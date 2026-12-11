package scheduler

import (
	"testing"
	"time"
)

func TestModesAndRestart(t *testing.T) {
	dir := t.TempDir()
	a := New(dir, nil, time.UTC, Options{})
	if err := a.AddTask(TaskData{ID: "x", Schedule: "every 1h", Mode: ModeSilent, Shell: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddTask(TaskData{ID: "y", Schedule: "every 1h", Mode: ModeSilent}); err == nil {
		t.Fatal("expected validation error")
	}
	b := New(dir, nil, time.UTC, Options{})
	_ = b.load()
	_ = b.load() // cloud hydrate + disk load must not double-register
	got, ok := b.Get("x")
	if !ok || got.Mode != ModeSilent || got.Shell != "true" || len(b.cron.Entries()) != 1 {
		t.Fatal(got, len(b.cron.Entries()))
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if n := (anchored{base, time.Hour}).Next(base.Add(90 * time.Minute)); !n.Equal(base.Add(2 * time.Hour)) {
		t.Fatal(n)
	}
}
