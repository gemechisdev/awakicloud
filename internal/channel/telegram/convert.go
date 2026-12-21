package telegram

import (
	"context"
	"fmt"
	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/transport"
	"regexp"
	"strings"

	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

type mediaExtractor struct {
	check   func(*models.Message) bool
	process func(c *Channel, ctx context.Context, msg *models.Message) ([]transport.Attachment, error)
}

var mediaExtractors = []mediaExtractor{
	{
		check: func(m *models.Message) bool { return m.Animation != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processAnimation(ctx, m.Animation)
		},
	},
	{
		check: func(m *models.Message) bool { return m.Document != nil && m.Animation == nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processDocument(ctx, m.Document)
		},
	},
	{
		check: func(m *models.Message) bool { return len(m.Photo) > 0 },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processPhoto(ctx, m.Photo)
		},
	},
	{
		check: func(m *models.Message) bool { return m.Audio != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processAudio(ctx, m.Audio)
		},
	},
	{
		check: func(m *models.Message) bool { return m.Voice != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processVoice(ctx, m.Voice)
		},
	},
	{
		check: func(m *models.Message) bool { return m.Video != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processVideo(ctx, m.Video)
		},
	},
	{
		check: func(m *models.Message) bool { return m.VideoNote != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processVideoNote(ctx, m.VideoNote)
		},
	},
	{
		check: func(m *models.Message) bool { return m.Sticker != nil },
		process: func(c *Channel, ctx context.Context, m *models.Message) ([]transport.Attachment, error) {
			return c.processSticker(ctx, m.Sticker)
		},
	},
}

