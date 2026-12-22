package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/providers"
)

func TestModelListShowsHealth(t *testing.T) {
	h := newHarness(t)
	ps, err := providers.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.e.providers = ps
	p, err := ps.AddProvider("P", "https://example.invalid/v1", providers.ProtocolOpenAIChat, "k")
	if err != nil {
		t.Fatal(err)
	}
	good, err := ps.AddModel(p.ID, "good", "Good", 0)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := ps.AddModel(p.ID, "bad", "Bad", 0)
	if err != nil {
		t.Fatal(err)
	}
	ps.RecordHealth(good.ID, good.ModelID, nil)
	ps.RecordHealth(bad.ID, bad.ModelID, errors.New("status 429: slow down"))

	h.tap("ui:models:0")
	if text := h.ch.last().Text; !strings.Contains(text, "🟢") || !strings.Contains(text, "429") {
		t.Fatal(text)
	}
	h.tap("ui:mf:h") // working only
	text := h.ch.last().Text
	if strings.Contains(text, "429") || !strings.Contains(text, "1 model") {
		t.Fatal(text)
	}
	h.assertCallbackLimits()
}
