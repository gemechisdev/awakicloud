package filemgr

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	zw.Close()
	return buf.Bytes()
}

// ------------------------------------------------------------------ move

func TestMoveFileIntoFolderAndNewPath(t *testing.T) {
	m, root := newTree(t)
	id := fileID(t, m, root, "go.mod")
	rel, err := m.Move(id, "src")
	if err != nil || rel != "src/go.mod" {
		t.Fatalf("%q %v", rel, err)
	}
	if _, err := os.Stat(filepath.Join(root, "src", "go.mod")); err != nil {
		t.Fatal("not moved")
	}
	if p, err := m.Resolve(id); err != nil || filepath.Base(p) != "go.mod" || filepath.Base(filepath.Dir(p)) != "src" {
		t.Fatalf("id must follow: %q %v", p, err)
	}
	// new nested path with a new name; folders created
	rel, err = m.Move(id, "archive/2024/module.txt")
	if err != nil || rel != "archive/2024/module.txt" {
		t.Fatalf("%q %v", rel, err)
	}
	// trailing slash = into (even if missing)
	id2 := fileID(t, m, root, "README.md")
	if rel, err := m.Move(id2, "docs/"); err != nil || rel != "docs/README.md" {
		t.Fatalf("%q %v", rel, err)
	}
}

func TestMoveFolderAndGuards(t *testing.T) {
	m, root := newTree(t)
	src := fileID(t, m, root, "src")
	if _, err := m.Move(src, "src/deep"); err == nil || !strings.Contains(err.Error(), "inside itself") {
		t.Fatalf("into itself: %v", err)
	}
	if _, err := m.Move(src, "lib"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "lib", "deep", "b.txt")); err != nil {
		t.Fatal("folder contents must move")
	}
	id := fileID(t, m, root, "main.go")
	for _, bad := range []string{"", "../x", "../../etc/passwd", "go.mod", "a/../../x", "/etc/passwd", "x\x00y"} {
		if _, err := m.Move(id, bad); err == nil {
			t.Errorf("Move(%q) should fail", bad)
		}
	}
	if _, err := m.Move(0, "x"); err == nil {
		t.Fatal("root cannot move")
	}
	if _, err := os.Stat(filepath.Join(root, "main.go")); err != nil {
		t.Fatal("failed moves must leave the file alone")
	}
	// escaping symlink as destination folder
	out := t.TempDir()
	if os.Symlink(out, filepath.Join(root, "ln")) == nil {
		if _, err := m.Move(id, "ln"); err == nil {
			t.Fatal("must not move through an escaping symlink")
		}
		if _, err := os.Stat(filepath.Join(out, "main.go")); err == nil {
			t.Fatal("file escaped")
		}
	}
}

// ------------------------------------------------------------------ copy

func TestCopyFileAndFolderWithUndo(t *testing.T) {
	m, root := newTree(t)
	id := fileID(t, m, root, "main.go")
	newID, rel, seq, err := m.Copy(id, "src")
	if err != nil || rel != "src/main.go" || seq == 0 {
		t.Fatalf("%q %d %v", rel, seq, err)
	}
	if read(t, root, "src/main.go") != read(t, root, "main.go") {
		t.Fatal("content differs")
	}
	if p, _ := m.Resolve(newID); filepath.Base(p) != "main.go" {
		t.Fatal("new id wrong")
	}
	if _, err := m.Undo(seq); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "src", "main.go")); !os.IsNotExist(err) {
		t.Fatal("undo should remove the copy")
	}
	// folder copy skips .git and symlinks
	write(t, root, "src/.git/x", "g")
	src := fileID(t, m, root, "src")
	_, rel, _, err = m.Copy(src, "backup/src2")
	if err != nil || rel != "backup/src2" {
		t.Fatalf("%q %v", rel, err)
	}
	if read(t, root, "backup/src2/deep/b.txt") != "bee\n" {
		t.Fatal("nested file missing")
	}
	if _, err := os.Stat(filepath.Join(root, "backup", "src2", ".git")); err == nil {
		t.Fatal(".git must not be copied")
	}
	// never overwrites
	if _, _, _, err := m.Copy(id, "go.mod"); err == nil {
		t.Fatal("overwrite must fail")
	}
	if _, _, _, err := m.Copy(src, "src/inner"); err == nil {
		t.Fatal("folder into itself must fail")
	}
}

func TestDuplicateNaming(t *testing.T) {
	m, root := newTree(t)
	id := fileID(t, m, root, "main.go")
	var names []string
	for i := 0; i < 3; i++ {
		_, rel, _, err := m.Duplicate(id)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, rel)
	}
	if strings.Join(names, ",") != "main copy.go,main copy 2.go,main copy 3.go" {
		t.Fatalf("names = %v", names)
	}
	src := fileID(t, m, root, "src")
	if _, rel, _, err := m.Duplicate(src); err != nil || rel != "src copy" {
		t.Fatalf("folder dup: %q %v", rel, err)
	}
	if _, _, _, err := m.Duplicate(0); err == nil {
		t.Fatal("root dup must fail")
	}
}

