package telegram

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/transport"
	"github.com/gemechischala/awaki/internal/utils"
	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

type replier struct {
	ch         *Channel
	chatID     int64
	replyToID  int64 // 0 = no thread; first message threads, continuations don't
	firstReply bool  // whether the next SendText/SendFile should set the thread

	draftMu   sync.Mutex
	nextDraft int
}

func (r *replier) SendText(ctx context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}

	// Multi-line → HTML first so soft newlines survive.
	if r.ch.sendRichPreferHTML(ctx, r.chatID, text) {
		if r.replyToID != 0 && r.firstReply {
			r.firstReply = false
		}
		return nil
	}
	log.Warn().Msg("telegram: rich send failed, falling back to classic send")

	if r.replyToID != 0 && r.firstReply {
		r.ch.sendLongThreaded(ctx, r.chatID, r.replyToID, text)
		r.firstReply = false
		return nil
	}
	r.ch.sendLong(ctx, r.chatID, text)
	return nil
}

func (r *replier) SendFile(ctx context.Context, path, caption string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read file: %w", err)
	}
	if len(data) == 0 {
		return fmt.Errorf("file is empty: %s", path)
	}

	// Large files: the Bot API caps uploads at 50 MB. When the MTProto
	// bridge is installed, bigger documents ride MTProto (2 GB).
	if len(data) > botUploadLimit {
		if r.ch.client.HasLargeSend() {
			return r.ch.client.SendLargeDocument(ctx, r.chatID, filepath.Base(path), data, caption)
		}
		return fmt.Errorf("file too large for Bot API upload (%d bytes > 50 MB); enable AWAKI_TG_TRANSPORT=mtproto", len(data))
	}

	lower := strings.ToLower(path)
	upload := &models.InputFileUpload{Filename: filepath.Base(path), Data: bytes.NewReader(data)}

	switch {
	case utils.HasAnySuffix(lower, ".jpg", ".jpeg", ".png", ".webp"):
		return r.ch.client.SendPhoto(ctx, r.chatID, upload, caption)
	case utils.HasAnySuffix(lower, ".mp4", ".mov", ".avi", ".mkv"):
		return r.ch.client.SendVideo(ctx, r.chatID, upload, caption)
	case utils.HasAnySuffix(lower, ".mp3", ".wav", ".flac", ".aac", ".m4a"):
		return r.ch.client.SendAudio(ctx, r.chatID, upload, caption)
	case utils.HasAnySuffix(lower, ".ogg", ".opus"):
		return r.ch.client.SendVoice(ctx, r.chatID, upload, caption)
	case utils.HasAnySuffix(lower, ".gif"):
		return r.ch.client.SendAnimation(ctx, r.chatID, upload, caption)
	default:
		return r.ch.client.SendDocument(ctx, r.chatID, upload, caption)
	}
}

// SendPhotoBytes sends an in-memory image to the chat as a photo.
func (r *replier) SendPhotoBytes(ctx context.Context, filename string, data []byte, caption string) error {
	_, err := r.SendPhotoBytesFileID(ctx, filename, data, caption)
	return err
}

// SendPhotoBytesFileID sends a photo and returns the Telegram file_id for rich embeds.
func (r *replier) SendPhotoBytesFileID(ctx context.Context, filename string, data []byte, caption string) (string, error) {
	if filename == "" {
		filename = "image.png"
	}
	upload := &models.InputFileUpload{Filename: filename, Data: bytes.NewReader(data)}
	return r.ch.client.SendPhotoFileID(ctx, r.chatID, upload, caption)
}

func (r *replier) SendAsk(ctx context.Context, prompt string, kind transport.AskKind, options []transport.AskOption) error {
	text := prompt
	switch kind {
	case transport.AskConfirm:
		keyboard := [][]models.InlineKeyboardButton{{
			{Text: "✅ Yes", CallbackData: "yes"},
			{Text: "❌ No", CallbackData: "no"},
		}}
		_, err := r.ch.client.SendMessageWithKeyboard(ctx, r.chatID, text, "", keyboard)
		return err

	case transport.AskChoice:
		var rows [][]models.InlineKeyboardButton
		for _, opt := range options {
			rows = append(rows, []models.InlineKeyboardButton{
				{Text: opt.Label, CallbackData: opt.Value},
			})
		}
		_, err := r.ch.client.SendMessageWithKeyboard(ctx, r.chatID, text, "", rows)
		return err

	case transport.AskPoll:
		// Full AskEvent is handled via ConsumeEvents → sendPollAsk.
		// Fallback if someone calls SendAsk directly with poll kind:
		labels := make([]string, 0, len(options))
		for _, o := range options {
			lbl := o.Label
			if lbl == "" {
				lbl = o.Value
			}
			labels = append(labels, lbl)
		}
		_, err := r.ch.client.SendPoll(ctx, r.chatID, prompt, labels, false, false)
		return err

	default:
		r.ch.sendLong(ctx, r.chatID, text)
		return nil
	}
}

