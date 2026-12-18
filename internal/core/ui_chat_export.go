package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/exim"
)

// Single-chat export formats (callback / command argument values).
const (
	chatExportMarkdown = "md"
	chatExportFull     = "full"
	chatExportZip      = "zip"
)

// maxUploadBytes is the Bot API's upload limit.
const maxUploadBytes = 50 << 20

func (e *Engine) uiChatExport(ctx context.Context, msg channel.Message, ref string) {
	e.ui.clear(wizKey(msg))
	info, err := e.resolveChatRef(ref)
	if err != nil {
		_ = msg.Reply.SendText(ctx, "That chat is no longer available.")
		return
	}
	ref = chatRef(info.ID)
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "📤 **Export chat** · " + mdSafe(truncRunes(chatTitle(info, info.ID == e.chats.ActiveID()), 60)) +
			"\n\n**Markdown** — readable conversation.\n**With tools** — adds tool inputs and outputs (may contain secrets).\n**ZIP** — full history, restorable with /import.",
		Rows: [][]channel.Button{
			{{Text: "📝 Markdown", CallbackData: cb("cxr", ref, chatExportMarkdown)}, {Text: "🔧 With tools", CallbackData: cb("cxr", ref, chatExportFull)}},
			{{Text: "📦 ZIP (importable)", CallbackData: cb("cxr", ref, chatExportZip)}},
			{{Text: "⬅ Back", CallbackData: cb("cm", ref)}},
		},
	})
}

// exportChat builds one chat's export and sends it as a document.
func (e *Engine) exportChat(ctx context.Context, msg channel.Message, ref, format string) {
	fail := func(text string) { _ = msg.Reply.SendText(ctx, text) }
	info, err := e.resolveChatRef(ref)
	if err != nil {
		fail("That chat is no longer available.")
		return
	}
	ch, err := e.chats.Get(info.ID)
	if err == nil {
		err = ch.LoadMessages()
	}
	if err != nil {
		fail("Export failed: " + err.Error())
		return
	}
	if len(ch.Messages()) == 0 {
		fail("Nothing to export — this chat has no messages yet.")
		return
	}

	name := exim.FileStem(ch.Title) + "-" + chatRef(ch.ID)
	caption := "📤 Chat export"
	var data []byte
	switch format {
	case chatExportMarkdown, chatExportFull:
		data = exim.Transcript(ch, e.store.LoadTimezone(), format == chatExportFull)
		name += ".md"
	case chatExportZip:
		data, _, err = exim.Export(e.eximSource(), exim.Selection{
			Categories: []string{exim.CatChats},
			Items:      map[string][]string{exim.CatChats: {ch.ID}},
		})
		if err != nil {
			fail("Export failed: " + err.Error())
			return
		}
		name = "awaki-export-" + name + ".zip"
		caption += " · restore with /import"
	default:
		fail("Unknown format. Use: /export_chat md | full | zip")
		return
	}
	if format != chatExportMarkdown {
		caption += "\n⚠️ Includes tool output — may contain secrets."
	}
	if len(data) > maxUploadBytes {
		fail("Export is over Telegram's 50 MB limit. Try Markdown without tools.")
		return
	}

	dir, err := os.MkdirTemp("", "awaki-chat-export-*")
	if err != nil {
		fail("Export failed: " + err.Error())
		return
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		fail("Export failed: " + err.Error())
		return
	}
	if err := msg.Reply.SendFile(ctx, path, caption); err != nil {
		log.Error().Err(err).Str("chat", ch.ID).Msg("chat export send failed")
		fail("Failed to send file: " + err.Error())
	}
}

// cmdExportChat handles /export_chat [md|full|zip] for the current chat.
func (e *Engine) cmdExportChat(ctx context.Context, msg channel.Message, raw string) {
	id := e.chats.ActiveID()
	if id == "" {
		_ = msg.Reply.SendText(ctx, "No active chat to export.")
		return
	}
	if format := strings.ToLower(strings.TrimSpace(raw)); format != "" {
		e.exportChat(ctx, msg, id, format)
		return
	}
	e.uiChatExport(ctx, msg, chatRef(id))
}
