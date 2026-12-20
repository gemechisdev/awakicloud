package system

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExec(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestBashAndGitShareNonInteractiveSSHPolicy(t *testing.T) {
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("AWAKI_DATA_DIR", t.TempDir())
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	var bash, git string
	for _, kv := range bashEnv() {
		if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
			bash = kv
		}
	}
	for _, kv := range gitEnv(t.TempDir()) {
		if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
			git = kv
		}
	}
	if bash == "" || bash != git {
		t.Fatalf("bash=%q git=%q", bash, git)
	}
	for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=accept-new", "known_hosts"} {
		if !strings.Contains(bash, want) {
			t.Errorf("missing %q in %s", want, bash)
		}
	}
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /custom")
	for _, kv := range bashEnv() {
		if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") && kv != "GIT_SSH_COMMAND=ssh -i /custom" {
			t.Errorf("an explicit GIT_SSH_COMMAND must win: %s", kv)
		}
	}
}

func TestGitRefreshesChangedHostKeyAndRetries(t *testing.T) {
	bin := t.TempDir()
	data := t.TempDir()
	counter := filepath.Join(bin, "calls")
	// fake git: `remote -v` lists the remote; the first network call fails with a
	// host key error, the second succeeds.
	writeExec(t, bin, "git", `#!/bin/sh
case "$*" in *"remote -v"*) echo "origin	git@github.com:o/r.git (fetch)"; exit 0;; esac
n=$(cat `+counter+` 2>/dev/null || echo 0); n=$((n+1)); echo $n > `+counter+`
if [ "$n" = "1" ]; then echo "Host key verification failed." >&2; exit 128; fi
echo "fetched"
`)
	writeExec(t, bin, "ssh-keyscan", "#!/bin/sh\necho \"github.com ssh-ed25519 FRESH\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AWAKI_DATA_DIR", data)
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	kh := filepath.Join(data, "ssh", "known_hosts")
	_ = os.MkdirAll(filepath.Dir(kh), 0o700)
	_ = os.WriteFile(kh, []byte("github.com ssh-ed25519 STALE\n"), 0o600)

	out, err := gitRun{dir: t.TempDir()}.run(context.Background(), "fetch", "origin")
	if err != nil {
		t.Fatalf("retry should succeed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "host key refreshed for github.com") || !strings.Contains(out, "fetched") {
		t.Fatalf("output:\n%s", out)
	}
	if b, _ := os.ReadFile(kh); strings.Contains(string(b), "STALE") || !strings.Contains(string(b), "FRESH") {
		t.Fatalf("known_hosts:\n%s", b)
	}
}

func TestBashHostKeyFailureIsRepairedAndAgentToldToRerun(t *testing.T) {
	bin := t.TempDir()
	data := t.TempDir()
	writeExec(t, bin, "ssh-keyscan", "#!/bin/sh\necho \"git.example.org ssh-ed25519 FRESH\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AWAKI_DATA_DIR", data)
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	note := hostKeyNote(context.Background(), "git clone git@git.example.org:o/r.git", "fatal: Could not read from remote repository.\nHost key verification failed.")
	if !strings.Contains(note, "git.example.org") || !strings.Contains(note, "run the command again") {
		t.Fatalf("note: %q", note)
	}
	if hostKeyNote(context.Background(), "ls", "Permission denied (publickey).") != "" {
		t.Error("unrelated failures must not produce a note")
	}
}
