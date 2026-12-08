package core

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/exim"
)

func TestChatExport(t *testing.T) {
	h := newHarness(t)
	ch := h.say("ሰላም, build me a bot")
	ch.AppendMessage(domain.Turn{Role: "assistant", Content: []domain.ContentBlock{
		domain.TextBlock("On it."), domain.ToolUseBlock("1", "bash", []byte(`{"command":"ls"}`)),
	}})
	ch.AppendMessage(domain.Turn{Role: "user", Content: []domain.ContentBlock{domain.ToolResultBlock("1", "TOKEN=abc ```x```", false)}})

	plain := string(exim.Transcript(ch, nil, false))
	if !strings.Contains(plain, "build me a bot") || !strings.Contains(plain, "On it.") || strings.Contains(plain, "TOKEN=abc") {
		t.Fatalf("plain transcript:\n%s", plain)
	}
	full := string(exim.Transcript(ch, nil, true))
	if !strings.Contains(full, "````\nTOKEN=abc") || strings.Count(full, "## You") != 1 {
		t.Fatalf("full transcript:\n%s", full)
	}

	h.cmd("export_chat", "")
	for _, f := range []string{"md", "full", "zip"} {
		h.tap(cb("cxr", chatRef(ch.ID), f))
	}
	if len(h.rep.files) != 3 || filepath.Ext(h.rep.files[2]) != ".zip" {
		t.Fatalf("files sent: %v, texts: %v", h.rep.files, h.rep.texts)
	}

	// The ZIP round-trips with its messages.
	data, _, err := exim.Export(h.e.eximSource(), exim.Selection{Categories: []string{exim.CatChats}})
	if err != nil {
		t.Fatal(err)
	}
	other := newHarness(t)
	if _, err := exim.Import(data, other.e.eximTarget(), exim.Selection{Categories: []string{exim.CatChats}}); err != nil {
		t.Fatal(err)
	}
	got, err := other.e.chats.Get(ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.LoadMessages(); err != nil || len(got.Messages()) != 3 {
		t.Fatalf("imported %d messages, err %v", len(got.Messages()), err)
	}
}