// ------------------------------------------------------------------ unzip

func TestUnzipExtractsAndUndoes(t *testing.T) {
	m, root := newTree(t)
	data := makeZip(t, map[string]string{"proj/a.txt": "A", "proj/sub/b.txt": "B", "top.txt": "T"})
	n, seq, err := m.Unzip(0, data)
	if err != nil || n != 3 || seq == 0 {
		t.Fatalf("%d %d %v", n, seq, err)
	}
	if read(t, root, "proj/sub/b.txt") != "B" || read(t, root, "top.txt") != "T" {
		t.Fatal("content wrong")
	}
	if _, err := m.Undo(seq); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "top.txt")); !os.IsNotExist(err) {
		t.Fatal("undo should delete extracted files")
	}
}

func TestUnzipSecurity(t *testing.T) {
	m, root := newTree(t)
	outside := filepath.Join(filepath.Dir(root), "slip.txt")
	for _, name := range []string{"../slip.txt", "a/../../slip.txt", "/abs/slip.txt"} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		w.Write([]byte("x"))
		zw.Close()
		if _, _, err := m.Unzip(0, buf.Bytes()); err == nil {
			t.Errorf("%q must be rejected", name)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("zip-slip wrote outside the workspace")
	}
	// conflicts: nothing is extracted, nothing overwritten
	orig := read(t, root, "main.go")
	data := makeZip(t, map[string]string{"new.txt": "n", "main.go": "overwritten"})
	_, _, err := m.Unzip(0, data)
	if err == nil || !strings.Contains(err.Error(), "overwrite") {
		t.Fatalf("err = %v", err)
	}
	if read(t, root, "main.go") != orig {
		t.Fatal("existing file overwritten")
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); err == nil {
		t.Fatal("partial extraction")
	}
	if _, _, err := m.Unzip(0, []byte("not a zip")); err == nil {
		t.Fatal("garbage must fail")
	}
	if _, _, err := m.Unzip(0, makeZip(t, map[string]string{".git/x": "1"})); err == nil {
		t.Fatal("zip with only skipped entries must fail")
	}
}

func TestUnzipBombAndEntryLimits(t *testing.T) {
	m, _ := newTree(t)
	files := map[string]string{}
	for i := 0; i < MaxZipEntries+1; i++ {
		files[fmt.Sprintf("f%d.txt", i)] = "x"
	}
	if _, _, err := m.Unzip(0, makeZip(t, files)); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Fatalf("entry cap: %v", err)
	}
	// highly compressible 25 MB file: over the per-file limit when inflated
	big := strings.Repeat("a", MaxUploadBytes+1)
	if _, _, err := m.Unzip(0, makeZip(t, map[string]string{"big.txt": big})); err == nil {
		t.Fatal("oversized entry must fail")
	}
}

// ------------------------------------------------------------ sort/filter

func TestSortAndHideDotfiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a_small.txt", "x")
	write(t, root, "b_big.txt", strings.Repeat("x", 5000))
	write(t, root, "c_mid.txt", strings.Repeat("x", 500))
	write(t, root, ".dot", "d")
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(root, "b_big.txt"), old, old)
	m := New()
	m.SetRoot(root)
	order := func(s Screen) string {
		var out []string
		for _, r := range s.Rows {
			for _, b := range r {
				if strings.HasPrefix(b.Text, "📄") {
					out = append(out, strings.TrimPrefix(b.Text, "📄 "))
				}
			}
		}
		return strings.Join(out, ",")
	}
	if got := order(m.Dir(0, 0, rw)); got != ".dot,a_small.txt,b_big.txt,c_mid.txt" {
		t.Fatalf("name order: %s", got)
	}
	s := m.Handle(Action{Kind: KindSort, ID: 0}, rw).Screen
	if got := order(s); got != "b_big.txt,c_mid.txt,.dot,a_small.txt" || !strings.Contains(s.Text, "sorted by size") {
		t.Fatalf("size order: %s\n%s", got, s.Text)
	}
	s = m.Handle(Action{Kind: KindSort, ID: 0}, rw).Screen
	if got := order(s); !strings.HasSuffix(got, "b_big.txt") || !strings.Contains(s.Text, "sorted by time") {
		t.Fatalf("time order (oldest last): %s", got)
	}
	m.Handle(Action{Kind: KindSort, ID: 0}, rw) // back to name
	s = m.Handle(Action{Kind: KindHidden, ID: 0}, rw).Screen
	if strings.Contains(order(s), ".dot") || !strings.Contains(s.Text, "dotfiles hidden") {
		t.Fatalf("hidden: %s", order(s))
	}
	findBtn(t, s, "Dotfiles: hidden")
	findBtn(t, s, "Sort: name")
}

// ---------------------------------------------------------- jump to line

