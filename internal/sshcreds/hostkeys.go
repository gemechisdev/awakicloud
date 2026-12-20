package sshcreds

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Host key handling.
//
// Why "Host key verification failed" happened:
//   - StrictHostKeyChecking=accept-new only trusts hosts that are NOT in
//     known_hosts yet. A host whose key CHANGED (GitHub rotated its RSA key,
//     a server was rebuilt, a stale entry from an old deploy) is still refused.
//   - ~/.ssh/known_hosts is often read-only or ephemeral for the service user,
//     so accepted keys were never kept and the next call asked again.
//   - Only the git_* tools set GIT_SSH_COMMAND; `git`/`ssh` run through the bash
//     tool used OpenSSH's interactive default (ask) with no terminal.
//
// What Awaki does now (mode "auto", the default):
//   - every ssh it launches uses ONE persistent known_hosts in the data dir
//     (<data>/ssh/known_hosts), plain-text so entries can be refreshed;
//   - the hosts of the managed config, ~/.ssh/config and git remotes are
//     pre-seeded with ssh-keyscan at startup and when an identity is added;
//   - if a command still fails with a host key error, the stale entry of just
//     that host is replaced with the key it presents now, and the command is
//     retried (git tools) or the agent is told to re-run it (bash).
//
// This is trust-on-first-use plus automatic re-trust: it trades protection
// against a man-in-the-middle on first contact / key rotation for a bot that
// never gets stuck. AWAKI_SSH_HOSTKEY=accept-new keeps TOFU but never replaces
// a changed key; =strict only trusts keys already in known_hosts.

const (
	ModeAuto      = "auto"
	ModeAcceptNew = "accept-new"
	ModeStrict    = "strict"
)

// HostKeyMode reads AWAKI_SSH_HOSTKEY (auto | accept-new | strict).
func HostKeyMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AWAKI_SSH_HOSTKEY"))) {
	case "strict", "yes":
		return ModeStrict
	case "accept-new", "tofu":
		return ModeAcceptNew
	}
	return ModeAuto
}

// DataDir is the Awaki data directory (AWAKI_DATA_DIR, else ~/.awaki).
func DataDir() string {
	if d := strings.TrimSpace(os.Getenv("AWAKI_DATA_DIR")); d != "" {
		return d
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".awaki")
	}
	return ".awaki"
}

// KnownHostsPath is the persistent known_hosts file under dataDir.
func KnownHostsPath(dataDir string) string { return filepath.Join(dataDir, "ssh", "known_hosts") }

func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$`&|;<>(){}*?[]#~!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// HostKeyOptions are the ssh -o options that make host verification
// non-interactive and persistent, in command-line form.
func HostKeyOptions(dataDir string) []string {
	policy := "accept-new"
	if HostKeyMode() == ModeStrict {
		policy = "yes"
	}
	return []string{
		"-o", shellQuote("StrictHostKeyChecking=" + policy),
		"-o", shellQuote("UserKnownHostsFile=" + KnownHostsPath(dataDir)),
		"-o", "HashKnownHosts=no",
		"-o", "ConnectTimeout=20",
	}
}

// GitSSHCommand is the GIT_SSH_COMMAND every git/ssh child of Awaki uses.
// The managed config (-F) is included only when it exists and has content.
func GitSSHCommand(dataDir string) string {
	parts := []string{"ssh"}
	cfg := filepath.Join(dataDir, "ssh", "config")
	if st, err := os.Stat(cfg); err == nil && st.Size() > 0 {
		parts = append(parts, "-F", shellQuote(cfg))
	}
	parts = append(parts, "-o", "BatchMode=yes")
	parts = append(parts, HostKeyOptions(dataDir)...)
	return strings.Join(parts, " ")
}

// IsHostKeyFailure reports whether command output is an ssh host-key error.
func IsHostKeyFailure(out string) bool {
	return strings.Contains(out, "Host key verification failed") ||
		strings.Contains(out, "REMOTE HOST IDENTIFICATION HAS CHANGED") ||
		(strings.Contains(out, "Host key for") && strings.Contains(out, "has changed"))
}

// ---------------------------------------------------------------------------
// ssh config parsing
// ---------------------------------------------------------------------------

// Target is one real host:port that ssh may connect to.
type Target struct {
	Alias string // Host alias from the config ("" when not from a config)
	Host  string // real host name
	Port  int    // 22 when unset
}

func (t Target) port() int {
	if t.Port <= 0 {
		return 22
	}
	return t.Port
}

// Token is how known_hosts names the host: "host" or "[host]:port".
func (t Target) Token() string {
	if t.port() == 22 {
		return t.Host
	}
	return "[" + t.Host + "]:" + strconv.Itoa(t.port())
}

func (t Target) key() string { return t.Token() }

// ParseConfigTargets extracts concrete (non-wildcard) hosts from ssh config
// text: the HostName (or the alias itself) and Port of each Host block.
func ParseConfigTargets(text string) []Target {
	type block struct {
		aliases []string
		host    string
		port    int
	}
	var blocks []*block
	var cur *block
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, " ")
		if !ok {
			key, val, ok = strings.Cut(line, "\t")
		}
		if !ok {
			key, val, ok = strings.Cut(line, "=")
		}
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), `"`)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "host":
			cur = &block{}
			for _, a := range strings.Fields(val) {
				if !strings.ContainsAny(a, "*?!") {
					cur.aliases = append(cur.aliases, a)
				}
			}
			blocks = append(blocks, cur)
		case "match":
			cur = nil
		case "hostname":
			if cur != nil {
				cur.host = val
			}
		case "port":
			if cur != nil {
				cur.port, _ = strconv.Atoi(val)
			}
		}
	}
	var out []Target
	for _, b := range blocks {
		for _, a := range b.aliases {
			h := b.host
			if h == "" {
				h = a
			}
			out = append(out, Target{Alias: a, Host: h, Port: b.port})
		}
	}
	return out
}

