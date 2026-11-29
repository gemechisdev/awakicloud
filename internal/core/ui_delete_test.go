package core

import (
	"os"
	"strings"
	"testing"
)

func TestDeleteChatFlow(t *testing.T) {
	h := newHarness(t)
	h.say("keep me")
	keep := h.active().ID
	h.tap("ui:nc:-") // closes the first chat, starts a new one
	h.say("delete me")
	doomed := h.active().ID

	h.tap("ui:cm:" + chatRef(doomed))
	if !hasCallback(h.ch.last(), "ui:cdel:") {
		t.Fatalf("chat card has no delete button: %+v", buttons(h.ch.last()))
	}

	h.tap("ui:cdel:" + chatRef(doomed))
	km := h.ch.last()
	if !strings.Contains(km.Text, "Delete this chat") || !hasCallback(km, "ui:cdely:") || !hasCallback(km, "ui:cm:") {
		t.Fatalf("confirm screen wrong: %q %+v", km.Text, buttons(km))
	}
	// nothing is deleted just by asking
	if _, err := h.e.chats.Get(doomed); err != nil {
		t.Fatalf("chat deleted before confirmation: %v", err)
	}

	h.tap(callbackFor(t, km, "ui:cdely:"))
	if _, err := h.e.chats.Get(doomed); err == nil {
		t.Fatal("chat still exists after confirmed delete")
	}
	if _, err := h.e.chats.Get(keep); err != nil {
		t.Fatalf("unrelated chat was affected: %v", err)
	}
	if id := h.e.chats.ActiveID(); id == "" || id == doomed {
		t.Fatalf("active chat not replaced: %q", id)
	}
	if !strings.Contains(h.ch.last().Text, "Chat deleted") {
		t.Fatalf("result text: %q", h.ch.last().Text)
	}

	// a stale confirm button must not blow up
	h.tap("ui:cdely:" + chatRef(doomed))
	if !strings.Contains(h.ch.last().Text, "already gone") {
		t.Fatalf("stale delete: %q", h.ch.last().Text)
	}
	h.assertCallbackLimits()
}

func TestDeleteProjectKeepsChats(t *testing.T) {
	h := newHarness(t)
	api := h.mkProject("API v2")
	h.tap("ui:nc:" + api)
	h.say("work in project")
	chatID := h.active().ID

	h.tap("ui:pd:" + api)
	if !hasCallback(h.ch.last(), "ui:pdel:") {
		t.Fatalf("project detail has no delete button: %+v", buttons(h.ch.last()))
	}
	h.tap("ui:pdel:" + api)
	km := h.ch.last()
	if !hasCallback(km, "ui:pdelk:") || !hasCallback(km, "ui:pdela:") || !hasCallback(km, "ui:pd:") {
		t.Fatalf("confirm needs keep / delete-all / cancel: %+v", buttons(km))
	}
	if _, err := os.Stat(h.e.projects.ProjectDir(api)); err != nil {
		t.Fatalf("project removed before confirmation: %v", err)
	}

	h.tap("ui:pdelk:" + api)
	if _, err := os.Stat(h.e.projects.ProjectDir(api)); !os.IsNotExist(err) {
		t.Fatalf("project dir still there: %v", err)
	}
	if _, ok := h.e.lookupProject(h.ctx, api); ok {
		t.Fatal("project still listed")
	}
	ch, err := h.e.chats.Get(chatID)
	if err != nil {
		t.Fatalf("chat should survive: %v", err)
	}
	if ch.ProjectSlug != "" || ch.Mode != "chat" {
		t.Fatalf("chat not moved to General: %+v", ch)
	}
	h.assertCallbackLimits()
}

func TestDeleteProjectWithChats(t *testing.T) {
	h := newHarness(t)
	api := h.mkProject("API v2")
	h.tap("ui:nc:" + api)
	h.say("first")
	first := h.active().ID
	h.tap("ui:nc:" + api)
	h.say("second")
	second := h.active().ID
	h.tap("ui:nc:-")
	h.say("unrelated")
	other := h.active().ID

	h.tap("ui:pdel:" + api)
	if txt := h.ch.last().Text; !strings.Contains(txt, "2 chats") {
		t.Fatalf("confirm should mention the 2 chats: %q", txt)
	}
	h.tap("ui:pdela:" + api)

	for _, id := range []string{first, second} {
		if _, err := h.e.chats.Get(id); err == nil {
			t.Errorf("project chat %s should be deleted", id)
		}
	}
	if _, err := h.e.chats.Get(other); err != nil {
		t.Errorf("unrelated chat must survive: %v", err)
	}
	if _, ok := h.e.lookupProject(h.ctx, api); ok {
		t.Error("project still listed")
	}
}

func TestDeleteMemoryFileFromUI(t *testing.T) {
	h := newHarness(t)
	if err := h.st.WriteMemory("notes.md", "remember this"); err != nil {
		t.Fatal(err)
	}
	h.tap("ui:mem:notes.md")
	if !hasCallback(h.ch.last(), "ui:memdel:notes.md") {
		t.Fatalf("memory view has no delete button: %+v", buttons(h.ch.last()))
	}
	h.tap("ui:memdel:notes.md")
	km := h.ch.last()
	if !hasCallback(km, "ui:memrm:notes.md") || !hasCallback(km, "ui:mem:notes.md") {
		t.Fatalf("confirm buttons: %+v", buttons(km))
	}
	if _, err := h.st.ReadMemory("notes.md"); err != nil {
		t.Fatalf("deleted before confirmation: %v", err)
	}
	h.tap("ui:memrm:notes.md")
	if _, err := h.st.ReadMemory("notes.md"); err == nil {
		t.Fatal("memory file still exists")
	}
	if !strings.Contains(h.ch.last().Text, "Deleted memory file") {
		t.Fatalf("result: %q", h.ch.last().Text)
	}
}
