//go:build nogotd

// Package mtg — build-tag stub for non-MTProto builds.
package mtg

import (
	"context"
	"fmt"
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

// Run is unavailable in nogotd builds.
func Run(ctx context.Context, token string, apiID int, apiHash, sessionPath string, fn func(context.Context, *Service) error) error {
	return fmt.Errorf("mtg: MTProto not included in this build (rebuild without -tags nogotd)")
}

// Service is a no-op placeholder for stub builds.
type Service struct{}

var _ MTAPI = (*Service)(nil)

func (s *Service) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (int, string, error) {
	return 0, "", fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	return nil, fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) DownloadBotFileID(ctx context.Context, fileID string) ([]byte, error) {
	return nil, fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) SendDocumentToChat(ctx context.Context, chatID int64, filename string, data []byte, caption string) error {
	return fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) RememberPeer(chatID, accessHash int64) {}
func (s *Service) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	return fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) PinMessage(ctx context.Context, chatID int64, messageID int) error {
	return fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) GetChatPinnedFile(ctx context.Context, chatID int64) (string, string, int, error) {
	return "", "", 0, fmt.Errorf("mtg: MTProto not included in this build")
}
func (s *Service) SendOrEditText(ctx context.Context, chatID int64, text string, editMsgID int) (int, error) {
	return 0, fmt.Errorf("mtg: MTProto not included in this build")
}
