package filemgr

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// change is one planned file modification, computed before anything is written.
type change struct {
	abs, rel string
	old      []byte // content when planned (nil for a new file)
	existed  bool
	data     []byte // new content (ignored when del)
	del      bool
}

// commit writes the changes atomically (all or nothing) as one undo step.
// When a change records old content it must still match the file on disk,
// so a preview can never overwrite edits made in the meantime.
func (m *Manager) commit(chs []change) (seq int, err error) {
	for _, c := range chs {
		if err := m.checkWritePath(c.abs); err != nil {
			return 0, fmt.Errorf("%s: %w", code(c.rel), err)
		}
		if c.existed && c.old != nil {
			cur, rerr := os.ReadFile(c.abs)
			if rerr != nil || !bytes.Equal(cur, c.old) {
				return 0, fmt.Errorf("%s changed since it was planned — nothing applied", code(c.rel))
			}
		}
		if !c.existed {
			if _, err := os.Lstat(c.abs); err == nil {
				return 0, fmt.Errorf("%s now exists — nothing applied", code(c.rel))
			}
		}
	}
	var ops []undoOp
	rollback := func() {
		for i := len(ops) - 1; i >= 0; i-- {
			_ = restore(ops[i])
		}
	}
	for _, c := range chs {
		var op undoOp
		var err error
		if c.del {
			op, err = deleteTracked(c.abs)
		} else {
			if err := os.MkdirAll(filepath.Dir(c.abs), 0o755); err != nil {
				rollback()
				return 0, err
			}
			op, err = writeTracked(c.abs, c.data)
		}
		if err != nil {
			rollback()
			return 0, fmt.Errorf("write %s failed: %w", code(c.rel), err)
		}
		ops = append(ops, op)
	}
	return m.pushUndo(ops), nil
}

// ------------------------------------------------------------------- diff

const maxDiffRunes = 3200

