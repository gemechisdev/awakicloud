package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate is "Max requests per sliding Window".
type Rate struct {
	Max    int
	Window time.Duration
}

var rateUnits = map[string]time.Duration{
	"s": time.Second, "sec": time.Second, "second": time.Second,
	"m": time.Minute, "min": time.Minute, "minute": time.Minute,
	"h": time.Hour, "hr": time.Hour, "hour": time.Hour,
	"d": 24 * time.Hour, "day": 24 * time.Hour,
	"mo": 30 * 24 * time.Hour, "month": 30 * 24 * time.Hour,
}

// ParseRates reads "10/min, 500/day". Empty or "off" means unlimited.
func ParseRates(spec string) ([]Rate, error) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "" || spec == "off" {
		return nil, nil
	}
	var out []Rate
	for _, part := range strings.Split(spec, ",") {
		n, unit, ok := strings.Cut(part, "/")
		max, err := strconv.Atoi(strings.TrimSpace(n))
		window := rateUnits[strings.TrimSpace(unit)]
		if !ok || err != nil || max <= 0 || window == 0 {
			return nil, fmt.Errorf("bad limit %q (use e.g. 10/min, 500/day; units: sec, min, hour, day, month)", strings.TrimSpace(part))
		}
		out = append(out, Rate{max, window})
	}
	return out, nil
}

// maxRateWait is the longest the loop sleeps before giving up (Continue resumes).
const maxRateWait = time.Hour

var limiter = struct {
	sync.Mutex
	path string
	hits map[string][]time.Time
}{hits: map[string][]time.Time{}}

// SetRateStatePath persists request history so limits survive restarts.
func SetRateStatePath(path string) {
	limiter.Lock()
	defer limiter.Unlock()
	limiter.path = path
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &limiter.hits)
		if limiter.hits == nil {
			limiter.hits = map[string][]time.Time{}
		}
	}
}

// reserve records a request and returns 0, or returns how long to wait.
// spare is the number of slots that must remain free after this request.
func reserve(key string, rates []Rate, spare int, now time.Time) time.Duration {
	limiter.Lock()
	defer limiter.Unlock()
	var longest, wait time.Duration
	for _, r := range rates {
		longest = max(longest, r.Window)
	}
	var kept []time.Time
	for _, t := range limiter.hits[key] {
		if now.Sub(t) < longest {
			kept = append(kept, t)
		}
	}
	for _, r := range rates {
		var in []time.Time
		for _, t := range kept {
			if now.Sub(t) < r.Window {
				in = append(in, t)
			}
		}
		if over := len(in) + spare - r.Max; over >= 0 {
			d := r.Window // not enough capacity even when idle
			if over < len(in) {
				d = in[over].Add(r.Window).Sub(now)
			}
			wait = max(wait, d)
		}
	}
	if wait == 0 {
		kept = append(kept, now)
	}
	limiter.hits[key] = kept
	if wait == 0 && limiter.path != "" {
		if b, err := json.Marshal(limiter.hits); err == nil {
			_ = os.WriteFile(limiter.path, b, 0o600)
		}
	}
	return wait
}

type waitNoticeKey struct{}

// WithWaitNotice registers a callback fired before a visible rate-limit pause.
func WithWaitNotice(ctx context.Context, fn func(time.Duration)) context.Context {
	return context.WithValue(ctx, waitNoticeKey{}, fn)
}

func pause(ctx context.Context, d time.Duration) error {
	if d > maxRateWait {
		return fmt.Errorf("rate limit reached; resets in %s. Tap Continue after that", d.Round(time.Minute))
	}
	if fn, ok := ctx.Value(waitNoticeKey{}).(func(time.Duration)); ok && d > 2*time.Second {
		fn(d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// waitSlot blocks until a request is allowed. Optional calls never wait and
// leave one slot free for the real work.
func waitSlot(ctx context.Context, key string, rates []Rate, optional bool) error {
	if len(rates) == 0 {
		return nil
	}
	spare := 0
	if optional {
		spare = 1
	}
	for {
		d := reserve(key, rates, spare, time.Now())
		if d == 0 {
			return nil
		}
		if optional {
			return fmt.Errorf("skipped: rate limit")
		}
		if err := pause(ctx, d+250*time.Millisecond); err != nil {
			return err
		}
	}
}

func isRateLimited(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, k := range []string{"429", "too many requests", "rate limit", "rate_limit", "resource_exhausted"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}
