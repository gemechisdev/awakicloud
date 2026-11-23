package filemgr

import (
	"os"
	"strings"
	"testing"
)

func TestLineDiff(t *testing.T) {
	d := lineDiff("a\nb\nc\nd\ne\nf\ng\nh\n", "a\nb\nc\nX\ne\nf\ng\nh\n")
	if !strings.Contains(d, "-d") || !strings.Contains(d, "+X") || !strings.Contains(d, " c") {
		t.Fatalf("diff:\n%s", d)
	}
	if strings.Contains(d, " a") {
		t.Fatalf("far context must be trimmed:\n%s", d)
	}
	if got := lineDiff("same\n", "same\n"); got != "(no differences)" {
		t.Fatal(got)
	}
	if d := lineDiff("", "new\nfile\n"); d != "+new\n+file" {
		t.Fatalf("new file diff: %q", d)
	}
	if d := lineDiff("x\ny\n", ""); d != "-x\n-y" {
		t.Fatalf("delete diff: %q", d)
	}
	// two distant changes get a gap marker
	var old, nw []string
	for i := 0; i < 30; i++ {
		old = append(old, "line")
		nw = append(nw, "line")
	}
	nw[2], nw[27] = "A", "B"
	if d := lineDiff(strings.Join(old, "\n")+"\n", strings.Join(nw, "\n")+"\n"); !strings.Contains(d, "@@") {
		t.Fatalf("expected gap marker:\n%s", d)
	}
	// fences in content cannot break the block; huge change is summarised
	if d := lineDiff("", "```\nx\n```\n"); strings.Count(d, "```") != 0 {
		t.Fatalf("fence leaked: %q", d)
	}
	big := strings.Repeat("a\n", 3000)
	if d := lineDiff(big, strings.Repeat("b\n", 3000)); !strings.Contains(d, "too large") {
		t.Fatalf("large: %.80q", d)
	}
}

func TestPreviewReplaceApplyAndCancel(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "p.txt", "hello world\nsecond\n")
	id := fileID(t, m, root, "p.txt")
	m.SetPreview(true)

	r := m.SubmitReplace(id, "world", "there", rw)
	if !strings.Contains(r.Screen.Text, "Preview") || !strings.Contains(r.Screen.Text, "```diff") ||
		!strings.Contains(r.Screen.Text, "-hello world") || !strings.Contains(r.Screen.Text, "+hello there") {
		t.Fatalf("preview:\n%s", r.Screen.Text)
	}
	if read(t, root, "p.txt") != "hello world\nsecond\n" {
		t.Fatal("nothing may be written before Apply")
	}
	apply := act(t, findBtn(t, r.Screen, "Apply").CallbackData)
	done := m.Handle(apply, rw)
	if read(t, root, "p.txt") != "hello there\nsecond\n" || !strings.Contains(done.Screen.Text, "Replaced 1 occurrence") {
		t.Fatalf("after apply:\n%s", done.Screen.Text)
	}
	findBtn(t, done.Screen, "↩ Undo")
	// the token is single-use
	if again := m.Handle(apply, rw); !strings.Contains(again.Screen.Text, "no longer current") {
		t.Fatalf("reuse:\n%s", again.Screen.Text)
	}

	// cancel path
	r2 := m.SubmitReplace(id, "there", "friend", rw)
	cancel := act(t, findBtn(t, r2.Screen, "Cancel").CallbackData)
	if c := m.Handle(cancel, rw); !strings.Contains(c.Screen.Text, "Cancelled") || read(t, root, "p.txt") != "hello there\nsecond\n" {
		t.Fatal("cancel must change nothing")
	}
	if stale := m.Handle(act(t, findBtn(t, r2.Screen, "Apply").CallbackData), rw); !strings.Contains(stale.Screen.Text, "no longer current") {
		t.Fatal("discarded preview must not apply")
	}
}

func TestPreviewNewerPreviewReplacesOlder(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "q.txt", "one two\n")
	id := fileID(t, m, root, "q.txt")
	m.SetPreview(true)
	r1 := m.SubmitReplace(id, "one", "1", rw)
	m.SubmitReplace(id, "two", "2", rw)
	if s := m.Handle(act(t, findBtn(t, r1.Screen, "Apply").CallbackData), rw); !strings.Contains(s.Screen.Text, "no longer current") {
		t.Fatal("older preview must be invalidated")
	}
	if read(t, root, "q.txt") != "one two\n" {
		t.Fatal("stale preview applied")
	}
}

func TestPreviewRefusesWhenFileChangedMeanwhile(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "c.txt", "alpha\n")
	id := fileID(t, m, root, "c.txt")
	m.SetPreview(true)
	r := m.SubmitReplace(id, "alpha", "beta", rw)
	write(t, root, "c.txt", "alpha edited elsewhere\n")
	res := m.Handle(act(t, findBtn(t, r.Screen, "Apply").CallbackData), rw)
	if !strings.Contains(res.Screen.Text, "changed since") || read(t, root, "c.txt") != "alpha edited elsewhere\n" {
		t.Fatalf("must not clobber:\n%s", res.Screen.Text)
	}
}

