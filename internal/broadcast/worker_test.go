package broadcast

import (
	"context"
	"testing"
	"time"

	"attendance/internal/store"
)

func TestSendToEveryone(t *testing.T) {
	w := newWorld(t)
	id := w.create(Audience{KindActive, ""}, "Hi **all**")
	w.drain()
	// Alice, Bob, Carol in order, each with the converted text.
	if got := w.tg.chats(); !sameIDs(got, []int64{1001, 1002, 1003}) {
		t.Errorf("sent to %v", got)
	}
	for _, c := range w.tg.calls {
		if c.html != "Hi <b>all</b>" {
			t.Errorf("sent %q", c.html)
		}
	}
	if s := w.status(id); s != "sent" {
		t.Errorf("status %s", s)
	}
	for _, st := range []int64{1, 2, 3} {
		if r := w.recipient(id, st); r.Status != "sent" || r.Attempts != 1 {
			t.Errorf("student %d: %+v", st, r)
		}
	}
	if got := w.delivered(id); !sameIDs(got, []int64{1, 2, 3}) {
		t.Errorf("delivered %v", got)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE outcome = 'sent' AND broadcast_id = ?", id); n != 3 {
		t.Errorf("%d attempts logged", n)
	}
	var started, finished *int64
	w.db.QueryRow("SELECT started_at, finished_at FROM broadcasts WHERE id = ?", id).Scan(&started, &finished)
	if started == nil || finished == nil || *finished < *started {
		t.Errorf("times %v %v", started, finished)
	}
}

func TestNothingIsSentWhileSwitchedOff(t *testing.T) {
	w := newWorld(t)
	store.SetSetting(context.Background(), w.db, SettingEnabled, "0")
	id := w.create(Audience{KindActive, ""}, "x")
	did, _, err := w.svc.Step(context.Background())
	if did || err != nil || len(w.tg.calls) != 0 || w.status(id) != "queued" {
		t.Errorf("did %v err %v calls %d status %s", did, err, len(w.tg.calls), w.status(id))
	}
	// Switched on, the same broadcast goes out; nothing was lost.
	store.SetSetting(context.Background(), w.db, SettingEnabled, "1")
	w.drain()
	if w.status(id) != "sent" {
		t.Errorf("status %s", w.status(id))
	}
}

// Broadcasts go out in the order they were made, and one student's failure
// stops nobody else.
func TestFIFOAndIsolation(t *testing.T) {
	w := newWorld(t)
	w.tg.script[1002] = []error{apiErr(403, "Forbidden: bot was blocked by the user", 0)}
	first := w.create(Audience{KindGroup, "A"}, "one")    // Alice, Bob, Frank
	second := w.create(Audience{KindStudent, "3"}, "two") // Carol
	if got := w.count("SELECT COUNT(*) FROM broadcasts"); got != 2 {
		t.Fatal(got)
	}
	w.drain()
	if got := w.tg.chats(); !sameIDs(got, []int64{1001, 1002, 1006, 1003}) {
		t.Errorf("order of sending: %v", got)
	}
	if w.status(first) != "partial" || w.status(second) != "sent" {
		t.Errorf("statuses %s %s", w.status(first), w.status(second))
	}
	if r := w.recipient(first, 2); r.Status != "failed" || r.Reason != ReasonBlocked || r.Attempts != 1 {
		t.Errorf("blocked: %+v", r)
	}
	if r := w.recipient(first, 6); r.Status != "sent" {
		t.Errorf("after the failure: %+v", r)
	}
	if got := w.delivered(first); !sameIDs(got, []int64{1, 6}) {
		t.Errorf("delivered %v", got)
	}
}

func TestPermanentErrorsAreNotRetried(t *testing.T) {
	w := newWorld(t)
	w.tg.script[1001] = []error{apiErr(403, "Forbidden: user is deactivated", 0)}
	w.tg.script[1002] = []error{apiErr(400, "Bad Request: chat not found", 0)}
	w.tg.script[1003] = []error{apiErr(400, "Bad Request: something new", 0)}
	id := w.create(Audience{KindActive, ""}, "x")
	w.drain()
	for st, want := range map[int64]string{1: ReasonBlocked, 2: ReasonChatGone, 3: ReasonRejected} {
		if r := w.recipient(id, st); r.Status != "failed" || r.Reason != want || r.Attempts != 1 {
			t.Errorf("student %d: %+v, want failed/%s after one attempt", st, r, want)
		}
	}
	if len(w.tg.calls) != 3 || w.status(id) != "partial" {
		t.Errorf("%d calls, status %s", len(w.tg.calls), w.status(id))
	}
}