func (c *Channel) convertAndDispatch(ctx context.Context, msgs []*models.Message) {
	if len(msgs) == 0 {
		return
	}

	chatID := msgs[0].Chat.ID
	var textParts []string
	var attachments []transport.Attachment

	for _, msg := range msgs {
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			text = strings.TrimSpace(msg.Caption)
		}
		if text != "" {
			textParts = append(textParts, text)
		}

		for _, ex := range mediaExtractors {
			if ex.check(msg) {
				atts, err := ex.process(c, ctx, msg)
				if err != nil {
					log.Error().Err(err).Msg("failed to process media")
				} else {
					attachments = append(attachments, atts...)
				}
			}
		}

		if msg.Venue != nil {
			textParts = append(textParts, fmt.Sprintf("[Venue: %s, %s — lat=%.6f, lon=%.6f]",
				msg.Venue.Title, msg.Venue.Address,
				msg.Venue.Location.Latitude, msg.Venue.Location.Longitude))
		} else if msg.Location != nil {
			textParts = append(textParts, fmt.Sprintf("[Location: lat=%.6f, lon=%.6f]",
				msg.Location.Latitude, msg.Location.Longitude))
		}

		if msg.Contact != nil {
			textParts = append(textParts, fmt.Sprintf("[Contact: %s %s, phone: %s]",
				msg.Contact.FirstName, msg.Contact.LastName, msg.Contact.PhoneNumber))
		}

		if msg.Poll != nil {
			opts := make([]string, len(msg.Poll.Options))
			for i, o := range msg.Poll.Options {
				opts[i] = o.Text
			}
			textParts = append(textParts, fmt.Sprintf("[Poll: %s — options: %s]",
				msg.Poll.Question, strings.Join(opts, ", ")))
		}

		if msg.Dice != nil {
			textParts = append(textParts, fmt.Sprintf("[Dice: %s = %d]",
				msg.Dice.Emoji, msg.Dice.Value))
		}
	}

	// /ask is text only. With media it would fall through to the agent and be saved.
	if len(attachments) > 0 && hasAskCaption(msgs) {
		c.send(ctx, chatID, "/ask only takes text, so nothing was sent\\.")
		return
	}

	text := strings.Join(textParts, "\n\n")

	var fileTexts []string
	budget := maxInlineTotal
	for _, att := range attachments {
		if !strings.HasPrefix(att.MimeType, "image/") && isTextMIME(att.MimeType) {
			fileTexts = append(fileTexts, inlineFile(att.Filename, att.Data, &budget))
		}
	}

	if len(fileTexts) > 0 {
		filesStr := strings.Join(fileTexts, "\n\n")
		if text != "" {
			text = filesStr + "\n\n" + text
		} else {
			text = filesStr
		}
	}

	if text == "" && len(attachments) == 0 {
		return
	}

	if text == "" && len(attachments) > 0 {
		text = "What's in these files?"
	}

	// Default replier; commands always use this one (no thread on /help etc.).
	var reply transport.Replier = c.newReplier(chatID)
	from := senderOf(msgs[0].From)

	// Slash commands: route to the command handler instead of the AI agent.
	// Only plain text (no attachments) whose first word is a registered
	// command qualifies; /cancel, /skip and unknown text fall through.
	if len(msgs) == 1 && len(attachments) == 0 && isRegisteredCommand(text) {
		c.handleCommand(ctx, chatID, reply, text, from)
		return
	}

	// Unregistered slash commands do nothing: they are not agent requests.
	// "/cancel", "/skip" and "/clear" still pass so an open wizard can use
	// them (the engine drops them if no wizard is waiting).
	if len(msgs) == 1 && len(attachments) == 0 && looksLikeSlashCommand(text) && !isWizardWord(text) {
		log.Debug().Str("text", text).Msg("telegram: ignoring unregistered command")
		return
	}

	// Prepend a "Replying to:" block when the user quoted or replied to
	// something. Only the first message of a media group carries the quote.
	//
	// Exception: in groups Telegram sends a reply-keyboard tap as a reply to
	// the bot's "Navigation" message. That is a button press, not a quote —
	// prefixing it would stop the engine from recognising the label (and the
	// press would reach the agent as a request).
	navTap := len(msgs) == 1 && len(attachments) == 0 && isNavigationReply(msgs[0], c.client.BotID())
	if quoted := extractQuote(msgs[0]); quoted != "" && !navTap {
		text = formatQuotedBlock(quoted) + "\n\n" + text
		// Thread the bot's own first response back under the user's message.
		// The Replier only applies the thread to its first SendText; any
		// continuation chunks are sent unthreaded.
		reply = c.NewReplierForThread(chatID, int64(msgs[0].ID))
	}

	c.handler(ctx, channel.Message{
		Text:        text,
		Attachments: attachments,
		Reply:       reply,
		From:        from,
		ChatID:      chatID,
		IsGroup:     chatID < 0,
	})
}

