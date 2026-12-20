package core

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/uikit"
)

func providerHarness(t *testing.T, nProviders, modelsEach int) *harness {
	t.Helper()
	h := newHarness(t)
	ps, err := providers.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.e.providers = ps
	for i := 0; i < nProviders; i++ {
		p, err := ps.AddProvider(fmt.Sprintf("Prov%02d", i), "https://example.test/v1", providers.ProtocolOpenAIChat, "key-123456789")
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < modelsEach; j++ {
			if _, err := ps.AddModel(p.ID, fmt.Sprintf("m-%d-%d", i, j), fmt.Sprintf("Model %02d-%02d", i, j), 128000); err != nil {
				t.Fatal(err)
			}
		}
	}
	return h
}

// cbByLabel finds the callback of the button whose label contains label.
func cbByLabel(t *testing.T, km channel.KeyboardMessage, label string) string {
	t.Helper()
	for _, b := range buttons(km) {
		if strings.Contains(b.Text, label) {
			return b.CallbackData
		}
	}
	t.Fatalf("no button %q in %+v", label, buttons(km))
	return ""
}

func TestProvidersPagerWrapsAndJumps(t *testing.T) {
	h := providerHarness(t, 34, 0) // 34 providers / 8 = 5 pages
	h.tap("ui:providers:0")
	km := h.ch.last()
	if !strings.Contains(km.Text, "page 1/5") {
		t.Fatalf("header:\n%s", km.Text)
	}
	// ◀ on the first page goes to the LAST page, ⏮ jumps 3 back (wrapping).
	if got := cbByLabel(t, km, "◀"); got != "ui:providers:4" {
		t.Errorf("prev on first page = %q", got)
	}
	if got := cbByLabel(t, km, "⏮"); got != "ui:providers:2" {
		t.Errorf("⏮ on first page = %q", got)
	}
	if got := cbByLabel(t, km, "⏭"); got != "ui:providers:3" {
		t.Errorf("⏭ on first page = %q", got)
	}
	h.tap(cbByLabel(t, km, "◀"))
	km = h.ch.last()
	if !strings.Contains(km.Text, "page 5/5") {
		t.Fatalf("expected last page:\n%s", km.Text)
	}
	// ▶ on the last page wraps to the first.
	if got := cbByLabel(t, km, "▶"); got != "ui:providers:0" {
		t.Errorf("next on last page = %q", got)
	}
	h.assertCallbackLimits()
}

func TestPageJumpPromptAndBackKeepsPage(t *testing.T) {
	h := providerHarness(t, 34, 0)
	h.tap("ui:providers:2")
	jump := cbByLabel(t, h.ch.last(), "3/5")
	if !strings.HasPrefix(jump, "ui:pj:2:5:providers:") {
		t.Fatalf("jump callback = %q", jump)
	}
	h.tap(jump)
	if w := h.e.ui.get(wizKey(h.msg())); w == nil || w.Kind != "page_jump" {
		t.Fatalf("wizard not started: %+v", w)
	}
	// invalid input keeps the prompt open
	m := h.msg()
	m.Text = "99"
	h.e.handleUICallback(h.ctx, m)
	if h.e.ui.get(wizKey(h.msg())) == nil {
		t.Fatal("invalid page must keep the prompt")
	}
	m.Text = "5"
	h.e.handleUICallback(h.ctx, m)
	if !strings.Contains(h.ch.last().Text, "page 5/5") {
		t.Fatalf("typed jump failed:\n%s", h.ch.last().Text)
	}
	if h.e.ui.get(wizKey(h.msg())) != nil {
		t.Fatal("wizard must be cleared after a valid jump")
	}
	// Back with no page restores the page that was showing.
	h.tap("ui:providers")
	if !strings.Contains(h.ch.last().Text, "page 5/5") {
		t.Fatalf("back lost the page:\n%s", h.ch.last().Text)
	}
}

func TestModelsFiltersSearchAndWrap(t *testing.T) {
	h := providerHarness(t, 3, 10) // 30 models → 4 pages
	h.tap("ui:models:0")
	km := h.ch.last()
	if !strings.Contains(km.Text, "30 models") || !strings.Contains(km.Text, "page 1/4") {
		t.Fatalf("header:\n%s", km.Text)
	}
	if got := cbByLabel(t, km, "◀"); got != "ui:models:3" {
		t.Errorf("prev wrap = %q", got)
	}
	// search through the prompt
	h.tap("ui:lq:models")
	m := h.msg()
	m.Text = "Model 01-0"
	h.e.handleUICallback(h.ctx, m)
	km = h.ch.last()
	if !strings.Contains(km.Text, "10 models of 30") {
		t.Fatalf("search result:\n%s", km.Text)
	}
	h.tap("ui:lqx:models")
	if !strings.Contains(h.ch.last().Text, "30 models") {
		t.Fatalf("clear failed:\n%s", h.ch.last().Text)
	}
	// capability filter: new models have no image generation
	h.tap("ui:mf:i")
	if !strings.Contains(h.ch.last().Text, "No model matches") {
		t.Fatalf("image-gen filter:\n%s", h.ch.last().Text)
	}
	h.tap("ui:lqx:models")
	// provider filter
	h.tap("ui:mpick:0")
	pick := cbByLabel(t, h.ch.last(), "1")
	h.tap(pick)
	if !strings.Contains(h.ch.last().Text, "10 models of 30") {
		t.Fatalf("provider filter:\n%s", h.ch.last().Text)
	}
	h.assertCallbackLimits()
}

func TestSkillsAndProjectsUseSharedPager(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 20; i++ {
		h.mkProject(fmt.Sprintf("proj %02d", i))
	}
	h.tap("ui:projects:0")
	km := h.ch.last()
	if !strings.Contains(km.Text, "page 1/3") {
		t.Fatalf("projects header:\n%s", km.Text)
	}
	if got := cbByLabel(t, km, "◀"); got != "ui:projects:2" {
		t.Errorf("prev wrap = %q", got)
	}
	h.tap("ui:psort")
	if !strings.Contains(h.ch.last().Text, "sorted: A–Z") {
		t.Errorf("sort:\n%s", h.ch.last().Text)
	}
}

func TestMonoAppliedToChromeNotData(t *testing.T) {
	uikit.SetMono(true)
	defer uikit.SetMono(false)
	h := providerHarness(t, 1, 1)
	h.tap("ui:providers:0")
	km := h.ch.last()
	if !strings.Contains(km.Text, "𝙰𝙸 𝙿𝚛𝚘𝚟𝚒𝚍𝚎𝚛𝚜") {
		t.Errorf("title not monospace:\n%s", km.Text)
	}
	if !strings.Contains(km.Text, "Prov00") {
		t.Errorf("provider name must stay plain:\n%s", km.Text)
	}
	for _, b := range buttons(km) {
		if strings.ContainsAny(b.CallbackData, "𝙰𝚊𝟶") {
			t.Errorf("callback data must never be converted: %q", b.CallbackData)
		}
	}
	if strings.ContainsAny(km.Text, "\uE000\uE001") {
		t.Error("sentinels leaked into the message")
	}
}
