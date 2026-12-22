package sqlite

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/store"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	_ "modernc.org/sqlite"
)

// Store is a SQLite-backed store.Store. Optional OnChange fires after mutations
// so a cloud syncer can debounce snapshot uploads.
type Store struct {
	mu       sync.Mutex
	db       *sql.DB
	path     string
	skills   string // export dir for tools that expect SkillsDir on disk
	onChange func()
}

var _ store.Store = (*Store)(nil)

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "awaki.db")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // safe with WAL + single writer
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite schema: %w", err)
	}
	// Best-effort column upgrades for existing DBs (CREATE TABLE IF NOT EXISTS won't alter).
	_, _ = db.Exec(`ALTER TABLE skills ADD COLUMN package_zip BLOB`)
	_, _ = db.Exec(`ALTER TABLE skills ADD COLUMN package_hash TEXT NOT NULL DEFAULT ''`)
	s := &Store{
		db:     db,
		path:   path,
		skills: filepath.Join(dataDir, "skills"),
	}
	_ = os.MkdirAll(s.skills, 0o755)
	// Best-effort repair of known skills-table corruption (malformed types /
	// broken unique index) so /skills and agent skill loading keep working.
	if dropped, err := s.repairSkillsTable(); err != nil {
		log.Warn().Err(err).Msg("skills table repair failed on open")
	} else if len(dropped) > 0 {
		log.Warn().Strs("dropped", dropped).Msg("skills table repaired on open; dropped malformed entries")
	}
	log.Info().Str("path", path).Msg("sqlite store open")
	return s, nil
}

func (s *Store) Path() string { return s.path }
func (s *Store) DB() *sql.DB  { return s.db }

// AccountsPersister exposes account rows on the main database so the
// accounts.Manager (internal/accounts) survives redeploys and snapshots.
func (s *Store) AccountsPersister() accounts.Persister {
	return accounts.NewSQLitePersister(s.db)
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.Close()
}

func (s *Store) SetOnChange(fn func()) { s.onChange = fn }

func (s *Store) touch() {
	if s.onChange != nil {
		s.onChange()
	}
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func (s *Store) setKV(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO kv(key,value,updated_at) VALUES(?,?,?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, value, now(),
	)
	return err
}

func (s *Store) getKV(key string) (string, bool) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM kv WHERE key=?`, key).Scan(&v)
	if err != nil {
		return "", false
	}
	return v, true
}

// ---------------------------------------------------------------------------
// Identity
// ---------------------------------------------------------------------------

func (s *Store) ReadSoul() string {
	v, _ := s.getKV("soul")
	return v
}

func (s *Store) WriteSoul(content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setKV("soul", content); err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) ReadUser() string {
	v, _ := s.getKV("user")
	return v
}

func (s *Store) WriteUser(content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setKV("user", content); err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) LoadTimezone() *time.Location {
	if user := s.ReadUser(); user != "" {
		for _, line := range strings.Split(user, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), "timezone:") {
				tz := strings.TrimSpace(line[len("timezone:"):])
				if loc, err := time.LoadLocation(tz); err == nil {
					return loc
				}
			}
		}
	}
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

// ---------------------------------------------------------------------------
// Memory
// ---------------------------------------------------------------------------

func (s *Store) ListMemory() ([]store.MemoryFile, error) {
	rows, err := s.db.Query(`SELECT name, content FROM memory ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MemoryFile
	for rows.Next() {
		var name, content string
		if err := rows.Scan(&name, &content); err != nil {
			return nil, err
		}
		out = append(out, store.MemoryFile{Name: name, Size: int64(len(content)), Content: content})
	}
	return out, rows.Err()
}

func (s *Store) ReadMemory(filename string) (string, error) {
	name := safeName(filename)
	var content string
	err := s.db.QueryRow(`SELECT content FROM memory WHERE name=?`, name).Scan(&content)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("memory file %q not found", name)
	}
	return content, err
}