// A temporary error is tried again after 2, 5 and 15 seconds: four attempts
// in all, and then it is a failure. Meanwhile the others are sent.
func TestTemporaryErrorsRetryThreeTimes(t *testing.T) {
	w := newWorld(t)
	down := apiErr(502, "Bad Gateway", 0)
	w.tg.script[1001] = []error{down, down, down, down, nil} // never gets through
	w.tg.script[1002] = []error{down, down}                  // gets through the third time
	id := w.create(Audience{KindActive, ""}, "x")
	start := w.clock.t
	w.drain()

	c1 := w.tg.callsTo(1001)
	if len(c1) != 4 {
		t.Fatalf("%d attempts for Alice, want 4", len(c1))
	}
	for i, min := range []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second} {
		if gap := c1[i+1].at.Sub(c1[i].at); gap < min {
			t.Errorf("gap before attempt %d: %v, want at least %v", i+2, gap, min)
		}
	}
	// Alice's last attempt is 2+5+15 = 22 s after the first, no later than
	// the waits need.
	if d := c1[3].at.Sub(start); d < 22*time.Second || d > 23*time.Second {
		t.Errorf("last attempt after %v", d)
	}
	if r := w.recipient(id, 1); r.Status != "failed" || r.Reason != ReasonDown || r.Attempts != 4 {
		t.Errorf("Alice: %+v", r)
	}
	if r := w.recipient(id, 2); r.Status != "sent" || r.Attempts != 3 {
		t.Errorf("Bob: %+v", r)
	}
	if r := w.recipient(id, 3); r.Status != "sent" || r.Attempts != 1 {
		t.Errorf("Carol was held up: %+v", r)
	}
	// Carol went out before Alice's first retry: waiting does not block.
	c3 := w.tg.callsTo(1003)
	if !c3[0].at.Before(c1[1].at) {
		t.Errorf("Carol at %v, Alice's retry at %v", c3[0].at, c1[1].at)
	}
	if w.status(id) != "partial" {
		t.Errorf("status %s", w.status(id))
	}
	// Every attempt is in the technical log: 4 + 3 + 1.
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE broadcast_id = ?", id); n != 8 {
		t.Errorf("%d attempts logged, want 8", n)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE outcome = 'retry' AND code = 502"); n != 5 {
		t.Errorf("%d retries logged, want 5", n)
	}
}

// 429 stops everybody for retry_after plus a second and does not use up an attempt.
func TestRateLimitPausesEverything(t *testing.T) {
	w := newWorld(t)
	w.tg.script[1001] = []error{apiErr(429, "Too Many Requests: retry after 7", 7)}
	id := w.create(Audience{KindActive, ""}, "x")
	w.drain()
	c1 := w.tg.callsTo(1001)
	if len(c1) != 2 {
		t.Fatalf("%d calls to Alice", len(c1))
	}
	if gap := c1[1].at.Sub(c1[0].at); gap < 8*time.Second {
		t.Errorf("waited %v after retry_after 7", gap)
	}
	// The pause is for everyone: Bob is not sent before it ends.
	if b := w.tg.callsTo(1002)[0]; b.at.Sub(c1[0].at) < 8*time.Second {
		t.Errorf("Bob was sent %v after the 429", b.at.Sub(c1[0].at))
	}
	if r := w.recipient(id, 1); r.Status != "sent" || r.Attempts != 1 {
		t.Errorf("Alice: %+v, want sent on attempt 1 (a 429 is not an attempt)", r)
	}
	if w.status(id) != "sent" {
		t.Errorf("status %s", w.status(id))
	}
}

// Text Telegram cannot read fails for everybody: stop after the first.
func TestMarkupErrorStopsTheBroadcast(t *testing.T) {
	w := newWorld(t)
	w.tg.script[1001] = []error{apiErr(400, "Bad Request: can't parse entities: Unsupported start tag", 0)}
	bad := w.create(Audience{KindActive, ""}, "x")
	other := w.create(Audience{KindStudent, "3"}, "y")
	w.drain()
	if got := w.tg.chats(); !sameIDs(got, []int64{1001, 1003}) {
		t.Errorf("sent to %v: only the first of the bad broadcast, then the other broadcast", got)
	}
	for _, st := range []int64{1, 2, 3} {
		if r := w.recipient(bad, st); r.Status != "failed" || r.Reason != ReasonMarkup {
			t.Errorf("student %d: %+v", st, r)
		}
	}
	var stop string
	w.db.QueryRow("SELECT stop_reason FROM broadcasts WHERE id = ?", bad).Scan(&stop)
	if w.status(bad) != "partial" || stop != "markup_error" {
		t.Errorf("status %s stop %q", w.status(bad), stop)
	}
	if w.status(other) != "sent" {
		t.Errorf("the other broadcast: %s", w.status(other))
	}
}

// If the answer was lost the message may have arrived: it is never sent again by itself.
func TestUnknownResultIsNotRetried(t *testing.T) {
	w := newWorld(t)
	w.tg.script[1002] = []error{errLost, nil}
	id := w.create(Audience{KindActive, ""}, "x")
	w.drain()
	if n := len(w.tg.callsTo(1002)); n != 1 {
		t.Errorf("%d attempts to a student whose result is unknown", n)
	}
	if r := w.recipient(id, 2); r.Status != "unknown" || r.Reason != ReasonUnknown {
		t.Errorf("Bob: %+v", r)
	}
	if w.status(id) != "partial" {
		t.Errorf("status %s", w.status(id))
	}
	// An unknown result is not "delivered": a repeat may include Bob (after a person confirms).
	if got := w.delivered(id); !sameIDs(got, []int64{1, 3}) {
		t.Errorf("delivered %v", got)
	}
}

// The write lock is not held while Telegram is slow: other writes go through.
func TestNoTransactionDuringSend(t *testing.T) {
	w := newWorld(t)
	w.create(Audience{KindStudent, "1"}, "x")
	var writeErr error
	w.tg.hook = func(int64) {
		_, writeErr = w.db.Exec("INSERT INTO settings(key, value) VALUES ('during-send', '1')")
	}
	start := time.Now()
	w.drain()
	if writeErr != nil {
		t.Errorf("a write during the send failed: %v", writeErr)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("the write waited for the worker's transaction (%v)", time.Since(start))
	}
}

func TestRateSetting(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for value, want := range map[string]float64{"10": 10, "": 25, "abc": 25, "0": 25, "99": MaxRate, "-3": 25} {
		store.SetSetting(ctx, w.db, SettingRate, value)
		w.svc.Step(ctx)
		if got := w.svc.Limiter.Rate(); got != want {
			t.Errorf("rate setting %q: %v, want %v", value, got, want)
		}
	}
}
