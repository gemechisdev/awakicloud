package filemgr

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Git UI for the file manager. All state is derived live from the git CLI in
// the repo that owns the current folder (repo root found via `git rev-parse`),
// so screens never go stale the way cached indexes would.
//
// Multi-remote: remotes are listed with an index; callbacks carry the index
// (`files:git:<n>:<remoteIdx>`), so pull/push target any configured remote —
// the VSCode model, not a hardcoded origin.

// maxGitRemotes caps how many remotes get buttons (callback grid width).
const maxGitRemotes = 6

// gitRepo locates the repository that contains dir (or dir itself when it is
// a repo root). Returns "" when dir is not inside a work tree.
func gitRepo(dir string) string {
	out, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// gitRepoAny is gitRepo with a one-level-down fallback: when dir itself is
// not inside a work tree (e.g. the workspace root sits one level above the
// checked-out repo), the immediate child directories are probed for a repo.
// Returns (repo, childName) where childName is "" when dir is inside the
// repo directly.
func gitRepoAny(dir string) (repo, child string) {
	if r := gitRepo(dir); r != "" {
		return r, ""
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return "", ""
	}
	for _, de := range des {
		if de.IsDir() {
			if r := gitRepo(filepath.Join(dir, de.Name())); r != "" {
				return r, de.Name()
			}
		}
	}
	return "", ""
}

// runGit runs a git command in dir and returns trimmed stdout.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("%s", firstLine(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// runGitErr runs git and treats ANY output as an error message (for commands
// whose failure output goes to stdout).
func runGitErr(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s", firstLine(string(out)))
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// gitField returns the first line of a git command, or "" on failure.
func gitField(dir string, args ...string) string {
	out, err := runGit(dir, args...)
	if err != nil {
		return ""
	}
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		return out[:i]
	}
	return out
}

// GitInfo is the live repo state shown on the dashboard.
type GitInfo struct {
	Repo      string // work-tree root ("" = not a repo)
	Dir       string // the folder the screen was opened from
	Branch    string // current branch or detached sha
	Detached  bool
	Ahead     int
	Behind    int
	Dirty     int // staged+unstaged changed files
	Untracked int
	Staged    int
	Remotes   []string
	Upstream  string // e.g. "origin/main"
}

// gitStatusMap returns a map of **dir-relative** path → porcelain status code
// (e.g. "??" untracked, "M" modified, "A" staged-add, "D" deleted, "R" renamed).
// The keys are relative to `dir`, so callers can look up an entry by its
// immediate name when `dir` is the repo root, or by `prefix/name` otherwise.
//
// If `dir` is not inside a git work tree, one level down is searched for a
// child directory that IS a repo root (common for promoted projects where
// the workspace root sits one level above the actual `.git`).
//
// Returns nil when no relevant repo is found.
func gitStatusMap(dir string) map[string]string {
	repo, _ := gitRepoAny(dir)
	if repo == "" {
		return nil
	}
	out, err := runGit(repo, "status", "--porcelain")
	if err != nil {
		return nil
	}
	// Build a map keyed by path relative to `dir`. An empty map (clean repo)
	// is still returned non-nil so the Git column is shown for clean trees too.
	m := make(map[string]string, 64)
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		status := strings.TrimSpace(line[:2])
		path := strings.TrimSpace(line[3:])
		// Renamed: "old -> new" — key by the new name.
		if i := strings.Index(path, " -> "); i >= 0 {
			path = path[i+len(" -> "):]
		}
		// path is relative to repo; we need it relative to dir.
		rel, rerr := filepath.Rel(dir, filepath.Join(repo, path))
		if rerr != nil {
			rel = path
		}
		m[rel] = status
	}
	return m
}

// gitInfo collects the dashboard state for dir.
func gitInfo(dir string) (*GitInfo, error) {
	repo, child := gitRepoAny(dir)
	if repo == "" {
		return nil, fmt.Errorf("this folder is not inside a git repository")
	}
	if child != "" {
		// Repo lives in a subfolder: show state from the repo root.
		dir = repo
	}
	g := &GitInfo{Repo: repo, Dir: dir}

	g.Branch = gitField(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if g.Branch == "HEAD" {
		g.Detached = true
		g.Branch = gitField(dir, "rev-parse", "--short", "HEAD")
	}

	if up := gitField(dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); up != "" {
		g.Upstream = up
		ab := gitField(dir, "rev-list", "--left-right", "--count", up+"...HEAD")
		if parts := strings.Fields(ab); len(parts) == 2 {
			g.Behind, _ = strconv.Atoi(parts[0])
			g.Ahead, _ = strconv.Atoi(parts[1])
		}
	}

	// Porcelain status: X (staged) Y (unstaged) path.
	out, err := runGit(dir, "status", "--porcelain")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			if len(line) < 3 {
				continue
			}
			x, y := line[0], line[1]
			if line[0] == '?' && line[1] == '?' {
				g.Untracked++
			} else {
				if x != ' ' && x != '?' {
					g.Staged++
				}
				if y != ' ' && y != '?' {
					g.Dirty++
				}
			}
		}
	}
	g.Dirty += g.Untracked

	if out, err := runGit(dir, "remote"); err == nil && out != "" {
		g.Remotes = strings.Split(out, "\n")
		if len(g.Remotes) > maxGitRemotes {
			g.Remotes = g.Remotes[:maxGitRemotes]
		}
	}
	return g, nil
}