func (s *Store) WriteMemory(filename, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := safeName(filename)
	_, err := s.db.Exec(
		`INSERT INTO memory(name,content,updated_at) VALUES(?,?,?)
		 ON CONFLICT(name) DO UPDATE SET content=excluded.content, updated_at=excluded.updated_at`,
		name, content, now(),
	)
	if err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) DeleteMemory(filename string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM memory WHERE name=?`, safeName(filename))
	if err != nil {
		return err
	}
	s.touch()
	return nil
}

// ---------------------------------------------------------------------------
// Skills
// ---------------------------------------------------------------------------

func (s *Store) SkillsDir() string { return s.skills }

// repairSkillsTable removes malformed skill rows (wrong types, null required
// columns, or duplicate primary keys that slipped past a broken index) and
// rebuilds the table so subsequent queries succeed. Returns names of dropped
// skills (for owner notification) and any hard error.
func (s *Store) repairSkillsTable() (dropped []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Read via rowid + CAST so we can recover even when types are wrong or
	// the unique index is corrupted. CAST turns numeric description into text
	// so Scan succeeds; we still reject rows whose updated_at is missing.
	const qFull = `SELECT rowid, CAST(name AS TEXT), CAST(description AS TEXT), CAST(body AS TEXT),
		package_zip, IFNULL(CAST(package_hash AS TEXT),''), CAST(updated_at AS TEXT)
		FROM skills`
	const qSimple = `SELECT rowid, CAST(name AS TEXT), CAST(description AS TEXT), CAST(body AS TEXT),
		CAST(updated_at AS TEXT) FROM skills`

	rows, err := s.db.Query(qFull)
	usePkg := true
	if err != nil {
		rows, err = s.db.Query(qSimple)
		if err != nil {
			return nil, err
		}
		usePkg = false
	}
	defer rows.Close()

	type goodRow struct {
		name, desc, body, hash, updated string
		pkg                             []byte
	}
	seen := map[string]bool{}
	var good []goodRow
	var badNames []string

	for rows.Next() {
		var rowid int64
		var name, desc, body, hash, updated string
		var pkg []byte
		var scanErr error
		if usePkg {
			scanErr = rows.Scan(&rowid, &name, &desc, &body, &pkg, &hash, &updated)
		} else {
			scanErr = rows.Scan(&rowid, &name, &desc, &body, &updated)
		}
		if scanErr != nil {
			badNames = append(badNames, fmt.Sprintf("rowid=%d", rowid))
			continue
		}
		// Reject rows that lack required text fields (nulls become empty after CAST)
		if name == "" || updated == "" {
			label := name
			if label == "" {
				label = fmt.Sprintf("rowid=%d", rowid)
			}
			badNames = append(badNames, label)
			continue
		}
		if desc == "" {
			desc = name
		}
		if seen[name] {
			badNames = append(badNames, name+" (duplicate)")
			continue
		}
		seen[name] = true
		good = append(good, goodRow{name: name, desc: desc, body: body, hash: hash, updated: updated, pkg: pkg})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(badNames) == 0 {
		return nil, nil
	}

	// Rebuild table to fix broken indexes and remove bad rows.
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM skills`); err != nil {
		return nil, err
	}
	for _, g := range good {
		_, err := tx.Exec(
			`INSERT INTO skills(name,description,body,package_zip,package_hash,updated_at) VALUES(?,?,?,?,?,?)`,
			g.name, g.desc, g.body, g.pkg, g.hash, g.updated,
		)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_, _ = s.db.Exec(`REINDEX skills`)
	log.Warn().Strs("dropped", badNames).Int("kept", len(good)).Msg("skills table repaired: dropped malformed rows")
	return badNames, nil
}

func (s *Store) LoadSkills() ([]store.Skill, error) {
	// First attempt normal load.
	out, err := s.loadSkillsOnce()
	if err == nil {
		return out, nil
	}
	// On any load failure (including "database disk image is malformed"), try repair.
	log.Warn().Err(err).Msg("skills load failed, attempting repair")
	dropped, repairErr := s.repairSkillsTable()
	if repairErr != nil {
		return nil, fmt.Errorf("skills load failed and repair failed: %w (original: %v)", repairErr, err)
	}
	if len(dropped) > 0 {
		out, err = s.loadSkillsOnce()
		if err != nil {
			return nil, err
		}
		_ = dropped
		return out, nil
	}
	return s.loadSkillsOnce()
}

