package filemgr

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Button is one inline button. CopyText, when set, is used by surfaces that
// support tap-to-copy buttons (rich messages); CallbackData is the fallback.
type Button struct {
	Text         string
	CallbackData string
	CopyText     string
}

// Screen is a markdown body plus rows of buttons.
type Screen struct {
	Text string
	Rows [][]Button
	// Titles optionally names a group of rows: Titles[i] heads Rows[i]. Rich
	// surfaces draw it as a labelled section; classic keyboards ignore it.
	Titles map[int]string
}

// Options tunes what a screen offers.
type Options struct {
	// AllowDelete is false in plan mode: the Delete button is not shown and
	// delete callbacks are refused.
	AllowDelete bool
	// AllowWrite is false in plan mode: creating and renaming are hidden and
	// refused (it mirrors AllowDelete; both come from the permission mode).
	AllowWrite bool
	// Notice is a one-line status shown above the content.
	Notice string
	// Numbers renders file content with line numbers (no syntax colouring).
	Numbers bool
}

// Result is what handling one callback produces.
type Result struct {
	Screen Screen
	// NoScreen means leave the current message alone (e.g. KindCopy).
	NoScreen bool
	// Copy, if set, is a path the UI should send as tap-to-copy text.
	Copy string
	// Inject, if set, is a user message to hand to the agent.
	Inject string
	// Prompt, if set, asks the engine to collect one line of text (new file /
	// folder name, rename) and pass it to Submit.
	Prompt *Prompt
	// Retry keeps an already-open prompt open after a fixable mistake.
	Retry bool
	// SendPath, if set, is an absolute path the UI should upload as a file.
	SendPath    string
	SendCaption string
	// SendTemp means SendPath is a temporary file the UI must delete after sending.
	SendTemp bool
}

// ---------------------------------------------------------------- handling

