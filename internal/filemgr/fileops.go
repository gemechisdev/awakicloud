package filemgr

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	MaxCopyFiles   = 5000
	MaxCopyBytes   = 200 << 20
	MaxZipEntries  = 5000
	MaxUnzipBytes  = 200 << 20
	maxConflictsIn = 5
)

// resolveDest turns what the owner typed into a target path inside the root.
// An existing folder (or a trailing "/") means "put it inside"; anything else
// is the new full path. Missing parent folders are allowed (created later).
func (m *Manager) resolveDest(src, dest string) (string, error) {
	root := m.Root()
	raw := strings.TrimSpace(strings.ReplaceAll(dest, "\\", "/"))
	if raw == "" {
		return "", errors.New("destination is empty")
	}
	intoDir := strings.HasSuffix(raw, "/")
	var abs string
	if filepath.IsAbs(raw) {
		abs = filepath.Clean(raw)
	} else {
		clean := path.Clean(raw)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return "", ErrOutside
		}
		abs = filepath.Join(root, filepath.FromSlash(clean))
	}
	if !Within(root, abs) {
		return "", ErrOutside
	}
	if st, err := os.Stat(abs); err == nil && st.IsDir() {
		intoDir = true
	}
	target := abs
	if intoDir {
		target = filepath.Join(abs, filepath.Base(src))
	}
	if target == root {
		return "", errors.New("pick a destination inside the workspace")
	}
	if Within(src, target) && src != target {
		if st, err := os.Stat(src); err == nil && st.IsDir() {
			return "", errors.New("cannot put a folder inside itself")
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(strings.TrimPrefix(target, root)), "/") {
		if seg == "" {
			continue
		}
		if err := ValidateName(seg); err != nil {
			return "", err
		}
	}
	if err := m.checkWritePath(target); err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("%s already exists", code(m.Rel(target)))
	}
	return target, nil
}

// Move moves the file or folder behind id to dest. The id follows the item.
func (m *Manager) Move(id int, dest string) (rel string, err error) {
	src, err := m.Resolve(id)
	if err != nil {
		return "", err
	}
	if src == m.Root() {
		return "", errors.New("the workspace root cannot be moved")
	}
	target, err := m.resolveDest(src, dest)
	if err != nil {
		return "", err
	}
	if target == src {
		return "", errors.New("it is already there")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(src, target); err != nil {
		return "", fmt.Errorf("move failed: %w", err)
	}
	m.mu.Lock()
	delete(m.ids, src)
	m.nodes[id] = target
	m.ids[target] = id
	m.mu.Unlock()
	return m.Rel(target), nil
}

// Copy copies a file or folder to dest (never overwriting). It is undoable.
func (m *Manager) Copy(id int, dest string) (newID int, rel string, seq int, err error) {
	src, err := m.Resolve(id)
	if err != nil {
		return 0, "", 0, err
	}
	target, err := m.resolveDest(src, dest)
	if err != nil {
		return 0, "", 0, err
	}
	return m.copyTo(src, target)
}

// Duplicate copies next to the original as "name copy.ext", "name copy 2.ext"…
func (m *Manager) Duplicate(id int) (newID int, rel string, seq int, err error) {
	src, err := m.Resolve(id)
	if err != nil {
		return 0, "", 0, err
	}
	if src == m.Root() {
		return 0, "", 0, errors.New("the workspace root cannot be duplicated")
	}
	dir, base := filepath.Split(src)
	ext := ""
	if st, err := os.Stat(src); err == nil && !st.IsDir() {
		ext = filepath.Ext(base)
	}
	stem := strings.TrimSuffix(base, ext)
	target := ""
	for i := 1; i < 1000; i++ {
		suffix := " copy"
		if i > 1 {
			suffix = fmt.Sprintf(" copy %d", i)
		}
		cand := filepath.Join(dir, stem+suffix+ext)
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			target = cand
			break
		}
	}
	if target == "" {
		return 0, "", 0, errors.New("too many copies already exist")
	}
	if err := m.checkWritePath(target); err != nil {
		return 0, "", 0, err
	}
	return m.copyTo(src, target)
}

