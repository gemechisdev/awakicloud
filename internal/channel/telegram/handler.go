package telegram

import (
	"context"
	"github.com/gemechischala/awaki/internal/channel"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

func isUsernameByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z')
}

// mentionsBot reports whether a raw group-message body mentions the bot.
// names are the bot's username(s); text may be the message or its caption.
// The @handle must stand on its own: "@mybot2" or "me@mybot" are not
// mentions of "mybot".
func mentionsBot(names []string, text string) bool {
	lower := strings.ToLower(text)
	for _, n := range names {
		n = strings.ToLower(strings.TrimPrefix(n, "@"))
		if n == "" {
			continue
		}
		needle := "@" + n
		for from := 0; from < len(lower); {
			i := strings.Index(lower[from:], needle)
			if i < 0 {
				break
			}
			start := from + i
			end := start + len(needle)
			startOK := start == 0 || !isUsernameByte(lower[start-1])
			endOK := end >= len(lower) || !isUsernameByte(lower[end])
			if startOK && endOK {
				return true
			}
			from = start + 1
		}
	}
	return false
}

// isSlashCommand reports whether the text starts with a slash command.
func isSlashCommand(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "/")
}

// commandForBot reports whether a slash command is addressed to this bot:
// "/new" (unaddressed) and "/new@thisbot" are; "/new@otherbot" is not.
func commandForBot(names []string, text string) bool {
	tok := strings.Fields(strings.TrimSpace(text))
	if len(tok) == 0 {
		return false
	}
	at := strings.IndexByte(tok[0], '@')
	if at < 0 || len(names) == 0 {
		return true
	}
	target := strings.ToLower(tok[0][at+1:])
	for _, n := range names {
		if strings.ToLower(strings.TrimPrefix(n, "@")) == target {
			return true
		}
	}
	return false
}

type mediaGroupBuffer struct {
	messages []*models.Message
	timer    *time.Timer
}

// isPriorityUpdate reports updates that must never wait behind ordinary
// messages: button taps and registered slash commands (/stop above all).
func isPriorityUpdate(update *models.Update) bool {
	if update == nil {
		return false
	}
	if update.CallbackQuery != nil {
		return true
	}
	if m := update.Message; m != nil && m.MediaGroupID == "" {
		return isRegisteredCommand(m.Text)
	}
	return false
}

// defaultHandler is the single entry point for updates. The Telegram library
// runs several workers (see client.New), so a slow handler no longer stalls
// the whole update stream. Priority updates (commands, button taps) run
// immediately on their worker; everything else is serialised so ordinary
// messages keep their order.
func (c *Channel) defaultHandler(ctx context.Context, update *models.Update) {
	if isPriorityUpdate(update) {
		c.dispatchUpdate(ctx, update)
		return
	}
	c.msgSerial.Lock()
	defer c.msgSerial.Unlock()
	c.dispatchUpdate(ctx, update)
}

func (c *Channel) dispatchUpdate(ctx context.Context, update *models.Update) {
	if update.PollAnswer != nil {
		c.handlePollAnswer(ctx, update.PollAnswer)
		return
	}

	if update.CallbackQuery != nil {
		c.handleCallback(ctx, update.CallbackQuery)
		return
	}

	if update.Message == nil {
		return
	}
	msg := update.Message
	if msg.From == nil {
		log.Trace().Msg("ignoring message with no sender")
		return
	}

	// Pending @username claims: a user added by handle claims their account
	// with their first message. The claim hook may authorize them.
	if c.onFirstContact != nil {
		c.onFirstContact(msg.From.ID, msg.From.Username,
			strings.TrimSpace(msg.From.FirstName+" "+msg.From.LastName))
	}

	isGroup := msg.Chat.ID < 0

	// Cheap pre-filter: when an authorizer is installed, unknown senders get
	// the unauthorized notice instead of being processed. In group chats
	// unauthorized members (and their mentions) are ignored silently — the
	// notice is only for private chats, so groups are never spammed.
	if c.authorize != nil {
		if _, ok := c.authorize(msg.From.ID); !ok {
			if !isGroup && c.rejectUnauthorized != nil {
				c.rejectUnauthorized(ctx, msg.From, msg.Chat.ID)
			} else {
				log.Trace().Int64("user", msg.From.ID).Msg("ignoring message from unauthorized user")
			}
			return
		}
	} else if msg.From.ID != c.ownerID {
		log.Trace().Msg("ignoring message from non-owner")
		return
	}

	// Learn the owner's MTProto peer (access hash) so >50 MB sends over
	// MTProto can target this chat later. Best effort.
	c.rememberPeer(msg.From.ID)

	// Group chats: a plain message is only a request when it mentions the
	// bot (or replies to it). Slash commands addressed to this bot always
	// work for authorized accounts. Albums are judged as a whole once all
	// their parts have arrived (see handleMediaGroup). Unauthorized senders
	// were rejected above, so only authorized users reach this point.
	if isGroup && c.groupMentionRequired(ctx, msg) {
		return
	}

	if msg.MediaGroupID != "" {
		c.handleMediaGroup(ctx, msg)
	} else {
		c.convertAndDispatch(ctx, []*models.Message{msg})
	}
}

