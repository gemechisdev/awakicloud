package skills

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/store"
)

// SkillPackager is implemented by sqlite store to persist full packages in DB.
type SkillPackager interface {
	SyncSkillPackage(name string) (hash string, changed bool, err error)
}

// Manager installs and inspects Agent Skill packages under Store.SkillsDir().
//
// On-disk layout (one skill = one directory):
//
//	{SkillsDir}/
//	  pdf-processing/          ← one skill package
//	    SKILL.md               ← required (Agent Skills / open standard style)
//	    references/            ← optional
//	    scripts/               ← optional
//	    assets/                ← optional
//	  github-workflow/         ← another skill
//	    SKILL.md
//
// This matches the common Agent Skills layout used by Anthropic/OpenAI-style
// skill packages: each skill is its own folder with SKILL.md at the root of
// that folder — not a single shared folder of mixed files.
type Manager struct {
	st store.Store
}

func NewManager(st store.Store) *Manager {
	return &Manager{st: st}
}

func (m *Manager) Dir() string { return m.st.SkillsDir() }

func (m *Manager) List() ([]domain.Skill, error) {
	return m.st.LoadSkills()
}

// Get returns a top-level skill; bundled children are resolved by Read etc.
func (m *Manager) Get(name string) (domain.Skill, bool, error) {
	list, err := m.List()
	if err != nil {
		return domain.Skill{}, false, err
	}
	name = sanitize(name)
	for _, s := range list {
		if strings.EqualFold(s.Name, name) || sanitize(s.Name) == name {
			return enrich(s), true, nil
		}
	}
	return domain.Skill{}, false, nil
}

// Remove deletes a skill, or one child of a bundle.
func (m *Manager) Remove(name string) error {
	sk, prefix, err := m.resolve(name)
	if err != nil {
		return err
	}
	if prefix != "" {
		return m.removeChild(sk, filepath.Base(prefix))
	}
	return m.st.DeleteSkill(sk.Name)
}

func (m *Manager) syncPackage(name string) {
	if p, ok := m.st.(SkillPackager); ok {
		if _, _, err := p.SyncSkillPackage(name); err != nil {
			// non-fatal; disk still has the files
			_ = err
		}
	}
}

// InstallPath installs from a file path: .zip package(s) or a single .md skill file.
// Returns all skills installed (zip may contain multiple).
func (m *Manager) InstallPath(path, preferredName string) ([]domain.Skill, error) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".zip":
		return m.InstallZip(path, preferredName)
	case ".md":
		sk, err := m.InstallMarkdownFile(path, preferredName)
		if err != nil {
			return nil, err
		}
		return []domain.Skill{sk}, nil
	default:
		return nil, fmt.Errorf("unsupported skill file type %q (use .zip or .md)", ext)
	}
}

// InstallMarkdownFile installs a Level-1 skill from a single markdown file.
// Accepts SKILL.md or {name}.md (name taken from filename if needed).
func (m *Manager) InstallMarkdownFile(mdPath, preferredName string) (domain.Skill, error) {
	body, err := os.ReadFile(mdPath)
	if err != nil {
		return domain.Skill{}, err
	}
	doc := domain.ParseSkillMD(string(body))
	name := preferredName
	if name == "" {
		name = doc.Name
	}
	if name == "" {
		base := strings.TrimSuffix(filepath.Base(mdPath), filepath.Ext(mdPath))
		if strings.EqualFold(base, "skill") {
			return domain.Skill{}, fmt.Errorf("name required when file is SKILL.md without frontmatter name")
		}
		name = base
	}
	tmp, err := os.MkdirTemp("", "awaki-skill-md-*")
	if err != nil {
		return domain.Skill{}, err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, "SKILL.md"), body, 0o644); err != nil {
		return domain.Skill{}, err
	}
	return m.installSkillDir(tmp, name)
}

// InstallZip extracts skill package(s). Accepted layouts: SKILL.md at the zip
// root, one skill folder, or many skill folders (which become one bundle).
// preferredName names the skill, or the bundle when there are several.
func (m *Manager) InstallZip(zipPath, preferredName string, opts ...InstallOptions) ([]domain.Skill, error) {
	var o InstallOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	tmp, err := os.MkdirTemp("", "awaki-skill-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	if err := unzipTo(zipPath, tmp); err != nil {
		return nil, err
	}
	roots := findAllSkillRoots(tmp)
	if len(roots) == 0 {
		return nil, fmt.Errorf("no SKILL.md found in zip — see /skills format help")
	}
	if len(roots) == 1 {
		root := roots[0]
		doc := domain.ParseSkillMD(readSkillFile(root))
		name := preferredName
		if name == "" {
			name = doc.Name
		}
		if name == "" && root != tmp {
			name = filepath.Base(root)
		}
		if sanitize(name) == "" {
			return nil, fmt.Errorf("could not determine skill name for %s", root)
		}
		if preferredName == "" && !o.Split {
			// May update a child of a bundle installed from the same pack.
			src := "zip:" + sanitize(localGroup(tmp, roots, ""))
			if b, _ := m.bundleBySource(src); b != "" {
				return m.installStaged(roots, packInfo{group: b, source: src}, o)
			}
		}
		sk, err := m.installSkillDir(root, name)
		if err != nil {
			return nil, err
		}
		return []domain.Skill{sk}, nil
	}
	group := preferredName
	if group == "" {
		group = localGroup(tmp, roots, "")
	}
	return m.installStaged(roots, packInfo{group: group, source: "zip:" + sanitize(group)}, o)
}

