package rich

import (
	"strings"
	"testing"
)

func TestEscapeHTML(t *testing.T) {
	in := "a <b> & \"c\" 'd'"
	out := EscapeHTML(in)
	if strings.Contains(out, "<") || strings.Contains(out, ">") {
		t.Fatalf("unescaped brackets: %q", out)
	}
	if !strings.Contains(out, "&amp;") {
		t.Fatalf("expected &amp; in %q", out)
	}
}

func TestInlineMDEscapesThenFormats(t *testing.T) {
	in := "say **hello** <script> and `code`"
	out := inlineMDToHTML(in)
	if strings.Contains(out, "<script>") {
		t.Fatalf("script not escaped: %q", out)
	}
	if !strings.Contains(out, "<b>hello</b>") {
		t.Fatalf("bold missing: %q", out)
	}
	if !strings.Contains(out, "<code>code</code>") {
		t.Fatalf("code missing: %q", out)
	}
}

func TestMarkdownToRichHTML_HeadingsAndList(t *testing.T) {
	md := "# Title\n\n- item one\n- item two\n\nPlain **bold**."
	html := MarkdownToRichHTML(md)
	if !strings.Contains(html, "<h1>Title</h1>") {
		t.Fatalf("heading missing: %q", html)
	}
	if !strings.Contains(html, "<li>") {
		t.Fatalf("list missing: %q", html)
	}
	if !strings.Contains(html, "<b>bold</b>") {
		t.Fatalf("bold missing: %q", html)
	}
}

func TestMarkdownToRichHTML_SoftLinesAsParagraphs(t *testing.T) {
	md := "Commands:\n\n/start — main\n/help — list"
	html := MarkdownToRichHTML(md)
	if strings.Count(html, "<p>") < 2 {
		t.Fatalf("expected multiple paragraphs: %q", html)
	}
}

func TestScreenButtonsGroupsAndDropsFillers(t *testing.T) {
	rows := [][]map[string]string{
		{
			{"type": "callback_data", "style": "primary", "data": "files:d:1", "label": "📁 docs"},
			{"type": "callback_data", "style": "primary", "data": "files:f:2", "label": "📄 a.go"},
		},
		{
			{"type": "callback_data", "style": "primary", "data": "files:f:3", "label": "📄 odd"},
			{"type": "callback_data", "style": "primary", "data": "ui:noop", "label": "\u2800"}, // filler
		},
		{{"type": "callback_data", "style": "primary", "data": "ui:noop", "label": "\u2800"}}, // only filler
		{{"type": "callback_data", "style": "primary", "data": "ui:noop", "label": "1/3"}},    // real pager label
		{{"type": "callback_data", "style": "primary", "data": "ui:home", "label": "⬅ Home"}},
	}
	titles := map[int]string{0: "Open", 2: "Browse", 4: "Go <to>"}
	out := ScreenButtons(rows, titles, "center")

	if strings.Contains(out, "\u2800") {
		t.Fatalf("filler button leaked into output:\n%s", out)
	}
	if got := strings.Count(out, "<tg-button-row"); got != 4 {
		t.Fatalf("want 4 rows (the filler-only row is skipped), got %d:\n%s", got, out)
	}
	if !strings.Contains(out, "<hr/>\n<p><b>Open</b></p>\n<tg-button-row") {
		t.Fatalf("Open heading must precede its row:\n%s", out)
	}
	// "Browse" headed the skipped filler-only row, so it moves to the next drawn row.
	i := strings.Index(out, "<b>Browse</b>")
	j := strings.Index(out, "1/3")
	if i < 0 || j < i {
		t.Fatalf("Browse heading must land just before the pager row:\n%s", out)
	}
	if !strings.Contains(out, "<b>Go &lt;to&gt;</b>") {
		t.Fatalf("titles must be HTML-escaped:\n%s", out)
	}
	if strings.Count(out, "<hr/>") != 3 {
		t.Fatalf("want one divider per heading:\n%s", out)
	}
}

func TestScreenButtonsWithoutTitlesMatchesPlainRows(t *testing.T) {
	row := []map[string]string{{"type": "url", "style": "primary", "url": "https://t.me", "label": "Go"}}
	if got, want := ScreenButtons([][]map[string]string{row}, nil, ""), ButtonRow(row, "center")+"\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if ScreenButtons(nil, map[int]string{0: "X"}, "") != "" {
		t.Fatal("no rows must render nothing, not a dangling heading")
	}
}

func TestIsBlankButton(t *testing.T) {
	if !IsBlankButton(map[string]string{"data": "ui:noop", "label": " \u2800 "}) {
		t.Fatal("blank no-op is a filler")
	}
	for _, b := range []map[string]string{
		{"data": "ui:noop", "label": "2/5"},
		{"data": "files:d:1", "label": "\u2800"},
		{"type": "copy_text", "text": "x", "label": ""},
	} {
		if IsBlankButton(b) {
			t.Fatalf("must keep %v", b)
		}
	}
}

func TestAutoNavTitles(t *testing.T) {
	item := []map[string]string{{"data": "x:1", "label": "📄 a"}}
	home := []map[string]string{{"data": "ui:home", "label": "⬅ Home"}}
	nav := []map[string]string{{"data": "d", "label": "🏠 Root"}, {"data": "ui:home", "label": "⬅ Home"}}
	mixed := []map[string]string{{"data": "d", "label": "🔄 Refresh"}, {"data": "ui:home", "label": "⬅ Home"}}

	if got := AutoNavTitles([][]map[string]string{item, item, nav}); got[2] != "Go to" || len(got) != 1 {
		t.Fatalf("trailing nav row must be titled: %v", got)
	}
	if got := AutoNavTitles([][]map[string]string{item, home, nav}); got[1] != "Go to" || len(got) != 1 {
		t.Fatalf("a run of nav rows gets one title at its start: %v", got)
	}
	for name, rows := range map[string][][]map[string]string{
		"only a nav row": {home},
		"no nav footer":  {item, item},
		"mixed last row": {item, mixed},
		"empty":          nil,
	} {
		if got := AutoNavTitles(rows); got != nil {
			t.Fatalf("%s: want no titles, got %v", name, got)
		}
	}
}
