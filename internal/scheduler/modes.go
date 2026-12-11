package scheduler

import (
	"errors"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Delivery modes. Empty means ModeAgent (schedules created before modes existed).
const (
	ModeAgent  = "agent"  // wake the AI (with the shell result, if any)
	ModeNotify = "notify" // preset message + status to the owner, no AI
	ModeSilent = "silent" // run the shell command only
)

// ErrBusy asks the scheduler to retry shortly without counting a failure.
var ErrBusy = errors.New("agent busy, will retry")

const busyRetry = 30 * time.Second

// Validate checks that a task's mode has what it needs to run.
func (t *TaskData) Validate() error {
	switch t.Mode {
	case "", ModeAgent:
		if strings.TrimSpace(t.Command) == "" {
			return errors.New("agent mode needs an instruction")
		}
	case ModeNotify:
		if strings.TrimSpace(t.Command) == "" {
			return errors.New("notify mode needs a message")
		}
	case ModeSilent:
		if strings.TrimSpace(t.Shell) == "" {
			return errors.New("silent mode needs a shell command")
		}
	default:
		return errors.New("mode must be agent, notify or silent")
	}
	return nil
}

// anchored fires every interval counted from a fixed time, so restarts and
// redeploys don't push the next run further away.
type anchored struct {
	base  time.Time
	every time.Duration
}

func (a anchored) Next(t time.Time) time.Time {
	if t.Before(a.base) {
		return a.base.Add(a.every)
	}
	return a.base.Add((t.Sub(a.base)/a.every + 1) * a.every)
}

func (s *Scheduler) addEntry(t *Task) error {
	var sched cron.Schedule
	if raw, ok := strings.CutPrefix(t.Schedule, "@every "); ok {
		if d, err := time.ParseDuration(raw); err == nil && d >= time.Second {
			sched = anchored{t.CreatedAt, d}
		}
	}
	if sched != nil {
		t.entryID = s.cron.Schedule(sched, cron.FuncJob(s.makeRunner(t.ID, t.Command, t.Skill)))
		return nil
	}
	id, err := s.cron.AddFunc(t.Schedule, s.makeRunner(t.ID, t.Command, t.Skill))
	t.entryID = id
	return err
}

// catchUp runs, once, each recurring task whose fire time passed while offline.
func (s *Scheduler) catchUp() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().In(s.cron.Location())
	for _, t := range s.tasks {
		if t.Kind == "once" || t.entryID == 0 {
			continue
		}
		last := t.State.LastRunAt
		if last.IsZero() {
			last = t.CreatedAt
		}
		if next := s.cron.Entry(t.entryID).Schedule.Next(last.In(s.cron.Location())); next.Before(now) {
			// Short delay so the chat channel is connected first.
			time.AfterFunc(15*time.Second, s.makeRunner(t.ID, t.Command, t.Skill))
		}
	}
}

// Get returns a copy of one task's data.
func (s *Scheduler) Get(id string) (TaskData, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tasks[id]; ok {
		return t.TaskData, true
	}
	return TaskData{}, false
}
