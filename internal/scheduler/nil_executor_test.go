package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// An overdue one-shot restored before SetExecutor must not panic, and must
// still run once the executor is wired.
func TestOnceTaskWaitsForExecutor(t *testing.T) {
	s := New(t.TempDir(), nil, time.UTC, Options{})
	task := &Task{TaskData: TaskData{ID: "t1", Kind: "once", Command: "x", RunAt: time.Now().Add(-time.Minute)}}
	s.mu.Lock()
	s.tasks[task.ID] = task
	s.armOnceLocked(task)
	s.mu.Unlock()

	time.Sleep(200 * time.Millisecond) // fired with nil executor: must not panic
	var ran atomic.Bool
	s.SetExecutor(func(context.Context, string, string, string) (string, error) {
		ran.Store(true)
		return "", nil
	})
	deadline := time.Now().Add(5 * time.Second)
	for !ran.Load() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !ran.Load() {
		t.Fatal("task never ran after executor was set")
	}
}
