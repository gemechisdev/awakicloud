package filemgr

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initRepo creates a real git repository with one commit and a remote stub.
func initRepo(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "t")
	run("config", "user.email", "t@t")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "init")
	// A second remote-less URL-less remote is impossible; use a local bare repo.
	bare := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("bare: %v: %s", err, out)
	}
	run("remote", "add", "origin", bare)
	run("remote", "add", "mirror", bare)
	return root
}

func TestGitInfoAndScreens(t *testing.T) {
	repo := initRepo(t)
	m := New()
	if err := m.SetRoot(repo); err != nil {
		t.Fatal(err)
	}

	// Dashboard: branch + clean state right after the commit.
	res := m.Handle(Action{Kind: KindGit, ID: 0}, Options{AllowWrite: true})
	if res.Screen.Text == "" {
		t.Fatal("empty dashboard")
	}
	if !strings.Contains(res.Screen.Text, "main") {
		t.Fatalf("dashboard missing branch: %q", res.Screen.Text)
	}
	if !strings.Contains(res.Screen.Text, "clean") {
		t.Fatalf("dashboard missing clean state: %q", res.Screen.Text)
	}

	// Remotes screen lists both remotes with per-remote buttons.
	res = m.Handle(Action{Kind: KindGitRemote, ID: 0}, Options{AllowWrite: true})
	for _, want := range []string{"origin", "mirror", "Pull origin", "Push mirror"} {
		if !strings.Contains(res.Screen.Text, want) && !rowsContain(res.Screen.Rows, want) {
			t.Fatalf("remotes screen missing %q", want)
		}
	}
	// Log screen shows the commit.
	res = m.Handle(Action{Kind: KindGitLog, ID: 0}, Options{})
	if !strings.Contains(res.Screen.Text, "init") {
		t.Fatalf("log missing commit: %q", res.Screen.Text)
	}

	// Branch screen marks main and shows checkout buttons.
	res = m.Handle(Action{Kind: KindGitBranch, ID: 0}, Options{AllowWrite: true})
	if !strings.Contains(res.Screen.Text, "main") {
		t.Fatalf("branch screen missing main: %q", res.Screen.Text)
	}
	// There should be a "New branch…" button in AllowWrite mode.
	if !rowsContain(res.Screen.Rows, "New branch") {
		t.Fatalf("branch screen missing New button: %+v", res.Screen.Rows)
	}

	// Stage all + commit wizard.
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = m.Handle(Action{Kind: KindGitStage, ID: 0}, Options{AllowWrite: true})
	if !strings.Contains(res.Screen.Text, "staged") {
		t.Fatalf("stage notice: %q", res.Screen.Text)
	}
	// The dashboard now lists the changed file.
	res = m.Handle(Action{Kind: KindGit, ID: 0}, Options{AllowWrite: true})
	if !strings.Contains(res.Screen.Text, "b.txt") {
		t.Fatalf("dashboard missing changed file: %q", res.Screen.Text)
	}
	res = m.Handle(Action{Kind: KindGitCommit, ID: 0}, Options{AllowWrite: true})
	if res.Prompt == nil || res.Prompt.Kind != WizardGitCommit {
		t.Fatalf("expected commit prompt, got %+v", res.Prompt)
	}
	res = m.GitCommit(0, "second commit", Options{AllowWrite: true})
	if !strings.Contains(res.Screen.Text, "Committed") {
		t.Fatalf("commit notice: %q", res.Screen.Text)
	}
}

func TestGitNotARepo(t *testing.T) {
	dir := t.TempDir()
	m := New()
	if err := m.SetRoot(dir); err != nil {
		t.Fatal(err)
	}
	res := m.Handle(Action{Kind: KindGit, ID: 0}, Options{})
	if !strings.Contains(res.Screen.Text, "not inside a git repository") {
		t.Fatalf("expected not-a-repo error, got: %q", res.Screen.Text)
	}
}

func TestGitParseCallbacks(t *testing.T) {
	for _, tc := range []struct {
		data string
		kind string
		id   int
		arg  int
	}{
		{"files:git:5", KindGit, 5, 0},
		{"files:gpull:5:2", KindGitPull, 5, 2},
		{"files:glog:7:3", KindGitLog, 7, 3},
		{"files:gco:4:1", KindGitCheckout, 4, 1},
		{"files:gaic:3", KindGitAICommit, 3, 0},
	} {
		a, err := ParseCallback(tc.data)
		if err != nil {
			t.Fatalf("%s: %v", tc.data, err)
		}
		if a.Kind != tc.kind || a.ID != tc.id || a.Arg != tc.arg {
			t.Fatalf("%s parsed as %+v", tc.data, a)
		}
	}
	if _, err := ParseCallback("files:gpush:5:x"); err == nil {
		t.Fatal("non-numeric remote index accepted")
	}
}

func TestGitAICommitInject(t *testing.T) {
	repo := initRepo(t)
	m := New()
	if err := m.SetRoot(repo); err != nil {
		t.Fatal(err)
	}
	// Add a change so there's something to commit.
	if err := os.WriteFile(filepath.Join(repo, "c.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := m.Handle(Action{Kind: KindGitAICommit, ID: 0}, Options{AllowWrite: true})
	if res.Inject == "" {
		t.Fatal("expected inject message, got empty")
	}
	if !strings.Contains(res.Inject, "Recent commits") {
		t.Fatalf("inject missing recent commits: %q", res.Inject)
	}
	if !strings.Contains(res.Inject, "Staged changes") {
		t.Fatalf("inject missing staged diff: %q", res.Inject)
	}
}

func TestGitStatusMapChildRepo(t *testing.T) {
	// Create a parent dir with a child that is a git repo.
	parent := t.TempDir()
	repo := filepath.Join(parent, "proj")
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	os.MkdirAll(repo, 0o755)
	run(repo, "init", "-b", "main")
	run(repo, "config", "user.name", "t")
	run(repo, "config", "user.email", "t@t")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "-A")
	run(repo, "commit", "-m", "init")
	// Add an untracked file so the status map is non-empty.
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// From the parent dir, gitStatusMap should find the child repo.
	m := gitStatusMap(parent)
	if m == nil {
		t.Fatal("gitStatusMap(parent) returned nil — expected child repo discovery")
	}
	// The entry key is dir-relative: "proj/b.txt".
	if got, ok := m["proj/b.txt"]; !ok || got != "??" {
		t.Fatalf("expected proj/b.txt → ??, got %q (ok=%v)", got, ok)
	}
}

func TestGitStatusMapInRepo(t *testing.T) {
	repo := initRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := gitStatusMap(repo)
	if m == nil {
		t.Fatal("gitStatusMap returned nil for a dirty repo")
	}
	if got, ok := m["b.txt"]; !ok || got != "??" {
		t.Fatalf("expected b.txt → ??, got %q (ok=%v)", got, ok)
	}
}

func rowsContain(rows [][]Button, want string) bool {
	for _, r := range rows {
		for _, b := range r {
			if strings.Contains(b.Text, want) {
				return true
			}
		}
	}
	return false
}