// noticePrefix renders opts.Notice above the content, matching the Dir/File
// builders' convention.
func noticePrefix(opts Options) string {
	if opts.Notice == "" {
		return ""
	}
	return opts.Notice + "\n\n"
}

// GitScreen renders the repo dashboard.
func (m *Manager) GitScreen(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	g, err := gitInfo(abs)
	if err != nil {
		return errResult(err)
	}
	self := m.touch(abs)
	var b strings.Builder
	fmt.Fprintf(&b, "## 🌿 Git — %s\n\n", m.Display(g.Repo))
	state := "clean ✅"
	if g.Dirty > 0 {
		state = fmt.Sprintf("%d changed", g.Dirty)
	}
	sync := ""
	if g.Upstream != "" {
		sync = fmt.Sprintf(" · ↑%d ↓%d vs %s", g.Ahead, g.Behind, g.Upstream)
	} else if !g.Detached {
		sync = " · no upstream"
	}
	branch := g.Branch
	if g.Detached {
		branch += " (detached)"
	}
	fmt.Fprintf(&b, "**%s** · %s%s\n\n", branch, state, sync)

	changes, _ := gitStatusLines(g.Repo, 12)
	if len(changes) > 0 {
		b.WriteString("| Status | File |\n|---|---|\n")
		for _, c := range changes {
			b.WriteString("| " + c.Status + " | `" + c.Path + "` |\n")
		}
		if g.Dirty > len(changes) {
			fmt.Fprintf(&b, "\n… and %d more\n", g.Dirty-len(changes))
		}
		b.WriteString("\n")
	}

	rows := [][]Button{
		{
			{Text: "📊 Status", CallbackData: cbGit(KindGitStatus, self)},
			{Text: "📜 Log", CallbackData: cbGit(KindGitLog, self)},
			{Text: "🔀 Branches", CallbackData: cbGit(KindGitBranch, self)},
		},
	}
	if opts.AllowWrite && g.Dirty > 0 {
		rows = append(rows, []Button{
			{Text: "➕ Stage all", CallbackData: cbGit(KindGitStage, self)},
			{Text: "💾 Commit…", CallbackData: cbGit(KindGitCommit, self)},
			{Text: "🤖 AI commit", CallbackData: cbGit(KindGitAICommit, self)},
		})
	}
	if opts.AllowWrite {
		rows = append(rows, []Button{
			{Text: "⬇️ Pull", CallbackData: cbGit(KindGitPull, self)},
			{Text: "⬆️ Push", CallbackData: cbGit(KindGitPush, self)},
			{Text: "🔄 Fetch", CallbackData: cbGit(KindGitFetch, self)},
		})
	}
	rows = append(rows, []Button{
		{Text: "🌐 Remotes", CallbackData: cbGit(KindGitRemote, self)},
		{Text: "📁 Folder", CallbackData: cbDir(self, 0)},
	})

	titles := map[int]string{0: "Git"}
	return Result{Screen: Screen{Text: noticePrefix(opts) + strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: titles}}
}

// gitChange is one row of the status table.
type gitChange struct{ Status, Path string }

// gitStatusLines returns up to max porcelain rows, trimmed to friendly form.
func gitStatusLines(repo string, max int) ([]gitChange, error) {
	out, err := runGit(repo, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	var lines []gitChange
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		st, path := strings.TrimSpace(line[:2]), strings.TrimSpace(line[3:])
		if renamed := strings.Contains(line, " -> "); renamed {
			parts := strings.SplitN(path, " -> ", 2)
			path = parts[1]
		}
		lines = append(lines, gitChange{Status: st, Path: relTo(repo, path)})
		if len(lines) >= max {
			break
		}
	}
	return lines, nil
}

