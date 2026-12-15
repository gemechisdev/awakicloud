package telegram

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/channel/telegram/client"
	"github.com/gemechischala/awaki/internal/channel/telegram/rich"
	"github.com/gemechischala/awaki/internal/transport"

	"github.com/go-telegram/bot/models"
	"github.com/rs/zerolog/log"
)

type Channel struct {
	client  *client.Client
	ownerID int64

	handler channel.Handler
	onReady func() // optional; called once, right before getUpdates starts

	// authorize optionally replaces the single-owner gate. ok=false sends
	// the unauthorized notice (rejectUnauthorized) instead of processing.
	authorize func(userID int64) (struct{}, bool)
	// rejectUnauthorized renders the "not authorized" notice with buttons.
	rejectUnauthorized func(ctx context.Context, from *models.User, chatID int64)
	// onFirstContact fires for every incoming message sender before the
	// auth check, so pending @username accounts can claim themselves.
	onFirstContact func(userID int64, username, displayName string)

	mu          sync.Mutex
	mediaGroups map[string]*mediaGroupBuffer

	// unauthorized rate limiting: user id → last notice time
	lastNotice map[int64]time.Time

	// chatTarget is the chat that UI keyboard/rich screens target. Set per
	// request by the engine (multi-account / group chats); 0 falls back to
	// the owner's private chat.
	chatTarget int64
	chatMu     sync.Mutex

	// msgSerial keeps ordinary (non-command, non-callback) messages in order
	// while commands and button taps run concurrently on other workers.
	msgSerial sync.Mutex

	// agentActions maps short ids (callback suffix) → text injected on click.
	agentActions map[string]string
	actionSeq    int

	// pollSessions tracks open polls waiting for answers (ask_user kind=poll).
	pollSessions map[string]*pollSession // poll_id → session

	// peerLearner is the optional MTProto peer cache hook (large sends).
	peerLearner func(chatID, accessHash int64)
}

// pollSession holds state for an ask_user poll with optional multi-select grace.
type pollSession struct {
	options     []string
	replyCh     chan<- string
	allowsMulti bool
	graceSec    int

	mu        sync.Mutex
	optionIDs []int
	timer     *time.Timer
}

func New(token string, ownerID int64) (*Channel, error) {
	ch := &Channel{
		ownerID:      ownerID,
		mediaGroups:  make(map[string]*mediaGroupBuffer),
		agentActions: make(map[string]string),
		pollSessions: make(map[string]*pollSession),
	}

	cl, err := client.New(token, ch.defaultHandler)
	if err != nil {
		return nil, err
	}
	ch.client = cl

	return ch, nil
}

// SetOnReady registers a callback invoked once, after the startup grace period
// and immediately before long-polling begins. Use it to flip /ready so the
// platform only retires the previous instance when this one can take over.
func (c *Channel) SetOnReady(fn func()) { c.onReady = fn }

// SetChatTarget tells the channel where to deliver UI screens until the next
// change. The engine sets this for every incoming dispatch (msg.ChatID); 0
// or unset means "owner's private chat".
func (c *Channel) SetChatTarget(chatID int64) {
	c.chatMu.Lock()
	c.chatTarget = chatID
	c.chatMu.Unlock()
}

// chatTargetLocked returns the effective screen target: the per-request chat
// when set, otherwise the owner's private chat.
func (c *Channel) chatTargetLocked() int64 {
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	if c.chatTarget != 0 {
		return c.chatTarget
	}
	return c.ownerID
}

// SetAuthorizer replaces the single-owner gate with an accounts lookup.
// When installed, senders who fail the check get a friendly notice with a
// contact button instead of being silently dropped. Rate limited per user.
func (c *Channel) SetAuthorizer(lookup func(userID int64) (authorized bool),
	developerID int64,
	onFirstContact func(userID int64, username, displayName string)) {
	c.lastNotice = make(map[int64]time.Time)
	c.authorize = func(userID int64) (struct{}, bool) {
		var s struct{}
		return s, lookup(userID)
	}
	c.onFirstContact = onFirstContact
	c.rejectUnauthorized = func(ctx context.Context, from *models.User, chatID int64) {
		c.sendUnauthorizedNotice(ctx, from, chatID, developerID)
	}
}

// noticeCooldown keeps the notice to at most one per user per 5 minutes.
const noticeCooldown = 5 * time.Minute