func (s *Store) loadSkillsOnce() ([]store.Skill, error) {
	rows, err := s.db.Query(`SELECT name, description, body, package_zip, IFNULL(package_hash, '') FROM skills ORDER BY name`)
	if err != nil {
		// Older schema without package columns
		rows, err = s.db.Query(`SELECT name, description, body FROM skills ORDER BY name`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []store.Skill
		for rows.Next() {
			var name, desc, body string
			if err := rows.Scan(&name, &desc, &body); err != nil {
				log.Warn().Err(err).Msg("skipping unreadable skill row")
				continue
			}
			out = append(out, s.exportSkillRow(name, desc, body, nil, ""))
		}
		return out, rows.Err()
	}
	defer rows.Close()
	var out []store.Skill
	for rows.Next() {
		var name, desc, body, hash string
		var pkg []byte
		if err := rows.Scan(&name, &desc, &body, &pkg, &hash); err != nil {
			log.Warn().Err(err).Msg("skipping unreadable skill row")
			continue
		}
		out = append(out, s.exportSkillRow(name, desc, body, pkg, hash))
	}
	return out, rows.Err()
}

func (s *Store) exportSkillRow(name, desc, body string, pkg []byte, hash string) store.Skill {
	dir := filepath.Join(s.skills, name)
	_ = os.MkdirAll(dir, 0o755)
	mdPath := filepath.Join(dir, "SKILL.md")
	// Restore full package from DB zip when present (L2/L3 survive ephemeral disk).
	if len(pkg) > 0 {
		need := true
		if st, err := os.Stat(mdPath); err == nil && st.Size() > 0 {
			// Re-extract if hash file missing or mismatch
			hf := filepath.Join(dir, ".package_hash")
			if prev, err := os.ReadFile(hf); err == nil && string(prev) == hash && hash != "" {
				need = false
			}
		}
		if need {
			// Replace the tree so files removed from the package do not linger.
			if _, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg))); err == nil {
				_ = os.RemoveAll(dir)
			}
			_ = extractSkillZip(pkg, dir)
			if hash != "" {
				_ = os.WriteFile(filepath.Join(dir, ".package_hash"), []byte(hash), 0o644)
			}
		}
	} else {
		_ = os.WriteFile(mdPath, []byte(body), 0o644)
	}
	// Repairs rows saved with a broken block-scalar description (">-", "|").
	if domain.BrokenDescription(desc) {
		desc = domain.SkillDescription(body, desc)
	}
	if desc == "" {
		desc = name
	}
	sk := store.Skill{Name: name, Description: desc, FilePath: mdPath, Dir: dir}
	if st, err := os.Stat(filepath.Join(dir, "references")); err == nil && st.IsDir() {
		sk.HasReferences = true
	}
	if st, err := os.Stat(filepath.Join(dir, "scripts")); err == nil && st.IsDir() {
		sk.HasScripts = true
	}
	if st, err := os.Stat(filepath.Join(dir, "assets")); err == nil && st.IsDir() {
		sk.HasAssets = true
	}
	return sk
}

func (s *Store) CreateSkill(name, description, body string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = safeName(name)
	content := domain.ComposeSkillMD(name, description, body)
	description = domain.SkillDescription(content, description)
	dir := filepath.Join(s.skills, name)
	_ = os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	pkg, hash, err := zipSkillDir(dir)
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(
		`INSERT INTO skills(name,description,body,package_zip,package_hash,updated_at) VALUES(?,?,?,?,?,?)
		 ON CONFLICT(name) DO UPDATE SET description=excluded.description, body=excluded.body,
		 package_zip=excluded.package_zip, package_hash=excluded.package_hash, updated_at=excluded.updated_at`,
		name, description, content, pkg, hash, now(),
	)
	if err != nil {
		return "", err
	}
	_ = os.WriteFile(filepath.Join(dir, ".package_hash"), []byte(hash), 0o644)
	s.touch()
	return path, nil
}

func (s *Store) UpdateSkill(name, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = safeName(name)
	dir := filepath.Join(s.skills, name)
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		return err
	}
	pkg, hash, err := zipSkillDir(dir)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(
		`UPDATE skills SET description=COALESCE(NULLIF(?,''), description), body=?, package_zip=?, package_hash=?, updated_at=? WHERE name=?`,
		domain.ParseSkillMD(content).Description, content, pkg, hash, now(), name,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("skill %q not found", name)
	}
	_ = os.WriteFile(filepath.Join(dir, ".package_hash"), []byte(hash), 0o644)
	s.touch()
	return nil
}

