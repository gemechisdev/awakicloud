package filemgr

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Wizard kinds used by the engine for the name prompts.
const (
	WizardNewDir  = "files_newdir"
	WizardNewFile = "files_newfile"
	WizardRename  = "files_rename"

	WizardUpload      = "files_upload"
	WizardReplaceFind = "files_replace_find"
	WizardReplaceWith = "files_replace_with"
	WizardPatch       = "files_patch"
	WizardLines       = "files_lines"
	WizardDoc         = "files_doc"
	WizardSearch      = "files_search"
	WizardMove        = "files_move"
	WizardCopyTo      = "files_copyto"
	WizardUnzip       = "files_unzip"

	WizardGitCommit = "files_git_commit"
	WizardGitBranch = "files_git_branch"
)

// Prompt asks the engine to collect one line of text from the owner.
type Prompt struct {
	Kind       string // Wizard* constant
	ID         int    // folder id (new*) or item id (rename)
	CancelData string // callback_data of the Cancel button
	Data       string // carried value (the "find" text between the replace steps)
}

// ValidateName checks one path segment.
func ValidateName(name string) error {
	if name == "" {
		return errors.New("name is empty")
	}
	if name == "." || name == ".." {
		return errors.New("that name is not allowed")
	}
	if len(name) > 255 {
		return errors.New("name is too long (max 255 bytes)")
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return errors.New("name cannot contain slashes or control characters")
		}
	}
	return nil
}

// splitName turns "a/b/c.go" into validated segments.
func splitName(name string) ([]string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Trim(name, "/")
	if name == "" {
		return nil, errors.New("name is empty")
	}
	segs := strings.Split(name, "/")
	if len(segs) > MaxNameDepth {
		return nil, fmt.Errorf("path is too deep (max %d levels)", MaxNameDepth)
	}
	for _, s := range segs {
		if err := ValidateName(strings.TrimSpace(s)); err != nil {
			return nil, err
		}
	}
	for i := range segs {
		segs[i] = strings.TrimSpace(segs[i])
	}
	return segs, nil
}

// Create makes a folder or file called name (which may be a relative path
// such as "pkg/util.go"; missing parents are created) inside folder parentID.
// It never overwrites and never follows a symlink out of the workspace.
func (m *Manager) Create(parentID int, name string, dir bool, content string) (id int, rel string, err error) {
	parent, err := m.Resolve(parentID)
	if err != nil {
		return 0, "", err
	}
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return 0, "", errors.New("the target is not a folder")
	}
	segs, err := splitName(name)
	if err != nil {
		return 0, "", err
	}
	if len(content) > MaxCreateBytes {
		return 0, "", fmt.Errorf("initial content is too large (max %d KB)", MaxCreateBytes>>10)
	}
	root := m.Root()
	cur := parent
	for i, seg := range segs {
		last := i == len(segs)-1
		next := filepath.Join(cur, seg)
		if _, lerr := os.Lstat(next); lerr == nil {
			if last {
				return 0, "", fmt.Errorf("%s already exists", code(m.Rel(next)))
			}
			if err := checkInside(root, next); err != nil {
				return 0, "", err
			}
			if st, err := os.Stat(next); err != nil || !st.IsDir() {
				return 0, "", fmt.Errorf("%s is a file, not a folder", code(m.Rel(next)))
			}
			cur = next
			continue
		} else if !os.IsNotExist(lerr) {
			return 0, "", lerr
		}
		if !last || dir {
			if err := os.Mkdir(next, 0o755); err != nil {
				return 0, "", fmt.Errorf("cannot create folder: %w", err)
			}
			cur = next
			continue
		}
		body := content
		if body != "" && !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		f, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return 0, "", fmt.Errorf("cannot create file: %w", err)
		}
		_, werr := f.WriteString(body)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return 0, "", fmt.Errorf("cannot write file: %w", werr)
		}
		cur = next
	}
	return m.touch(cur), m.Rel(cur), nil
}