// Open returns the root browse screen, or — when rel is given — the directory
// or file at that path (relative to the root, or absolute inside it).
func (m *Manager) Open(rel string, opts Options) Result {
	root := m.Root()
	if root == "" {
		return errResult(ErrNoRoot)
	}
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "." || rel == "/" {
		return Result{Screen: m.Dir(0, 0, opts)}
	}
	abs := filepath.Clean(rel)
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, abs)
	}
	if err := checkInside(root, abs); err != nil {
		if err == ErrNotFound {
			if r, ok := m.openLineJump(abs, opts); ok {
				return r
			}
		}
		return errResult(err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return errResult(ErrNotFound)
	}
	id := m.touch(abs)
	if st.IsDir() {
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	return Result{Screen: m.File(id, 0, opts)}
}

// openLineJump handles "path:120": the numbered view a few lines above 120.
func (m *Manager) openLineJump(abs string, opts Options) (Result, bool) {
	i := strings.LastIndexByte(abs, ':')
	if i <= 0 {
		return Result{}, false
	}
	n, err := parseNum(abs[i+1:])
	if err != nil {
		return Result{}, false
	}
	file := abs[:i]
	if checkInside(m.Root(), file) != nil {
		return Result{}, false
	}
	if st, err := os.Stat(file); err != nil || st.IsDir() {
		return Result{}, false
	}
	opts.Numbers = true
	start := n - 3
	if start < 1 {
		start = 1
	}
	return Result{Screen: m.File(m.touch(file), start, opts)}, true
}

// Handle executes a parsed callback.
func (m *Manager) Handle(a Action, opts Options) Result {
	switch a.Kind {
	case KindDir:
		return Result{Screen: m.Dir(a.ID, a.Arg, opts)}
	case KindFile:
		return Result{Screen: m.File(a.ID, a.Arg, opts)}
	case KindFileNum:
		opts.Numbers = true
		return Result{Screen: m.File(a.ID, a.Arg, opts)}
	case KindCopy:
		abs, err := m.Resolve(a.ID)
		if err != nil {
			return errResult(err)
		}
		return Result{NoScreen: true, Copy: m.Rel(abs)}
	case KindEdit:
		abs, err := m.Resolve(a.ID)
		if err != nil {
			return errResult(err)
		}
		opts.Notice = "✏️ Agent has this file as context — send your edit instructions."
		return Result{Screen: m.File(m.touch(abs), 0, opts), Inject: EditFocusText(m.Rel(abs))}
	case KindSend:
		abs, err := m.Resolve(a.ID)
		if err != nil {
			return errResult(err)
		}
		st, err := os.Stat(abs)
		switch {
		case err != nil:
			return errResult(ErrNotFound)
		case st.IsDir():
			return errResult(errors.New("folders cannot be sent — open a file"))
		case st.Size() == 0:
			return errResult(errors.New("the file is empty — Telegram cannot send empty files"))
		case st.Size() > MaxSendBytes:
			return errResult(fmt.Errorf("file is %s — over Telegram's %s upload limit", HumanSize(st.Size()), HumanSize(MaxSendBytes)))
		}
		return Result{NoScreen: true, SendPath: abs, SendCaption: m.Rel(abs)}
	case KindSort:
		m.mu.Lock()
		switch m.sortBy {
		case "", "name":
			m.sortBy = "size"
		case "size":
			m.sortBy = "time"
		default:
			m.sortBy = "name"
		}
		m.mu.Unlock()
		return Result{Screen: m.Dir(a.ID, 0, opts)}
	case KindHidden:
		m.mu.Lock()
		m.hideDot = !m.hideDot
		m.mu.Unlock()
		return Result{Screen: m.Dir(a.ID, 0, opts)}
	case KindDup:
		return Result{Screen: m.SubmitDuplicate(a.ID, opts).Screen}
	case KindApply:
		if !opts.AllowWrite {
			opts.Notice = "🔒 Applying edits is disabled in plan mode."
			return Result{Screen: m.Dir(0, 0, opts)}
		}
		return m.applyStaged(a.ID, opts)
	case KindDiscard:
		return m.discardStaged(a.ID, opts)
	case KindPreview:
		m.SetPreview(!m.Preview())
		return Result{Screen: m.Dir(a.ID, 0, opts)}
	case KindSearch: // read-only features stay available in plan mode
		return m.prompt(a)
	case KindGit:
		return m.GitScreen(a.ID, opts)
	case KindGitStatus:
		return m.gitStatusScreen(a.ID, opts)
	case KindGitBranch:
		return m.gitBranchScreen(a.ID, opts)
	case KindGitBranchPrompt:
		if !opts.AllowWrite {
			opts.Notice = "🔒 Git write actions are disabled in plan mode."
			return Result{Screen: m.gitBranchScreen(a.ID, opts).Screen}
		}
		return Result{
			Screen: Screen{Text: "🔀 **Switch branch**\n\nSend me the branch name as your next message."},
			Prompt: &Prompt{Kind: WizardGitBranch, ID: a.ID, CancelData: cbGit(KindGit, a.ID)},
		}
	case KindGitLog:
		return m.gitLogScreen(a.ID, a.Arg, opts)
	case KindGitRemote:
		return m.gitRemotesScreen(a.ID, opts)
	case KindGitDiff:
		return m.gitDiffScreen(a.ID, opts)
	case KindGitCheckout:
		return m.gitCheckout(a.ID, a.Arg, opts)
	case KindGitPull, KindGitPush, KindGitFetch:
		op := 0
		switch a.Kind {
		case KindGitPush:
			op = 1
		case KindGitFetch:
			op = 2
		}
		return m.gitSync(a.ID, op, a.Arg, opts)
	case KindGitStage:
		return m.gitStageAll(a.ID, opts)
	case KindGitCommit:
		return m.gitCommitPrompt(a.ID, opts)
	case KindGitAICommit:
		return m.gitAICommit(a.ID, opts)
	case KindRecent:
		return Result{Screen: m.RecentScreen(opts)}
	case KindZip:
		zp, name, err := m.ZipFolder(a.ID)
		if err != nil {
			return errResult(err)
		}
		return Result{NoScreen: true, SendPath: zp, SendCaption: name, SendTemp: true}
	case KindUndo:
		if !opts.AllowWrite {
			opts.Notice = "🔒 Undo is disabled in plan mode."
			return Result{Screen: m.Dir(0, 0, opts)}
		}
		restored, err := m.Undo(a.ID)
		if err != nil {
			opts.Notice = "⚠️ " + err.Error()
			return Result{Screen: m.Dir(0, 0, opts)}
		}
		var b strings.Builder
		b.WriteString("↩ Undone:")
		for i, r := range restored {
			if i == 8 {
				fmt.Fprintf(&b, " … +%d more", len(restored)-8)
				break
			}
			b.WriteString(" " + code(r))
		}
		opts.Notice = b.String()
		return Result{Screen: m.Dir(0, 0, opts)}
	case KindNewDir, KindNewFile, KindRename, KindUpload, KindReplace, KindPatch, KindLines, KindGetDoc, KindMove, KindCopyTo, KindUnzip:
		if !opts.AllowWrite {
			opts.Notice = "🔒 Creating and renaming are disabled in plan mode."
			return Result{Screen: m.File(a.ID, 0, opts)}
		}
		r := m.prompt(a)
		if a.Kind == KindGetDoc && r.Prompt != nil {
			if abs, err := m.Resolve(a.ID); err == nil {
				if st, err := os.Stat(abs); err == nil && st.Size() > 0 && st.Size() <= MaxSendBytes {
					r.SendPath, r.SendCaption = abs, m.Rel(abs)
				} else if err == nil && st.Size() == 0 {
					r.Screen.Text += "\n\n(The file is empty, so there is nothing to send — just upload your new version.)"
				}
			}
		}
		return r
	case KindDelAsk:
		if !opts.AllowDelete {
			opts.Notice = "🔒 Delete is disabled in plan mode."
			return Result{Screen: m.Dir(a.ID, 0, opts)}
		}
		return Result{Screen: m.DeleteConfirm(a.ID)}
	case KindDelete:
		if !opts.AllowDelete {
			opts.Notice = "🔒 Delete is disabled in plan mode."
			return Result{Screen: m.Dir(a.ID, 0, opts)}
		}
		wasDir := false
		if abs, rerr := m.Resolve(a.ID); rerr == nil {
			if st, serr := os.Lstat(abs); serr == nil && st.IsDir() {
				wasDir = true
			}
		}
		parent, rel, seq, err := m.deleteFile(a.ID)
		if err != nil {
			return errResult(err)
		}
		opts.Notice = "🗑 Deleted " + code(rel)
		if wasDir {
			opts.Notice = "🗑 Deleted folder " + code(rel) + " (cannot be restored)"
		} else if seq == 0 {
			opts.Notice += " (too large to restore)"
		}
		return Result{Screen: withUndo(m.Dir(parent, 0, opts), seq)}
	}
	return errResult(fmt.Errorf("unknown action %q", a.Kind))
}

// EditFocusText is the message handed to the agent by "Ask agent to edit".
func EditFocusText(rel string) string {
	return "Focus file: " + rel + ". Wait for my edit instructions."
}

// ---------------------------------------------------------------- directory

// Dir renders the browse screen for directory id, page (0-based).
func (m *Manager) Dir(id, page int, opts Options) Screen {
	abs, err := m.Resolve(id)
	if err != nil {
		return ErrorScreen(err)
	}
	root := m.Root()
	st, err := os.Stat(abs)
	if err != nil {
		return ErrorScreen(ErrNotFound)
	}
	if !st.IsDir() {
		return m.File(id, 0, opts)
	}
	m.mu.Lock()
	lopts := ListOpts{Sort: m.sortBy, HideDot: m.hideDot}
	m.mu.Unlock()
	l, err := ListDirOpts(root, abs, lopts)
	if err != nil {
		return ErrorScreen(fmt.Errorf("cannot read directory: %w", err))
	}
	self := m.touch(abs)

	pages := (len(l.Entries) + PageSize - 1) / PageSize
	if pages < 1 {
		pages = 1
	}
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	lo := page * PageSize
	hi := lo + PageSize
	if hi > len(l.Entries) {
		hi = len(l.Entries)
	}
	visible := l.Entries[lo:hi]

	// Git status map (nil when not in a repo).
	gitMap := gitStatusMap(abs)
	var gitPrefix string // repo-relative prefix for this dir
	if gitMap != nil {
		repo := gitRepo(abs)
		gitPrefix, _ = filepath.Rel(repo, abs)
		if gitPrefix == "." {
			gitPrefix = ""
		}
	}

	var b strings.Builder
	if opts.Notice != "" {
		b.WriteString(opts.Notice + "\n\n")
	}
	b.WriteString("📂 " + code(m.Display(abs)) + "\n\n")
	if len(l.Entries) == 0 {
		b.WriteString("Empty directory\n")
	} else {
		meta := fmt.Sprintf("%d entries", l.Total)
		if l.Total == 1 {
			meta = "1 entry"
		}
		if pages > 1 {
			meta += fmt.Sprintf(" · page %d/%d", page+1, pages)
		}
		if lopts.Sort == "size" || lopts.Sort == "time" {
			meta += " · sorted by " + lopts.Sort
		}
		if lopts.HideDot {
			meta += " · dotfiles hidden"
		}
		b.WriteString(meta + "\n\n")
		// A table (rich screens render it natively; classic ones degrade to
		// bullets) so columns line up. Table cells hold text only — Telegram
		// does not allow buttons inside them — so tap targets stay in the
		// button grid below.
		hasGit := gitMap != nil
		if hasGit {
			b.WriteString("| Name | Size | Git | Mod |\n|---|---|---|---|\n")
		} else {
			b.WriteString("| Name | Size | Mod |\n|---|---|---|\n")
		}
		for _, e := range visible {
			b.WriteString(entryRow2(e, hasGit, gitMap, gitPrefix) + "\n")
		}
		if l.Truncated {
			fmt.Fprintf(&b, "\n⚠️ Too many entries — showing the first %d. Ask the agent to search (glob_files) or open a subfolder directly with /files <path>.\n", MaxList)
		}
	}

	var cells []Button
	for _, e := range visible {
		if e.Outside {
			continue
		}
		childID := m.register(filepath.Join(abs, e.Name))
		if e.Dir {
			cells = append(cells, Button{Text: "📁 " + trunc(e.Name, GridLabelRunes), CallbackData: cbDir(childID, 0)})
		} else {
			cells = append(cells, Button{Text: "📄 " + trunc(e.Name, GridLabelRunes), CallbackData: cbFile(childID, 0)})
		}
	}
	titles := map[int]string{}
	rows := gridRows(cells)
	if len(rows) > 0 {
		titles[0] = "Open"
	}
	if pages > 1 {
		var pager []Button
		if page > 0 {
			pager = append(pager, Button{Text: "◀️ Prev", CallbackData: cbDir(self, page-1)})
		}
		pager = append(pager, Button{Text: fmt.Sprintf("%d/%d", page+1, pages), CallbackData: "ui:noop"})
		if page < pages-1 {
			pager = append(pager, Button{Text: "Next ▶️", CallbackData: cbDir(self, page+1)})
		}
		rows = append(rows, pager)
	}
	titles[len(rows)] = "Browse"
	var nav []Button
	if abs != root {
		parent := m.touch(filepath.Dir(abs))
		nav = append(nav, Button{Text: "⬆️ Up", CallbackData: cbDir(parent, 0)})
	}
	nav = append(nav, Button{Text: "🔄 Refresh", CallbackData: cbDir(self, page)})
	rows = append(rows, nav)
	rows = append(rows, []Button{
		{Text: "🔍 Search", CallbackData: cbSimple(KindSearch, self)},
		{Text: "📦 ZIP", CallbackData: cbSimple(KindZip, self)},
		{Text: "🕘 Recent", CallbackData: cbSimple(KindRecent, 0)},
	})
	// Git: only shown when this folder lives inside a work tree.
	if gitRepo(abs) != "" {
		rows = append(rows, []Button{
			{Text: "🌿 Git", CallbackData: cbGit(KindGit, self)},
			{Text: "📊 Status", CallbackData: cbGit(KindGitStatus, self)},
			{Text: "⬇️ Pull", CallbackData: cbGitArg(KindGitPull, self, 0)},
		})
	}
	sortLabel, hideLabel := "↕ Sort: name", "👁 Dotfiles: shown"
	if lopts.Sort == "size" || lopts.Sort == "time" {
		sortLabel = "↕ Sort: " + lopts.Sort
	}
	if lopts.HideDot {
		hideLabel = "👁 Dotfiles: hidden"
	}
	viewRow := []Button{
		{Text: sortLabel, CallbackData: cbSimple(KindSort, self)},
		{Text: hideLabel, CallbackData: cbSimple(KindHidden, self)},
	}
	if opts.AllowWrite {
		pl := "🧪 Preview: off"
		if m.Preview() {
			pl = "🧪 Preview: on"
		}
		viewRow = append(viewRow, Button{Text: pl, CallbackData: cbSimple(KindPreview, self)})
	}
	rows = append(rows, viewRow)
	if opts.AllowWrite {
		titles[len(rows)] = "Edit"
		w := []Button{
			{Text: "➕ File", CallbackData: cbSimple(KindNewFile, self)},
			{Text: "➕ Folder", CallbackData: cbSimple(KindNewDir, self)},
		}
		if abs != root {
			w = append(w, Button{Text: "✏️ Rename", CallbackData: cbSimple(KindRename, self)})
		}
		rows = append(rows, w)
		rows = append(rows, []Button{
			{Text: "⬆️ Upload here", CallbackData: cbSimple(KindUpload, self)},
			{Text: "🗜 Unzip here", CallbackData: cbSimple(KindUnzip, self)},
			{Text: "🩹 Patch", CallbackData: cbSimple(KindPatch, self)},
		})
		if abs != root {
			rows = append(rows, []Button{
				{Text: "📑 Duplicate", CallbackData: cbSimple(KindDup, self)},
				{Text: "📋 Copy to…", CallbackData: cbSimple(KindCopyTo, self)},
				{Text: "🚚 Move to…", CallbackData: cbSimple(KindMove, self)},
			})
		}
	}
	if opts.AllowDelete && abs != root {
		if _, ok := titles[len(rows)-1]; !ok && !opts.AllowWrite {
			titles[len(rows)] = "Edit" // delete without the other edit tools
		}
		rows = append(rows, []Button{{Text: "🗑 Delete folder", CallbackData: cbSimple(KindDelAsk, self)}})
	}
	var nav2 []Button
	if abs != root {
		nav2 = append(nav2, Button{Text: "🏠 Root", CallbackData: cbDir(0, 0)})
	}
	nav2 = append(nav2, Button{Text: "⬅ Home", CallbackData: "ui:home"})
	titles[len(rows)] = "Go to"
	rows = append(rows, nav2)

	return Screen{Text: strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: titles}
}

// gridRows lays cells out GridCols per row. An odd last cell is padded with a
// blank no-op button so every button in the grid has the same width.
func gridRows(cells []Button) [][]Button {
	var rows [][]Button
	cols := GridCols
	if len(cells) < cols {
		cols = len(cells)
	}
	for i := 0; i < len(cells); i += cols {
		end := i + cols
		if end > len(cells) {
			end = len(cells)
		}
		row := append([]Button(nil), cells[i:end]...)
		for cols > 1 && len(row) < cols && len(cells) > 1 {
			row = append(row, Button{Text: "\u2800", CallbackData: "ui:noop"})
		}
		rows = append(rows, row)
	}
	return rows
}

// numberLines prefixes each line of text (starting at first) with its number.
func numberLines(text string, first, last int) string {
	w := len(fmt.Sprintf("%d", last))
	ls := strings.Split(text, "\n")
	for i := range ls {
		ls[i] = fmt.Sprintf("%*d│ %s", w, first+i, ls[i])
	}
	return strings.Join(ls, "\n")
}

// entryRow is one markdown table row for the folder listing. Cells are
// text-only on Telegram. A "|" inside a name would split the cell, so it is
// swapped for a look-alike (the button keeps the real name); code() already
// neutralises backticks and control characters.
func entryRow(e Entry) string {
	name := cellSafe(e.Name)
	switch {
	case e.Outside:
		return "| 🔗 " + code(name) + " | outside workspace |"
	case e.Dir:
		return "| 📁 " + code(name+"/") + " | — |"
	default:
		return "| 📄 " + code(name) + " | " + HumanSize(e.Size) + " |"
	}
}

// entryRow2 renders a table row with optional Git status and Modified-time columns.
// gitMap is nil when the folder is not inside a git work tree.
// gitPrefix is the repo-relative path of the directory being listed ("" = root).
func entryRow2(e Entry, hasGit bool, gitMap map[string]string, gitPrefix string) string {
	name := cellSafe(e.Name)
	icon, sizeCell := "📄", HumanSize(e.Size)
	switch {
	case e.Outside:
		icon, sizeCell = "🔗", "outside workspace"
	case e.Dir:
		icon, sizeCell = "📁", "—"
		name = name + "/"
	}
	// Git status.
	gitCell := "—"
	if hasGit && gitMap != nil && !e.Outside {
		rel := e.Name
		if gitPrefix != "" {
			rel = gitPrefix + "/" + e.Name
		}
		if st, ok := gitMap[rel]; ok {
			gitCell = st
		}
	}
	// Relative modified time.
	modCell := relTime(e.ModTime)

	if hasGit {
		return fmt.Sprintf("| %s %s | %s | %s | %s |", icon, code(name), sizeCell, gitCell, modCell)
	}
	return fmt.Sprintf("| %s %s | %s | %s |", icon, code(name), sizeCell, modCell)
}

// relTime formats t as a short relative age: "now", "5m", "3h", "2d", "4w".
func relTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dw", int(d.Hours()/168))
	}
}