// groupMentionRequired reports whether a group message should be ignored.
// It returns true (ignore) when the message is not addressed to the bot.
func (c *Channel) groupMentionRequired(ctx context.Context, msg *models.Message) bool {
	// No username known (getMe failed?) — be permissive rather than
	// silently deaf in groups.
	names := c.client.BotUsernames(ctx)
	if len(names) == 0 {
		return false
	}
	// Slash commands are explicit; they only need to be for this bot
	// ("/cmd" or "/cmd@thisbot", never "/cmd@otherbot").
	if isSlashCommand(msg.Text) {
		if commandForBot(names, msg.Text) {
			return false
		}
		log.Trace().Int64("chat", msg.Chat.ID).Msg("group command for another bot ignored")
		return true
	}
	// Albums arrive as several messages with the caption on only one; the
	// decision is made for the whole album in handleMediaGroup.
	if msg.MediaGroupID != "" {
		return false
	}
	if c.addressedToBot(names, msg) {
		return false
	}
	log.Trace().Int64("chat", msg.Chat.ID).Msg("group message without bot mention ignored")
	return true
}

// addressedToBot reports whether a single group message mentions the bot in
// its text or caption, or replies to one of the bot's own messages.
func (c *Channel) addressedToBot(names []string, msg *models.Message) bool {
	if mentionsBot(names, msg.Text) || mentionsBot(names, msg.Caption) {
		return true
	}
	if isSlashCommand(msg.Caption) && commandForBot(names, msg.Caption) {
		return true
	}
	r := msg.ReplyToMessage
	return r != nil && r.From != nil && r.From.IsBot && r.From.ID == c.client.BotID()
}

// albumAddressed reports whether any part of a group album addresses the bot.
func (c *Channel) albumAddressed(ctx context.Context, msgs []*models.Message) bool {
	names := c.client.BotUsernames(ctx)
	if len(names) == 0 {
		return true
	}
	for _, m := range msgs {
		if c.addressedToBot(names, m) {
			return true
		}
	}
	return false
}

func (c *Channel) handleCallback(ctx context.Context, cb *models.CallbackQuery) {
	if c.authorize != nil {
		if _, ok := c.authorize(cb.From.ID); !ok {
			_ = c.client.AnswerCallbackQuery(ctx, cb.ID)
			chatID := cb.From.ID
			if cb.Message.Message != nil {
				chatID = cb.Message.Message.Chat.ID
			}
			// Private chats get the notice; unauthorized taps in groups are
			// ignored silently.
			if chatID >= 0 && c.rejectUnauthorized != nil {
				c.rejectUnauthorized(ctx, &cb.From, chatID)
			}
			return
		}
	} else if cb.From.ID != c.ownerID {
		return
	}
	_ = c.client.AnswerCallbackQuery(ctx, cb.ID)

	// Read-only plan checklist buttons — acknowledge only
	if strings.HasPrefix(cb.Data, "plan:noop") {
		return
	}

	var chatID int64
	var editID int
	if cb.Message.Message != nil {
		chatID = cb.Message.Message.Chat.ID
		editID = cb.Message.Message.ID
	} else {
		chatID = cb.From.ID
	}

	// Agent-authored action buttons → inject configured text as a user
	// message from the person who tapped, in the chat they tapped in.
	if strings.HasPrefix(cb.Data, "agent:act:") {
		id := strings.TrimPrefix(cb.Data, "agent:act:")
		if text, ok := c.lookupAgentAction(id); ok {
			c.dispatchAgentAction(ctx, chatID, &cb.From, text)
			return
		}
		log.Warn().Str("id", id).Msg("telegram: unknown agent action id")
		return
	}
	c.handler(ctx, channel.Message{
		Text:          cb.Data,
		Reply:         c.newReplier(chatID),
		EditMessageID: editID,
		From:          senderOf(&cb.From),
		ChatID:        chatID,
		IsGroup:       chatID < 0,
	})
}

func (c *Channel) handleMediaGroup(ctx context.Context, msg *models.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()

	groupID := msg.MediaGroupID
	if buf, ok := c.mediaGroups[groupID]; ok {
		buf.messages = append(buf.messages, msg)
		buf.timer.Reset(1 * time.Second)
	} else {
		buf := &mediaGroupBuffer{
			messages: []*models.Message{msg},
		}
		buf.timer = time.AfterFunc(1*time.Second, func() {
			if ctx.Err() != nil {
				return
			}
			c.mu.Lock()
			msgs := c.mediaGroups[groupID].messages
			delete(c.mediaGroups, groupID)
			c.mu.Unlock()

			// In groups an album is only a request when some part of it
			// mentions the bot (or replies to it).
			if len(msgs) > 0 && msgs[0].Chat.ID < 0 && !c.albumAddressed(ctx, msgs) {
				log.Trace().Int64("chat", msgs[0].Chat.ID).Msg("group album without bot mention ignored")
				return
			}
			c.convertAndDispatch(ctx, msgs)
		})
		c.mediaGroups[groupID] = buf
	}
}
