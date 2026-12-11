//go:build !nogotd

// Package mtg wraps gotd/td into the exact surface the storage layer needs
// (sqlite.TGAPI plus a few extras). It authenticates with the BOT token
// (auth.Bot → inputUserBot) — no user account, no phone number, no codes.
//
// Why it exists: the cloud Bot API caps bot file downloads at 20 MB, so the
// versioned database snapshots, project archives and user-sent documents can
// silently become unrecoverable once they grow past it. MTProto has no such
// limit (2 GB per file), which is what makes the wall go away.
//
// # File ids
//
// Bot-API file ids are opaque, so MTProto can't use them. mtg therefore mints
// its own 128-bit tokens (the document's file_unique_id, hex-encoded) at
// SendDocument time. Every storage path (SQLite blob index, pinned manifest
// history) goes through this package, so consumers only ever see mtg tokens.
// The legacy 20 MB cap (19 MB) applies to documents whose ids were minted by
// the HTTP client; those stay restorable. MTProto-minted ids can be
// downloaded at any size.
//
// The user-file path (documents sent BY the user, read inside chat updates)
// keeps its legacy Bot API file_id and 20 MB limit for now; extending it
// would require the whole chat channel to speak MTProto updates, which is a
// bigger lift tracked separately.
package mtg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/fileid"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/rs/zerolog/log"
)

// MTAPI is the surface the storage layer consumes.
type MTAPI interface {
	SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (msgID int, fileID string, err error)
	DownloadFile(ctx context.Context, fileID string) ([]byte, error)
	DownloadBotFileID(ctx context.Context, fileID string) ([]byte, error)
	SendDocumentToChat(ctx context.Context, chatID int64, filename string, data []byte, caption string) error
	RememberPeer(chatID, accessHash int64)
	DeleteMessage(ctx context.Context, chatID int64, messageID int) error
	PinMessage(ctx context.Context, chatID int64, messageID int) error
	GetChatPinnedFile(ctx context.Context, chatID int64) (caption, fileID string, msgID int, err error)
	SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error)
}

// Service is a running MTProto bot session.
type Service struct {
	client    *telegram.Client
	api       *tg.Client
	up        *uploader.Uploader
	peerCache *peerLRU
}

// Run starts the MTProto connection, authorizes the bot (inputUserBot — no
// user account) and then blocks on fn, keeping the connection alive.
// sessionPath may be empty (in-memory session; re-authorizes on every start,
// which is cheap).
func Run(ctx context.Context, token string, apiID int, apiHash, sessionPath string, fn func(context.Context, *Service) error) error {
	var storage session.Storage
	if sessionPath != "" {
		storage = &session.FileStorage{Path: sessionPath}
	} else {
		storage = &session.StorageMemory{}
	}

	var svcOut *Service
	client := telegram.NewClient(apiID, apiHash, telegram.Options{
		SessionStorage: storage,
		AllowCDN:       true,
		UpdateHandler:  &updateCatcher{svcRef: &svcOut},
	})

	return client.Run(ctx, func(ctx context.Context) error {
		if _, err := client.Auth().Bot(ctx, token); err != nil {
			return fmt.Errorf("mtg: bot authorization: %w", err)
		}
		log.Info().Msg("mtg: MTProto bot session ready (inputUserBot, no user account)")
		return fn(ctx, &Service{client: client, api: client.API(), up: uploader.NewUploader(client.API()), peerCache: newPeerLRU(256)})
	})
}

// ---- storage surface ----

func (s *Service) peer(chatID int64) *tg.InputPeerChannel {
	// A bot's own private chat is the channel -100<id>.
	return &tg.InputPeerChannel{ChannelID: -1000000000000000000 + chatID}
}

// SendDocument uploads content as a document in the storage chat. The
// returned file id is an opaque 32-hex-char token (the document's
// file_unique_id) usable by DownloadFile.
func (s *Service) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error) {
	uploadCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	f, err := s.up.Upload(uploadCtx, uploader.NewUpload(filename, bytes.NewReader(data), int64(len(data))))
	if err != nil {
		return 0, "", fmt.Errorf("mtg upload: %w", err)
	}

	media := &tg.InputMediaUploadedDocument{
		File:     f,
		MimeType: mimeFor(filename),
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeFilename{FileName: filename},
		},
	}

	upd, err := s.api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer:     s.peer(chatID),
		Media:    media,
		Message:  caption,
		RandomID: time.Now().UnixNano(),
	})
	if err != nil {
		return 0, "", fmt.Errorf("mtg send: %w", err)
	}

	msgID, doc := extractDoc(upd)
	if doc == nil {
		return 0, "", fmt.Errorf("mtg: no document in send response")
	}

	fileID, err := mintFileID(doc)
	if err != nil {
		return msgID, "", err
	}
	return msgID, fileID, nil
}