// lineDiff renders a unified-style diff (2 lines of context) of old → new.
// Large inputs fall back to a one-line summary.
func lineDiff(oldText, newText string) string {
	a := splitLines(oldText)
	b := splitLines(newText)
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	am, bm := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if len(am)*len(bm) > 4_000_000 {
		return fmt.Sprintf("(change too large to display line by line: −%d +%d lines)", len(am), len(bm))
	}
	// LCS table on the differing middle
	n, k := len(am), len(bm)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, k+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := k - 1; j >= 0; j-- {
			if am[i] == bm[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	type row struct {
		op   byte
		text string
		no   int // old line number (for context/-), 0 for +
	}
	var rows []row
	for i := 0; i < pre; i++ {
		rows = append(rows, row{' ', a[i], i + 1})
	}
	i, j := 0, 0
	for i < n || j < k {
		switch {
		case i < n && j < k && am[i] == bm[j]:
			rows = append(rows, row{' ', am[i], pre + i + 1})
			i++
			j++
		case j < k && (i == n || dp[i][j+1] >= dp[i+1][j]):
			rows = append(rows, row{'+', bm[j], 0})
			j++
		default:
			rows = append(rows, row{'-', am[i], pre + i + 1})
			i++
		}
	}
	for x := 0; x < suf; x++ {
		rows = append(rows, row{' ', a[len(a)-suf+x], len(a) - suf + x + 1})
	}
	// keep changed rows plus 2 lines of context, mark gaps
	const ctx = 2
	keep := make([]bool, len(rows))
	for idx, r := range rows {
		if r.op != ' ' {
			for d := -ctx; d <= ctx; d++ {
				if idx+d >= 0 && idx+d < len(rows) {
					keep[idx+d] = true
				}
			}
		}
	}
	var out []string
	gap := false
	for idx, r := range rows {
		if !keep[idx] {
			gap = true
			continue
		}
		if gap && len(out) > 0 {
			out = append(out, "@@")
		}
		gap = false
		out = append(out, string(r.op)+sanitizeDiffLine(r.text))
	}
	if len(out) == 0 {
		return "(no differences)"
	}
	text := strings.Join(out, "\n")
	if utf8.RuneCountInString(text) > maxDiffRunes {
		cut := []rune(text)[:maxDiffRunes]
		shown := strings.Count(string(cut), "\n") + 1
		text = string(cut) + fmt.Sprintf("\n… (%d more lines not shown)", len(out)-shown)
	}
	return text
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func sanitizeDiffLine(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\t", "    ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > 200 {
		s = string([]rune(s)[:200]) + "…"
	}
	return strings.ReplaceAll(s, "```", fenceBreaker)
}

// ------------------------------------------------------- staging / preview

// staged is one edit waiting for ✅ Apply.
type staged struct {
	token  int
	chs    []change
	notice string
	after  func(opts Options, seq int) Screen
}

// SetPreview turns diff previews on or off (session-wide).
func (m *Manager) SetPreview(on bool) {
	m.mu.Lock()
	m.preview = on
	m.mu.Unlock()
}

// Preview reports whether edits wait for confirmation.
func (m *Manager) Preview() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.preview
}

// finish applies chs now, or — with previews on — stages them and returns the
// diff screen. notice/after describe what to show once applied.
func (m *Manager) finish(opts Options, chs []change, notice string, after func(opts Options, seq int) Screen) Result {
	if !m.Preview() {
		seq, err := m.commit(chs)
		if err != nil {
			opts.Notice = "⚠️ " + err.Error()
			return Result{Screen: m.Dir(0, 0, opts)}
		}
		opts.Notice = notice
		return Result{Screen: after(opts, seq)}
	}
	m.mu.Lock()
	m.stageSeq++
	st := &staged{token: m.stageSeq, chs: chs, notice: notice, after: after}
	m.pending = st
	m.mu.Unlock()
	return Result{Screen: m.previewScreen(st)}
}

func (m *Manager) previewScreen(st *staged) Screen {
	var b strings.Builder
	fmt.Fprintf(&b, "🔍 **Preview** — %d file(s). Nothing is written until you apply.\n\n", len(st.chs))
	budget := maxDiffRunes
	for _, c := range st.chs {
		head := "✏️ " + code(c.rel)
		switch {
		case c.del:
			head = "🗑 " + code(c.rel) + " (delete)"
		case !c.existed:
			head = "🆕 " + code(c.rel) + " (new file)"
		}
		diff := lineDiff(string(c.old), string(c.data))
		if c.del {
			diff = lineDiff(string(c.old), "")
		}
		if r := utf8.RuneCountInString(diff); r > budget {
			if budget < 200 {
				fmt.Fprintf(&b, "%s\n(diff omitted — too long to show)\n\n", head)
				continue
			}
			diff = string([]rune(diff)[:budget]) + "\n…"
		}
		budget -= utf8.RuneCountInString(diff)
		fmt.Fprintf(&b, "%s\n```diff\n%s\n```\n", head, diff)
	}
	return Screen{
		Text: strings.TrimRight(b.String(), "\n"),
		Rows: [][]Button{{
			{Text: "✅ Apply", CallbackData: cbSimple(KindApply, st.token)},
			{Text: "❌ Cancel", CallbackData: cbSimple(KindDiscard, st.token)},
		}},
	}
}

// applyStaged commits the staged edit with the given token.
func (m *Manager) applyStaged(token int, opts Options) Result {
	m.mu.Lock()
	st := m.pending
	if st == nil || st.token != token {
		m.mu.Unlock()
		opts.Notice = "⚠️ That preview is no longer current."
		return Result{Screen: m.Dir(0, 0, opts)}
	}
	m.pending = nil
	m.mu.Unlock()
	seq, err := m.commit(st.chs)
	if err != nil {
		opts.Notice = "⚠️ " + err.Error()
		return Result{Screen: m.Dir(0, 0, opts)}
	}
	opts.Notice = st.notice
	return Result{Screen: st.after(opts, seq)}
}

func (m *Manager) discardStaged(token int, opts Options) Result {
	m.mu.Lock()
	if m.pending != nil && m.pending.token == token {
		m.pending = nil
	}
	m.mu.Unlock()
	opts.Notice = "❌ Cancelled — nothing was changed."
	return Result{Screen: m.Dir(0, 0, opts)}
}
