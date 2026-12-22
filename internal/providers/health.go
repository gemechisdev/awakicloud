package providers

// Model health is the outcome of the last real request per model, kept in
// model_health.json next to providers.json. It is advisory and local only.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// HealthState summarises the last outcome.
type HealthState string

const (
	HealthOK      HealthState = "ok"
	HealthLimited HealthState = "limited" // temporary: limits, quota, timeouts, overload
	HealthFailed  HealthState = "failed"  // needs a change: key, model id, bad request
)

// Health is the record of one model.
type Health struct {
	ModelID string      `json:"model_id"` // wire id the result belongs to
	State   HealthState `json:"state"`
	Reason  string      `json:"reason,omitempty"`
	At      time.Time   `json:"at"`
	LastOK  time.Time   `json:"last_ok,omitempty"`
	Fails   int         `json:"fails,omitempty"` // consecutive
}

const healthSaveEvery = time.Minute

// RecordHealth stores the outcome of a request. A cancelled request says
// nothing about the model and is ignored.
func (s *Store) RecordHealth(id, wireModel string, err error) {
	if id == "" || errors.Is(err, context.Canceled) {
		return
	}
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.loadHealthLocked()
	old := s.health[id]
	h := Health{ModelID: wireModel, State: HealthOK, At: time.Now(), LastOK: old.LastOK}
	if old.ModelID != wireModel {
		h.LastOK = time.Time{}
	}
	if err == nil {
		h.LastOK = h.At
	} else {
		h.State, h.Reason = classify(err)
		h.Fails = old.Fails + 1
	}
	s.health[id] = h
	// Agent loops call often: repeated successes are written at most once a minute.
	if old.State == h.State && old.Reason == h.Reason && h.At.Sub(s.healthSaved) < healthSaveEvery {
		return
	}
	s.healthSaved = h.At
	if data, mErr := json.Marshal(s.health); mErr == nil {
		tmp := s.healthPath() + ".tmp"
		if os.WriteFile(tmp, data, 0o600) == nil {
			_ = os.Rename(tmp, s.healthPath())
		}
	}
}

// ModelHealth returns the record for m, if it has been used with its current wire id.
func (s *Store) ModelHealth(m Model) (Health, bool) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.loadHealthLocked()
	h, ok := s.health[m.ID]
	return h, ok && h.ModelID == m.ModelID
}

func (s *Store) healthPath() string {
	return filepath.Join(filepath.Dir(s.path), "model_health.json")
}

func (s *Store) loadHealthLocked() {
	if s.health != nil {
		return
	}
	s.health = map[string]Health{}
	if data, err := os.ReadFile(s.healthPath()); err == nil {
		_ = json.Unmarshal(data, &s.health)
		if s.health == nil {
			s.health = map[string]Health{}
		}
	}
}

var statusRe = regexp.MustCompile(`(?:status|HTTP|error)[ :]+([45]\d\d)\b|"code":\s*([45]\d\d)\b`)

func classify(err error) (HealthState, string) {
	msg := strings.ToLower(err.Error())
	code := 0
	if m := statusRe.FindStringSubmatch(err.Error()); m != nil {
		code, _ = strconv.Atoi(m[1] + m[2])
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(msg, w) {
				return true
			}
		}
		return false
	}
	with := func(label string) string {
		if code > 0 {
			return strconv.Itoa(code) + " " + label
		}
		return label
	}
	switch {
	case code == 401 || code == 403:
		return HealthFailed, with("key rejected")
	case code == 404:
		return HealthFailed, with("model or URL not found")
	case code == 402 || has("insufficient", "quota", "balance", "credit"):
		return HealthLimited, with("out of quota or credit")
	case code == 429 || has("rate limit", "too many requests", "resource_exhausted"):
		return HealthLimited, with("rate limited")
	case code == 413 || has("context_length", "context length", "request_too_large", "too many tokens"):
		return HealthLimited, with("chat too large for this model")
	case errors.Is(err, context.DeadlineExceeded) || code == 408 || code == 504 || code == 524 || has("timeout", "timed out"):
		return HealthLimited, with("timed out")
	case code >= 500 || has("overloaded", "capacity", "busy"):
		return HealthLimited, with("provider overloaded")
	}
	reason := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(reason); len(r) > 120 {
		reason = string(r[:119]) + "…"
	}
	return HealthFailed, reason
}