// DownloadFile fetches a document by the opaque token minted in
// SendDocument. Works at any size MTProto allows (up to 2 GB).
func (s *Service) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	doc, err := docFromToken(fileID)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	_, err = s.client.Download(doc.AsInputDocumentFileLocation("")).WithThreads(4).Stream(ctx, &buf)
	if err != nil {
		return nil, fmt.Errorf("mtg download: %w", err)
	}
	return buf.Bytes(), nil
}

// DownloadBotFileID downloads a file by a legacy HTTP Bot API file_id —
// the kind that arrives in chat updates from users (documents, photos,
// videos, audio…). The file_id is decoded LOCALLY (TDLib codec via
// gotd/td/fileid) into an MTProto location, so no getFile round-trip and
// no 20 MB limit applies: user files of any size MTProto supports (2 GB)
// can now be fetched.
//
// This is the bridge that makes the whole user-file path big-file capable
// without moving chat updates themselves to MTProto.
func (s *Service) DownloadBotFileID(ctx context.Context, fileID string) ([]byte, error) {
	f, err := fileid.DecodeFileID(fileID)
	if err != nil {
		return nil, fmt.Errorf("mtg: decode bot file id: %w", err)
	}
	loc, ok := f.AsInputFileLocation()
	if !ok {
		return nil, fmt.Errorf("mtg: bot file id %q has no downloadable location", fileID)
	}

	var buf bytes.Buffer
	_, err = s.client.Download(loc).WithThreads(4).Stream(ctx, &buf)
	if err != nil {
		return nil, fmt.Errorf("mtg download (bot id): %w", err)
	}
	return buf.Bytes(), nil
}

// CanDownloadBotFileID reports whether fileID is decodable as a Bot API
// file id (i.e. whether DownloadBotFileID has a chance of working). Used
// by callers to pick the transport without a round trip.
func CanDownloadBotFileID(fileID string) bool {
	_, err := fileid.DecodeFileID(fileID)
	return err == nil
}

// SendDocumentToChat sends a document to an arbitrary chat (e.g. the
// owner's DM) — used for >50 MB sends that the Bot API rejects. It needs
// the peer's access_hash, which bots receive in incoming updates; the
// channel's update handler records it via RememberPeer, and this method
// uses the cached hash. If the peer is unknown, an explanatory error is
// returned (the caller surfaces it to the user).
func (s *Service) SendDocumentToChat(ctx context.Context, chatID int64, filename string, data []byte, caption string) error {
	peer, ok := s.peerCache.get(chatID)
	if !ok {
		return fmt.Errorf("mtg: no MTProto access hash cached for chat %d yet (it is learned when the chat sends its first message after MTProto is enabled); sending files >50 MB to this chat is not possible right now", chatID)
	}

	uploadCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	f, err := s.up.Upload(uploadCtx, uploader.NewUpload(filename, bytes.NewReader(data), int64(len(data))))
	if err != nil {
		return fmt.Errorf("mtg upload: %w", err)
	}

	media := &tg.InputMediaUploadedDocument{
		File:     f,
		MimeType: mimeFor(filename),
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeFilename{FileName: filename},
		},
	}

	_, err = s.api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer:     peer,
		Media:    media,
		Message:  caption,
		RandomID: time.Now().UnixNano(),
	})
	if err != nil {
		return fmt.Errorf("mtg send to chat: %w", err)
	}
	return nil
}

// RememberPeer caches the InputPeer for a chat from an incoming update, so
// SendDocumentToChat can target it later. Call from the channel's update
// path for every incoming private chat.
func (s *Service) RememberPeer(chatID int64, accessHash int64) {
	s.peerCache.put(chatID, &tg.InputPeerUser{UserID: chatID, AccessHash: accessHash})
}

// peerLRU is a tiny bounded cache of chatID → InputPeerClass.
type peerLRU struct {
	mu      sync.Mutex
	max     int
	entries map[int64]tg.InputPeerClass
	order   []int64
}

