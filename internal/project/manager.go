package project

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/gemechischala/awaki/internal/workspace"
)

const (
	ModeChat    = "chat"
	ModeProject = "project"

	// maxArchiveBytes is the largest archive we will upload. A bot may upload
	// 50MB but can only DOWNLOAD 20MB, so anything bigger could never be restored.
	maxArchiveBytes = 19 << 20
)

// effectiveArchiveBytes is the cap used by syncLocked; overridden by
// SetArchiveLimit at boot. Defaults to maxArchiveBytes (19 MB, Bot API).
var effectiveArchiveBytes = maxArchiveBytes

// SetArchiveLimit raises the project-archive size cap. Pass 0 to keep the
// default 19 MB; pass a larger value when the transport is MTProto (which has
// no 20 MB download limit).
func SetArchiveLimit(maxBytes int) {
	if maxBytes > 0 && maxBytes > effectiveArchiveBytes {
		effectiveArchiveBytes = maxBytes
	}
}

// Meta is persisted next to the working tree and in archive captions.
type Meta struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Slug        string    `json:"slug"`
	ChatID      string    `json:"chat_id,omitempty"`
	Hash        string    `json:"hash,omitempty"`         // legacy: zip-byte hash (backward compat)
	ContentHash string    `json:"content_hash,omitempty"` // content-based hash (file paths + contents)
	GitHead     string    `json:"git_head,omitempty"`     // "relpath=sha" per repository found in the tree at sync time (diagnostics)
	GitOmitted  bool      `json:"git_omitted,omitempty"`  // archive exceeded the size limit and was re-taken without .git/objects
	FileCount   int       `json:"file_count,omitempty"`   // number of non-ignored files
	TotalSize   int64     `json:"total_size,omitempty"`   // total bytes of non-ignored files
	LastEditor  string    `json:"last_editor,omitempty"`  // last chat_id that edited
	UpdatedAt   time.Time `json:"updated_at"`
}

// ProjectState tracks in-memory dirty state for auto-sync. Not persisted.
type ProjectState struct {
	mu          sync.Mutex
	slug        string
	dirty       bool
	changeCount int
	lastSync    time.Time
}

func newProjectState(slug string) *ProjectState {
	return &ProjectState{slug: slug}
}

func (ps *ProjectState) markDirty() {
	ps.mu.Lock()
	ps.dirty = true
	ps.changeCount++
	ps.mu.Unlock()
}

func (ps *ProjectState) isDirtyAndClear() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	d := ps.dirty
	ps.dirty = false
	ps.changeCount = 0
	return d
}

func (ps *ProjectState) setLastSync(t time.Time) {
	ps.mu.Lock()
	ps.lastSync = t
	ps.mu.Unlock()
}

func (ps *ProjectState) lastSyncTime() time.Time {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.lastSync
}

// slugLocks serializes restore, sync and delete per project, so a background
// sync never reads a tree that is still being restored.
var slugLocks sync.Map

