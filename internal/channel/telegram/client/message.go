package client

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func (c *Client) EditMessage(ctx context.Context, chatID int64, messageID int, text string, parseMode models.ParseMode) error {
	_, err := c.b.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:    chatID,
		MessageID: messageID,
		Text:      text,
		ParseMode: parseMode,
	})
	return err
}

func (c *Client) EditMessageWithKeyboard(ctx context.Context, chatID int64, messageID int, text string, parseMode models.ParseMode, keyboard [][]models.InlineKeyboardButton) error {
	_, err := c.b.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:    chatID,
		MessageID: messageID,
		Text:      text,
		ParseMode: parseMode,
		ReplyMarkup: &models.InlineKeyboardMarkup{
			InlineKeyboard: keyboard,
		},
	})
	return err
}

func (c *Client) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	_, err := c.b.DeleteMessage(ctx, &bot.DeleteMessageParams{
		ChatID:    chatID,
		MessageID: messageID,
	})
	return err
}

func (c *Client) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	// MTProto bridge: when a large-file hook is installed, Bot API file_ids
	// (which is what user messages carry) are decoded locally and downloaded
	// over MTProto — no 20 MB limit. Falls back to HTTP on any error.
	if c.largeDownload != nil {
		if data, err := c.largeDownload(ctx, fileID); err == nil {
			return data, nil
		}
		// Hook exists but failed (e.g. MTProto not ready) — fall through
		// to HTTP, which handles ≤20 MB and is better than failing.
	}
	f, err := c.b.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		return nil, err
	}
	url := c.b.FileDownloadLink(f)
	if url == "" {
		return nil, fmt.Errorf("empty download link for file %s", fileID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}