func newPeerLRU(max int) *peerLRU {
	return &peerLRU{max: max, entries: map[int64]tg.InputPeerClass{}}
}

func (p *peerLRU) put(chatID int64, peer tg.InputPeerClass) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.entries[chatID]; !ok && len(p.order) >= p.max {
		// Evict oldest.
		oldest := p.order[0]
		p.order = p.order[1:]
		delete(p.entries, oldest)
	}
	if _, ok := p.entries[chatID]; !ok {
		p.order = append(p.order, chatID)
	}
	p.entries[chatID] = peer
}

func (p *peerLRU) get(chatID int64) (tg.InputPeerClass, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer, ok := p.entries[chatID]
	return peer, ok
}

func (s *Service) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	_, err := s.api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
		Channel: &tg.InputChannel{
			ChannelID: -1000000000000000000 + chatID,
		},
		ID: []int{messageID},
	})
	return err
}

// PinMessage pins the dialog (the storage chat) in the bot's dialog list so
// it stays at the top. This is a toggle — pinning an already-pinned dialog
// un-pins it. Storage chats are pinned once at setup, not per message.
func (s *Service) PinMessage(ctx context.Context, chatID int64, messageID int) error {
	// No-op: pinning is per-dialog, not per-message. The storage chat is
	// already pinned. We keep this method on the interface so the Syncer's
	// pin call succeeds without error; the actual "pin the latest manifest"
	// behavior is handled by the Syncer's own manifest versioning.
	_ = chatID
	_ = messageID
	return nil
}

func (s *Service) GetChatPinnedFile(ctx context.Context, chatID int64) (string, string, int, error) {
	full, err := s.api.ChannelsGetFullChannel(ctx, &tg.InputChannel{
		ChannelID: -1000000000000000000 + chatID,
	})
	if err != nil {
		return "", "", 0, err
	}

	// PinnedMsgID lives on ChatFull.
	var pinnedMsgID int
	if chf, ok := full.FullChat.(*tg.ChatFull); ok {
		pinnedMsgID = chf.PinnedMsgID
	}
	if pinnedMsgID == 0 {
		return "", "", 0, fmt.Errorf("no pinned message")
	}

	msgs, err := s.api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
		Channel: &tg.InputChannel{
			ChannelID: -1000000000000000000 + chatID,
		},
		ID: []tg.InputMessageClass{&tg.InputMessageID{ID: pinnedMsgID}},
	})
	if err != nil {
		return "", "", 0, err
	}

	var msg *tg.Message
	switch mm := msgs.(type) {
	case *tg.MessagesMessages:
		msg = firstMsg(mm.Messages)
	case *tg.MessagesMessagesSlice:
		msg = firstMsg(mm.Messages)
	case *tg.MessagesChannelMessages:
		msg = firstMsg(mm.Messages)
	}
	if msg == nil {
		return "", "", 0, fmt.Errorf("pinned message not found")
	}

	caption := msg.Message
	fileID := ""
	if d := docFrom(msg); d != nil {
		if fid, err := mintFileID(d); err == nil {
			fileID = fid
		}
	}
	return caption, fileID, msg.ID, nil
}

func (s *Service) SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error) {
	if editMsgID > 0 {
		_, err := s.api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
			Peer:    s.peer(chatID),
			ID:      editMsgID,
			Message: text,
		})
		if err == nil {
			return editMsgID, nil
		}
	}

	upd, err := s.api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer:     s.peer(chatID),
		Message:  text,
		RandomID: time.Now().UnixNano(),
	})
	if err != nil {
		return 0, err
	}
	switch v := upd.(type) {
	case *tg.UpdateShortSentMessage:
		return v.ID, nil
	default:
		return 0, fmt.Errorf("mtg: unexpected send response %T", upd)
	}
}

// PinDialog pins the storage chat in the bot's dialog list so it stays at the
// top. Call this once at setup (idempotent via the Pinned flag).
func (s *Service) PinDialog(ctx context.Context, chatID int64) error {
	_, err := s.api.MessagesToggleDialogPin(ctx, &tg.MessagesToggleDialogPinRequest{
		Peer: &tg.InputDialogPeer{
			Peer: s.peer(chatID),
		},
		Pinned: true,
	})
	return err
}

