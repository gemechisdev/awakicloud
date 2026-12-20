package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/channel/telegram/rich"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/uikit"
)

// Reply-keyboard labels (persistent bottom bar).
const (
	navNewChat  = "💬 New Chat"
	navChats    = "📜 Chats"
	navHistory  = "📜 History" // legacy reply-keyboard label (older clients still send it)
	navProjects = "📁 Projects"
	navSettings = "⚙️ Settings"
	navProfile  = "👤 Profile"
	navFiles    = "🗃️ Files"
)

func mainMenuKeyboard(current string, ownerID int64) channel.KeyboardMessage {
	km := channel.KeyboardMessage{
		Text: "👋 **Welcome to Awaki**\n\n" +
			"Your self-hosted AI agent on Telegram.\n\n" +
			current +
			"**Quick start**\n" +
			"1. Settings → Providers — add an API key\n" +
			"2. Pick a model under Models\n" +
			"3. Send a message, or open a Project for durable work\n\n" +
			"**Useful**\n" +
			"• /mode — auto · ask · plan permissions\n" +
			"• /plan <task> — one-shot read-only plan\n" +
			"• /tasks — background work with live progress\n" +
			"• /files — browse and open project files\n" +
			"• /help — full command list\n\n" +
			"Just type when a model is configured.",
		Rows: [][]channel.Button{
			{
				{Text: "💬 New Chat", CallbackData: cb("new")},
				{Text: "📜 Chats", CallbackData: cb("chats")},
			},
			{
				{Text: "📁 Projects", CallbackData: cb("projects", "0")},
				{Text: "📍 This chat", CallbackData: cb("cur")},
			},
			{
				{Text: "⚙️ Settings", CallbackData: "ui:settings"},
				{Text: "👤 Profile", CallbackData: "ui:profile"},
			},
			{
				{Text: "📋 Tasks", CallbackData: "ui:tasks"},
				{Text: "⏰ Schedules", CallbackData: "ui:schedules"},
			},
			{
				{Text: "📂 Files", CallbackData: "files:d:0"},
				{Text: "🛡️ Mode", CallbackData: "ui:mode"},
			},
		},
		RowTitles: map[int]string{0: "Chat & projects", 2: "Setup", 3: "Work"},
		ReplyKeyboard: [][]string{
			{navNewChat, navChats, navFiles},
			{navProjects, navSettings, navProfile},
		},
	}
	// The contact button points at the configured owner, not a fixed account.
	if ownerID != 0 {
		km.Rows = append(km.Rows, []channel.Button{
			{Text: "👨‍💻 Developer", URL: fmt.Sprintf("tg://user?id=%d", ownerID)},
		})
		km.RowTitles[5] = "Help"
	}
	return km
}

// settingsKeyboard builds the Settings screen. Secrets-bearing areas (SSH /
// Git credentials, data export and import) are owner-only, so they are not
// even shown to other accounts.
func settingsKeyboard(isOwner bool) channel.KeyboardMessage {
	km := channel.KeyboardMessage{
		Text: "⚙️ Settings\n\nConfigure AI providers, models, and agent identity.",
		Rows: [][]channel.Button{
			// 2-per-row, grouped by related actions.
			{{Text: "🔌 Manage AI Providers", CallbackData: "ui:providers:0"}, {Text: "🧠 Models (all)", CallbackData: "ui:models:0"}},
			{{Text: "🧩 MCP Servers", CallbackData: "ui:mcp"}, {Text: "📚 Agent Skills", CallbackData: "ui:skills"}},
			{{Text: "🛡️ Permission mode", CallbackData: "ui:mode"}, {Text: "👥 Accounts", CallbackData: "ui:accounts"}},
			{{Text: "📁 Projects", CallbackData: "ui:projects"}, {Text: "📂 Files", CallbackData: "files:d:0"}},
			{{Text: "⏰ Schedules / reminders", CallbackData: "ui:schedules"}, {Text: "🔑 SSH / Git credentials", CallbackData: "ui:ssh"}},
			{{Text: "🧬 Soul", CallbackData: "ui:soul"}, {Text: "🧠 Memory", CallbackData: "ui:memory"}},
			{{Text: "📤 Export data", CallbackData: "ui:export"}, {Text: "📥 Import data", CallbackData: "ui:import"}},
			{{Text: "⬅ Home", CallbackData: "ui:home"}},
		},
		RowTitles: map[int]string{0: "AI & tools", 2: "Access & permissions", 3: "Workspace", 4: "Automation & credentials", 5: "Agent identity", 6: "Data", 7: "Go to"},
	}
	if !isOwner {
		km.Rows[4] = []channel.Button{{Text: "⏰ Schedules / reminders", CallbackData: "ui:schedules"}}
		km.Rows = append(km.Rows[:6], km.Rows[7:]...) // drop the Data row
		km.RowTitles = map[int]string{0: "AI & tools", 2: "Access & permissions", 3: "Workspace", 4: "Automation", 5: "Agent identity", 6: "Go to"}
	}
	return km
}

type keyboardSender interface {
	SendKeyboardToOwner(ctx context.Context, km channel.KeyboardMessage)
	SendOrEditKeyboardToOwner(ctx context.Context, editMsgID int, km channel.KeyboardMessage)
	// SendRichScreen sends a Telegram Rich Message screen with styled buttons.
	// Returns the message ID (or editMsgID when editing).
	SendRichScreen(ctx context.Context, km channel.KeyboardMessage, editMsgID int) (int, error)
}