// Rename renames the item behind id within its folder. The id stays valid.
func (m *Manager) Rename(id int, newName string) (rel string, err error) {
	abs, err := m.Resolve(id)
	if err != nil {
		return "", err
	}
	if abs == m.Root() {
		return "", errors.New("the workspace root cannot be renamed")
	}
	newName = strings.TrimSpace(newName)
	if err := ValidateName(newName); err != nil {
		return "", err
	}
	target := filepath.Join(filepath.Dir(abs), newName)
	if target == abs {
		return "", errors.New("that is already its name")
	}
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("%s already exists", code(m.Rel(target)))
	}
	if err := os.Rename(abs, target); err != nil {
		return "", fmt.Errorf("rename failed: %w", err)
	}
	m.mu.Lock()
	delete(m.ids, abs)
	m.nodes[id] = target
	m.ids[target] = id
	m.mu.Unlock()
	return m.Rel(target), nil
}

// prompt builds the name prompt for a KindNewDir / KindNewFile / KindRename.
func (m *Manager) prompt(a Action) Result {
	abs, err := m.Resolve(a.ID)
	if err != nil {
		return errResult(err)
	}
	switch a.Kind {
	case KindRename:
		if abs == m.Root() {
			return errResult(errors.New("the workspace root cannot be renamed"))
		}
		self := m.touch(abs)
		cancel := cbFile(self, 0)
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			cancel = cbDir(self, 0)
		}
		return Result{
			Screen: promptScreen("✏️ **Rename** "+code(m.Rel(abs))+"\n\nSend the new name (just the name, no slashes).", cancel),
			Prompt: &Prompt{Kind: WizardRename, ID: self, CancelData: cancel},
		}
	case KindReplace:
		if st, err := os.Stat(abs); err != nil || st.IsDir() {
			return errResult(errors.New("open a file first, then tap Replace"))
		}
		self := m.touch(abs)
		cancel := cbFile(self, 0)
		return Result{
			Screen: promptScreen("🔎 **Replace in** "+code(m.Rel(abs))+"\n\nSend the text to find (case-sensitive). Start with `re:` for a regular expression.", cancel),
			Prompt: &Prompt{Kind: WizardReplaceFind, ID: self, CancelData: cancel},
		}
	case KindMove, KindCopyTo:
		if abs == m.Root() {
			return errResult(errors.New("the workspace root cannot be moved or copied"))
		}
		self := m.touch(abs)
		cancel := cbFile(self, 0)
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			cancel = cbDir(self, 0)
		}
		verb, kind, icon := "Move", WizardMove, "🚚"
		if a.Kind == KindCopyTo {
			verb, kind, icon = "Copy", WizardCopyTo, "📋"
		}
		return Result{
			Screen: promptScreen(icon+" **"+verb+"** "+code(m.Rel(abs))+"\n\nSend the destination: an existing folder (e.g. `src/util`) to put it inside, or a new path ending in the new name (e.g. `docs/old/readme.md`). Folders are created as needed; nothing is overwritten.", cancel),
			Prompt: &Prompt{Kind: kind, ID: self, CancelData: cancel},
		}
	case KindUnzip:
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			abs = filepath.Dir(abs)
		}
		self := m.touch(abs)
		cancel := cbDir(self, 0)
		return Result{
			Screen: promptScreen("🗜 **Unzip into** "+code(m.Display(abs))+"\n\nSend a `.zip` file as a document. Paths are checked, existing files are never overwritten (↩ Undo available).", cancel),
			Prompt: &Prompt{Kind: WizardUnzip, ID: self, CancelData: cancel},
		}
	case KindSearch:
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			abs = filepath.Dir(abs)
		}
		self := m.touch(abs)
		cancel := cbDir(self, 0)
		return Result{
			Screen: promptScreen("🔍 **Search in** "+code(m.Display(abs))+"\n\nSend text to find in file names and file contents (case-insensitive). Start with `re:` for a regular expression.", cancel),
			Prompt: &Prompt{Kind: WizardSearch, ID: self, CancelData: cancel},
		}
	case KindLines:
		if st, err := os.Stat(abs); err != nil || st.IsDir() {
			return errResult(errors.New("open a file first, then tap Edit lines"))
		}
		self := m.touch(abs)
		cancel := cbFileN(self, 0)
		return Result{
			Screen: promptScreen("🧮 **Edit lines** in "+code(m.Rel(abs))+"\n\nTap 🔢 Lines on the file to see line numbers. Send one or more blocks:\n\n```\n@12\n+new line inserted here\n-line to delete (must match)\n kept line (starts with a space)\n```\n`@40-45` followed by plain text replaces those lines (`"+EmptyReplacement+"` deletes them). Line numbers refer to the file as it is now.", cancel),
			Prompt: &Prompt{Kind: WizardLines, ID: self, CancelData: cancel},
		}
	case KindGetDoc:
		if st, err := os.Stat(abs); err != nil || st.IsDir() {
			return errResult(errors.New("open a file first"))
		}
		self := m.touch(abs)
		cancel := cbFile(self, 0)
		return Result{
			Screen: promptScreen("📝 **Edit as file** — "+code(m.Rel(abs))+"\n\nI sent you the file. Edit it, then send the edited document back; it replaces the original (↩ Undo available). The file name does not need to match.", cancel),
			Prompt: &Prompt{Kind: WizardDoc, ID: self, CancelData: cancel},
		}
	case KindUpload, KindPatch:
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			abs = filepath.Dir(abs)
		}
		self := m.touch(abs)
		cancel := cbDir(self, 0)
		if a.Kind == KindUpload {
			return Result{
				Screen: promptScreen("⬆️ **Upload to** "+code(m.Display(abs))+"\n\nSend one or more files as documents. Files with the same name are replaced (↩ Undo stays available).", cancel),
				Prompt: &Prompt{Kind: WizardUpload, ID: self, CancelData: cancel},
			}
		}
		return Result{
			Screen: promptScreen("🩹 **Apply patch**\n\nPaste a unified diff or upload a `.patch` file. Paths start at the workspace root (git `a/…` `b/…` or plain). All hunks must match, otherwise nothing is changed.\n\nOr paste whole files as `File: path/to/x.go` followed by the code (optionally in a code block).", cancel),
			Prompt: &Prompt{Kind: WizardPatch, ID: self, CancelData: cancel},
		}
	default:
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			abs = filepath.Dir(abs)
		}
		self := m.touch(abs)
		cancel := cbDir(self, 0)
		var text, kind string
		if a.Kind == KindNewDir {
			kind = WizardNewDir
			text = "📁 **New folder** in " + code(m.Display(abs)) + "\n\nSend the folder name (e.g. `docs` or `a/b/c`)."
		} else {
			kind = WizardNewFile
			text = "📄 **New file** in " + code(m.Display(abs)) + "\n\nSend the file name (e.g. `util.go` or `pkg/util.go`).\nOptional: put the initial content on the lines after the name."
		}
		return Result{Screen: promptScreen(text, cancel), Prompt: &Prompt{Kind: kind, ID: self, CancelData: cancel}}
	}
}