func readSkillFile(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	return string(data)
}

// InstallMarkdown creates a Level-1 skill from fields.
func (m *Manager) InstallMarkdown(name, description, body string) (domain.Skill, error) {
	path, err := m.st.CreateSkill(name, description, body)
	if err != nil {
		return domain.Skill{}, err
	}
	name = sanitize(name)
	m.syncPackage(name)
	return domain.Skill{
		Name:        name,
		Description: description,
		FilePath:    path,
		Dir:         filepath.Dir(path),
	}, nil
}

func (m *Manager) Tree(name string) (string, error) {
	sk, prefix, err := m.resolve(name)
	if err != nil {
		return "", err
	}
	if prefix != "" {
		sk.Dir = filepath.Join(sk.Dir, prefix)
	}
	var b strings.Builder
	n := 0
	_ = filepath.Walk(sk.Dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		rel, _ := filepath.Rel(sk.Dir, path)
		if rel == "." || rel == ".package_hash" {
			return nil
		}
		if info.IsDir() {
			fmt.Fprintf(&b, "%s/\n", rel)
		} else {
			fmt.Fprintf(&b, "%s (%d bytes)\n", rel, info.Size())
		}
		n++
		if n >= 400 {
			b.WriteString("…\n")
			return io.EOF
		}
		return nil
	})
	return b.String(), nil
}

// ReadFile reads a file inside a skill package. name may be a bundled child.
func (m *Manager) ReadFile(name, rel string) (string, error) {
	sk, prefix, err := m.resolve(name)
	if err != nil {
		return "", err
	}
	rel = filepath.Clean(filepath.Join(prefix, rel))
	if rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("invalid path")
	}
	data, err := os.ReadFile(filepath.Join(sk.Dir, rel))
	if err != nil {
		return "", err
	}
	if len(data) > 200_000 {
		return string(data[:200_000]) + "\n…(truncated)", nil
	}
	if strings.EqualFold(filepath.Ext(rel), ".md") {
		return expandSkillDir(string(data), ownerDir(sk, rel)), nil
	}
	return string(data), nil
}

// ScriptPath locates a script in a skill or bundled child.
func (m *Manager) ScriptPath(skillName, script string) (string, error) {
	path, _, err := m.scriptAndDir(skillName, script)
	return path, err
}

// ScriptContext also returns the directory of the skill that owns the script.
func (m *Manager) ScriptContext(skillName, script string) (path, dir string, err error) {
	return m.scriptAndDir(skillName, script)
}

func (m *Manager) scriptAndDir(skillName, script string) (string, string, error) {
	sk, prefix, err := m.resolve(skillName)
	if err != nil {
		return "", "", err
	}
	script = filepath.Clean(script)
	if strings.Contains(script, "..") || filepath.IsAbs(script) {
		return "", "", fmt.Errorf("invalid script path")
	}
	base := filepath.Join(sk.Dir, prefix)
	for _, c := range []string{filepath.Join(base, "scripts", script), filepath.Join(base, script)} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			rel, _ := filepath.Rel(sk.Dir, c)
			return c, ownerDir(sk, rel), nil
		}
	}
	return "", "", fmt.Errorf("script %q not found in skill %q", script, skillName)
}

func enrich(s domain.Skill) domain.Skill {
	if s.Dir == "" && s.FilePath != "" {
		s.Dir = filepath.Dir(s.FilePath)
	}
	if s.Dir == "" {
		return s
	}
	if st, err := os.Stat(filepath.Join(s.Dir, "references")); err == nil && st.IsDir() {
		s.HasReferences = true
	}
	if st, err := os.Stat(filepath.Join(s.Dir, "scripts")); err == nil && st.IsDir() {
		s.HasScripts = true
	}
	if st, err := os.Stat(filepath.Join(s.Dir, "assets")); err == nil && st.IsDir() {
		s.HasAssets = true
	}
	if _, err := os.Stat(filepath.Join(s.Dir, ".disabled")); err == nil {
		s.Disabled = true
	}
	if mf, ok := readManifest(s.Dir); ok {
		s.Children = nil
		for _, c := range mf.Children {
			s.Children = append(s.Children, c.Name)
		}
	}
	return s
}

// findAllSkillRoots returns directories that contain SKILL.md.
func findAllSkillRoots(dir string) []string {
	var roots []string
	// Direct SKILL.md at dir
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
		return []string{dir}
	}
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if strings.EqualFold(info.Name(), "SKILL.md") {
			roots = append(roots, filepath.Dir(path))
		}
		return nil
	})
	// De-dupe and drop nested roots inside another skill root
	var filtered []string
	for _, r := range roots {
		nested := false
		for _, o := range roots {
			if r != o && strings.HasPrefix(r, o+string(os.PathSeparator)) {
				nested = true
				break
			}
		}
		if !nested {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

func unzipTo(zipPath, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		name := f.Name
		if strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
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
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode())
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

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		out.Close()
		return err
	})
}

func sanitize(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ', r == '_':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func parseFrontmatter(content string) (name, description string) {
	d := domain.ParseSkillMD(content)
	return d.Name, d.Description
}
