package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/store/sqlite"
)

func writeSkill(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: " + name + "\ndescription: >-\n  Does " + name + " work. Use when asked\n  about " + name + ".\n---\n\n# " + name +
		"\n\n| a | b |\n|---|---|\n\nRun ${CLAUDE_SKILL_DIR}/run.py\n"
	for f, c := range map[string]string{"SKILL.md": md, "run.py": "print(1)\n"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func newManager(t *testing.T) (*Manager, *sqlite.Store) {
	t.Helper()
	st, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewManager(st), st
}

func TestParseFrontmatterBlockScalar(t *testing.T) {
	d := domain.ParseSkillMD("---\r\nname: x\r\ndescription: >-\r\n  one\r\n  two --- three\r\n---\r\nbody\r\n")
	if d.Name != "x" || d.Description != "one two --- three" || d.Body != "body" {
		t.Fatalf("%+v", d)
	}
}

func TestMultiSkillSourceBecomesOneBundle(t *testing.T) {
	m, st := newManager(t)
	src := t.TempDir()
	for _, n := range []string{"founder-cfo", "founder-plan", "founder-ops"} {
		writeSkill(t, src, n)
	}
	got, err := m.InstallLocal(src, InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := st.LoadSkills()
	if len(got) != 1 || len(list) != 1 || list[0].Name != "founder" {
		t.Fatalf("got %+v list %+v", got, list)
	}
	if !strings.Contains(list[0].Description, "cfo, ops, plan") {
		t.Fatal(list[0].Description)
	}
	body, err := m.Read("founder-cfo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "CLAUDE_SKILL_DIR") || !strings.Contains(body, filepath.Join("references", "founder-cfo", "run.py")) {
		t.Fatal(body)
	}
	if _, dir, err := m.ScriptContext("founder", "references/founder-cfo/run.py"); err != nil || filepath.Base(dir) != "founder-cfo" {
		t.Fatal(dir, err)
	}
	if err := m.Update("founder-ops", "---\nname: founder-ops\ndescription: \"changed text\"\n---\nnew\n"); err != nil {
		t.Fatal(err)
	}
	if r, _ := m.Read("founder"); !strings.Contains(r, "changed text") {
		t.Fatal(r)
	}
	if err := m.Remove("founder-ops"); err != nil {
		t.Fatal(err)
	}
	// Survives losing the disk copy, as on an ephemeral host.
	if err := os.RemoveAll(m.Dir()); err != nil {
		t.Fatal(err)
	}
	sk, ok, _ := m.Get("founder")
	if !ok || len(sk.Children) != 2 {
		t.Fatalf("%+v", sk)
	}
	if _, err := m.Read("founder-plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Unbundle("founder"); err != nil {
		t.Fatal(err)
	}
	if list, _ = st.LoadSkills(); len(list) != 2 {
		t.Fatalf("%+v", list)
	}
}

func TestSplitThenReinstallAbsorbsAndAutoBundle(t *testing.T) {
	m, st := newManager(t)
	src := t.TempDir()
	for _, n := range []string{"founder-cfo", "founder-plan", "founder-ops"} {
		writeSkill(t, src, n)
	}
	if _, err := m.InstallLocal(src, InstallOptions{Split: true}); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.LoadSkills(); len(list) != 3 || list[0].Description != "Does founder-cfo work. Use when asked about founder-cfo." {
		t.Fatalf("%+v", list)
	}
	if _, err := m.InstallLocal(src, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.LoadSkills(); len(list) != 1 {
		t.Fatalf("duplicates left: %+v", list)
	}
	if _, err := m.Unbundle("founder"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AutoBundleReport(true); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.LoadSkills(); len(list) != 1 || list[0].Name != "founder" {
		t.Fatalf("%+v", list)
	}
}

func TestBrokenStoredDescriptionIsRepaired(t *testing.T) {
	_, st := newManager(t)
	if _, err := st.CreateSkill("old", ">-", "# Old\n\nHelps with old things.\n\n|---|\n"); err != nil {
		t.Fatal(err)
	}
	list, _ := st.LoadSkills()
	if len(list) != 1 || list[0].Description != "Helps with old things." {
		t.Fatalf("%+v", list)
	}
}
