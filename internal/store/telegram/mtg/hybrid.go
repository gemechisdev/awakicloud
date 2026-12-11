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
// *telegram.DBSyncAPI satisfies it.
type HTTPClient interface {
	SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error)
	DownloadFile(ctx context.Context, fileID string) ([]byte, error)
	DeleteMessage(ctx context.Context, chatID int64, messageID int) error
	PinMessage(ctx context.Context, chatID int64, messageID int) error
	GetChatPinnedFile(ctx context.Context, chatID int64) (caption, fileID string, msgID int, err error)
	SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error)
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

// DownloadFile fetches by id, choosing the transport automatically.
func (h *Hybrid) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	if h.mgr != nil && isMTToken(fileID) {
		svc, err := h.mgr.API(ctx)
		if err != nil {
			return nil, fmt.Errorf("mtg hybrid: mtproto unavailable: %w", err)
		}
		return svc.DownloadFile(ctx, fileID)
	}
	return h.http.DownloadFile(ctx, fileID)
}

// SendDocument uploads via MTProto when available (so the file comes back
// with an mtg token and can be downloaded at any size), else HTTP.
func (h *Hybrid) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error) {
	if h.mgr != nil {
		svc, err := h.mgr.API(ctx)
		if err == nil {
			msgID, fileID, serr := svc.SendDocument(ctx, chatID, filename, data, caption)
			if serr == nil {
				return msgID, fileID, nil
			}
			// Fall through to HTTP only for small payloads: a >20 MB upload
			// would "succeed" on HTTP but could never be downloaded again.
			if len(data) <= 19<<20 {
				return h.http.SendDocument(ctx, chatID, filename, data, caption)
			}
			return 0, "", fmt.Errorf("mtg hybrid: mtproto send failed and payload too large for HTTP fallback: %w", serr)
		}
	}
	return h.http.SendDocument(ctx, chatID, filename, data, caption)
}

// The remaining operations are transport-agnostic (no file bytes): keep them
// on the HTTP client, which has always handled them fine. Pinning semantics
// differ slightly between the two, and the HTTP client's behavior is what
// the syncer's manifest recovery logic expects.

func (h *Hybrid) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	return h.http.DeleteMessage(ctx, chatID, messageID)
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