func TestOpenPathWithLineJump(t *testing.T) {
	m, root := newTree(t)
	var sb strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&sb, "line%02d\n", i)
	}
	write(t, root, "j.txt", sb.String())
	s := m.Open("j.txt:20", rw).Screen
	if !strings.Contains(s.Text, "17│ line17") || strings.Contains(s.Text, "16│") {
		t.Fatalf("jump:\n%s", firstLines(s.Text, 6))
	}
	if s := m.Open("j.txt:1", rw).Screen; !strings.Contains(s.Text, "1│ line01") {
		t.Fatal("jump to line 1")
	}
	if s := m.Open("nope.txt:5", rw).Screen; !strings.Contains(s.Text, "⚠️") {
		t.Fatal("missing file must warn")
	}
	if s := m.Open("src:3", rw).Screen; !strings.Contains(s.Text, "⚠️") {
		t.Fatal("folder with :N is not a jump")
	}
}

// -------------------------------------------------------------- prompts

func TestMoveCopyDupUnzipFlowsAndPlanMode(t *testing.T) {
	m, root := newTree(t)
	id := fileID(t, m, root, "main.go")

	mp := m.Handle(Action{Kind: KindMove, ID: id}, rw)
	if mp.Prompt == nil || mp.Prompt.Kind != WizardMove {
		t.Fatalf("move prompt: %+v", mp)
	}
	if r := m.Submit(WizardMove, id, "go.mod", rw); !r.Retry || !strings.Contains(r.Screen.Text, "already exists") {
		t.Fatalf("collision should retry:\n%s", r.Screen.Text)
	}
	ok := m.Submit(WizardMove, id, "src", rw)
	if !strings.Contains(ok.Screen.Text, "Moved to `src/main.go`") {
		t.Fatalf("moved:\n%s", ok.Screen.Text)
	}
	cp := m.Handle(Action{Kind: KindCopyTo, ID: id}, rw)
	if cp.Prompt == nil || cp.Prompt.Kind != WizardCopyTo {
		t.Fatal("copy prompt")
	}
	done := m.Submit(WizardCopyTo, id, "docs/", rw)
	if !strings.Contains(done.Screen.Text, "Copied to `docs/main.go`") {
		t.Fatalf("copied:\n%s", done.Screen.Text)
	}
	findBtn(t, done.Screen, "↩ Undo")
	dup := m.Handle(Action{Kind: KindDup, ID: id}, rw)
	if !strings.Contains(dup.Screen.Text, "Duplicated as `src/main copy.go`") {
		t.Fatalf("dup:\n%s", dup.Screen.Text)
	}
	if up := m.Handle(Action{Kind: KindUnzip, ID: 0}, rw); up.Prompt == nil || up.Prompt.Kind != WizardUnzip {
		t.Fatal("unzip prompt")
	}
	ur := m.SubmitUnzip(0, makeZip(t, map[string]string{"z/1.txt": "1"}), rw)
	if !strings.Contains(ur.Screen.Text, "Extracted 1 file(s)") {
		t.Fatalf("unzip:\n%s", ur.Screen.Text)
	}
	bad := m.SubmitUnzip(0, []byte("nope"), rw)
	if !bad.Retry || !strings.Contains(bad.Screen.Text, "not a valid ZIP") {
		t.Fatalf("bad zip:\n%s", bad.Screen.Text)
	}

	// plan mode: hidden + refused
	plan := Options{}
	f := m.Open("go.mod", plan).Screen
	d := m.Dir(0, 0, plan)
	for _, s := range []Screen{f, d} {
		for _, b := range allButtons(s) {
			for _, hid := range []string{"Duplicate", "Copy to", "Move to", "Unzip"} {
				if strings.Contains(b.Text, hid) {
					t.Fatalf("plan mode must hide %q", b.Text)
				}
			}
		}
	}
	gid := fileID(t, m, root, "go.mod")
	for _, k := range []string{KindMove, KindCopyTo, KindUnzip, KindDup} {
		r := m.Handle(Action{Kind: k, ID: gid}, plan)
		if r.Prompt != nil || !strings.Contains(r.Screen.Text, "disabled in plan mode") {
			t.Fatalf("%s: %s", k, r.Screen.Text)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal("go.mod must be untouched")
	}
}

func TestSubfolderScreenHasFileOpsButtons(t *testing.T) {
	m, root := newTree(t)
	d := m.Dir(fileID(t, m, root, "src"), 0, rw)
	for _, l := range []string{"📑 Duplicate", "📋 Copy to…", "🚚 Move to…", "🗜 Unzip here"} {
		findBtn(t, d, l)
	}
	rootScreen := m.Dir(0, 0, rw)
	for _, b := range allButtons(rootScreen) {
		if strings.Contains(b.Text, "Move to") {
			t.Fatal("root folder must not offer Move")
		}
	}
	for _, d := range []string{"files:dup:1", "files:cpto:1", "files:mv:1", "files:unzip:1", "files:sort:0", "files:hid:0"} {
		if _, err := ParseCallback(d); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
}
