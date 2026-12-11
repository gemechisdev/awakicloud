//go:build !nogotd

package mtg

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Manager owns a process-lifetime MTProto connection. It starts the client
// lazily on the first Download/Send call and reuses it for the life of the
// process. Run must be non-blocking for callers: the first call waits for
// the connection to come up (bounded by startTimeout), later calls reuse it.
//
// Why a manager: the MTProto client must stay connected (its Run blocks for
// the connection lifetime), but the storage layer calls it from many
// goroutines at unpredictable times (bootstrap, syncer flush, project
// restore). A single connection, started once and shared, is the cheapest
// correct shape — one session, one set of keepalives, no auth races.
type Manager struct {
	token       string
	apiID       int
	apiHash     string
	sessionPath string

	mu       sync.Mutex
	svc      *Service
	starting bool
	startErr error
	ready    chan struct{}
	// readyOnce guards close(ready): Run's success path and the error
	// handler below can both reach the close, and a double close panics.
	readyOnce sync.Once
}

// NewManager creates a lazy MTProto connection manager. Call Start at boot
// (non-blocking) or let the first use trigger it.
func NewManager(token string, apiID int, apiHash, sessionPath string) *Manager {
	return &Manager{token: token, apiID: apiID, apiHash: apiHash, sessionPath: sessionPath}
}

// Start begins connecting in the background. Non-blocking. Call Ready/Wait
// to synchronize, or just use the service — the first call waits.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.starting || m.svc != nil {
		m.mu.Unlock()
		return
	}
	m.starting = true
	m.ready = make(chan struct{})
	m.mu.Unlock()

	go func() {
		err := Run(ctx, m.token, m.apiID, m.apiHash, m.sessionPath, func(runCtx context.Context, svc *Service) error {
			m.mu.Lock()
			m.svc = svc
			m.startErr = nil
			m.mu.Unlock()
			m.readyOnce.Do(func() { close(m.ready) })
			log.Info().Msg("mtg: manager connection ready")

			// Block until ctx is done, keeping the connection alive.
			<-runCtx.Done()
			return nil
		})
		if err != nil {
			m.mu.Lock()
			m.startErr = err
			m.mu.Unlock()
			m.readyOnce.Do(func() { close(m.ready) })
			log.Error().Err(err).Msg("mtg: connection failed")
		}
	}()
}

// Wait blocks until the connection is ready or the timeout elapses.
// Returns the service or an error.
func (m *Manager) Wait(timeout time.Duration) (*Service, error) {
	m.mu.Lock()
	ready, svc := m.ready, m.svc
	m.mu.Unlock()

	if svc != nil {
		return svc, nil
	}
	if ready == nil {
		// Start was never called — do it now on the caller's goroutine.
		m.Start(context.Background())
		m.mu.Lock()
		ready = m.ready
		m.mu.Unlock()
	}

	select {
	case <-ready:
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.svc != nil {
			return m.svc, nil
		}
		return nil, fmt.Errorf("mtg: connection failed: %v", m.startErr)
	case <-time.After(timeout):
		return nil, fmt.Errorf("mtg: connection not ready within %s", timeout)
	}
}

// API returns a ready MTAPI or an error. This is what storage code calls.
// The waitTimeout is generous on the first call (cold start), cheap after.
func (m *Manager) API(ctx context.Context) (MTAPI, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return m.Wait(30 * time.Second)
}
