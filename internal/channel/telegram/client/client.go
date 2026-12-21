package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

// pollTimeout is the long-poll window for getUpdates. Keep this short so a
// terminating instance releases exclusive getUpdates access within a few
// seconds of SIGTERM (the library default is 60s, which causes deploy races).
const pollTimeout = 10 * time.Second

type UpdateHandler func(ctx context.Context, update *models.Update)

type Client struct {
	b     *bot.Bot
	token string
	http  *http.Client

	// largeDownload, when set, is tried FIRST for every file download. It is
	// the MTProto bridge (mtg.Hybrid.DownloadBotFileID): Bot API file_ids are
	// decoded locally and fetched without the 20 MB limit. On error the HTTP
	// path below is used as fallback.
	largeDownload func(ctx context.Context, fileID string) ([]byte, error)

	// largeSend sends documents beyond the Bot API 50 MB upload cap over
	// MTProto (up to 2 GB). Optional; nil means large sends error out.
	largeSend func(ctx context.Context, chatID int64, filename string, data []byte, caption string) error

	mu           sync.Mutex
	botUsernames []string
}

// SetLargeDownload installs the MTProto download bridge.
func (c *Client) SetLargeDownload(fn func(ctx context.Context, fileID string) ([]byte, error)) {
	c.largeDownload = fn
}

// SetLargeSend installs the MTProto send bridge for >50 MB documents.
func (c *Client) SetLargeSend(fn func(ctx context.Context, chatID int64, filename string, data []byte, caption string) error) {
	c.largeSend = fn
}

// HasLargeSend reports whether the MTProto send bridge is installed.
func (c *Client) HasLargeSend() bool { return c.largeSend != nil }

// SendLargeDocument sends via the MTProto bridge (for >50 MB uploads).
func (c *Client) SendLargeDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) error {
	if c.largeSend == nil {
		return fmt.Errorf("no large-send bridge installed")
	}
	return c.largeSend(ctx, chatID, filename, data, caption)
}

func New(token string, handler UpdateHandler) (*Client, error) {
	// The library long-polls for pollTimeout-1s, so the HTTP timeout needs real
	// headroom or ordinary network delay is logged as a getUpdates error.
	httpClient := &http.Client{Timeout: pollTimeout + 20*time.Second}
	b, err := bot.New(token,
		bot.WithHTTPClient(pollTimeout, httpClient),
		// Default is 1 worker: one slow handler would block every later update,
		// including /stop. Ordinary messages are re-serialised in defaultHandler.
		bot.WithWorkers(8),
		bot.WithDefaultHandler(func(ctx context.Context, _ *bot.Bot, update *models.Update) {
			handler(ctx, update)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("telegram bot init: %w", err)
	}
	log.Info().Dur("poll_timeout", pollTimeout).Msg("telegram bot authorized")
	return &Client{b: b, token: token, http: httpClient}, nil
}

func (c *Client) Start(ctx context.Context) {
	c.b.Start(ctx)
}

// DeleteWebhook removes a webhook if set and optionally drops pending updates
// so long-polling getUpdates can take over after a deploy.
func (c *Client) DeleteWebhook(ctx context.Context, dropPending bool) error {
	_, err := c.b.DeleteWebhook(ctx, &bot.DeleteWebhookParams{
		DropPendingUpdates: dropPending,
	})
	return err
}

func (c *Client) SetMyCommands(ctx context.Context, commands []models.BotCommand) {
	c.b.SetMyCommands(ctx, &bot.SetMyCommandsParams{Commands: commands})
}

// BotID returns the bot's numeric user id (parsed from the token prefix).
func (c *Client) BotID() int64 {
	return c.b.ID()
}

// BotUsernames returns the bot's username (via getMe), best-effort.
// Used for group-chat mention detection.
func (c *Client) BotUsernames(ctx context.Context) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.botUsernames != nil {
		return c.botUsernames
	}
	if me, err := c.b.GetMe(ctx); err == nil && me != nil {
		c.botUsernames = []string{strings.ToLower(me.Username)}
	}
	return c.botUsernames
}

// EscapeMarkdown escapes special characters for Telegram MarkdownV2.
func EscapeMarkdown(s string) string {
	return bot.EscapeMarkdown(s)
}