func (c *Channel) sendUnauthorizedNotice(ctx context.Context, from *models.User, chatID, developerID int64) {
	c.mu.Lock()
	if c.lastNotice == nil {
		c.lastNotice = make(map[int64]time.Time)
	}
	if time.Since(c.lastNotice[from.ID]) < noticeCooldown {
		c.mu.Unlock()
		log.Debug().Int64("user", from.ID).Msg("unauthorized notice suppressed (cooldown)")
		return
	}
	c.lastNotice[from.ID] = time.Now()
	c.mu.Unlock()

	name := ""
	if from != nil {
		name = strings.TrimSpace(from.FirstName + " " + from.LastName)
	}
	greeting := ""
	if name != "" {
		greeting = "Hi " + name + "! "
	}
	text := greeting + "you are not authorized to use this bot yet.\n\n" +
		"Access is by invitation — ask the developer to add your Telegram account, then send any message to continue."

	var b strings.Builder
	if text != "" {
		b.WriteString("<p>" + rich.EscapeHTML(text) + "</p>")
	}
	devURL := fmt.Sprintf("tg://user?id=%d", developerID)
	b.WriteString(rich.ButtonRow([]map[string]string{
		{"type": "url", "style": "primary", "url": devURL, "label": "🛠 Contact developer"},
	}, "center"))
	if _, err := c.client.SendRichMessage(ctx, chatID, "html", b.String(), false, false); err != nil {
		log.Warn().Err(err).Msg("unauthorized notice send failed")
	}
	if from != nil {
		log.Info().Int64("user", from.ID).Str("username", from.Username).Msg("unauthorized sender notice sent")
	}
}

// SetLargeDownload installs the MTProto download bridge so user-sent files
// (Bot API file_ids) can be fetched beyond the 20 MB Bot API limit.
func (c *Channel) SetLargeDownload(fn func(ctx context.Context, fileID string) ([]byte, error)) {
	c.client.SetLargeDownload(fn)
}

// SetLargeSend installs the MTProto send bridge for documents the Bot API
// rejects (>50 MB uploads).
func (c *Channel) SetLargeSend(fn func(ctx context.Context, chatID int64, filename string, data []byte, caption string) error) {
	c.client.SetLargeSend(fn)
}

// SetPeerLearner installs a callback invoked for each incoming owner message
// so the MTProto layer can cache the user's access hash (needed to target
// the chat for >50 MB sends). No-op when unset.
func (c *Channel) SetPeerLearner(fn func(chatID, accessHash int64)) {
	c.peerLearner = fn
}

// rememberPeer routes the peer learning to the installed callback.
// The Bot API User type carries no access hash, so this is only populated
// when the MTProto update stream feeds it — see mtg.updateCatcher. Here it
// is a hook point; the channel calls it with what it has.
func (c *Channel) rememberPeer(userID int64) {
	if c.peerLearner != nil {
		// The access hash itself comes from the MTProto update stream, not
		// Bot API updates; passing 0 would poison the cache. The MTProto
		// layer learns peers on its own via updateCatcher — this hook stays
		// for transports that DO carry the hash.
		_ = userID
	}
}

func (c *Channel) Name() string   { return "telegram" }
func (c *Channel) OwnerID() int64 { return c.ownerID }

func (c *Channel) OwnerReplier() transport.Replier {
	return c.newReplier(c.ownerID)
}

func (c *Channel) newReplier(chatID int64) *replier {
	return &replier{ch: c, chatID: chatID}
}

// NewReplierForThread returns a Replier that, when it sends text, will
// visually thread under the given replyToID. The thread is only set on
// the *first* message in the chunk; subsequent chunks are sent as
// continuations without the thread marker.
func (c *Channel) NewReplierForThread(chatID, replyToID int64) transport.Replier {
	return &replier{ch: c, chatID: chatID, replyToID: replyToID, firstReply: true}
}

func (c *Channel) Run(ctx context.Context, handler channel.Handler) error {
	c.handler = handler

	cmds := make([]models.BotCommand, 0, len(channel.MenuCommands()))
	for _, pair := range channel.MenuCommands() {
		cmds = append(cmds, models.BotCommand{Command: pair[0], Description: pair[1]})
	}
	c.client.SetMyCommands(ctx, cmds)

	// Grace period so the previous instance can finish its last getUpdates
	// long-poll and exit after SIGTERM. Poll timeout is ~10s; default grace
	// covers one full poll + platform stop lag.
	grace := pollGracePeriod()
	if grace > 0 {
		log.Info().
			Dur("grace", grace).
			Int64("owner_id", c.ownerID).
			Msg("telegram: waiting before polling so prior instance can release getUpdates")
		timer := time.NewTimer(grace)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}

	// Ensure long-polling mode; drop queued updates from the old instance.
	if err := c.client.DeleteWebhook(ctx, true); err != nil {
		log.Warn().Err(err).Msg("telegram: DeleteWebhook failed (continuing)")
	}

	// Signal readiness only once we are about to own getUpdates. Platforms
	// that probe /ready will keep the old instance until then.
	if c.onReady != nil {
		c.onReady()
	}

	log.Info().Int64("owner_id", c.ownerID).Msg("telegram bot polling started")
	c.client.Start(ctx)
	// Drop pending updates on shutdown so the next instance starts clean.
	if ctx.Err() != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = c.client.DeleteWebhook(stopCtx, true)
		cancel()
	}
	return ctx.Err()
}

// pollGracePeriod returns how long to wait before getUpdates after startup.
// Override with AWAKI_POLL_GRACE_SEC (seconds). Default 25. Set 0 to disable.
func pollGracePeriod() time.Duration {
	const defaultSec = 25
	v := os.Getenv("AWAKI_POLL_GRACE_SEC")
	if v == "" {
		return defaultSec * time.Second
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return defaultSec * time.Second
	}
	return time.Duration(n) * time.Second
}