// ConfigTargets reads and parses ssh config files (missing files are skipped)
// and returns the distinct concrete targets.
func ConfigTargets(paths ...string) []Target {
	seen := map[string]bool{}
	var out []Target
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, t := range ParseConfigTargets(string(b)) {
			if !seen[t.key()] {
				seen[t.key()] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// DefaultConfigPaths are the ssh configs Awaki knows about.
func DefaultConfigPaths(dataDir string) []string {
	paths := []string{filepath.Join(dataDir, "ssh", "config")}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".ssh", "config"))
	}
	return paths
}

// ResolveAlias maps a host or Host alias (as typed in a git URL) to its real
// target using the known configs; unknown names resolve to themselves.
func ResolveAlias(name string, dataDir string) Target {
	for _, t := range ConfigTargets(DefaultConfigPaths(dataDir)...) {
		if t.Alias == name {
			return t
		}
	}
	return Target{Host: name}
}

// ---------------------------------------------------------------------------
// known_hosts maintenance (plain-text file owned by Awaki)
// ---------------------------------------------------------------------------

var knownHostsMu sync.Mutex

func readLines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func writeLines(path string, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	return os.WriteFile(path, []byte(body), 0o600)
}

func lineHosts(line string) []string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil
	}
	f := strings.Fields(line)
	if len(f) > 0 && strings.HasPrefix(f[0], "@") && len(f) > 1 { // @cert-authority / @revoked
		f = f[1:]
	}
	if len(f) == 0 {
		return nil
	}
	return strings.Split(f[0], ",")
}

// HasHost reports whether known_hosts already has an entry for the target.
func HasHost(knownHosts string, t Target) bool {
	for _, l := range readLines(knownHosts) {
		for _, h := range lineHosts(l) {
			if h == t.Token() {
				return true
			}
		}
	}
	return false
}

// RemoveHost deletes every entry of the target and returns how many lines went.
func RemoveHost(knownHosts string, t Target) (int, error) {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	lines := readLines(knownHosts)
	var keep []string
	removed := 0
	for _, l := range lines {
		drop := false
		for _, h := range lineHosts(l) {
			if h == t.Token() {
				drop = true
			}
		}
		if drop {
			removed++
		} else {
			keep = append(keep, l)
		}
	}
	if removed == 0 {
		return 0, nil
	}
	return removed, writeLines(knownHosts, keep)
}

func appendUnique(knownHosts string, add []string) (int, error) {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	lines := readLines(knownHosts)
	have := map[string]bool{}
	for _, l := range lines {
		have[strings.TrimSpace(l)] = true
	}
	n := 0
	for _, l := range add {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || have[l] {
			continue
		}
		have[l] = true
		lines = append(lines, l)
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, writeLines(knownHosts, lines)
}

// Scan fetches the host's public keys with ssh-keyscan.
func Scan(ctx context.Context, t Target) ([]string, error) {
	bin, err := exec.LookPath("ssh-keyscan")
	if err != nil {
		return nil, fmt.Errorf("ssh-keyscan not installed: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	args := []string{"-T", "10", "-t", "ed25519,ecdsa,rsa"}
	if t.port() != 22 {
		args = append(args, "-p", strconv.Itoa(t.port()))
	}
	args = append(args, t.Host)
	out, err := exec.CommandContext(ctx, bin, args...).Output() // stderr (banners) discarded
	var keys []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			keys = append(keys, l)
		}
	}
	if len(keys) == 0 {
		if err == nil {
			err = fmt.Errorf("no host keys returned")
		}
		return nil, fmt.Errorf("scan %s: %w", t.Token(), err)
	}
	return keys, nil
}

// EnsureKnownHosts scans every target that has no entry yet. Returns the
// tokens added and the ones that could not be scanned (offline, no keyscan).
func EnsureKnownHosts(ctx context.Context, knownHosts string, targets []Target) (added, failed []string) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	for _, t := range targets {
		if t.Host == "" || HasHost(knownHosts, t) {
			continue
		}
		wg.Add(1)
		go func(t Target) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			keys, err := Scan(ctx, t)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = append(failed, t.Token())
				log.Debug().Err(err).Str("host", t.Token()).Msg("ssh: host key scan failed")
				return
			}
			if n, err := appendUnique(knownHosts, keys); err != nil {
				failed = append(failed, t.Token())
			} else if n > 0 {
				added = append(added, t.Token())
			}
		}(t)
	}
	wg.Wait()
	sort.Strings(added)
	sort.Strings(failed)
	return added, failed
}