func relTo(repo, p string) string {
	if !filepath.IsAbs(p) {
		return p
	}
	if rel, err := filepath.Rel(repo, p); err == nil {
		return rel
	}
	return p
}

// prevPage clamps the log page at 0.
func prevPage(skip int) int {
	if skip <= 0 {
		return 0
	}
	return skip - 1
}

// cbGit builds a `files:git*:<id>[:<arg>]` callback.
func cbGit(kind string, id int) string { return cbSimple(kind, id) }

// cbGitArg builds a `files:git*:<id>:<arg>` callback (remote index, skip count).
func cbGitArg(kind string, id, arg int) string {
	return fmt.Sprintf("files:%s:%d:%d", kind, id, arg)
}

// remoteByIndex returns the name of the idx-th configured remote.
func remoteByIndex(repo string, idx int) (string, error) {
	out, err := runGit(repo, "remote")
	if err != nil || out == "" {
		return "", fmt.Errorf("no remotes configured")
	}
	remotes := strings.Split(out, "\n")
	if idx < 0 || idx >= len(remotes) {
		return "", fmt.Errorf("remote index out of range")
	}
	return remotes[idx], nil
}

// gitSync runs pull/push/fetch against the chosen remote and reports.
func (m *Manager) gitSync(id int, op, remoteIdx int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Git write actions are disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	remote, err := remoteByIndex(repo, remoteIdx)
	if err != nil {
		return errResult(err)
	}
	branch := gitField(repo, "rev-parse", "--abbrev-ref", "HEAD")

	var out string
	switch op {
	case 0: // pull
		out, err = runGit(repo, "pull", remote, branch)
	case 1: // push
		out, err = runGit(repo, "push", "-u", remote, branch)
	default: // fetch
		out, err = runGit(repo, "fetch", remote)
	}
	if err != nil {
		opts.Notice = "⚠️ git " + opName(op) + " failed: " + err.Error()
		return Result{Screen: m.GitScreen(id, opts).Screen}
	}
	summary := strings.TrimSpace(out)
	if summary == "" {
		summary = "done"
	}
	if len(summary) > 400 {
		summary = summary[:400] + "…"
	}
	opts.Notice = fmt.Sprintf("✅ %s %s (%s): %s", opIcon(op), opName(op), remote, summary)
	return Result{Screen: m.GitScreen(id, opts).Screen}
}

func opName(op int) string {
	switch op {
	case 0:
		return "pull"
	case 1:
		return "push"
	default:
		return "fetch"
	}
}

func opIcon(op int) string {
	switch op {
	case 0:
		return "⬇️"
	case 1:
		return "⬆️"
	default:
		return "🔄"
	}
}