func entryLine(e Entry) string {
	switch {
	case e.Outside:
		return "🔗 " + code(e.Name) + " → outside workspace"
	case e.Dir:
		return "📁 " + code(e.Name+"/")
	default:
		return "📄 " + code(e.Name) + " · " + HumanSize(e.Size)
	}
}

// --------------------------------------------------------------------- file

// File renders the file view for id starting at 1-based line `line` (0 = first).
func (m *Manager) File(id, line int, opts Options) Screen {
	abs, err := m.Resolve(id)
	if err != nil {
		return ErrorScreen(err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return ErrorScreen(ErrNotFound)
	}
	if st.IsDir() {
		return m.Dir(id, 0, opts)
	}
	self := m.touch(abs)
	m.noteRecent(abs)
	pg, err := ReadPage(abs, line, PreviewRunes)
	if err != nil {
		return ErrorScreen(fmt.Errorf("cannot read file: %w", err))
	}
	if pg.First == 0 && !pg.Empty && !pg.Binary {
		// offset past the end (file shrank since the button was drawn)
		if pg, err = ReadPage(abs, 1, PreviewRunes); err != nil {
			return ErrorScreen(fmt.Errorf("cannot read file: %w", err))
		}
	}

	rel := m.Rel(abs)
	var b strings.Builder
	if opts.Notice != "" {
		b.WriteString(opts.Notice + "\n\n")
	}
	head := "📄 " + code(rel) + " · " + HumanSize(pg.Size)
	switch {
	case pg.Binary:
		head += " · binary"
	case pg.Empty:
		head += " · empty"
	default:
		head += fmt.Sprintf(" · lines %d–%d of %s", pg.First, pg.Last, fmtTotal(pg))
	}
	b.WriteString(head + "\n\n")
	if pg.Size > 200<<10 && !pg.Binary {
		b.WriteString("ℹ️ Large file — shown in pages. Tap 📤 Send file to get all of it.\n\n")
	}
	switch {
	case pg.Binary:
		b.WriteString("Binary file — use agent tools to process it (file_info, bash).\n")
	case pg.Empty:
		b.WriteString("(empty file)\n")
	default:
		body, lang := pg.Text, Lang(filepath.Base(abs))
		if opts.Numbers {
			body, lang = numberLines(pg.Text, pg.First, pg.Last), ""
		}
		b.WriteString("```" + lang + "\n" + body + "\n```\n")
	}

	var rows [][]Button
	copyBtn := Button{Text: "📋 Copy path", CallbackData: cbSimple(KindCopy, self)}
	if len(rel) <= maxCopyText {
		copyBtn.CopyText = rel
	}
	cbF := cbFile
	if opts.Numbers {
		cbF = cbFileN
	}
	reload := cbF(self, 0)
	if pg.First > 1 {
		reload = cbF(self, pg.First)
	}
	titles := map[int]string{0: "File"}
	rows = append(rows, []Button{copyBtn, {Text: "🔄 Reload", CallbackData: reload}, {Text: "📤 Send file", CallbackData: cbSimple(KindSend, self)}})
	if !pg.Binary && !pg.Empty {
		var paging []Button
		toggle := Button{Text: "🔢 Lines", CallbackData: cbFileN(self, pg.First)}
		if opts.Numbers {
			toggle = Button{Text: "🔢 Off", CallbackData: cbFile(self, pg.First)}
		}
		titles[len(rows)] = "Read"
		paging = append(paging, toggle)
		if pg.First > 1 {
			paging = append(paging, Button{Text: "⏮ Start", CallbackData: cbF(self, 0)})
		}
		if pg.More {
			paging = append(paging, Button{Text: "⬇ More", CallbackData: cbF(self, pg.Next)})
		}
		rows = append(rows, paging)
	}
	parent := m.touch(filepath.Dir(abs))
	titles[len(rows)] = "Edit"
	rows = append(rows, []Button{
		{Text: "⬆️ Folder", CallbackData: cbDir(parent, 0)},
		{Text: "✏️ Ask agent to edit", CallbackData: cbSimple(KindEdit, self)},
	})
	last := []Button{}
	if opts.AllowWrite {
		if !pg.Binary {
			rows = append(rows,
				[]Button{{Text: "🔎 Replace", CallbackData: cbSimple(KindReplace, self)}, {Text: "🧮 Edit lines", CallbackData: cbSimple(KindLines, self)}},
				[]Button{{Text: "🩹 Apply patch", CallbackData: cbSimple(KindPatch, self)}, {Text: "📝 Edit as file", CallbackData: cbSimple(KindGetDoc, self)}},
				[]Button{{Text: "📑 Duplicate", CallbackData: cbSimple(KindDup, self)}, {Text: "📋 Copy to…", CallbackData: cbSimple(KindCopyTo, self)}, {Text: "🚚 Move to…", CallbackData: cbSimple(KindMove, self)}},
			)
		}
		last = append(last, Button{Text: "✏️ Rename", CallbackData: cbSimple(KindRename, self)})
	}
	if opts.AllowDelete {
		last = append(last, Button{Text: "🗑 Delete", CallbackData: cbSimple(KindDelAsk, self)})
	}
	last = append(last, Button{Text: "⬅ Home", CallbackData: "ui:home"})
	titles[len(rows)] = "Manage"
	rows = append(rows, last)

	return Screen{Text: strings.TrimRight(b.String(), "\n"), Rows: rows, Titles: titles}
}

// ------------------------------------------------------------------- delete

// DeleteConfirm renders the "are you sure" card for a file.
func (m *Manager) DeleteConfirm(id int) Screen {
	abs, err := m.Resolve(id)
	if err != nil {
		return ErrorScreen(err)
	}
	if abs == m.Root() {
		return ErrorScreen(errors.New("the workspace root cannot be deleted"))
	}
	st, err := os.Lstat(abs)
	if err != nil {
		return ErrorScreen(ErrNotFound)
	}
	if st.IsDir() {
		self := m.touch(abs)
		files, dirs, size, capped := dirStats(abs)
		count := func(n int, one, many string) string {
			s := fmt.Sprintf("%d", n)
			if capped {
				s += "+"
			}
			if n == 1 && !capped {
				return s + " " + one
			}
			return s + " " + many
		}
		return Screen{
			Text: fmt.Sprintf("🗑 Delete folder %s and everything in it?\n\n%s, %s, %s.\n\n⚠️ This cannot be undone.",
				code(m.Rel(abs)), count(files, "file", "files"), count(dirs, "subfolder", "subfolders"), HumanSize(size)),
			Rows: [][]Button{{
				{Text: "✅ Delete folder", CallbackData: cbSimple(KindDelete, self)},
				{Text: "❌ Cancel", CallbackData: cbDir(self, 0)},
			}},
		}
	}
	self := m.touch(abs)
	return Screen{
		Text: "🗑 Delete " + code(m.Rel(abs)) + "?\n\nYou can ↩ Undo right after (files up to 5 MB).",
		Rows: [][]Button{{
			{Text: "✅ Delete", CallbackData: cbSimple(KindDelete, self)},
			{Text: "❌ Cancel", CallbackData: cbFile(self, 0)},
		}},
	}
}

// Delete removes the file or folder behind id. It refuses the workspace root.
// It returns the (re-registered) id of the parent directory and the deleted
// path relative to the root.
func (m *Manager) Delete(id int) (parentID int, rel string, err error) {
	parentID, rel, _, err = m.deleteFile(id)
	return
}

// deleteFile is Delete that also records an undo step (files up to
// MaxEditBytes can be restored; larger ones are removed for good, seq = 0).
func (m *Manager) deleteFile(id int) (parentID int, rel string, seq int, err error) {
	abs, err := m.Resolve(id)
	if err != nil {
		return 0, "", 0, err
	}
	if abs == m.Root() {
		return 0, "", 0, errors.New("the workspace root cannot be deleted")
	}
	st, err := os.Lstat(abs)
	if err != nil {
		return 0, "", 0, ErrNotFound
	}
	rel = m.Rel(abs)
	if st.IsDir() {
		// Folders are not restorable (seq = 0). RemoveAll does not follow
		// symlinks, and Resolve already jailed abs inside the workspace.
		if err := os.RemoveAll(abs); err != nil {
			return 0, "", 0, fmt.Errorf("delete failed: %w", err)
		}
		return m.touch(filepath.Dir(abs)), rel, 0, nil
	}
	op, err := deleteTracked(abs)
	if err != nil {
		return 0, "", 0, fmt.Errorf("delete failed: %w", err)
	}
	return m.touch(filepath.Dir(abs)), rel, m.pushUndo([]undoOp{op}), nil
}

// maxStatEntries bounds the walk behind the folder-delete confirmation.
const maxStatEntries = 20000

// dirStats counts files, subfolders and bytes under abs without following
// symlinks. capped reports that the walk stopped at maxStatEntries.
func dirStats(abs string) (files, dirs int, size int64, capped bool) {
	n := 0
	_ = filepath.WalkDir(abs, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == abs {
			return nil
		}
		if n++; n > maxStatEntries {
			capped = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			dirs++
			return nil
		}
		files++
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			size += info.Size()
		}
		return nil
	})
	return
}

// -------------------------------------------------------------------- misc

// ErrorScreen is shown when a button cannot be honoured.
func ErrorScreen(err error) Screen {
	return Screen{
		Text: "⚠️ " + err.Error(),
		Rows: [][]Button{{
			{Text: "🏠 Root", CallbackData: cbDir(0, 0)},
			{Text: "⬅ Home", CallbackData: "ui:home"},
		}},
	}
}

func errResult(err error) Result { return Result{Screen: ErrorScreen(err)} }

// code renders s as an inline code span, neutralising characters that would
// break the span or the line (file names can contain anything).
func code(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case r < 0x20 || r == 0x7f:
			return ' '
		}
		return r
	}, s)
	return "`" + s + "`"
}

func trunc(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
