//go:build !nogotd

package mtg

import (
	"context"
	"encoding/hex"
	"fmt"
)

// Hybrid wraps the HTTP Bot API client and the MTProto service behind one
// interface. It routes each download by file-id shape:
//   - 32-hex-char tokens are mtg-minted (MTProto only) → MTProto, no size limit
//   - anything else is a legacy Bot API file_id → HTTP client, 20 MB limit
//
// This lets old data (snapshots, archives uploaded before MTProto) keep
// restoring with zero migration, while everything uploaded after the switch
// rides the unlimited path.
type Hybrid struct {
	http HTTPClient
	mgr  *Manager
}

// HTTPClient is the subset of the HTTP storage API the Hybrid needs.
// *telegram.DBSyncAPI satisfies it (DeleteMessage arrives via the optional
// messageDeleter interface below).
type HTTPClient interface {
	SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error)
	DownloadFile(ctx context.Context, fileID string) ([]byte, error)
	PinMessage(ctx context.Context, chatID int64, messageID int) error
	GetChatPinnedFile(ctx context.Context, chatID int64) (caption, fileID string, msgID int, err error)
	SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error)
}

// messageDeleter is implemented by HTTP clients that can delete messages.
type messageDeleter interface {
	DeleteMessage(ctx context.Context, chatID int64, messageID int) error
}

// NewHybrid combines the HTTP client (small/legacy files) with the MTProto
// manager (large files). mgr may be nil — then everything goes over HTTP.
func NewHybrid(httpClient HTTPClient, mgr *Manager) *Hybrid {
	return &Hybrid{http: httpClient, mgr: mgr}
}

// isMTToken reports whether fileID is a token minted by mtg.SendDocument.
// Hex 32 chars = 16 bytes = 8B doc ID || 8B access hash.
func isMTToken(fileID string) bool {
	if len(fileID) != 32 {
		return false
	}
	_, err := hex.DecodeString(fileID)
	return err == nil
}

// sizeThreshold is the payload size above which SendDocument uses MTProto.
// Below it, HTTP is preferred: the file comes back with a Bot API file_id,
// which the pinned-manifest recovery path (HTTP getChat) can read directly.
// Above it, HTTP uploads would be unrecoverable (>20 MB download limit),
// so MTProto is the only correct transport.
const sizeThreshold = 19 << 20

// DownloadFile fetches by id, choosing the transport automatically.
//   - mtg tokens (32 hex) → MTProto
//   - Bot API file_ids → MTProto when decodable (removes the 20 MB wall for
//     any legacy id, e.g. a large file uploaded before MTProto was enabled
//     or referenced through the HTTP pinned-message path), HTTP otherwise.
func (h *Hybrid) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	if h.mgr != nil {
		svc, err := h.mgr.API(ctx)
		if err == nil {
			if isMTToken(fileID) {
				return svc.DownloadFile(ctx, fileID)
			}
			if CanDownloadBotFileID(fileID) {
				return svc.DownloadBotFileID(ctx, fileID)
			}
		}
		// MTProto unavailable: fall through to HTTP for anything small
		// enough, and let >20 MB fail loudly rather than silently.
	}
	return h.http.DownloadFile(ctx, fileID)
}

// DownloadBotFileID downloads a file by a Bot API file_id (the kind that
// arrives in user messages). When the MTProto manager is available it
// decodes the file id locally and downloads over MTProto — no 20 MB limit.
// Falls back to HTTP when MTProto is off or the id is not decodable.
func (h *Hybrid) DownloadBotFileID(ctx context.Context, fileID string) ([]byte, error) {
	if h.mgr != nil && CanDownloadBotFileID(fileID) {
		svc, err := h.mgr.API(ctx)
		if err != nil {
			return nil, fmt.Errorf("mtg hybrid: mtproto unavailable for bot file id download: %w", err)
		}
		return svc.DownloadBotFileID(ctx, fileID)
	}
	// Not decodable as a Bot API file id, or MTProto disabled entirely —
	// let the HTTP client handle it (≤20 MB, as before).
	return h.http.DownloadFile(ctx, fileID)
}

// SendDocument uploads via the transport that keeps the payload recoverable:
//   - ≤19 MB → HTTP: the file gets a Bot API file_id, which the pinned-manifest
//     recovery path (HTTP getChat + download) can read directly. Small files
//     gain nothing from MTProto and would lose that interoperability.
//   - >19 MB → MTProto: HTTP uploads beyond 20 MB can never be downloaded
//     again by a bot, so MTProto is the only correct transport. On MTProto
//     failure, an error is returned — a >19 MB HTTP "success" would be a
//     silent data-loss trap.
func (h *Hybrid) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error) {
	if h.mgr != nil && len(data) > sizeThreshold {
		svc, err := h.mgr.API(ctx)
		if err != nil {
			return 0, "", fmt.Errorf("mtg hybrid: payload %d bytes needs MTProto (HTTP could never download it back) and mtproto is unavailable: %w", len(data), err)
		}
		return svc.SendDocument(ctx, chatID, filename, data, caption)
	}
	return h.http.SendDocument(ctx, chatID, filename, data, caption)
}

// RememberPeer caches an MTProto peer (from an incoming update) so large
// sends can target that chat later. No-op without MTProto.
func (h *Hybrid) RememberPeer(chatID, accessHash int64) {
	if h.mgr == nil {
		return
	}
	if svc, err := h.mgr.API(context.Background()); err == nil {
		svc.RememberPeer(chatID, accessHash)
	}
}

// SendLargeDocument sends a document over MTProto when it exceeds the Bot
// API 50 MB upload cap.
func (h *Hybrid) SendLargeDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) error {
	if h.mgr == nil {
		return fmt.Errorf("mtproto transport not enabled; cannot send files >50 MB")
	}
	svc, err := h.mgr.API(ctx)
	if err != nil {
		return err
	}
	return svc.SendDocumentToChat(ctx, chatID, filename, data, caption)
}

// The remaining operations are transport-agnostic (no file bytes): keep them
// on the HTTP client, which has always handled them fine. Pinning semantics
// differ slightly between the two, and the HTTP client's behavior is what
// the syncer's manifest recovery logic expects.

func (h *Hybrid) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	if md, ok := h.http.(messageDeleter); ok {
		return md.DeleteMessage(ctx, chatID, messageID)
	}
	return nil
}

func (h *Hybrid) PinMessage(ctx context.Context, chatID int64, messageID int) error {
	return h.http.PinMessage(ctx, chatID, messageID)
}

func (h *Hybrid) GetChatPinnedFile(ctx context.Context, chatID int64) (string, string, int, error) {
	return h.http.GetChatPinnedFile(ctx, chatID)
}

func (h *Hybrid) SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error) {
	return h.http.SendOrEditText(ctx, chatID, text, editMsgID)
}