// gitStatusScreen renders the full status with per-file buttons.
func (m *Manager) gitStatusScreen(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	self := m.touch(abs)

	lines, err := gitStatusLines(repo, 30)
	if err != nil {
		return errResult(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## 📊 Git status — %s\n\n", m.Display(repo))
	if len(lines) == 0 {
		b.WriteString("Working tree clean ✅")
	} else {
		b.WriteString("| Status | File |\n|---|---|\n")
		for _, c := range lines {
			b.WriteString("| " + c.Status + " | `" + c.Path + "` |\n")
		}
	}
	legend := "\n\n`??` untracked · `M` modified · `A` added · `D` deleted · `R` renamed"
	return Result{Screen: Screen{
		Text:   noticePrefix(opts) + strings.TrimRight(b.String(), "\n") + legend,
		Rows:   [][]Button{{{Text: "🌿 Dashboard", CallbackData: cbGit(KindGit, self)}}},
		Titles: map[int]string{0: "Git"},
	}}
}

// gitLogScreen shows recent commits with paging.
func (m *Manager) gitLogScreen(id, skip int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	self := m.touch(abs)

	out, err := runGit(repo, "log", "--oneline", "--no-decorate", fmt.Sprintf("--skip=%d", skip*15), "-15")
	if err != nil {
		return errResult(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## 📜 Recent commits — %s\n\n", m.Display(repo))
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		sha, msg := line[:7], ""
		if len(line) > 8 {
			msg = line[8:]
		}
		fmt.Fprintf(&b, "- `%s` %s\n", sha, trunc(msg, 80))
	}
	rows := [][]Button{
		{
			{Text: "◀️ Newer", CallbackData: cbGitArg(KindGitLog, self, prevPage(skip))},
			{Text: fmt.Sprintf("page %d", skip+1), CallbackData: "ui:noop"},
			{Text: "Older ▶️", CallbackData: cbGitArg(KindGitLog, self, skip+1)},
		},
		{{Text: "🌿 Dashboard", CallbackData: cbGit(KindGit, self)}},
	}
	return Result{Screen: Screen{Text: noticePrefix(opts) + strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: map[int]string{0: "Git"}}}
}

// gitBranchScreen lists local branches with the current one marked.
// Each branch (up to a cap) gets a direct ⬅ checkout button — no text prompt.
// The "🔀 New branch…" button opens the wizard for switching to a new name.
func (m *Manager) gitBranchScreen(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	self := m.touch(abs)

	out, err := runGit(repo, "branch", "--list")
	if err != nil {
		return errResult(err)
	}
	// Parse branch names + current marker.
	type br struct {
		Name    string
		Current bool
	}
	var branches []br
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cur := strings.HasPrefix(line, "* ")
		if cur {
			line = strings.TrimPrefix(line, "* ")
		}
		branches = append(branches, br{Name: line, Current: cur})
	}

	var b strings.Builder
	fmt.Fprintf(&b, "## 🔀 Branches — %s\n\n", m.Display(repo))
	for i, br := range branches {
		if br.Current {
			fmt.Fprintf(&b, "%d. **%s** ← current\n", i+1, br.Name)
		} else {
			fmt.Fprintf(&b, "%d. %s\n", i+1, br.Name)
		}
	}

	var rows [][]Button
	// Direct checkout buttons (skip the current branch).
	const maxBranchButtons = 5
	checked := 0
	for i, br := range branches {
		if br.Current {
			continue
		}
		if checked >= maxBranchButtons {
			break
		}
		rows = append(rows, []Button{{Text: "⬅ " + trunc(br.Name, 18), CallbackData: cbGitArg(KindGitCheckout, self, i)}})
		checked++
	}
	if opts.AllowWrite {
		rows = append(rows, []Button{
			{Text: "🔀 New branch…", CallbackData: cbGit(KindGitBranchPrompt, self)},
			{Text: "⬇️ Pull", CallbackData: cbGit(KindGitPull, self)},
			{Text: "⬆️ Push", CallbackData: cbGit(KindGitPush, self)},
		})
	}
	rows = append(rows, []Button{{Text: "🌿 Dashboard", CallbackData: cbGit(KindGit, self)}})
	return Result{Screen: Screen{Text: noticePrefix(opts) + strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: map[int]string{0: "Git"}}}
}

// gitRemotesScreen lists every configured remote with its URL and actions.
func (m *Manager) gitRemotesScreen(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	self := m.touch(abs)

	out, err := runGit(repo, "remote", "-v")
	if err != nil {
		return errResult(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## 🌐 Remotes — %s\n\n", m.Display(repo))
	var rows [][]Button
	idx := 0
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || seen[fields[0]] {
			continue
		}
		seen[fields[0]] = true
		fmt.Fprintf(&b, "- **%s** — `%s`\n", fields[0], fields[1])
		if opts.AllowWrite && idx < maxGitRemotes {
			rows = append(rows, []Button{
				{Text: "⬇️ Pull " + fields[0], CallbackData: cbGitArg(KindGitPull, self, idx)},
				{Text: "⬆️ Push " + fields[0], CallbackData: cbGitArg(KindGitPush, self, idx)},
			})
			idx++
		}
	}
	if len(seen) == 0 {
		b.WriteString("_No remotes configured._")
	}
	if opts.AllowWrite && len(seen) > 0 {
		rows = append(rows, []Button{{Text: "🔄 Fetch all", CallbackData: cbGitArg(KindGitFetch, self, 0)}})
	}
	rows = append(rows, []Button{{Text: "🌿 Dashboard", CallbackData: cbGit(KindGit, self)}})
	return Result{Screen: Screen{Text: noticePrefix(opts) + strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: map[int]string{0: "Git"}}}
}

// gitDiffScreen shows the unified working diff (capped for Telegram).
func (m *Manager) gitDiffScreen(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	out, err := runGit(repo, "diff", "HEAD", "--stat")
	if err != nil {
		return errResult(err)
	}
	if out == "" {
		out = "No unstaged changes."
	}
	self := m.touch(abs)
	return Result{Screen: Screen{
		Text:   noticePrefix(opts) + "## 📄 Diff stat\n\n```\n" + trunc(out, 3500) + "\n```",
		Rows:   [][]Button{{{Text: "🌿 Dashboard", CallbackData: cbGit(KindGit, self)}}},
		Titles: map[int]string{0: "Git"},
	}}
}

// gitStageAll stages every change (like `git add -A`).
func (m *Manager) gitStageAll(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Git write actions are disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	if err := runGitErr(repo, "add", "-A"); err != nil {
		opts.Notice = "⚠️ git add failed: " + err.Error()
	} else {
		opts.Notice = "✅ All changes staged"
	}
	return Result{Screen: m.GitScreen(id, opts).Screen}
}

// gitCommitPrompt opens the commit-message wizard.
func (m *Manager) gitCommitPrompt(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Git write actions are disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	staged, _ := runGit(repo, "diff", "--cached", "--numstat")
	if strings.TrimSpace(staged) == "" {
		opts.Notice = "⚠️ Nothing staged — tap ➕ Stage all first."
		return Result{Screen: m.GitScreen(id, opts).Screen}
	}
	return Result{
		Screen: Screen{Text: "💾 **Commit staged changes**\n\nSend me the commit message as your next message."},
		Prompt: &Prompt{Kind: WizardGitCommit, ID: id, CancelData: cbGit(KindGit, id)},
	}
}

// GitCommit performs the staged commit with the given message.
func (m *Manager) GitCommit(id int, message string, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		return errResult(errors.New("git write actions are disabled in plan mode"))
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return errResult(errors.New("commit message is empty"))
	}
	if err := runGitErr(repo, "commit", "-m", message); err != nil {
		return errResult(fmt.Errorf("git commit failed: %w", err))
	}
	sha := gitField(repo, "rev-parse", "--short", "HEAD")
	opts.Notice = "✅ Committed " + sha + " — " + trunc(firstLine(message), 60)
	return Result{Screen: m.GitScreen(id, opts).Screen}
}

// GitSwitch checks out the branch named in text.
func (m *Manager) GitSwitch(id int, branch string, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		return errResult(errors.New("git write actions are disabled in plan mode"))
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	branch = strings.TrimSpace(branch)
	if branch == "" || strings.ContainsAny(branch, " ;&|`$") {
		return errResult(errors.New("invalid branch name"))
	}
	if err := runGitErr(repo, "checkout", branch); err != nil {
		return errResult(err)
	}
	opts.Notice = "✅ Switched to " + branch
	return Result{Screen: m.GitScreen(id, opts).Screen}
}

// gitCheckout handles a direct ⬅ branch button (by index in the list).
func (m *Manager) gitCheckout(id int, branchIdx int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Git write actions are disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	// Re-list branches (the list may have changed since the button was drawn).
	out, err := runGit(repo, "branch", "--list")
	if err != nil {
		return errResult(err)
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "* ") {
			line = strings.TrimPrefix(line, "* ")
		}
		names = append(names, line)
	}
	if branchIdx < 0 || branchIdx >= len(names) {
		return errResult(fmt.Errorf("branch index %d out of range (%d branches)", branchIdx, len(names)))
	}
	branch := names[branchIdx]
	if err := runGitErr(repo, "checkout", branch); err != nil {
		return errResult(err)
	}
	opts.Notice = "✅ Switched to " + branch
	return Result{Screen: m.GitScreen(id, opts).Screen}
}

// gitAICommit builds a prompt message for the agent: git log + staged diff,
// so it can write a commit message that matches the repo's style.
func (m *Manager) gitAICommit(id int, opts Options) Result {
	abs, err := m.Resolve(id)
	if err != nil {
		return errResult(err)
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Git write actions are disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	repo, _ := gitRepoAny(abs)
	if repo == "" {
		return errResult(errors.New("not inside a git repository"))
	}
	// Recent commits (pattern).
	logOut, _ := runGit(repo, "log", "--oneline", "-5")
	if strings.TrimSpace(logOut) == "" {
		logOut = "(no commits yet)"
	}
	// Staged diff.
	di, _ := runGit(repo, "diff", "--cached")
	if strings.TrimSpace(di) == "" {
		// Nothing staged yet — stage all first, then report.
		if err := runGitErr(repo, "add", "-A"); err != nil {
			return errResult(fmt.Errorf("git add failed: %w", err))
		}
		di, _ = runGit(repo, "diff", "--cached")
		if strings.TrimSpace(di) == "" {
			opts.Notice = "⚠️ Nothing to commit — working tree is clean."
			return Result{Screen: m.GitScreen(id, opts).Screen}
		}
	}
	if len(di) > 4000 {
		di = di[:4000] + "\n… (truncated)"
	}
	msg := fmt.Sprintf(
		"Write a git commit message for the staged changes below, matching the style of recent commits.\n"+
			"Use `git_commit` to commit with that message.\n\n"+
			"## Recent commits\n```\n%s\n```\n\n"+
			"## Staged changes (git diff --cached)\n```\n%s\n```",
		logOut, di,
	)
	return Result{
		NoScreen: true,
		Inject:   msg,
	}
}
