package telegram

import (
	"context"
	"github.com/gemechischala/awaki/internal/channel"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

// mentionsBot reports whether a raw group-message body mentions the bot.
// names are the bot's username(s); text may be the message or its caption.
func mentionsBot(names []string, text string) bool {
	text = strings.ToLower(text)
	for _, n := range names {
		if strings.Contains(text, "@"+n) {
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

	// Cheap pre-filter: when an authorizer is installed, unknown senders get
	// the unauthorized notice instead of being processed.
	if c.authorize != nil {
		if _, ok := c.authorize(msg.From.ID); !ok {
			if c.rejectUnauthorized != nil {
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
	// bot (any of its @usernames). Slash commands and button taps already
	// passed the command/callback gates above. Unauthorized senders were
	// rejected earlier, so only authorized users can reach this point.
	if msg.Chat.ID < 0 {
		if c.groupMentionRequired(ctx, msg) {
			return
		}
	}

	// Group chats: a plain message is only a request when it mentions the
	// bot (any of its @usernames). Slash commands and button taps already
	// passed the command/callback gates above. Unauthorized senders were
	// rejected earlier, so only authorized users can reach this point.
	if msg.Chat.ID < 0 {
		if c.groupMentionRequired(ctx, msg) {
			return
		}
	}

	if msg.MediaGroupID != "" {
		c.handleMediaGroup(ctx, msg)
	} else {
		c.convertAndDispatch(ctx, []*models.Message{msg})
	}
}

// groupMentionRequired reports whether a group message should be ignored.
// It returns true (ignore) when the message does not mention the bot.
func (c *Channel) groupMentionRequired(ctx context.Context, msg *models.Message) bool {
	// No username known (getMe failed?) — be permissive rather than
	// silently deaf in groups.
	names := c.client.BotUsernames(ctx)
	if len(names) == 0 {
		return false
	}
	if msg.MediaGroupID != "" {
		// Media groups: check the caption of the first message only (media
		// messages carry no text; a caption on any message counts).
		if mentionsBot(names, msg.Caption) {
			return false
		}
	} else {
		text := msg.Text
		if mentionsBot(names, text) {
			return false
		}
		// A reply to the bot's own message also counts as addressing it.
		if msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil &&
			msg.ReplyToMessage.From.IsBot && msg.ReplyToMessage.From.ID == c.client.BotID() {
			return false
		}
	}
	log.Trace().Int64("chat", msg.Chat.ID).Msg("group message without bot mention ignored")
	return true
}

func (c *Channel) handleCallback(ctx context.Context, cb *models.CallbackQuery) {
	if c.authorize != nil {
		if _, ok := c.authorize(cb.From.ID); !ok {
			_ = c.client.AnswerCallbackQuery(ctx, cb.ID)
			if c.rejectUnauthorized != nil {
				chatID := cb.From.ID
				if cb.Message.Message != nil {
					chatID = cb.Message.Message.Chat.ID
				}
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

	// Agent-authored action buttons → inject configured text as a user message.
	if strings.HasPrefix(cb.Data, "agent:act:") {
		id := strings.TrimPrefix(cb.Data, "agent:act:")
		if text, ok := c.lookupAgentAction(id); ok {
			c.dispatchAgentAction(ctx, text)
			return
		}
		log.Warn().Str("id", id).Msg("telegram: unknown agent action id")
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

			c.convertAndDispatch(ctx, msgs)
		})
		c.mediaGroups[groupID] = buf
	}
}