// SyncSkillPackage zips the on-disk skill tree and stores it in SQLite if the hash changed.
func (s *Store) SyncSkillPackage(name string) (hash string, changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = safeName(name)
	dir := filepath.Join(s.skills, name)
	pkg, hash, err := zipSkillDir(dir)
	if err != nil {
		return "", false, err
	}
	var prev string
	_ = s.db.QueryRow(`SELECT IFNULL(package_hash,'') FROM skills WHERE name=?`, name).Scan(&prev)
	if prev == hash {
		return hash, false, nil
	}
	body, _ := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	_, err = s.db.Exec(
		`UPDATE skills SET description=COALESCE(NULLIF(?,''), description), body=?, package_zip=?, package_hash=?, updated_at=? WHERE name=?`,
		domain.ParseSkillMD(string(body)).Description, string(body), pkg, hash, now(), name,
	)
	if err != nil {
		return hash, false, err
	}
	_ = os.WriteFile(filepath.Join(dir, ".package_hash"), []byte(hash), 0o644)
	s.touch()
	return hash, true, nil
}

func (s *Store) DeleteSkill(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = safeName(name)
	_, err := s.db.Exec(`DELETE FROM skills WHERE name=?`, name)
	if err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(s.skills, name))
	s.touch()
	return nil
}

func (s *Store) ReadSkill(name string) (string, error) {
	name = safeName(name)
	var body string
	err := s.db.QueryRow(`SELECT body FROM skills WHERE name=?`, name).Scan(&body)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("skill %q not found", name)
	}
	return body, err
}

