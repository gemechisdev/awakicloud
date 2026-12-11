//go:build nogotd

package mtg

import (
	"context"
)

// HTTPClient is the subset of the HTTP storage API the Hybrid needs.
type HTTPClient interface {
	SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error)
	DownloadFile(ctx context.Context, fileID string) ([]byte, error)
	DeleteMessage(ctx context.Context, chatID int64, messageID int) error
	PinMessage(ctx context.Context, chatID int64, messageID int) error
	GetChatPinnedFile(ctx context.Context, chatID int64) (caption, fileID string, msgID int, err error)
	SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error)
}

// Hybrid is a no-op passthrough for nogotd builds.
type Hybrid struct{ http HTTPClient }

// NewHybrid returns a passthrough.
func NewHybrid(httpClient HTTPClient, mgr *Manager) *Hybrid { return &Hybrid{http: httpClient} }

func (h *Hybrid) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error) {
	return h.http.SendDocument(ctx, chatID, filename, data, caption)
}
func (h *Hybrid) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	return h.http.DownloadFile(ctx, fileID)
}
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
