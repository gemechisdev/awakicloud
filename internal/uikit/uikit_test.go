package uikit

import (
	"strings"
	"testing"
)

func TestMonoMapping(t *testing.T) {
	if got := Mono("Aa0Zz9"); got != "𝙰𝚊𝟶𝚉𝚣𝟿" {
		t.Fatalf("got %q", got)
	}
	for _, c := range []struct {
		in   rune
		want rune
	}{{'A', 0x1D670}, {'Z', 0x1D689}, {'a', 0x1D68A}, {'z', 0x1D6A3}, {'0', 0x1D7F6}, {'9', 0x1D7FF}} {
		if r := []rune(Mono(string(c.in)))[0]; r != c.want {
			t.Errorf("%c -> %U want %U", c.in, r, c.want)
		}
	}
	if Mono("ሰላም — ok!") != "ሰላም — 𝚘𝚔!" {
		t.Errorf("non-latin must pass through: %q", Mono("ሰላም — ok!"))
	}
}

func TestApplyProtects(t *testing.T) {
	SetMono(true)
	defer SetMono(true)
	cases := map[string]string{
		"Providers":                             "𝙿𝚛𝚘𝚟𝚒𝚍𝚎𝚛𝚜",
		"Open `ui:home` now":                    "𝙾𝚙𝚎𝚗 `ui:home` 𝚗𝚘𝚠",
		"see https://x.io/a1 ok":                "𝚜𝚎𝚎 https://x.io/a1 𝚘𝚔",
		"use /mode now":                         "𝚞𝚜𝚎 /mode 𝚗𝚘𝚠",
		"[link](https://a.b/c) text":            "[𝚕𝚒𝚗𝚔](https://a.b/c) 𝚝𝚎𝚡𝚝",
		"<b>bold</b> tag":                       "<b>𝚋𝚘𝚕𝚍</b> 𝚝𝚊𝚐",
		"page 3/9":                              "𝚙𝚊𝚐𝚎 𝟹/𝟿",
		Keep("gpt-4o") + " via " + Keep("Z.AI"): "gpt-4o 𝚟𝚒𝚊 Z.AI",
	}
	for in, want := range cases {
		if got := Apply(in); got != want {
			t.Errorf("Apply(%q) = %q want %q", in, got, want)
		}
	}
}

func TestApplyOffStillStripsSentinels(t *testing.T) {
	SetMono(false)
	defer SetMono(true)
	if got := Apply("a " + Keep("b") + " c"); got != "a b c" {
		t.Fatalf("got %q", got)
	}
	if strings.ContainsAny(Apply(Keep("x")), "\uE000\uE001") {
		t.Fatal("sentinels leaked")
	}
}

func TestStepWraps(t *testing.T) {
	cases := []struct{ page, d, pages, want int }{
		{0, -1, 5, 4}, {4, 1, 5, 0}, {1, -3, 5, 3}, {3, 3, 5, 1}, {0, -3, 16, 13}, {15, 3, 16, 2}, {0, 1, 1, 0}, {0, -1, 2, 1},
	}
	for _, c := range cases {
		if got := Step(c.page, c.d, c.pages); got != c.want {
			t.Errorf("Step(%d,%d,%d)=%d want %d", c.page, c.d, c.pages, got, c.want)
		}
	}
}

func TestBoundsAndClamp(t *testing.T) {
	if s, e, p, pg := Bounds(13, 6, 99); s != 12 || e != 13 || p != 3 || pg != 2 {
		t.Errorf("%d %d %d %d", s, e, p, pg)
	}
	if s, e, p, pg := Bounds(0, 6, 3); s != 0 || e != 0 || p != 1 || pg != 0 {
		t.Errorf("empty: %d %d %d %d", s, e, p, pg)
	}
	if Pages(12, 6) != 2 || Pages(13, 6) != 3 {
		t.Error("Pages")
	}
}

func TestNavRow(t *testing.T) {
	if Nav(0, 1) != nil {
		t.Fatal("single page must have no pager")
	}
	short := Nav(0, 3) // no double arrows
	if len(short) != 3 || short[0].Page != 2 || short[2].Page != 1 {
		t.Fatalf("short pager must wrap: %+v", short)
	}
	long := Nav(0, 16)
	if len(long) != 5 || long[0].Label != "⏮" || long[0].Page != 13 || long[1].Page != 15 || long[3].Page != 1 || long[4].Page != 3 {
		t.Fatalf("long pager: %+v", long)
	}
	last := Nav(15, 16)
	if last[3].Page != 0 || last[4].Page != 2 {
		t.Fatalf("last page must wrap forward: %+v", last)
	}
}

func TestWindow(t *testing.T) {
	var labels []string
	for _, c := range Window(5, 16) {
		labels = append(labels, c.Label)
	}
	if got := strings.Join(labels, " "); got != "1 … 5 ⟦6⟧ 7 … 16" {
		t.Fatalf("got %q", got)
	}
	if Window(0, 4) != nil {
		t.Fatal("no window under 5 pages")
	}
	labels = nil
	for _, c := range Window(0, 5) {
		labels = append(labels, c.Label)
	}
	if got := strings.Join(labels, " "); got != "⟦1⟧ 2 … 5" {
		t.Fatalf("got %q", got)
	}
}

func TestRouteRoundTrip(t *testing.T) {
	r := Route("chats:p=my-proj:{}")
	if r.Data(7) != "ui:chats:p=my-proj:7" {
		t.Fatal(r.Data(7))
	}
	cur, pages, got, ok := ParseJump(r.JumpData(2, 9))
	if !ok || cur != 2 || pages != 9 || got != r {
		t.Fatalf("%v %v %v %v", cur, pages, got, ok)
	}
	if _, _, _, ok := ParseJump("ui:pj:1:2:nope"); ok {
		t.Fatal("route without placeholder must be rejected")
	}
}