func lockSlug(slug string) (unlock func()) {
	v, _ := slugLocks.LoadOrStore(slug, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

var psMu sync.Mutex
var projectStates = map[string]*ProjectState{}

func stateFor(slug string) *ProjectState {
	psMu.Lock()
	defer psMu.Unlock()
	s, ok := projectStates[slug]
	if !ok {
		s = newProjectState(slug)
		projectStates[slug] = s
	}
	return s
}

// BlobStore is the durable backend (local files and/or Telegram).
type BlobStore interface {
	SaveArchive(ctx context.Context, meta Meta, zip []byte) error
	LoadArchive(ctx context.Context, slug string) (Meta, []byte, error)
	ListArchives(ctx context.Context) ([]Meta, error)
	// DeleteArchive removes the archive for slug. Deleting a missing archive is
	// not an error.
	DeleteArchive(ctx context.Context, slug string) error
}

// Manager owns local project dirs under dataDir/projects.
type Manager struct {
	dataDir string
	blobs   BlobStore

	mu       sync.Mutex
	onChange func()
}

func NewManager(dataDir string, blobs BlobStore) *Manager {
	if blobs == nil {
		blobs = NewLocalBlobStore(filepath.Join(dataDir, "project-archives"))
	}
	return &Manager{dataDir: dataDir, blobs: blobs}
}

// SetOnChange registers a callback fired after project-affecting operations,
// so an auto-syncer can debounce zip uploads to cloud storage.
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *Manager) touch() {
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (m *Manager) projectsRoot() string {
	return filepath.Join(m.dataDir, "projects")
}

func (m *Manager) scratchRoot() string {
	return filepath.Join(m.dataDir, "scratch")
}

func (m *Manager) ProjectDir(slug string) string {
	return filepath.Join(m.projectsRoot(), slug)
}

func (m *Manager) metaPath(slug string) string {
	return filepath.Join(m.ProjectDir(slug), ".awaki-project.json")
}

// ActivateScratch sets workspace to a per-chat disposable dir (normal chats).
func (m *Manager) ActivateScratch(chatID string) error {
	dir := filepath.Join(m.scratchRoot(), chatID)
	return workspace.SetRoot(dir)
}

// ActivateProject sets workspace to projects/{slug}, restoring the archive when
// the local tree has no files. If an archive cannot be loaded it returns an
// error and leaves the workspace unchanged: an empty stand-in would later be
// synced over the real project.
func (m *Manager) ActivateProject(ctx context.Context, slug string) error {
	if !validSlug(slug) {
		return fmt.Errorf("invalid project slug %q", slug)
	}
	defer lockSlug(slug)()
	if err := m.hydrate(ctx, slug); err != nil {
		return err
	}
	return workspace.SetRoot(m.ProjectDir(slug))
}

// hydrate makes sure the local tree holds the project's files. Caller holds the
// slug lock. The marker file alone proves nothing, so the tree itself is checked.
func (m *Manager) hydrate(ctx context.Context, slug string) error {
	dir := m.ProjectDir(slug)
	files, err := archivedPaths(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(files) > 0 {
		return nil // local work is newer than or equal to the archive
	}
	meta, data, err := m.blobs.LoadArchive(ctx, slug)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(dir, 0o755) // never archived: genuinely empty
	}
	if err != nil {
		return fmt.Errorf("load archive for %q: %w", slug, err)
	}
	if !zipHasFiles(data) {
		return os.MkdirAll(dir, 0o755) // empty archive: nothing to restore
	}

	// Extract aside and swap in, so a failed restore never leaves a partial tree.
	if err := os.MkdirAll(m.projectsRoot(), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(m.dataDir, ".restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	fresh := filepath.Join(tmp, "new")
	if err := ExtractZip(data, fresh); err != nil {
		return fmt.Errorf("extract project %q: %w", slug, err)
	}
	old := filepath.Join(tmp, "old")
	if err := os.Rename(dir, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(fresh, dir); err != nil {
		_ = os.Rename(old, dir)
		return err
	}
	// Carry over files that are never archived (.env, build output, the marker).
	if err := moveMissing(old, dir); err != nil {
		log.Warn().Err(err).Str("slug", slug).Msg("project restore: some local-only files were not carried over")
	}
	if local, err := readMetaFile(m.metaPath(slug)); err == nil && meta.ID == "" {
		meta = local // some backends return no metadata; keep the id and name
	}
	meta.Slug = slug
	if meta.Name == "" {
		meta.Name = slug
	}
	log.Info().Str("slug", slug).Int("bytes", len(data)).Msg("project restored from archive")
	return m.writeMeta(meta)
}

// moveMissing moves entries of src into dst without overwriting anything.
func moveMissing(src, dst string) error {
	entries, err := os.ReadDir(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		info, err := os.Lstat(to)
		switch {
		case os.IsNotExist(err):
			if err := os.Rename(from, to); err != nil {
				return err
			}
		case err != nil:
			return err
		case info.IsDir() && e.IsDir():
			if err := moveMissing(from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// Create creates a new project directory and meta; does not bind chat (caller does).
// It refuses to reuse a slug that already exists locally or in the blob store
// (allocates slug-2, slug-3, … instead) so cloud archives are never clobbered.
func (m *Manager) Create(name, chatID string) (Meta, error) {
	return m.CreateCtx(context.Background(), name, chatID)
}

// CreateCtx is Create with a context so cloud existence can be checked.
func (m *Manager) CreateCtx(ctx context.Context, name, chatID string) (Meta, error) {
	slug := Slugify(name)
	base := slug
	for i := 2; ; i++ {
		exists, _, _ := m.ProjectExists(ctx, slug)
		if !exists {
			// Also require the directory itself to be free (race / empty dir).
			if _, err := os.Stat(m.ProjectDir(slug)); os.IsNotExist(err) {
				break
			}
		}
		slug = fmt.Sprintf("%s-%d", base, i)
		if i > 50 {
			return Meta{}, fmt.Errorf("could not allocate unique slug")
		}
	}
	meta := Meta{
		ID:        uuid.NewString(),
		Name:      strings.TrimSpace(name),
		Slug:      slug,
		ChatID:    chatID,
		UpdatedAt: time.Now().UTC(),
	}
	if meta.Name == "" {
		meta.Name = slug
	}
	if err := os.MkdirAll(m.ProjectDir(slug), 0o755); err != nil {
		return Meta{}, err
	}
	if err := m.writeMeta(meta); err != nil {
		return Meta{}, err
	}
	if err := workspace.SetRoot(m.ProjectDir(slug)); err != nil {
		return Meta{}, err
	}
	log.Info().Str("slug", slug).Str("name", meta.Name).Msg("project created")
	return meta, nil
}

func (m *Manager) writeMeta(meta Meta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.metaPath(meta.Slug), data, 0o644)
}

// ImportProject ensures a project exists at the exact exported slug.
// Unlike Create, it never allocates a new slug or UUID.
//
//	merge (overwrite=false): if slug exists, leave local meta as-is and return it
//	                         (so chats can be remapped onto the local project id);
//	                         if missing, create with the exported id/slug.
//	overwrite: replace meta with the export (same slug), keeping the export id.
//
// Returns the effective meta that callers should use for chat linking.
func (m *Manager) ImportProject(meta Meta, overwrite bool) (effective Meta, changed bool, err error) {
	meta.Slug = strings.TrimSpace(meta.Slug)
	meta.Name = strings.TrimSpace(meta.Name)
	if meta.Slug == "" {
		if meta.Name != "" {
			meta.Slug = Slugify(meta.Name)
		} else {
			return Meta{}, false, fmt.Errorf("project slug is required")
		}
	}
	if meta.Name == "" {
		meta.Name = meta.Slug
	}
	if meta.ID == "" {
		meta.ID = uuid.NewString()
	}
	if meta.UpdatedAt.IsZero() {
		meta.UpdatedAt = time.Now().UTC()
	}

	exists, local, _ := m.ProjectExists(context.Background(), meta.Slug)
	if exists && !overwrite {
		// Keep local meta (union semantics). Ensure directory exists for tree merge.
		_ = os.MkdirAll(m.ProjectDir(local.Slug), 0o755)
		if local.ID == "" {
			local.ID = meta.ID
			_ = m.writeMeta(local)
		}
		return local, false, nil
	}
	if err := os.MkdirAll(m.ProjectDir(meta.Slug), 0o755); err != nil {
		return Meta{}, false, err
	}
	if err := m.writeMeta(meta); err != nil {
		return Meta{}, false, err
	}
	m.touch()
	log.Info().Str("slug", meta.Slug).Str("id", meta.ID).Bool("overwrite", overwrite).Msg("project imported")
	return meta, true, nil
}

func (m *Manager) ReadMeta(slug string) (Meta, error) {
	return readMetaFile(m.metaPath(slug))
}

func readMetaFile(path string) (Meta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Meta{}, err
	}
	var meta Meta
	if err := json.Unmarshal(data, &meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

// ProjectExists reports whether a project is already known: local meta file,
// local project directory, or an archive in the blob store (cloud/local zip).
// Use this before creating so /project <slug> activates existing work instead
// of overwriting it with an empty tree.
func (m *Manager) ProjectExists(ctx context.Context, slug string) (bool, Meta, error) {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return false, Meta{}, nil
	}
	if meta, err := m.ReadMeta(slug); err == nil {
		return true, meta, nil
	}
	// Directory present but meta missing (e.g. partial restore) — still exists.
	if info, err := os.Stat(m.ProjectDir(slug)); err == nil && info.IsDir() {
		return true, Meta{Name: slug, Slug: slug}, nil
	}
	if m.blobs != nil {
		if list, err := m.blobs.ListArchives(ctx); err == nil {
			for _, meta := range list {
				if meta.Slug == slug {
					return true, meta, nil
				}
			}
		}
		// List may be incomplete; try a direct load as a last resort.
		if meta, _, err := m.blobs.LoadArchive(ctx, slug); err == nil {
			return true, meta, nil
		}
	}
	return false, Meta{}, nil
}

// zipHasFiles reports whether an archive holds anything. An unreadable archive
// counts as holding data.
func zipHasFiles(data []byte) bool {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	return err != nil || len(r.File) > 0
}

// Sync zips the local tree and saves to the blob store if content changed.
// Change detection uses the content hash (file paths + contents), not zip bytes,
// so re-zipping the same files does not trigger a re-upload.
// lastEditor is the chat_id that triggered the change (may be empty).
func (m *Manager) Sync(ctx context.Context, slug string, lastEditor ...string) (Meta, error) {
	defer lockSlug(slug)()
	return m.syncLocked(ctx, slug, lastEditor...)
}

func (m *Manager) syncLocked(ctx context.Context, slug string, lastEditor ...string) (Meta, error) {
	meta, err := m.ReadMeta(slug)
	if err != nil {
		// synthesize from slug
		meta = Meta{ID: uuid.NewString(), Name: slug, Slug: slug, UpdatedAt: time.Now().UTC()}
	}
	data, contentHash, fileCount, totalSize, err := ZipTree(m.ProjectDir(slug))
	if err != nil {
		return meta, err
	}
	if meta.ContentHash == contentHash && contentHash != "" {
		log.Debug().Str("slug", slug).Msg("project sync skipped (content unchanged)")
		return meta, nil
	}
	// Never push an empty local tree over a non-empty archive. "Could not read
	// the archive" counts as non-empty: it is exactly when data is at risk.
	if fileCount == 0 {
		_, old, loadErr := m.blobs.LoadArchive(ctx, slug)
		switch {
		case errors.Is(loadErr, fs.ErrNotExist):
			// nothing to lose
		case loadErr != nil:
			return meta, fmt.Errorf("refusing to sync empty tree for %q: cannot verify existing archive: %w", slug, loadErr)
		case zipHasFiles(old):
			return meta, fmt.Errorf("refusing to overwrite non-empty archive for %q with empty local tree", slug)
		}
	}
	// Size guard. History is worth keeping, but Telegram's document limit is
	// 50MB, so an oversized archive is re-taken without the object database
	// (refs, HEAD and packed-refs still ship, which keeps the present state) and
	// the degradation is recorded instead of failing the sync outright.
	if len(data) > effectiveArchiveBytes {
		log.Warn().Str("slug", slug).Int("bytes", len(data)).
			Msg("project archive over size limit; retrying without .git/objects")
		trimmed, _, tCount, tSize, tErr := ZipTreeExceptGitObjects(m.ProjectDir(slug))
		if tErr != nil {
			return meta, fmt.Errorf("project archive too large (%d bytes) and the fallback failed: %w", len(data), tErr)
		}
		if len(trimmed) > effectiveArchiveBytes {
			return meta, fmt.Errorf("project archive too large (%d bytes) even without .git/objects; add ignores or split the project", len(trimmed))
		}
		// contentHash stays that of the FULL tree, which is what auto-sync
		// compares against; otherwise it would re-upload on every tick.
		data, fileCount, totalSize = trimmed, tCount, tSize
		meta.GitOmitted = true
	} else {
		meta.GitOmitted = false
	}
	// Keep legacy zip-byte hash for backward compatibility.
	meta.Hash = LegacyZipHash(data)
	meta.ContentHash = contentHash
	meta.GitHead = strings.Join(GitHeads(m.ProjectDir(slug)), ",")
	meta.FileCount = fileCount
	meta.TotalSize = totalSize
	if len(lastEditor) > 0 && lastEditor[0] != "" {
		meta.LastEditor = lastEditor[0]
	}
	meta.UpdatedAt = time.Now().UTC()
	if err := m.blobs.SaveArchive(ctx, meta, data); err != nil {
		return meta, err
	}
	_ = m.writeMeta(meta)
	log.Info().Str("slug", slug).Str("content_hash", contentHash).Int("bytes", len(data)).Msg("project synced")
	return meta, nil
}

// MarkDirty marks the project tree as changed so a debounced auto-sync will
// pick it up on the next tick.
func (m *Manager) MarkDirty(slug string) {
	stateFor(slug).markDirty()
}

// IsDirtyAndClear returns the dirty flag and resets it.
func (m *Manager) IsDirtyAndClear(slug string) bool {
	return stateFor(slug).isDirtyAndClear()
}

// LastSync returns the last successful sync time for a slug.
func (m *Manager) LastSync(slug string) time.Time {
	return stateFor(slug).lastSyncTime()
}

// SyncIfDirty zips and uploads the project only if it has been marked dirty
// since the last sync AND the content hash actually changed. Returns
// (synced, meta, err). If not dirty, returns (false, meta, nil) without
// touching cloud storage. lastEditor is the chat_id that triggered the change.
func (m *Manager) SyncIfDirty(ctx context.Context, slug string, lastEditor ...string) (bool, Meta, error) {
	if !m.IsDirtyAndClear(slug) {
		meta, _ := m.ReadMeta(slug)
		return false, meta, nil
	}
	meta, err := m.Sync(ctx, slug, lastEditor...)
	if err != nil {
		return false, meta, err
	}
	stateFor(slug).setLastSync(meta.UpdatedAt)
	return true, meta, nil
}

// SyncIfTreeChanged uploads the project archive when the CONTENT HASH of the
// local tree differs from the last synced hash. Unlike SyncIfDirty it does not
// depend on a tool having called MarkDirty, so changes made through bash, a
// build script, or any other path are still picked up. It also never clears the
// dirty flag, so a change can never be stranded (the hash is the source of
// truth). Returns (synced, meta, err).
func (m *Manager) SyncIfTreeChanged(ctx context.Context, slug string, lastEditor ...string) (bool, Meta, error) {
	defer lockSlug(slug)()
	meta, err := m.ReadMeta(slug)
	if err != nil {
		meta = Meta{Name: slug, Slug: slug}
	}
	dir := m.ProjectDir(slug)
	// Ephemeral disks: project trees are restored lazily on first use.
	// Auto-sync must not treat "not on disk yet" as a failure — there is
	// nothing local to upload until EnsureSessionWorkspace / ActivateProject
	// has materialized the archive.
	if st, statErr := os.Stat(dir); statErr != nil || !st.IsDir() {
		if statErr != nil && !os.IsNotExist(statErr) {
			return false, meta, statErr
		}
		log.Debug().Str("slug", slug).Msg("project auto-sync skipped (local tree not restored yet)")
		return false, meta, nil
	}
	hash, err := ContentHash(dir)
	if err != nil {
		return false, meta, err
	}
	// Change detection is the content hash alone: it covers every archived byte,
	// the git object database included. That means a repack (git gc, an occasional
	// `git repack`) re-uploads once — accepted deliberately. A second, git-aware
	// signal cannot tell "objects pruned" from "objects added", because both move
	// the object paths, so it would suppress real changes in order to hide a rare
	// redundant upload. Re-uploading is the safe failure mode.
	if meta.ContentHash != "" && meta.ContentHash == hash {
		return false, meta, nil // no real change — nothing to upload
	}
	meta, err = m.syncLocked(ctx, slug, lastEditor...)
	if err != nil {
		return false, meta, err
	}
	_ = m.writeMeta(meta)
	stateFor(slug).setLastSync(meta.UpdatedAt)
	return true, meta, nil
}

// Delete permanently removes a project: the archive in the durable backend
// first (so a failure leaves everything intact and the delete can be retried),
// then the local working tree and in-memory sync state. Chats bound to the
// project are the caller's responsibility.
func (m *Manager) Delete(ctx context.Context, slug string) error {
	slug = strings.TrimSpace(slug)
	if !validSlug(slug) {
		return fmt.Errorf("invalid project slug %q", slug)
	}
	defer lockSlug(slug)()
	if m.blobs != nil {
		if err := m.blobs.DeleteArchive(ctx, slug); err != nil {
			return fmt.Errorf("delete archive: %w", err)
		}
	}
	if err := os.RemoveAll(m.ProjectDir(slug)); err != nil {
		return fmt.Errorf("remove project files: %w", err)
	}
	psMu.Lock()
	delete(projectStates, slug)
	psMu.Unlock()
	m.touch()
	return nil
}

// RemoveScratch deletes a chat's scratch workspace. Missing is fine.
func (m *Manager) RemoveScratch(chatID string) error {
	if !validSlug(chatID) {
		return nil
	}
	return os.RemoveAll(filepath.Join(m.scratchRoot(), chatID))
}

// ListLocal returns projects present on disk.
func (m *Manager) ListLocal() ([]Meta, error) {
	entries, err := os.ReadDir(m.projectsRoot())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Meta
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		meta, err := m.ReadMeta(e.Name())
		if err != nil {
			out = append(out, Meta{Name: e.Name(), Slug: e.Name()})
			continue
		}
		out = append(out, meta)
	}
	return out, nil
}

// EnsureSessionWorkspace sets scratch or project root for a chat.
func (m *Manager) EnsureSessionWorkspace(ctx context.Context, mode, slug, chatID string) error {
	if mode == ModeProject && slug != "" {
		return m.ActivateProject(ctx, slug)
	}
	if chatID == "" {
		chatID = "default"
	}
	return m.ActivateScratch(chatID)
}

// ListCloud returns archives from the blob backend (Telegram + local).
func (m *Manager) ListCloud(ctx context.Context) ([]Meta, error) {
	return m.blobs.ListArchives(ctx)
}

// CopyTreeIgnoring copies files from src into dest, applying archive rules.
// Existing files in dest are overwritten. Directories are created as needed.
// Returns the number of files copied.
func CopyTreeIgnoring(src, dest string) (int, error) {
	if src == "" || dest == "" {
		return 0, fmt.Errorf("src and dest required")
	}
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return 0, err
	}
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return 0, err
	}
	if srcAbs == destAbs {
		return 0, nil
	}
	// Avoid copying a parent into a child
	if strings.HasPrefix(destAbs+string(os.PathSeparator), srcAbs+string(os.PathSeparator)) {
		return 0, fmt.Errorf("refusing to copy parent into child")
	}
	if err := os.MkdirAll(destAbs, 0o755); err != nil {
		return 0, err
	}
	copied := 0
	err = filepath.Walk(srcAbs, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcAbs, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if shouldExcludeFromArchive(relSlash) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(destAbs, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		copied++
		return nil
	})
	return copied, err
}

// PromoteFromWorkspace creates a project and copies the current workspace
// (usually scratch) into it. Caller is responsible for updating chat mode/slug
// and calling Sync. Returns meta and how many files were copied.
//
// If a project with the same slug already exists (local or cloud), this returns
// an error — callers should ActivateProject instead of promote/create.
func (m *Manager) PromoteFromWorkspace(name, chatID, currentRoot string) (Meta, int, error) {
	return m.PromoteFromWorkspaceCtx(context.Background(), name, chatID, currentRoot)
}

// PromoteFromWorkspaceCtx is PromoteFromWorkspace with context for existence checks.
func (m *Manager) PromoteFromWorkspaceCtx(ctx context.Context, name, chatID, currentRoot string) (Meta, int, error) {
	slug := Slugify(name)
	if exists, existing, _ := m.ProjectExists(ctx, slug); exists {
		return existing, 0, fmt.Errorf("project %q already exists (use activate, not create)", existing.Slug)
	}
	meta, err := m.CreateCtx(ctx, name, chatID)
	if err != nil {
		return Meta{}, 0, err
	}
	n := 0
	if currentRoot != "" {
		// Create already set workspace to the new project dir — copy from the
		// previous root before that happened would be ideal, so callers should
		// pass the old root. If currentRoot is already the project dir, skip.
		projDir := m.ProjectDir(meta.Slug)
		if filepath.Clean(currentRoot) != filepath.Clean(projDir) {
			n, err = CopyTreeIgnoring(currentRoot, projDir)
			if err != nil {
				return meta, n, fmt.Errorf("copy workspace into project: %w", err)
			}
		}
	}
	// Ensure workspace is bound to the new project
	_ = workspace.SetRoot(m.ProjectDir(meta.Slug))
	m.touch()
	return meta, n, nil
}

// Rename changes the display name of a project (the slug / directory never
// change, so chats bound to it stay valid). The new name is written to the
// local meta file and — best effort — to the cloud archive caption.
func (m *Manager) Rename(ctx context.Context, slug, name string) (Meta, error) {
	name = strings.TrimSpace(strings.Join(strings.Fields(name), " "))
	if name == "" {
		return Meta{}, fmt.Errorf("name is empty")
	}
	if len([]rune(name)) > 60 {
		return Meta{}, fmt.Errorf("name too long (max 60 characters)")
	}
	defer lockSlug(slug)()
	meta, err := m.ReadMeta(slug)
	if err != nil {
		if info, serr := os.Stat(m.ProjectDir(slug)); serr != nil || !info.IsDir() {
			return Meta{}, fmt.Errorf("project %q is not available locally", slug)
		}
		meta = Meta{ID: uuid.NewString(), Slug: slug, UpdatedAt: time.Now().UTC()}
	}
	meta.Name = name
	if err := m.writeMeta(meta); err != nil {
		return Meta{}, err
	}
	if m.blobs != nil {
		// Re-save the archive so the new caption reaches the cloud, but never
		// push an empty tree (Sync's safety rule).
		if data, contentHash, fileCount, size, zerr := ZipTree(m.ProjectDir(slug)); zerr == nil && fileCount > 0 && len(data) <= effectiveArchiveBytes {
			meta.ContentHash = contentHash
			meta.GitHead = strings.Join(GitHeads(m.ProjectDir(slug)), ",")
			meta.FileCount = fileCount
			meta.TotalSize = size
			meta.Hash = LegacyZipHash(data)
			_ = m.writeMeta(meta)
			if err := m.blobs.SaveArchive(ctx, meta, data); err != nil {
				log.Warn().Err(err).Str("slug", slug).Msg("project rename: cloud caption update failed")
			}
		}
	}
	m.touch()
	return meta, nil
}