// formatQuotedBlock renders the quoted text as a markdown blockquote
// with a "Replying to:" prefix, truncated to keep the agent's context small.
// Truncation preserves the most recent part of the quoted text (where the
// user's pointer usually is) — if a 20-line log was quoted, the agent
// should see the tail, not the head.
func formatQuotedBlock(quoted string) string {
	const maxRunes = 4000 // generous but bounded; full replies to long code
	runes := []rune(quoted)
	if len(runes) > maxRunes {
		quoted = string(runes[len(runes)-maxRunes:])
	}
	var b strings.Builder
	b.WriteString("> Replying to:\n")
	for _, line := range strings.Split(quoted, "\n") {
		if line == "" {
			b.WriteString("> \n")
		} else {
			b.WriteString("> ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// extractQuote builds a human-readable quoted block from a message's
// reply/quote context. Empty string when the message has no usable reply.
//
// Telegram exposes three shapes of "replying to something":
//
//  1. ReplyToMessage *Message — same-chat reply to a visible message. The
//     replied-to message's full Text/Caption is available.
//  2. ExternalReply   *ExternalReplyInfo — reply to a message in *another*
//     chat (forwarded or via a channel post). The message's own text is not
//     present on the reply info; only the origin is. Fall back to a
//     "[reply to {origin}] " placeholder.
//  3. Quote           *TextQuote — user long-pressed and selected a slice of
//     the replied-to message's text. This is the exact substring they meant;
//     it should take precedence over the full message text.
//
// We prefer the quote over the full message text when both are present,
// because it's what the user deliberately highlighted.
func extractQuote(msg *models.Message) string {
	if msg == nil {
		return ""
	}
	var quoted string

	// 1) Same-chat reply.
	if r := msg.ReplyToMessage; r != nil {
		if r.Text != "" {
			quoted = strings.TrimSpace(r.Text)
		} else if r.Caption != "" {
			quoted = strings.TrimSpace(r.Caption)
		}
	}

	// 2) External reply: no inline text, just the origin.
	if msg.ExternalReply != nil && quoted == "" {
		quoted = externalReplyLabel(msg.ExternalReply)
	}

	// 3) TextQuote overrides: it's the exact substring the user highlighted.
	if msg.Quote != nil && msg.Quote.Text != "" {
		quoted = strings.TrimSpace(msg.Quote.Text)
	}

	if quoted == "" {
		return ""
	}
	return quoted
}

// externalReplyLabel renders a minimal label for an external reply,
// e.g. "chat 'Awaki' message #1234". The bot only sees the origin — it has
// no body text for messages it didn't author — so this is informational.
func externalReplyLabel(e *models.ExternalReplyInfo) string {
	var chatName string
	if e.Chat != nil {
		switch {
		case e.Chat.Title != "":
			chatName = e.Chat.Title
		case e.Chat.FirstName != "":
			chatName = e.Chat.FirstName
		}
	}
	if chatName == "" {
		chatName = "external chat"
	}
	if e.MessageID > 0 {
		return fmt.Sprintf("(external reply to %s, message #%d)", chatName, e.MessageID)
	}
	return fmt.Sprintf("(external reply to %s)", chatName)
}

// isRegisteredCommand reports whether text starts with a known bot command,
// accepting Telegram's /cmd@BotName form.
func isRegisteredCommand(text string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	name := fields[0]
	if i := strings.Index(name, "@"); i > 0 {
		name = name[:i]
	}
	_, ok := commandMap[name]
	return ok
}

// navigationText is the body of the message that carries the persistent
// reply keyboard.
const navigationText = "Navigation"

// isNavigationReply reports whether m is a reply to the bot's own
// "Navigation" keyboard message, i.e. a reply-keyboard button tap in a group.
func isNavigationReply(m *models.Message, botID int64) bool {
	r := m.ReplyToMessage
	return r != nil && r.From != nil && r.From.ID == botID && r.Text == navigationText
}

var slashCommandRE = regexp.MustCompile(`^/[A-Za-z0-9_]{1,32}(@[A-Za-z0-9_]+)?(\s|$)`)

// looksLikeSlashCommand matches "/name", "/name@bot" and "/name args", but not
// paths like "/home/me/x.go".
func looksLikeSlashCommand(text string) bool {
	return slashCommandRE.MatchString(strings.TrimSpace(text))
}

func isWizardWord(text string) bool {
	switch strings.TrimSpace(text) {
	case "/cancel", "/skip", "/clear":
		return true
	}
	return false
}

// Text files are inlined only when small: the message is resent on every LLM
// call, and every attachment is also saved to disk for the agent to read.
const (
	maxInlineFile  = 16 << 10
	maxInlineTotal = 48 << 10
	previewBytes   = 2 << 10
)

func inlineFile(name string, data []byte, budget *int) string {
	if len(data) <= maxInlineFile && len(data) <= *budget {
		*budget -= len(data)
		return fmt.Sprintf("[File: %s]\n```\n%s\n```", name, data)
	}
	preview := strings.ToValidUTF8(string(data[:min(len(data), previewBytes)]), "")
	return fmt.Sprintf("[File: %s — %d bytes, too large to inline. Read the saved copy listed below. Preview:]\n```\n%s\n```", name, len(data), preview)
}