func (e *Engine) uiHome(ctx context.Context, msg channel.Message) {
	e.ui.clear(wizKey(msg))
	e.deliverKeyboard(ctx, msg, mainMenuKeyboard(e.currentLine(), e.ownerID))
}

func (e *Engine) uiSettings(ctx context.Context, msg channel.Message) {
	e.ui.clear(wizKey(msg))
	a, ok := e.accountOf(msg)
	e.deliverKeyboard(ctx, msg, settingsKeyboard(ok && a.Role == accounts.RoleOwner))
}

func (e *Engine) uiProfile(ctx context.Context, msg channel.Message) {
	user := e.store.ReadUser()
	soul := e.store.ReadSoul()
	var b strings.Builder
	b.WriteString("👤 Profile\n\n")
	if user != "" {
		b.WriteString("User:\n")
		b.WriteString(truncateUI(user, 800))
		b.WriteString("\n\n")
	} else {
		b.WriteString("User profile empty (user.md).\n\n")
	}
	if soul != "" {
		b.WriteString("Soul (identity):\n")
		b.WriteString(truncateUI(soul, 400))
	}
	active := "none"
	if m, p, err := e.providers.ActivePair(); err == nil {
		active = fmt.Sprintf("%s / %s", p.Name, m.DisplayName)
	}
	b.WriteString("\n\nActive model: ")
	b.WriteString(active)
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: b.String(),
		Rows: [][]channel.Button{{{Text: "⬅ Home", CallbackData: "ui:home"}}},
	})
}

// currentLine is the "where am I" header shown on the home screen.
func (e *Engine) currentLine() string {
	id := e.chats.ActiveID()
	if id == "" {
		return "📍 **Now:** no chat yet — tap New Chat or just send a message.\n\n"
	}
	ch, err := e.chats.Get(id)
	if err != nil {
		return ""
	}
	info := chatInfoOf(ch)
	where := "💬 General"
	if info.ProjectSlug != "" {
		where = "📁 " + code(info.ProjectSlug)
	}
	return "📍 **Now:** " + where + " › " + mdSafe(truncRunes(chatTitle(info, true), 40)) + "\n\n"
}

// monoKeyboard converts the chrome of a screen (text, button labels, section
// titles) to monospace glyphs. Spans marked with keep() stay plain; the
// persistent reply keyboard is left alone because its labels are matched
// literally when the user taps them.
func monoKeyboard(km channel.KeyboardMessage) channel.KeyboardMessage {
	km.Text = uikit.Apply(km.Text)
	rows := make([][]channel.Button, len(km.Rows))
	for i, r := range km.Rows {
		nr := make([]channel.Button, len(r))
		for j, b := range r {
			b.Text = uikit.Apply(b.Text)
			nr[j] = b
		}
		rows[i] = nr
	}
	km.Rows = rows
	if km.RowTitles != nil {
		titles := make(map[int]string, len(km.RowTitles))
		for k, v := range km.RowTitles {
			titles[k] = uikit.Apply(v)
		}
		km.RowTitles = titles
	}
	return km
}

func (e *Engine) deliverKeyboard(ctx context.Context, msg channel.Message, km channel.KeyboardMessage) {
	km = monoKeyboard(km)
	if km.ChatID == 0 {
		km.ChatID = msg.ChatID // answer in the chat the request came from
	}
	if ks, ok := e.ch.(keyboardSender); ok {
		// Use rich screens for substantial content; fall back to plain for short text.
		if rich.IsRichWorthy(km.Text) {
			if msg.EditMessageID > 0 {
				_, _ = ks.SendRichScreen(ctx, km, msg.EditMessageID)
				return
			}
			_, _ = ks.SendRichScreen(ctx, km, 0)
			return
		}
		if msg.EditMessageID > 0 {
			ks.SendOrEditKeyboardToOwner(ctx, msg.EditMessageID, km)
			return
		}
		ks.SendKeyboardToOwner(ctx, km)
		return
	}
	var b strings.Builder
	b.WriteString(km.Text)
	for _, row := range km.Rows {
		for _, btn := range row {
			b.WriteString("\n[")
			b.WriteString(btn.Text)
			b.WriteString("]")
		}
	}
	if msg.Reply != nil {
		_ = msg.Reply.SendText(ctx, b.String())
	}
}

func truncateUI(s string, n int) string {
	// Rune-safe: slicing bytes cut Amharic/emoji names in half.
	return truncRunes(s, n)
}

func parsePage(s string) int {
	n, _ := strconv.Atoi(s)
	if n < 0 {
		return 0
	}
	return n
}

func protocolShort(p providers.Protocol) string {
	switch p {
	case providers.ProtocolOpenAIChat:
		return "oc"
	case providers.ProtocolOpenAIResponses:
		return "or"
	case providers.ProtocolAnthropic:
		return "an"
	case providers.ProtocolGemini:
		return "gm"
	default:
		return "oc"
	}
}

func protocolFromShort(s string) (providers.Protocol, bool) {
	switch s {
	case "oc":
		return providers.ProtocolOpenAIChat, true
	case "or":
		return providers.ProtocolOpenAIResponses, true
	case "an":
		return providers.ProtocolAnthropic, true
	case "gm":
		return providers.ProtocolGemini, true
	}
	return providers.ParseProtocol(s)
}