func TestPreviewPatchLinesAndBlocksAndNewFile(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "a.txt", "1\n2\n3\n")
	m.SetPreview(true)
	patch := "--- a/a.txt\n+++ b/a.txt\n@@ -1,3 +1,3 @@\n 1\n-2\n+TWO\n 3\n--- /dev/null\n+++ b/n.txt\n@@ -0,0 +1 @@\n+fresh\n"
	r := m.Submit(WizardPatch, 0, patch, rw)
	for _, want := range []string{"2 file(s)", "`a.txt`", "+TWO", "🆕 `n.txt` (new file)", "+fresh"} {
		if !strings.Contains(r.Screen.Text, want) {
			t.Errorf("missing %q:\n%s", want, r.Screen.Text)
		}
	}
	if _, err := os.Stat(root + "/n.txt"); err == nil || read(t, root, "a.txt") != "1\n2\n3\n" {
		t.Fatal("preview must not write")
	}
	done := m.Handle(act(t, findBtn(t, r.Screen, "Apply").CallbackData), rw)
	if read(t, root, "a.txt") != "1\nTWO\n3\n" || read(t, root, "n.txt") != "fresh\n" || !strings.Contains(done.Screen.Text, "Patched 2 file(s)") {
		t.Fatalf("applied:\n%s", done.Screen.Text)
	}
	// line edit preview + whole-file block preview (existing file)
	id := fileID(t, m, root, "a.txt")
	lp := m.Submit(WizardLines, id, "@2\n-TWO\n+2!", rw)
	if !strings.Contains(lp.Screen.Text, "+2!") || read(t, root, "a.txt") != "1\nTWO\n3\n" {
		t.Fatalf("lines preview:\n%s", lp.Screen.Text)
	}
	m.Handle(act(t, findBtn(t, lp.Screen, "Apply").CallbackData), rw)
	if read(t, root, "a.txt") != "1\n2!\n3\n" {
		t.Fatal("line edit not applied")
	}
	bp := m.Submit(WizardPatch, 0, "File: a.txt\nwhole new\n", rw)
	if !strings.Contains(bp.Screen.Text, "+whole new") || !strings.Contains(bp.Screen.Text, "-1") {
		t.Fatalf("block preview:\n%s", bp.Screen.Text)
	}
}

func TestPreviewDeleteViaPatchAndUndoStillWorks(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "gone.txt", "bye\n")
	m.SetPreview(true)
	r := m.Submit(WizardPatch, 0, "--- a/gone.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-bye\n", rw)
	if !strings.Contains(r.Screen.Text, "(delete)") || !strings.Contains(r.Screen.Text, "-bye") {
		t.Fatalf("delete preview:\n%s", r.Screen.Text)
	}
	done := m.Handle(act(t, findBtn(t, r.Screen, "Apply").CallbackData), rw)
	if _, err := os.Stat(root + "/gone.txt"); !os.IsNotExist(err) {
		t.Fatal("not deleted")
	}
	m.Handle(act(t, findBtn(t, done.Screen, "↩ Undo").CallbackData), rw)
	if read(t, root, "gone.txt") != "bye\n" {
		t.Fatal("undo after previewed apply failed")
	}
}

func TestPreviewToggleErrorsAndPlanMode(t *testing.T) {
	m, root := newTree(t)
	d := m.Dir(0, 0, rw)
	findBtn(t, d, "Preview: off")
	d2 := m.Handle(act(t, findBtn(t, d, "Preview: off").CallbackData), rw).Screen
	findBtn(t, d2, "Preview: on")
	if !m.Preview() {
		t.Fatal("toggle should enable")
	}
	for _, b := range allButtons(m.Dir(0, 0, Options{})) {
		if strings.Contains(b.Text, "Preview") {
			t.Fatal("plan mode hides the preview toggle")
		}
	}
	// errors are reported without staging anything
	write(t, root, "e.txt", "x\n")
	id := fileID(t, m, root, "e.txt")
	r := m.SubmitReplace(id, "zzz", "y", rw)
	if !strings.Contains(r.Screen.Text, "no matches") || m.pending != nil {
		t.Fatalf("error path staged something: %v", m.pending)
	}
	// forged Apply in plan mode is refused and keeps the stage untouched
	p := m.SubmitReplace(id, "x", "y", rw)
	tok := act(t, findBtn(t, p.Screen, "Apply").CallbackData)
	if r := m.Handle(tok, Options{}); !strings.Contains(r.Screen.Text, "disabled in plan mode") || read(t, root, "e.txt") != "x\n" {
		t.Fatalf("plan-mode apply:\n%s", r.Screen.Text)
	}
	for _, d := range []string{"files:ok:3", "files:no:3", "files:prev:0"} {
		if _, err := ParseCallback(d); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
}

func TestDeleteIsUndoable(t *testing.T) {
	m, root := newTree(t)
	write(t, root, "keep.txt", "precious\n")
	id := fileID(t, m, root, "keep.txt")
	res := m.Handle(Action{Kind: KindDelete, ID: id}, rw)
	if _, err := os.Stat(root + "/keep.txt"); !os.IsNotExist(err) {
		t.Fatal("not deleted")
	}
	undo := act(t, findBtn(t, res.Screen, "↩ Undo").CallbackData)
	m.Handle(undo, rw)
	if read(t, root, "keep.txt") != "precious\n" {
		t.Fatal("delete not restored")
	}
	// too large to keep: deleted for good, and says so
	big := make([]byte, MaxEditBytes+1)
	os.WriteFile(root+"/big.bin", big, 0o644)
	r := m.Handle(Action{Kind: KindDelete, ID: m.touch(root + "/big.bin")}, rw)
	if !strings.Contains(r.Screen.Text, "too large to restore") {
		t.Fatalf("large delete:\n%s", r.Screen.Text)
	}
	for _, b := range allButtons(r.Screen) {
		if strings.Contains(b.Text, "Undo") {
			t.Fatal("no undo for a file that was not kept")
		}
	}
}
