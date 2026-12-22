package providers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestModelHealth(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := Model{ID: "a", ModelID: "x:free"}
	for msg, want := range map[string]HealthState{
		`POST u: status 524: {"title":"A timeout occurred"}`:         HealthLimited,
		`status 429: {"error":{"code":429}}`:                         HealthLimited,
		`status 503: {"error":{"message":"All providers are busy"}}`: HealthLimited,
		`status 402: insufficient balance`:                           HealthLimited,
		`status 401: invalid api key`:                                HealthFailed,
		`status 404: no such model`:                                  HealthFailed,
	} {
		s.RecordHealth(m.ID, m.ModelID, errors.New(msg))
		if h, ok := s.ModelHealth(m); !ok || h.State != want {
			t.Errorf("%s: %+v", msg, h)
		}
	}
	s.RecordHealth(m.ID, m.ModelID, nil)
	s.RecordHealth(m.ID, m.ModelID, context.Canceled)
	s.RecordHealth(m.ID, m.ModelID, context.DeadlineExceeded)
	s2, _ := NewStore(dir)
	h, ok := s2.ModelHealth(m)
	if !ok || h.State != HealthLimited || h.Fails != 1 || time.Since(h.LastOK) > time.Minute {
		t.Fatalf("%+v", h)
	}
	if _, ok := s2.ModelHealth(Model{ID: "a", ModelID: "renamed"}); ok {
		t.Fatal("stale record shown for a different wire id")
	}
}
