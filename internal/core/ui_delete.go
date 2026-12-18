package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/core/chat"
	"github.com/gemechischala/awaki/internal/store"
)

// ---------------------------------------------------------------------------
// Delete chat
// ---------------------------------------------------------------------------

// uiConfirmDeleteChat asks before permanently deleting one chat.
func (e *Engine) uiConfirmDeleteChat(ctx context.Context, msg channel.Message, ref string) {
	info, err := e.resolveChatRef(ref)
	if err != nil {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "That chat is no longer available.",
			Rows: [][]channel.Button{{{Text: "📜 Chats", CallbackData: cb("chats")}}},
		})
		return
	}
	isCur := info.ID == e.chats.ActiveID()
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ **Delete this chat?**\n\n💬 %s", mdSafe(truncRunes(chatTitle(info, isCur), 80)))
	if info.UserTurns > 0 {
		b.WriteString(" · " + plural(info.UserTurns, "msg", "msgs"))
	}
	b.WriteString("\n\nThe conversation is removed permanently. This cannot be undone.")
	if info.ProjectSlug != "" {
		b.WriteString(" The project's files are not affected.")
	}
	if isCur {
		b.WriteString("\n\nThis is your current chat — a fresh one will be started.")
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: b.String(),
		Rows: [][]channel.Button{{
			{Text: "🗑 Yes, delete", CallbackData: cb("cdely", chatRef(info.ID))},
			{Text: "↩ Cancel", CallbackData: cb("cm", chatRef(info.ID))},
		}},
	})
}

// deleteChat permanently removes one chat.
func (e *Engine) deleteChat(ctx context.Context, msg channel.Message, ref string) {
	info, err := e.resolveChatRef(ref)
	if err != nil {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "That chat is already gone.",
			Rows: [][]channel.Button{{{Text: "📜 Chats", CallbackData: cb("chats")}, {Text: "🏠 Home", CallbackData: cb("home")}}},
		})
		return
	}
	isCur := info.ID == e.chats.ActiveID()
	if isCur && e.refuseIfBusy(ctx, msg) {
		return
	}
	e.navMu.Lock()
	defer e.navMu.Unlock()
	e.ui.clear(wizKey(msg))

	if _, err := e.chats.Delete(info.ID); err != nil {
		_ = msg.Reply.SendText(ctx, "Delete failed: "+err.Error())
		if isCur {
			e.rebindActiveWorkspace(ctx)
		}
		return
	}
	e.forgetChat(info.ID)
	if isCur {
		e.rebindActiveWorkspace(ctx)
	}
	e.invalidateProjects()

	text := "🗑 Chat deleted."
	if isCur {
		text += " A fresh chat is now active."
	}
	back := scopeAll
	var rows [][]channel.Button
	if info.ProjectSlug != "" {
		back = scopeProject(info.ProjectSlug)
		rows = append(rows, []channel.Button{{Text: "📂 Project", CallbackData: cb("pd", info.ProjectSlug)}})
	}
	rows = append(rows, []channel.Button{
		{Text: "⬅ Chats", CallbackData: cb("chats", back.token(), "0")},
		{Text: "🏠 Home", CallbackData: cb("home")},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: text, Rows: rows})
}

// forgetChat drops the per-chat leftovers outside the chat store.
func (e *Engine) forgetChat(id string) {
	if e.permStore != nil {
		_ = e.permStore.Forget(id)
	}
	if e.projects != nil {
		_ = e.projects.RemoveScratch(id)
	}
}

// ---------------------------------------------------------------------------
// Delete project (optionally with its chats)
// ---------------------------------------------------------------------------

// boundChats returns every chat (including hidden empty ones) bound to slug.
func (e *Engine) boundChats(slug string) []store.ChatInfo {
	infos, err := e.store.ListChatsByProject(slug)
	if err != nil {
		return nil
	}
	out := make([]store.ChatInfo, 0, len(infos))
	for _, c := range infos {
		if c.ProjectSlug == slug {
			out = append(out, c)
		}
	}
	return out
}

func (e *Engine) lookupProject(ctx context.Context, slug string) (projectEntry, bool) {
	for _, p := range e.projectCatalog(ctx) {
		if p.Meta.Slug == slug {
			return p, true
		}
	}
	return projectEntry{}, false
}