func (r *replier) SendTyping(ctx context.Context) error {
	return r.ch.client.SendTyping(ctx, r.chatID)
}

// SendRichMessage sends a persistent Telegram Rich Message.
func (r *replier) SendRichMessage(ctx context.Context, contentType, content string, isRTL bool, disableNotification bool) error {
	id, err := r.ch.client.SendRichMessage(ctx, r.chatID, contentType, content, isRTL, disableNotification)
	if err != nil {
		return err
	}
	_ = id
	return nil
}

// SendRichMessageDraft streams an ephemeral rich message draft (30s lifetime).
func (r *replier) SendRichMessageDraft(ctx context.Context, draftID int, contentType, content string, canStop bool, keepOnStop bool) error {
	return r.ch.client.SendRichMessageDraft(ctx, r.chatID, draftID, contentType, content, canStop, keepOnStop)
}

// EditRichMessage updates an existing message to a Rich Message.
func (r *replier) EditRichMessage(ctx context.Context, messageID int, contentType, content string, isRTL bool) error {
	return r.ch.client.EditRichMessage(ctx, r.chatID, messageID, contentType, content, isRTL)
}

// nextDraftID returns a unique draft ID for this replier's chat.
func (r *replier) nextDraftID() int {
	r.draftMu.Lock()
	defer r.draftMu.Unlock()
	r.nextDraft++
	return r.nextDraft
}

// continueCallback is the inline-keyboard payload handled by core.handleUICallback.
const continueCallback = "run:continue"

// sendWithContinue sends text plus a Continue button so the owner can resume
// the chat (e.g. after an error or model switch for rate limits).
func (r *replier) sendWithContinue(ctx context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return r.sendContinueHint(ctx)
	}
	// Short: one classic message with an inline keyboard.
	if len([]rune(text)) <= classicContinueLimit {
		keyboard := [][]models.InlineKeyboardButton{{
			{Text: continueLabel, CallbackData: continueCallback},
		}}
		_, err := r.ch.client.SendMessageWithKeyboard(ctx, r.chatID, text, "", keyboard)
		if err == nil {
			r.firstReply = false
			return nil
		}
		log.Warn().Err(err).Msg("telegram: classic Continue message failed, trying rich")
	}
	// Long: classic messages stop at 4096 characters, so use a rich screen
	// with a rich button.
	_, err := r.ch.SendRichScreen(ctx, continueScreen(r.chatID, text), 0)
	if err == nil {
		r.firstReply = false
		return nil
	}
	// Last resort: the text in parts, then the button on its own.
	log.Warn().Err(err).Msg("telegram: rich Continue message failed")
	if sendErr := r.SendText(ctx, text); sendErr != nil {
		log.Warn().Err(sendErr).Msg("telegram: sending error text failed")
	}
	return r.sendContinueHint(ctx)
}

const (
	continueLabel        = "▶️ Continue"
	classicContinueLimit = 3500  // under Telegram's 4096, with room for wide characters
	richContinueLimit    = 12000 // leaves room for markup so the button is never cut off
)

// continueScreen shows long text verbatim with a Continue button under it.
func continueScreen(chatID int64, text string) channel.KeyboardMessage {
	if r := []rune(text); len(r) > richContinueLimit {
		text = string(r[:richContinueLimit]) + "\n… (truncated)"
		log.Warn().Int("chars", len(r)).Msg("telegram: long error truncated")
	}
	text = strings.ReplaceAll(text, "```", "ˋˋˋ")
	return channel.KeyboardMessage{
		ChatID: chatID,
		Text:   "⚠️ **The run stopped**\n\n```\n" + text + "\n```",
		Rows:   [][]channel.Button{{{Text: continueLabel, CallbackData: continueCallback}}},
	}
}

// sendContinueHint posts a compact Continue control under a finished reply.
func (r *replier) sendContinueHint(ctx context.Context) error {
	keyboard := [][]models.InlineKeyboardButton{{
		{Text: "▶️ Continue", CallbackData: continueCallback},
	}}
	_, err := r.ch.client.SendMessageWithKeyboard(ctx, r.chatID, "Continue from here?", "", keyboard)
	if err != nil {
		log.Warn().Err(err).Msg("telegram: sendContinueHint failed")
	}
	return err
}