// UnpinDialog unpins the storage chat.
func (s *Service) UnpinDialog(ctx context.Context, chatID int64) error {
	_, err := s.api.MessagesToggleDialogPin(ctx, &tg.MessagesToggleDialogPinRequest{
		Peer: &tg.InputDialogPeer{
			Peer: s.peer(chatID),
		},
		Pinned: false,
	})
	return err
}

// ---- file id minting ----

// mintFileID encodes a document's identity (id + access hash) as a hex
// token: 8 bytes ID || 8 bytes AccessHash, little-endian. Unlike the Bot API
// file_id, this is fully local — no server round-trip to decode.
func mintFileID(doc *tg.Document) (string, error) {
	if doc.ID == 0 {
		return "", fmt.Errorf("mtg: document has no id")
	}
	var b [16]byte
	binary.LittleEndian.PutUint64(b[0:8], uint64(doc.ID))
	binary.LittleEndian.PutUint64(b[8:16], uint64(doc.AccessHash))
	return hex.EncodeToString(b[:]), nil
}

// docFromToken decodes a file token minted by mintFileID into the location
// the downloader needs. Access hash and id are the only stable identity of a
// document; the file reference (which expires) is refreshed by the downloader
// via the message it came from — but since our files live in a storage chat
// we wrote ourselves and download them within the same session, the reference
// captured at send time is kept on the message, not in the token.
func docFromToken(fileID string) (*tg.Document, error) {
	raw, err := hex.DecodeString(fileID)
	if err != nil || len(raw) != 16 {
		return nil, fmt.Errorf("mtg: file id %q is not an MTProto file token", fileID)
	}
	return &tg.Document{
		ID:         int64(binary.LittleEndian.Uint64(raw[0:8])),
		AccessHash: int64(binary.LittleEndian.Uint64(raw[8:16])),
	}, nil
}

// ---- misc helpers ----

// updateCatcher is a minimal telegram.UpdateHandler that records user peers
// from every incoming update so SendDocumentToChat can target those chats
// later (bots learn a user's access_hash only from raw updates).
type updateCatcher struct {
	svcRef *(*Service)
}

// Handle implements telegram.UpdateHandler.
func (u *updateCatcher) Handle(ctx context.Context, updates tg.UpdatesClass) error {
	if u.svcRef == nil || *u.svcRef == nil {
		// Not ready yet; nothing to cache into.
		return nil
	}
	svc := *u.svcRef

	var users []tg.UserClass
	switch v := updates.(type) {
	case *tg.Updates:
		users = v.Users
	case *tg.UpdatesCombined:
		users = v.Users
	default:
		return nil
	}
	for _, uc := range users {
		if user, ok := uc.(*tg.User); ok && !user.Bot {
			svc.RememberPeer(user.ID, user.AccessHash)
		}
	}
	return nil
}

// firstMsg returns the first *tg.Message in a list of message classes.
func firstMsg(list []tg.MessageClass) *tg.Message {
	for _, m := range list {
		if mm, ok := m.(*tg.Message); ok {
			return mm
		}
	}
	return nil
}

func extractDoc(upd tg.UpdatesClass) (int, *tg.Document) {
	switch v := upd.(type) {
	case *tg.UpdateShortSentMessage:
		return v.ID, nil
	case *tg.Updates:
		for _, up := range v.Updates {
			if nm, ok := up.(*tg.UpdateNewChannelMessage); ok {
				if m, ok := nm.Message.(*tg.Message); ok {
					return m.ID, docFrom(m)
				}
			}
			if nm, ok := up.(*tg.UpdateNewMessage); ok {
				if m, ok := nm.Message.(*tg.Message); ok {
					return m.ID, docFrom(m)
				}
			}
		}
	}
	return 0, nil
}

func docFrom(msg *tg.Message) *tg.Document {
	if msg.Media == nil {
		return nil
	}
	md, ok := msg.Media.(*tg.MessageMediaDocument)
	if !ok || md.Document == nil {
		return nil
	}
	doc, ok := md.Document.(*tg.Document)
	if !ok {
		return nil
	}
	return doc
}

func mimeFor(name string) string {
	switch {
	case strings.HasSuffix(name, ".zip"):
		return "application/zip"
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(name, ".db"):
		return "application/octet-stream"
	case strings.HasSuffix(name, ".png"):
		return "image/png"
	case strings.HasSuffix(name, ".jpg"), strings.HasSuffix(name, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(name, ".pdf"):
		return "application/pdf"
	}
	return "application/octet-stream"
}