// uiConfirmDeleteProject offers: delete project only, project + chats, cancel.
func (e *Engine) uiConfirmDeleteProject(ctx context.Context, msg channel.Message, slug string) {
	if e.projects == nil {
		_ = msg.Reply.SendText(ctx, "Projects are not available.")
		return
	}
	entry, ok := e.lookupProject(ctx, slug)
	if !ok {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "Project " + code(slug) + " was not found.",
			Rows: [][]channel.Button{{{Text: "⬅ Projects", CallbackData: cb("projects", "0")}, {Text: "🏠 Home", CallbackData: cb("home")}}},
		})
		return
	}
	n := len(e.boundChats(slug))
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ **Delete project?**\n\n📁 **%s** %s\n%s\n\n", mdSafe(entry.Name()), code(slug), projectStats(entry.Meta))
	b.WriteString("All of its files are removed permanently, both the local copy and the cloud archive. This cannot be undone.")
	var rows [][]channel.Button
	if n == 0 {
		rows = append(rows, []channel.Button{{Text: "🗑 Delete project", CallbackData: cb("pdelk", slug)}})
	} else {
		fmt.Fprintf(&b, "\n\nIt has %s. Keep them (they move to General) or delete them too?", plural(n, "chat", "chats"))
		rows = append(rows,
			[]channel.Button{{Text: fmt.Sprintf("🗑 Project only · keep %s", plural(n, "chat", "chats")), CallbackData: cb("pdelk", slug)}},
			[]channel.Button{{Text: fmt.Sprintf("🗑 Project + %s", plural(n, "chat", "chats")), CallbackData: cb("pdela", slug)}},
		)
	}
	rows = append(rows, []channel.Button{{Text: "↩ Cancel", CallbackData: cb("pd", slug)}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: rows})
}

// deleteProject removes the project's files and archive, then either moves its
// chats to General (withChats=false) or deletes them too.
//
// The project goes first: if the cloud archive cannot be deleted nothing has
// changed yet and the user can simply retry.
func (e *Engine) deleteProject(ctx context.Context, msg channel.Message, slug string, withChats bool) {
	if e.projects == nil {
		_ = msg.Reply.SendText(ctx, "Projects are not available.")
		return
	}
	if e.currentProjectSlug() == slug && e.refuseIfBusy(ctx, msg) {
		return
	}
	e.navMu.Lock()
	defer e.navMu.Unlock()
	e.ui.clear(wizKey(msg))

	entry, ok := e.lookupProject(ctx, slug)
	if !ok {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "Project " + code(slug) + " is already gone.",
			Rows: [][]channel.Button{{{Text: "⬅ Projects", CallbackData: cb("projects", "0")}, {Text: "🏠 Home", CallbackData: cb("home")}}},
		})
		return
	}
	name := entry.Name()
	chats := e.boundChats(slug)
	curID := e.chats.ActiveID()
	touchesCurrent := false
	for _, c := range chats {
		if c.ID == curID {
			touchesCurrent = true
		}
	}

	if err := e.projects.Delete(ctx, slug); err != nil {
		e.invalidateProjects()
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "Could not delete project " + code(slug) + ": " + err.Error() + "\n\nNothing else was changed. You can try again.",
			Rows: [][]channel.Button{{{Text: "📂 Project", CallbackData: cb("pd", slug)}, {Text: "🏠 Home", CallbackData: cb("home")}}},
		})
		return
	}

	failed := 0
	for _, c := range chats {
		if withChats {
			if _, err := e.chats.Delete(c.ID); err != nil {
				failed++
				continue
			}
			e.forgetChat(c.ID)
		} else if _, err := e.chats.Bind(c.ID, chat.Project{}); err != nil {
			failed++
		}
	}
	if touchesCurrent {
		e.rebindActiveWorkspace(ctx)
	}
	e.invalidateProjects()

	var b strings.Builder
	fmt.Fprintf(&b, "🗑 Project **%s** deleted.", mdSafe(name))
	switch {
	case len(chats) == 0:
	case withChats:
		fmt.Fprintf(&b, " %s deleted too.", plural(len(chats)-failed, "chat", "chats"))
	default:
		fmt.Fprintf(&b, " %s moved to General.", plural(len(chats)-failed, "chat", "chats"))
	}
	if failed > 0 {
		fmt.Fprintf(&b, "\n\n⚠️ %s could not be updated; find them under Chats.", plural(failed, "chat", "chats"))
	}
	if touchesCurrent && !withChats {
		b.WriteString("\n\nYour current chat now uses a scratch workspace.")
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: b.String(),
		Rows: [][]channel.Button{{
			{Text: "⬅ Projects", CallbackData: cb("projects", "0")},
			{Text: "🏠 Home", CallbackData: cb("home")},
		}},
	})
}
