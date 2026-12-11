//go:build nogotd

package mtg

import (
	"context"
	"fmt"
	"time"
)

// Manager is a no-op placeholder for nogotd builds.
type Manager struct{}

// NewManager creates a stub manager.
func NewManager(token string, apiID int, apiHash, sessionPath string) *Manager { return &Manager{} }

// Start is a no-op.
func (m *Manager) Start(ctx context.Context) {}

// Wait always errors in nogotd builds.
func (m *Manager) Wait(timeout time.Duration) (*Service, error) {
	return nil, fmt.Errorf("mtg: MTProto not included in this build")
}

// API always errors in nogotd builds.
func (m *Manager) API(ctx context.Context) (MTAPI, error) {
	return nil, fmt.Errorf("mtg: MTProto not included in this build")
}