func promptScreen(text, cancel string) Screen {
	return Screen{Text: text, Rows: [][]Button{{{Text: "❌ Cancel", CallbackData: cancel}}}}
}

// Submit completes a prompt with the owner's text. On a fixable mistake
// (bad or taken name) Retry is set so the engine keeps the prompt open.
func (m *Manager) Submit(kind string, id int, text string, opts Options) Result {
	if kind == WizardSearch { // read-only: allowed in plan mode
		return Result{Screen: m.SearchScreen(id, text, opts)}
	}
	if !opts.AllowWrite {
		opts.Notice = "🔒 Creating and renaming are disabled in plan mode."
		return Result{Screen: m.File(id, 0, opts)}
	}
	retry := func(err error) Result {
		var a Action
		switch kind {
		case WizardNewDir:
			a = Action{Kind: KindNewDir, ID: id}
		case WizardNewFile:
			a = Action{Kind: KindNewFile, ID: id}
		case WizardUpload:
			a = Action{Kind: KindUpload, ID: id}
		case WizardPatch:
			a = Action{Kind: KindPatch, ID: id}
		case WizardReplaceFind:
			a = Action{Kind: KindReplace, ID: id}
		case WizardLines:
			a = Action{Kind: KindLines, ID: id}
		case WizardDoc:
			a = Action{Kind: KindGetDoc, ID: id}
		case WizardMove:
			a = Action{Kind: KindMove, ID: id}
		case WizardCopyTo:
			a = Action{Kind: KindCopyTo, ID: id}
		case WizardUnzip:
			a = Action{Kind: KindUnzip, ID: id}
		default:
			a = Action{Kind: KindRename, ID: id}
		}
		p := m.prompt(a)
		p.Screen.Text = "⚠️ " + err.Error() + "\n\n" + p.Screen.Text
		p.Retry = true
		return p
	}
	switch kind {
	case WizardReplaceFind:
		if strings.TrimSpace(text) == "" {
			return retry(errors.New("nothing to find"))
		}
		abs, err := m.Resolve(id)
		if err != nil {
			return errResult(err)
		}
		cancel := cbFile(m.touch(abs), 0)
		return Result{
			Screen: promptScreen("🔎 Find: "+code(trunc(text, 60))+"\n\nNow send the replacement text (send `"+EmptyReplacement+"` to delete the matches).", cancel),
			Prompt: &Prompt{Kind: WizardReplaceWith, ID: id, CancelData: cancel, Data: text},
		}
	case WizardMove:
		rel, err := m.Move(id, text)
		if err != nil {
			return retry(err)
		}
		opts.Notice = "🚚 Moved to " + code(rel)
		return Result{Screen: m.File(id, 0, opts)}
	case WizardCopyTo:
		newID, rel, seq, err := m.Copy(id, text)
		if err != nil {
			return retry(err)
		}
		opts.Notice = "📋 Copied to " + code(rel)
		return Result{Screen: withUndo(m.File(newID, 0, opts), seq)}
	case WizardLines:
		ch, lr, err := m.planLineEdits(id, text)
		if err != nil {
			return retry(trimErr(err))
		}
		notice := fmt.Sprintf("🧮 Edited %d block(s): +%d −%d", lr.Blocks, lr.Added, lr.Removed)
		return m.finish(opts, []change{ch}, notice, func(o Options, seq int) Screen {
			o.Numbers = true
			return withUndo(m.File(id, 0, o), seq)
		})
	case WizardPatch:
		chs, pr, err := m.planPatchOrBlocks(text)
		if err != nil {
			return retry(trimErr(err))
		}
		return m.finish(opts, chs, patchNotice(pr), func(o Options, seq int) Screen {
			return withUndo(m.Dir(0, 0, o), seq)
		})
	case WizardNewDir, WizardNewFile:
		name, content := text, ""
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			name, content = text[:i], text[i+1:]
		}
		isDir := kind == WizardNewDir
		if isDir {
			content = ""
		}
		newID, rel, err := m.Create(id, name, isDir, content)
		if err != nil {
			return retry(err)
		}
		opts.Notice = "✅ Created " + code(rel)
		return Result{Screen: m.File(newID, 0, opts)}
	case WizardRename:
		rel, err := m.Rename(id, text)
		if err != nil {
			return retry(err)
		}
		opts.Notice = "✅ Renamed to " + code(rel)
		return Result{Screen: m.File(id, 0, opts)}
	}
	return errResult(fmt.Errorf("unknown prompt %q", kind))
}