func zipSkillDir(dir string) ([]byte, string, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == "." || rel == ".package_hash" {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		// Store paths as skill-relative (no top-level skill name folder in zip payload)
		hdr := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate}
		hdr.SetMode(info.Mode()) // keeps scripts executable after a restore
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		f.Close()
		return err
	})
	if err != nil {
		_ = zw.Close()
		return nil, "", err
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func extractSkillZip(data []byte, dest string) error {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	_ = os.MkdirAll(dest, 0o755)
	for _, f := range r.File {
		name := filepath.Clean(f.Name)
		if name == "." || strings.HasPrefix(name, "..") {
			continue
		}
		target := filepath.Join(dest, name)
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644|(f.Mode()&0o111))
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		out.Close()
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Active chat
// ---------------------------------------------------------------------------

func (s *Store) GetActiveChatID() (string, error) {
	v, ok := s.getKV("active_chat")
	if !ok || v == "" {
		return "", fmt.Errorf("no active chat")
	}
	return v, nil
}

func (s *Store) SetActiveChatID(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setKV("active_chat", id); err != nil {
		return err
	}
	s.touch()
	return nil
}

// ---------------------------------------------------------------------------
// Chats
// ---------------------------------------------------------------------------

func (s *Store) NewChat() *store.Chat {
	nowt := time.Now()
	ch := &store.Chat{
		ID:        uuid.NewString(),
		Status:    "active",
		StartedAt: nowt,
		UpdatedAt: nowt,
	}
	ch.SetPersister(s)
	return ch
}

func (s *Store) SaveChat(ch *store.Chat) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch.UpdatedAt = time.Now()
	data, err := json.Marshal(ch)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO chats(id,meta_json,updated_at) VALUES(?,?,?)
		 ON CONFLICT(id) DO UPDATE SET meta_json=excluded.meta_json, updated_at=excluded.updated_at`,
		ch.ID, string(data), now(),
	)
	if err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) LoadChat(id string) (*store.Chat, error) {
	var meta string
	err := s.db.QueryRow(`SELECT meta_json FROM chats WHERE id=?`, id).Scan(&meta)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("chat %q not found", id)
	}
	if err != nil {
		return nil, err
	}
	var ch store.Chat
	if err := json.Unmarshal([]byte(meta), &ch); err != nil {
		return nil, err
	}
	ch.SetPersister(s)
	_ = s.LoadMessages(&ch)
	return &ch, nil
}

func (s *Store) ListChats() ([]store.ChatInfo, error) {
	rows, err := s.db.Query(`SELECT meta_json FROM chats ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ChatInfo
	for rows.Next() {
		var meta string
		if err := rows.Scan(&meta); err != nil {
			return nil, err
		}
		var ch store.Chat
		if json.Unmarshal([]byte(meta), &ch) != nil {
			continue
		}
		out = append(out, store.ChatInfo{
			ID:          ch.ID,
			Title:       ch.Title,
			Summary:     ch.Summary,
			Mode:        ch.Mode,
			ProjectSlug: ch.ProjectSlug,
			Tags:        ch.Tags,
			Status:      ch.Status,
			StartedAt:   ch.StartedAt,
			EndedAt:     ch.EndedAt,
			UpdatedAt:   ch.UpdatedAt,
			UserTurns:   ch.UserTurns,
		})
	}
	return out, rows.Err()
}

func (s *Store) ListChatsByProject(slug string) ([]store.ChatInfo, error) {
	rows, err := s.db.Query(`SELECT meta_json FROM chats WHERE json_extract(meta_json, '$.project_slug') = ? ORDER BY updated_at DESC`, slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ChatInfo
	for rows.Next() {
		var meta string
		if err := rows.Scan(&meta); err != nil {
			return nil, err
		}
		var ch store.Chat
		if json.Unmarshal([]byte(meta), &ch) != nil {
			continue
		}
		out = append(out, store.ChatInfo{
			ID:          ch.ID,
			Title:       ch.Title,
			Summary:     ch.Summary,
			Mode:        ch.Mode,
			ProjectSlug: ch.ProjectSlug,
			Tags:        ch.Tags,
			Status:      ch.Status,
			StartedAt:   ch.StartedAt,
			EndedAt:     ch.EndedAt,
			UpdatedAt:   ch.UpdatedAt,
			UserTurns:   ch.UserTurns,
		})
	}
	return out, rows.Err()
}

// DeleteChat removes the chat row and all of its messages atomically.
func (s *Store) DeleteChat(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE chat_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM chats WHERE id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) LoadMessages(ch *store.Chat) error {
	rows, err := s.db.Query(`SELECT turn_json FROM messages WHERE chat_id=? ORDER BY seq`, ch.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var msgs []store.Turn
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var t store.Turn
		if json.Unmarshal([]byte(raw), &t) != nil {
			continue
		}
		msgs = append(msgs, t)
	}
	ch.SetMessages(msgs)
	return rows.Err()
}

func (s *Store) AppendMessage(ch *store.Chat, msg store.Turn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var seq int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM messages WHERE chat_id=?`, ch.ID).Scan(&seq)
	seq++
	raw, _ := json.Marshal(msg)
	_, _ = s.db.Exec(`INSERT INTO messages(chat_id,seq,turn_json) VALUES(?,?,?)`, ch.ID, seq, string(raw))
	// keep meta in sync
	ch.UpdatedAt = time.Now()
	data, _ := json.Marshal(ch)
	_, _ = s.db.Exec(
		`INSERT INTO chats(id,meta_json,updated_at) VALUES(?,?,?)
		 ON CONFLICT(id) DO UPDATE SET meta_json=excluded.meta_json, updated_at=excluded.updated_at`,
		ch.ID, string(data), now(),
	)
	s.touch()
}

func (s *Store) ReplaceMessages(ch *store.Chat, msgs []store.Turn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE chat_id=?`, ch.ID); err != nil {
		return err
	}
	for i, msg := range msgs {
		raw, _ := json.Marshal(msg)
		if _, err := tx.Exec(`INSERT INTO messages(chat_id,seq,turn_json) VALUES(?,?,?)`, ch.ID, i+1, string(raw)); err != nil {
			return err
		}
	}
	ch.UpdatedAt = time.Now()
	data, _ := json.Marshal(ch)
	if _, err := tx.Exec(
		`INSERT INTO chats(id,meta_json,updated_at) VALUES(?,?,?)
		 ON CONFLICT(id) DO UPDATE SET meta_json=excluded.meta_json, updated_at=excluded.updated_at`,
		ch.ID, string(data), now(),
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) TextMessages(ch *store.Chat) ([]store.Message, error) {
	if err := s.LoadMessages(ch); err != nil {
		return nil, err
	}
	var out []store.Message
	for _, t := range ch.Messages() {
		var text strings.Builder
		for _, b := range t.Content {
			if b.Type == "text" || b.Type == "" {
				text.WriteString(b.Text)
			}
		}
		out = append(out, store.Message{Role: t.Role, Content: text.String()})
	}
	return out, nil
}

func (s *Store) HasMessages(ch *store.Chat) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM messages WHERE chat_id=?`, ch.ID).Scan(&n)
	return n > 0
}

// ---------------------------------------------------------------------------
// Config blobs (providers / schedules JSON)
// ---------------------------------------------------------------------------

func (s *Store) GetConfigJSON(name string) ([]byte, error) {
	v, ok := s.getKV("config:" + name)
	if !ok {
		return nil, fmt.Errorf("config %q not found", name)
	}
	return []byte(v), nil
}

func (s *Store) SetConfigJSON(name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setKV("config:"+name, string(data)); err != nil {
		return err
	}
	s.touch()
	return nil
}

// ---------------------------------------------------------------------------
// Blob pointers (project zips etc.)
// ---------------------------------------------------------------------------

type BlobRef struct {
	Kind      string
	Key       string
	FileID    string
	MessageID int
	Hash      string
	Size      int64
	MetaJSON  string
}

func (s *Store) UpsertBlob(ref BlobRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO blobs(kind,key,file_id,message_id,hash,size,meta_json,updated_at)
		 VALUES(?,?,?,?,?,?,?,?)
		 ON CONFLICT(kind,key) DO UPDATE SET
		   file_id=excluded.file_id, message_id=excluded.message_id,
		   hash=excluded.hash, size=excluded.size, meta_json=excluded.meta_json,
		   updated_at=excluded.updated_at`,
		ref.Kind, ref.Key, ref.FileID, ref.MessageID, ref.Hash, ref.Size, ref.MetaJSON, now(),
	)
	if err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) GetBlob(kind, key string) (BlobRef, bool) {
	var r BlobRef
	err := s.db.QueryRow(
		`SELECT kind,key,file_id,message_id,hash,size,meta_json FROM blobs WHERE kind=? AND key=?`,
		kind, key,
	).Scan(&r.Kind, &r.Key, &r.FileID, &r.MessageID, &r.Hash, &r.Size, &r.MetaJSON)
	if err != nil {
		return BlobRef{}, false
	}
	return r, true
}

