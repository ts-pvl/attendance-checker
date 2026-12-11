package broadcast

import (
	"context"
	"sync"
	"time"
)

// MaxRate is the most messages a second we ever send: Telegram allows about
// 30 a second for a bot sending to many chats, and the bot's own replies
// share that.
const MaxRate = 25

// Limiter is a token bucket with a pause that every sender honours: when
// Telegram answers 429, nothing is sent until its retry_after has passed.
type Limiter struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	until  time.Time // paused until

	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

func NewLimiter(rate, burst float64) *Limiter {
	l := &Limiter{burst: burst, tokens: burst, now: time.Now, sleep: sleepCtx}
	l.SetRate(rate)
	return l
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// SetRate sets messages per second, kept between 1 and MaxRate.
func (l *Limiter) SetRate(r float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rate = min(max(r, 1), MaxRate)
}

func (l *Limiter) Rate() float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rate
}

// Pause stops all sending for d; a shorter pause never shortens a longer one.
func (l *Limiter) Pause(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if u := l.now().Add(d); u.After(l.until) {
		l.until = u
	}
}

func (l *Limiter) Paused() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now().Before(l.until)
}

// Wait blocks until one message may be sent, or ctx ends.
func (l *Limiter) Wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		now := l.now()
		var wait time.Duration
		if now.Before(l.until) {
			wait = l.until.Sub(now)
		} else {
			if !l.last.IsZero() {
				l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
			}
			l.last = now
			if l.tokens >= 1 {
				l.tokens--
				l.mu.Unlock()
				return ctx.Err()
			}
			wait = time.Duration((1 - l.tokens) / l.rate * float64(time.Second))
		}
		l.mu.Unlock()
		if err := l.sleep(ctx, wait); err != nil {
			return err
		}
	}
}