// HealHostKey replaces the stored key(s) of one host with what it presents now.
// The old entries are kept (as a comment-free removal) only if the rescan fails.
func HealHostKey(ctx context.Context, knownHosts string, t Target) error {
	keys, err := Scan(ctx, t)
	if err != nil {
		return err // keep the old entry: nothing better to put there
	}
	if _, err := RemoveHost(knownHosts, t); err != nil {
		return err
	}
	_, err = appendUnique(knownHosts, keys)
	return err
}

var (
	changedHostRe = regexp.MustCompile(`Host key for (?:\[)?([A-Za-z0-9._-]+)(?:\]:(\d+))? has changed`)
	authHostRe    = regexp.MustCompile(`authenticity of host '(?:\[)?([A-Za-z0-9._-]+)(?:\]:(\d+))?`)
	// host or host:path / ssh://host in a command or URL
	urlHostRe = regexp.MustCompile(`(?:ssh://(?:[\w.-]+@)?([A-Za-z0-9._-]+)(?::(\d+))?/)|(?:\b(?:[\w.-]+@)([A-Za-z0-9._-]+):[^\s/])`)
)

// HostsFromText finds host names mentioned in ssh error output and in
// command/URL text (git@host:owner/repo, ssh://host/...).
func HostsFromText(texts ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(h string) {
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	for _, s := range texts {
		for _, m := range changedHostRe.FindAllStringSubmatch(s, -1) {
			add(m[1])
		}
		for _, m := range authHostRe.FindAllStringSubmatch(s, -1) {
			add(m[1])
		}
		for _, m := range urlHostRe.FindAllStringSubmatch(s, -1) {
			if m[1] != "" {
				add(m[1])
			} else {
				add(m[3])
			}
		}
	}
	return out
}

// HealFromFailure repairs host keys after a failed ssh/git command. hints are
// extra text to mine for hosts (the command line, remote URLs). It returns the
// host tokens that were refreshed. No-op unless the mode is "auto".
func HealFromFailure(ctx context.Context, dataDir, output string, hints ...string) []string {
	if HostKeyMode() != ModeAuto || !IsHostKeyFailure(output) {
		return nil
	}
	kh := KnownHostsPath(dataDir)
	var healed []string
	seen := map[string]bool{}
	for _, name := range HostsFromText(append([]string{output}, hints...)...) {
		t := ResolveAlias(name, dataDir)
		if seen[t.key()] {
			continue
		}
		seen[t.key()] = true
		if err := HealHostKey(ctx, kh, t); err != nil {
			log.Warn().Err(err).Str("host", t.Token()).Msg("ssh: could not refresh host key")
			continue
		}
		log.Warn().Str("host", t.Token()).Msg("ssh: host key refreshed automatically (AWAKI_SSH_HOSTKEY=auto)")
		healed = append(healed, t.Token())
	}
	return healed
}

// EnsureHostKeys seeds known_hosts for every concrete host in the managed
// config and ~/.ssh/config. Safe to call often; only unknown hosts are scanned.
func (s *Store) EnsureHostKeys(ctx context.Context) (added, failed []string) {
	if HostKeyMode() == ModeStrict {
		return nil, nil
	}
	targets := ConfigTargets(s.ConfigPath(), userSSHConfigPath())
	return EnsureKnownHosts(ctx, KnownHostsPath(s.dataDir), targets)
}

// RefreshHostKeys re-fetches the key of every configured host and replaces the
// stored one (manual "trust again" from /ssh). Returns refreshed and failed tokens.
func (s *Store) RefreshHostKeys(ctx context.Context) (refreshed, failed []string) {
	kh := KnownHostsPath(s.dataDir)
	for _, t := range ConfigTargets(s.ConfigPath(), userSSHConfigPath()) {
		if err := HealHostKey(ctx, kh, t); err != nil {
			failed = append(failed, t.Token())
		} else {
			refreshed = append(refreshed, t.Token())
		}
	}
	return refreshed, failed
}

func userSSHConfigPath() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".ssh", "config")
	}
	return ""
}