func (m *Manager) copyTo(src, target string) (int, string, int, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, "", 0, err
	}
	var ops []undoOp
	files, total := 0, int64(0)
	rollback := func() {
		for i := len(ops) - 1; i >= 0; i-- {
			_ = restore(ops[i])
		}
	}
	copyFile := func(from, to string, mode fs.FileMode) error {
		files++
		if files > MaxCopyFiles {
			return fmt.Errorf("more than %d files — copy a smaller folder", MaxCopyFiles)
		}
		f, err := os.Open(from)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
		if err != nil {
			return err
		}
		n, cerr := io.Copy(io.MultiWriter(out, h), f)
		if e := out.Close(); cerr == nil {
			cerr = e
		}
		if cerr != nil {
			os.Remove(to)
			return cerr
		}
		total += n
		op := undoOp{abs: to, mode: mode.Perm()}
		copy(op.newSum[:], h.Sum(nil))
		ops = append(ops, op)
		if total > MaxCopyBytes {
			return fmt.Errorf("more than %s — copy a smaller folder", HumanSize(MaxCopyBytes))
		}
		return nil
	}
	st, err := os.Stat(src)
	if err != nil {
		return 0, "", 0, ErrNotFound
	}
	if !st.IsDir() {
		if err := copyFile(src, target, st.Mode()); err != nil {
			rollback()
			return 0, "", 0, fmt.Errorf("copy failed: %w", err)
		}
	} else {
		err := filepath.WalkDir(src, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			rel, _ := filepath.Rel(src, p)
			dst := filepath.Join(target, rel)
			switch {
			case d.IsDir():
				if skipDirs[d.Name()] && p != src {
					return filepath.SkipDir
				}
				return os.MkdirAll(dst, 0o755)
			case d.Type().IsRegular():
				info, err := d.Info()
				if err != nil {
					return nil
				}
				return copyFile(p, dst, info.Mode())
			}
			return nil // symlinks and specials are not copied
		})
		if err != nil {
			rollback()
			os.RemoveAll(target)
			return 0, "", 0, fmt.Errorf("copy failed: %w", err)
		}
	}
	return m.touch(target), m.Rel(target), m.pushUndo(ops), nil
}

// ---------------------------------------------------------------- unzip

// Unzip extracts a ZIP into folder dirID. It refuses path traversal, symlinks,
// absurd sizes and any file that already exists; nothing is overwritten.
func (m *Manager) Unzip(dirID int, data []byte) (files int, seq int, err error) {
	dir, err := m.Resolve(dirID)
	if err != nil {
		return 0, 0, err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return 0, 0, errors.New("the target is not a folder")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, 0, errors.New("that is not a valid ZIP file")
	}
	if len(zr.File) > MaxZipEntries {
		return 0, 0, fmt.Errorf("the ZIP has %d entries (limit %d)", len(zr.File), MaxZipEntries)
	}
	type item struct {
		f      *zip.File
		target string
	}
	var items []item
	var declared uint64
	var conflicts []string
	for _, f := range zr.File {
		name := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if name == "." || name == "" || skipDirs[strings.SplitN(name, "/", 2)[0]] {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return 0, 0, fmt.Errorf("unsafe path in ZIP: %q", f.Name)
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if !Within(dir, target) {
			return 0, 0, fmt.Errorf("unsafe path in ZIP: %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			items = append(items, item{f, target})
			continue
		}
		declared += f.UncompressedSize64
		if declared > MaxUnzipBytes {
			return 0, 0, fmt.Errorf("the ZIP expands to more than %s", HumanSize(MaxUnzipBytes))
		}
		if _, err := os.Lstat(target); err == nil {
			if len(conflicts) < maxConflictsIn {
				conflicts = append(conflicts, code(m.Rel(target)))
			}
		}
		items = append(items, item{f, target})
	}
	if len(conflicts) > 0 {
		return 0, 0, fmt.Errorf("would overwrite existing files: %s — nothing extracted", strings.Join(conflicts, ", "))
	}
	if err := m.checkWritePath(filepath.Join(dir, "x")); err != nil {
		return 0, 0, err
	}
	var ops []undoOp
	var actual int64
	rollback := func() {
		for i := len(ops) - 1; i >= 0; i-- {
			_ = restore(ops[i])
		}
	}
	for _, it := range items {
		if err := m.checkWritePath(it.target); err != nil {
			rollback()
			return 0, 0, err
		}
		if it.f.FileInfo().IsDir() {
			if err := os.MkdirAll(it.target, 0o755); err != nil {
				rollback()
				return 0, 0, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(it.target), 0o755); err != nil {
			rollback()
			return 0, 0, err
		}
		rc, err := it.f.Open()
		if err != nil {
			rollback()
			return 0, 0, err
		}
		// Never trust the declared size: cap what is actually inflated.
		buf, rerr := io.ReadAll(io.LimitReader(rc, MaxUploadBytes+1))
		rc.Close()
		actual += int64(len(buf))
		if rerr != nil || len(buf) > MaxUploadBytes || actual > MaxUnzipBytes {
			rollback()
			return 0, 0, fmt.Errorf("%s is too large or corrupt", code(m.Rel(it.target)))
		}
		op, err := writeTracked(it.target, buf)
		if err != nil {
			rollback()
			return 0, 0, fmt.Errorf("cannot write %s: %w", code(m.Rel(it.target)), err)
		}
		ops = append(ops, op)
		files++
	}
	if files == 0 {
		return 0, 0, errors.New("the ZIP contains no files")
	}
	return files, m.pushUndo(ops), nil
}
