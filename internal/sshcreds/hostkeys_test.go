package sshcreds

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKeyscan installs an ssh-keyscan that prints the key stored in the
// returned file, so a test can "rotate" a host key by rewriting it.
func fakeKeyscan(t *testing.T, key string) (setKey func(string)) {
	t.Helper()
	bin := t.TempDir()
	keyFile := filepath.Join(bin, "key")
	script := `#!/bin/sh
port=22; host=""
while [ $# -gt 0 ]; do
  case "$1" in -T|-t) shift 2;; -p) port="$2"; shift 2;; *) host="$1"; shift;; esac
done
tok="$host"; [ "$port" != "22" ] && tok="[$host]:$port"
echo "# $host:$port SSH-2.0-fake" >&2
echo "$tok $(cat ` + keyFile + `)"
`
	if err := os.WriteFile(filepath.Join(bin, "ssh-keyscan"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	set := func(k string) {
		if err := os.WriteFile(keyFile, []byte(k+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set(key)
	return set
}

func TestParseConfigTargets(t *testing.T) {
	cfg := `
Host *
    IdentitiesOnly yes
Host github.com-work github.com-home
    HostName github.com
    User git
Host box
    HostName 10.1.2.3
    Port 2222
Host plain.example.org
Match all
    HostName ignored
`
	got := ParseConfigTargets(cfg)
	want := map[string]string{
		"github.com-work": "github.com", "github.com-home": "github.com",
		"box": "[10.1.2.3]:2222", "plain.example.org": "plain.example.org",
	}
	if len(got) != len(want) {
		t.Fatalf("targets: %+v", got)
	}
	for _, tg := range got {
		if want[tg.Alias] != tg.Token() {
			t.Errorf("%s -> %s, want %s", tg.Alias, tg.Token(), want[tg.Alias])
		}
	}
}

func TestEnsureKnownHostsSeedsOnceAndHandlesPorts(t *testing.T) {
	fakeKeyscan(t, "ssh-ed25519 AAAAKEY1")
	kh := filepath.Join(t.TempDir(), "ssh", "known_hosts")
	targets := []Target{{Alias: "a", Host: "github.com"}, {Alias: "b", Host: "github.com"}, {Alias: "box", Host: "10.1.2.3", Port: 2222}}
	added, failed := EnsureKnownHosts(context.Background(), kh, targets)
	if len(failed) != 0 || len(added) != 2 {
		t.Fatalf("added=%v failed=%v", added, failed)
	}
	body, _ := os.ReadFile(kh)
	if !strings.Contains(string(body), "github.com ssh-ed25519 AAAAKEY1") || !strings.Contains(string(body), "[10.1.2.3]:2222 ssh-ed25519") {
		t.Fatalf("known_hosts:\n%s", body)
	}
	if again, _ := EnsureKnownHosts(context.Background(), kh, targets); len(again) != 0 {
		t.Fatalf("second run must be a no-op, added %v", again)
	}
	if st, _ := os.Stat(kh); st.Mode().Perm() != 0o600 {
		t.Errorf("known_hosts mode %v", st.Mode().Perm())
	}
}

func TestHealReplacesChangedKeyOnlyForThatHost(t *testing.T) {
	setKey := fakeKeyscan(t, "ssh-ed25519 NEWKEY")
	data := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	kh := KnownHostsPath(data)
	_ = os.MkdirAll(filepath.Dir(kh), 0o700)
	_ = os.WriteFile(kh, []byte("github.com ssh-ed25519 OLDKEY\ngitlab.com ssh-ed25519 GITLABKEY\n"), 0o600)
	// alias → real host comes from the managed config
	_ = os.WriteFile(filepath.Join(data, "ssh", "config"), []byte("Host github.com-me\n    HostName github.com\n"), 0o600)

	out := "@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed."
	healed := HealFromFailure(context.Background(), data, out, "git@github.com-me:me/repo.git")
	if len(healed) != 1 || healed[0] != "github.com-me" && healed[0] != "github.com" {
		t.Fatalf("healed: %v", healed)
	}
	body, _ := os.ReadFile(kh)
	s := string(body)
	if strings.Contains(s, "OLDKEY") || !strings.Contains(s, "github.com ssh-ed25519 NEWKEY") {
		t.Fatalf("github entry not replaced:\n%s", s)
	}
	if !strings.Contains(s, "gitlab.com ssh-ed25519 GITLABKEY") {
		t.Fatalf("other hosts must be untouched:\n%s", s)
	}

	// strict and accept-new modes never replace a key
	setKey("ssh-ed25519 EVIL")
	for _, mode := range []string{"strict", "accept-new"} {
		t.Setenv("AWAKI_SSH_HOSTKEY", mode)
		if h := HealFromFailure(context.Background(), data, out, "git@github.com:me/repo.git"); h != nil {
			t.Fatalf("mode %s healed %v", mode, h)
		}
	}
	if b, _ := os.ReadFile(kh); strings.Contains(string(b), "EVIL") {
		t.Fatal("key replaced in a non-auto mode")
	}
}

func TestHealKeepsOldEntryWhenScanFails(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no ssh-keyscan
	data := t.TempDir()
	kh := KnownHostsPath(data)
	_ = os.MkdirAll(filepath.Dir(kh), 0o700)
	_ = os.WriteFile(kh, []byte("github.com ssh-ed25519 OLDKEY\n"), 0o600)
	if h := HealFromFailure(context.Background(), data, "Host key verification failed.", "git@github.com:o/r.git"); len(h) != 0 {
		t.Fatalf("healed %v without a scanner", h)
	}
	if b, _ := os.ReadFile(kh); !strings.Contains(string(b), "OLDKEY") {
		t.Fatal("old entry must survive a failed rescan")
	}
}

func TestHostsFromTextAndFailureDetection(t *testing.T) {
	got := HostsFromText(
		"Host key for github.com has changed and you have requested strict checking.",
		"git clone git@gitlab.com:o/r.git ssh://git@git.example.org:2222/o/r.git",
	)
	joined := strings.Join(got, ",")
	for _, h := range []string{"github.com", "gitlab.com", "git.example.org"} {
		if !strings.Contains(joined, h) {
			t.Errorf("missing %s in %v", h, got)
		}
	}
	if !IsHostKeyFailure("fatal: Could not read from remote repository.\nHost key verification failed.") || IsHostKeyFailure("Permission denied (publickey).") {
		t.Error("IsHostKeyFailure")
	}
}

func TestGitSSHCommandIsNonInteractiveAndPersistent(t *testing.T) {
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	data := t.TempDir()
	cmd := GitSSHCommand(data)
	for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=accept-new", "UserKnownHostsFile=" + KnownHostsPath(data), "HashKnownHosts=no"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("missing %q in %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "-F") {
		t.Error("no -F without a managed config")
	}
	t.Setenv("AWAKI_SSH_HOSTKEY", "strict")
	if !strings.Contains(GitSSHCommand(data), "StrictHostKeyChecking=yes") {
		t.Error("strict mode must use StrictHostKeyChecking=yes")
	}
	spaced := filepath.Join(t.TempDir(), "my data")
	if c := GitSSHCommand(spaced); !strings.Contains(c, "'UserKnownHostsFile="+KnownHostsPath(spaced)+"'") {
		t.Errorf("paths with spaces must be quoted: %s", c)
	}
}

func TestRenderedConfigVariants(t *testing.T) {
	t.Setenv("AWAKI_SSH_HOSTKEY", "")
	ids := []Identity{{Host: "github.com-a", HostName: "github.com", User: "git", IdentityFile: "/k/a"}}
	standalone := renderConfigWith(ids, "/data/ssh/known_hosts")
	synced := renderConfig(ids)
	for _, s := range []string{standalone, synced} {
		if !strings.Contains(s, "StrictHostKeyChecking accept-new") || !strings.Contains(s, "HashKnownHosts no") {
			t.Errorf("host key policy missing:\n%s", s)
		}
	}
	if !strings.Contains(standalone, "UserKnownHostsFile /data/ssh/known_hosts") {
		t.Errorf("standalone config must pin known_hosts:\n%s", standalone)
	}
	if strings.Contains(synced, "UserKnownHostsFile") {
		t.Errorf("config synced to ~/.ssh must not override the owner's known_hosts:\n%s", synced)
	}
}