// SubmitReplace runs the second replace step (find text came from the first).
func (m *Manager) SubmitReplace(id int, find, with string, opts Options) Result {
	if !opts.AllowWrite {
		opts.Notice = "🔒 Editing is disabled in plan mode."
		return Result{Screen: m.File(id, 0, opts)}
	}
	n, ch, err := m.planReplace(id, find, with)
	if err != nil {
		opts.Notice = "⚠️ " + err.Error()
		return Result{Screen: m.File(id, 0, opts)}
	}
	notice := fmt.Sprintf("✅ Replaced %d occurrence(s) of %s", n, code(trunc(find, 40)))
	return m.finish(opts, []change{ch}, notice, func(o Options, seq int) Screen {
		return withUndo(m.File(id, 0, o), seq)
	})
}

// trimErr shortens very long error text for chat.
func trimErr(err error) error {
	if r := []rune(err.Error()); len(r) > 500 {
		return errors.New(string(r[:500]) + "…")
	}
	return err
}

// SubmitUpload saves received files into folder id.
func (m *Manager) SubmitUpload(id int, ups []Upload, opts Options) Result {
	if !opts.AllowWrite {
		opts.Notice = "🔒 Uploading is disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	saved, seq, err := m.SaveUploads(id, ups)
	if err != nil {
		p := m.prompt(Action{Kind: KindUpload, ID: id})
		p.Screen.Text = "⚠️ " + err.Error() + "\n\n" + p.Screen.Text
		p.Retry = true
		return p
	}
	var b strings.Builder
	b.WriteString("✅ Saved ")
	for i, s := range saved {
		if i > 0 {
			b.WriteString(", ")
		}
		if i == 5 {
			fmt.Fprintf(&b, "and %d more", len(saved)-5)
			break
		}
		b.WriteString(code(s))
	}
	opts.Notice = b.String()
	return Result{Screen: withUndo(m.Dir(id, 0, opts), seq)}
}

func patchNotice(pr PatchResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🩹 Patched %d file(s):", len(pr.Files))
	for i, f := range pr.Files {
		if i == 8 {
			fmt.Fprintf(&b, "\n… and %d more", len(pr.Files)-8)
			break
		}
		icon := map[string]string{"created": "🆕", "deleted": "🗑", "modified": "✏️"}[f.Action]
		fmt.Fprintf(&b, "\n%s %s +%d −%d", icon, code(f.Path), f.Added, f.Removed)
	}
	return b.String()
}

// withUndo puts an ↩ Undo button on top of a screen after an edit.
func withUndo(s Screen, seq int) Screen {
	if seq == 0 {
		return s
	}
	row := []Button{{Text: "↩ Undo", CallbackData: cbSimple(KindUndo, seq)}}
	s.Rows = append([][]Button{row}, s.Rows...)
	if len(s.Titles) > 0 { // every row moved down by one
		shifted := make(map[int]string, len(s.Titles))
		for i, t := range s.Titles {
			shifted[i+1] = t
		}
		s.Titles = shifted
	}
	return s
}

// planPatchOrBlocks plans a unified diff or, when the text is not a diff,
// whole files given as "File: path" blocks.
func (m *Manager) planPatchOrBlocks(text string) ([]change, PatchResult, error) {
	if _, perr := ParsePatch(text); perr != nil {
		if blocks, berr := ParseFileBlocks(text); berr == nil {
			return m.planBlocks(blocks)
		}
		return nil, PatchResult{}, perr
	}
	return m.planPatch(text)
}

// ApplyPatchOrBlocks plans and immediately applies a diff or file blocks.
func (m *Manager) ApplyPatchOrBlocks(text string) (PatchResult, error) {
	chs, res, err := m.planPatchOrBlocks(text)
	if err != nil {
		return PatchResult{}, err
	}
	if res.Seq, err = m.commit(chs); err != nil {
		return PatchResult{}, err
	}
	return res, nil
}

// SubmitDoc replaces a file with the edited document the owner sent back.
func (m *Manager) SubmitDoc(id int, data []byte, opts Options) Result {
	if !opts.AllowWrite {
		opts.Notice = "🔒 Editing is disabled in plan mode."
		return Result{Screen: m.File(id, 0, opts)}
	}
	seq, err := m.ReplaceWholeFile(id, data)
	if err != nil {
		p := m.prompt(Action{Kind: KindGetDoc, ID: id})
		p.Screen.Text = "⚠️ " + err.Error() + "\n\n" + p.Screen.Text
		p.Retry = true
		return p
	}
	opts.Notice = "✅ File replaced with your edited copy"
	return Result{Screen: withUndo(m.File(id, 0, opts), seq)}
}

// SubmitDuplicate duplicates next to the original.
func (m *Manager) SubmitDuplicate(id int, opts Options) Result {
	if !opts.AllowWrite {
		opts.Notice = "🔒 Duplicating is disabled in plan mode."
		return Result{Screen: m.File(id, 0, opts)}
	}
	newID, rel, seq, err := m.Duplicate(id)
	if err != nil {
		opts.Notice = "⚠️ " + err.Error()
		return Result{Screen: m.File(id, 0, opts)}
	}
	opts.Notice = "📑 Duplicated as " + code(rel)
	return Result{Screen: withUndo(m.File(newID, 0, opts), seq)}
}

// SubmitUnzip extracts the ZIP the owner sent into folder id.
func (m *Manager) SubmitUnzip(id int, data []byte, opts Options) Result {
	if !opts.AllowWrite {
		opts.Notice = "🔒 Unzipping is disabled in plan mode."
		return Result{Screen: m.Dir(id, 0, opts)}
	}
	n, seq, err := m.Unzip(id, data)
	if err != nil {
		p := m.prompt(Action{Kind: KindUnzip, ID: id})
		p.Screen.Text = "⚠️ " + err.Error() + "\n\n" + p.Screen.Text
		p.Retry = true
		return p
	}
	opts.Notice = fmt.Sprintf("🗜 Extracted %d file(s)", n)
	return Result{Screen: withUndo(m.Dir(id, 0, opts), seq)}
}