func (s *Store) ListBlobs(kind string) []BlobRef {
	rows, err := s.db.Query(`SELECT kind,key,file_id,message_id,hash,size,meta_json FROM blobs WHERE kind=?`, kind)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []BlobRef
	for rows.Next() {
		var r BlobRef
		if rows.Scan(&r.Kind, &r.Key, &r.FileID, &r.MessageID, &r.Hash, &r.Size, &r.MetaJSON) == nil {
			out = append(out, r)
		}
	}
	return out
}

// DeleteBlob removes a blob pointer (not the remote file; see ProjectBlobStore).
func (s *Store) DeleteBlob(kind, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM blobs WHERE kind=? AND key=?`, kind, key); err != nil {
		return err
	}
	s.touch()
	return nil
}

func safeName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.ReplaceAll(name, "..", "")
	if name == "" || name == "." {
		return "unnamed"
	}
	return name
}

// ---------------------------------------------------------------------------
// SSH identities (survive redeploy via DB snapshot)
// ---------------------------------------------------------------------------

// SSHIdentityRow is the durable form of an SSH identity (private key included).
type SSHIdentityRow struct {
	ID         string
	Host       string
	HostName   string
	User       string
	PrivateKey []byte
	PublicKey  string
	GitName    string
	GitEmail   string
	GitHubUser string
	CreatedAt  string
}

func (s *Store) ListSSHIdentities() ([]SSHIdentityRow, error) {
	rows, err := s.db.Query(`SELECT id, host, host_name, user_name, private_key, public_key,
		git_name, git_email, github_user, created_at FROM ssh_identities ORDER BY host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SSHIdentityRow
	for rows.Next() {
		var r SSHIdentityRow
		if err := rows.Scan(&r.ID, &r.Host, &r.HostName, &r.User, &r.PrivateKey, &r.PublicKey,
			&r.GitName, &r.GitEmail, &r.GitHubUser, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertSSHIdentity(r SSHIdentityRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.CreatedAt == "" {
		r.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO ssh_identities(id,host,host_name,user_name,private_key,public_key,git_name,git_email,github_user,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			host=excluded.host, host_name=excluded.host_name, user_name=excluded.user_name,
			private_key=excluded.private_key, public_key=excluded.public_key,
			git_name=excluded.git_name, git_email=excluded.git_email,
			github_user=excluded.github_user`,
		r.ID, r.Host, r.HostName, r.User, r.PrivateKey, r.PublicKey, r.GitName, r.GitEmail, r.GitHubUser, r.CreatedAt,
	)
	if err != nil {
		return err
	}
	s.touch()
	return nil
}

func (s *Store) DeleteSSHIdentity(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM ssh_identities WHERE id=? OR host=?`, id, id)
	if err != nil {
		return err
	}
	s.touch()
	return nil
}
