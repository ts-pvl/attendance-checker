package broadcast

import (
	"context"
	"testing"
	"time"
)

// fakeClock moves only when something sleeps.
type fakeClock struct {
	t       time.Time
	onSleep func() // runs when something sleeps (a cancel arriving meanwhile)
}

func (c *fakeClock) Now() time.Time { return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	if c.onSleep != nil {
		f := c.onSleep
		c.onSleep = nil
		f()
	}
	return ctx.Err()
}

func newTestLimiter(rate, burst float64) (*Limiter, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	l := NewLimiter(rate, burst)
	l.now, l.sleep = c.Now, c.Sleep
	return l, c
}

func TestLimiterRate(t *testing.T) {
	ctx := context.Background()
	l, c := newTestLimiter(25, 5)
	start := c.t
	// 105 messages: the burst of 5 goes at once, the other 100 at 25 a second
	// take exactly 4 seconds.
	for i := 0; i < 105; i++ {
		if err := l.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if d := c.t.Sub(start); d < 3990*time.Millisecond || d > 4010*time.Millisecond {
		t.Errorf("105 messages took %v, want 4s", d)
	}
}

func TestLimiterNeverExceedsRateInAnyWindow(t *testing.T) {
	ctx := context.Background()
	l, c := newTestLimiter(25, 5)
	var at []time.Time
	for i := 0; i < 500; i++ {
		l.Wait(ctx)
		at = append(at, c.t)
	}
	// In any one second at most rate + burst = 30 messages (Telegram's limit).
	for i := range at {
		n := 0
		for j := i; j < len(at) && at[j].Sub(at[i]) < time.Second; j++ {
			n++
		}
		if n > 30 {
			t.Fatalf("%d messages within one second starting at message %d", n, i)
		}
	}
}

func TestLimiterPause(t *testing.T) {
	ctx := context.Background()
	l, c := newTestLimiter(25, 5)
	l.Wait(ctx)
	start := c.t
	l.Pause(8 * time.Second)
	if !l.Paused() {
		t.Error("not paused")
	}
	l.Wait(ctx)
	if d := c.t.Sub(start); d < 8*time.Second {
		t.Errorf("waited %v after a pause of 8s", d)
	}
	if l.Paused() {
		t.Error("still paused after the wait")
	}
	// A shorter pause never shortens a longer one.
	l.Pause(10 * time.Second)
	l.Pause(2 * time.Second)
	start = c.t
	l.Wait(ctx)
	if d := c.t.Sub(start); d < 10*time.Second {
		t.Errorf("a shorter pause replaced a longer one: %v", d)
	}
}

func TestLimiterRateChange(t *testing.T) {
	ctx := context.Background()
	l, c := newTestLimiter(25, 1)
	l.Wait(ctx)
	l.SetRate(10)
	start := c.t
	for i := 0; i < 10; i++ {
		l.Wait(ctx)
	}
	if d := c.t.Sub(start); d < 990*time.Millisecond || d > 1010*time.Millisecond {
		t.Errorf("10 messages at 10/s took %v", d)
	}
	// Never above Telegram's limit, never below 1.
	l.SetRate(500)
	if l.Rate() != MaxRate {
		t.Errorf("rate %v", l.Rate())
	}
	l.SetRate(0)
	if l.Rate() != 1 {
		t.Errorf("rate %v", l.Rate())
	}
}

func TestLimiterStopsOnCancel(t *testing.T) {
	l := NewLimiter(1, 1)
	l.Wait(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx); err == nil {
		t.Error("Wait ignored a cancelled context")
	}
}
