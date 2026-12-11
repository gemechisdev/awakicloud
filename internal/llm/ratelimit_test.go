package llm

import (
	"testing"
	"time"
)

func TestRates(t *testing.T) {
	r, err := ParseRates("2/min, 3/day")
	if err != nil || len(r) != 2 {
		t.Fatal(r, err)
	}
	if _, err := ParseRates("10/fortnight"); err == nil {
		t.Fatal("expected error")
	}
	now := time.Now()
	reserve("k", r, 0, now)
	reserve("k", r, 0, now.Add(time.Second))
	if d := reserve("k", r, 0, now.Add(2*time.Second)); d != 58*time.Second {
		t.Fatal("minute window", d)
	}
	reserve("k", r, 0, now.Add(61*time.Second))
	if d := reserve("k", r, 0, now.Add(5*time.Minute)); d != 24*time.Hour-5*time.Minute {
		t.Fatal("day window", d)
	}
}
