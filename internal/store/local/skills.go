package local

import (
	"fmt"
	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/store"
	"os"
	"path/filepath"
	"strings"
)

func (s *LocalStore) LoadSkills() ([]store.Skill, error) {
	return loadSkillsFromDir(s.SkillsDir())
}

func (s *LocalStore) CreateSkill(name, description, body string) (string, error) {
	safeName := sanitizeSkillName(name)
	skillDir := filepath.Join(s.SkillsDir(), safeName)

	if _, err := os.Stat(skillDir); err == nil {
		return "", fmt.Errorf("skill %q already exists", safeName)
	}

	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return "", err
	}

	content := domain.ComposeSkillMD(safeName, description, body)
	skillMd := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillMd, []byte(content), 0o644); err != nil {
		return "", err
	}
	return skillMd, nil
}

func (s *LocalStore) UpdateSkill(name, content string) error {
	safeName := sanitizeSkillName(name)
	skillMd := filepath.Join(s.SkillsDir(), safeName, "SKILL.md")

	if _, err := os.Stat(skillMd); os.IsNotExist(err) {
		return fmt.Errorf("skill %q not found", safeName)
	}
	return os.WriteFile(skillMd, []byte(content), 0o644)
}

func (s *LocalStore) DeleteSkill(name string) error {
	safeName := sanitizeSkillName(name)
	skillDir := filepath.Join(s.SkillsDir(), safeName)

	if _, err := os.Stat(skillDir); os.IsNotExist(err) {
		return fmt.Errorf("skill %q not found", safeName)
	}
	return os.RemoveAll(skillDir)
}

func (s *LocalStore) ReadSkill(name string) (string, error) {
	safeName := sanitizeSkillName(name)
	data, err := os.ReadFile(filepath.Join(s.SkillsDir(), safeName, "SKILL.md"))
	if os.IsNotExist(err) {
		return "", fmt.Errorf("skill %q not found", safeName)
	}
	return string(data), err
}

// --- helpers ---

func loadSkillsFromDir(rootDir string) ([]store.Skill, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var out []store.Skill
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		skillMd := filepath.Join(rootDir, e.Name(), "SKILL.md")
		data, err := os.ReadFile(skillMd)
		if err != nil {
			continue
		}
		name, desc := parseSkillFrontmatter(string(data))
		if name == "" {
			name = e.Name()
		}
		dir := filepath.Join(rootDir, e.Name())
		sk := store.Skill{
			Name:        name,
			Description: desc,
			FilePath:    skillMd,
			Dir:         dir,
		}
		if st, err := os.Stat(filepath.Join(dir, "references")); err == nil && st.IsDir() {
			sk.HasReferences = true
		}
		if st, err := os.Stat(filepath.Join(dir, "scripts")); err == nil && st.IsDir() {
			sk.HasScripts = true
		}
		if st, err := os.Stat(filepath.Join(dir, "assets")); err == nil && st.IsDir() {
			sk.HasAssets = true
		}
		if _, err := os.Stat(filepath.Join(dir, ".disabled")); err == nil {
			sk.Disabled = true
		}
		out = append(out, sk)
	}
	return out, nil
}

func parseSkillFrontmatter(content string) (name, description string) {
	d := domain.ParseSkillMD(content)
	return d.Name, domain.SkillDescription(content, d.Description)
}

func sanitizeSkillName(name string) string {
	name = strings.ToLower(name)
	name = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		if r == ' ' || r == '_' {
			return '-'
		}
		return -1
	}, name)
	return strings.Trim(name, "-")
}
