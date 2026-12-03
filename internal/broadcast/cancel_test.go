package broadcast

import (
	"context"
	"testing"
)

func TestCancelQueued(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindActive, ""}, "x")
	other := w.create(Audience{KindStudent, "3"}, "y")
	if err := w.svc.Cancel(ctx, id, "boss"); err != nil {
		t.Fatal(err)
	}
	if w.status(id) != "cancelled" {
		t.Errorf("status %s", w.status(id))
	}
	for _, st := range []int64{1, 2, 3} {
		if r := w.recipient(id, st); r.Status != "cancelled" {
			t.Errorf("student %d: %+v", st, r)
		}
	}
	// It is out of the queue; the next one is not affected.
	w.drain()
	if got := w.tg.chats(); !sameIDs(got, []int64{1003}) {
		t.Errorf("sent to %v", got)
	}
	if w.status(other) != "sent" {
		t.Errorf("other: %s", w.status(other))
	}
	if n := w.count("SELECT COUNT(*) FROM audit_log WHERE action = 'broadcast.cancel' AND actor = 'boss'"); n != 1 {
		t.Errorf("%d journal rows", n)
	}
	// Cancelling again is harmless.
	if err := w.svc.Cancel(ctx, id, "boss"); err != nil {
		t.Errorf("second cancel: %v", err)
	}
}

// Cancelled while a message is on its way: that one is finished, nothing
// after it is sent, and what was sent stays.
func TestCancelWhileSending(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindActive, ""}, "x")
	w.tg.hook = func(chat int64) {
		if chat == 1001 {
			if err := w.svc.Cancel(ctx, id, "boss"); err != nil {
				t.Errorf("cancel: %v", err)
			}
			if s := w.status(id); s != "cancelling" {
				t.Errorf("status during the send: %s", s)
			}
		}
	}
	w.drain()
	if got := w.tg.chats(); !sameIDs(got, []int64{1001}) {
		t.Errorf("sent to %v, want only the one in flight", got)
	}
	if w.status(id) != "cancelled" {
		t.Errorf("status %s", w.status(id))
	}
	if r := w.recipient(id, 1); r.Status != "sent" {
		t.Errorf("Alice: %+v", r)
	}
	for _, st := range []int64{2, 3} {
		if r := w.recipient(id, st); r.Status != "cancelled" {
			t.Errorf("student %d: %+v", st, r)
		}
	}
	if got := w.delivered(id); !sameIDs(got, []int64{1}) {
		t.Errorf("delivered %v", got)
	}
}

// Cancelled while waiting for a pause after a 429: nothing is sent when the pause ends.
func TestCancelWhileWaiting(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindActive, ""}, "x")
	w.svc.Limiter.Pause(30e9)
	w.clock.onSleep = func() { w.svc.Cancel(ctx, id, "boss") }
	w.drain()
	if len(w.tg.calls) != 0 {
		t.Errorf("sent to %v after the cancel", w.tg.chats())
	}
	if w.status(id) != "cancelled" {
		t.Errorf("status %s", w.status(id))
	}
	if r := w.recipient(id, 1); r.Status != "cancelled" || r.Attempts != 0 {
		t.Errorf("Alice: %+v, want cancelled with no attempt counted", r)
	}
}

func TestCancelFinishedBroadcast(t *testing.T) {
	w := newWorld(t)
	id := w.create(Audience{KindStudent, "1"}, "x")
	w.drain()
	if err := w.svc.Cancel(context.Background(), id, "boss"); err != ErrNotActive {
		t.Errorf("cancelling a finished broadcast: %v", err)
	}
	if err := w.svc.Cancel(context.Background(), 999, "boss"); err != ErrNotFound {
		t.Errorf("cancelling nothing: %v", err)
	}
}

// The process died with a message on its way. On start that student's result
// is "unknown" and is not sent again; everything else goes on.
func TestRecoveryAfterCrash(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindActive, ""}, "x")
	// The worker claims Alice and "dies" before it can record anything.
	cl, _, err := w.svc.claim(ctx)
	if err != nil || cl == nil || cl.student != 1 {
		t.Fatalf("claim: %+v %v", cl, err)
	}
	if r := w.recipient(id, 1); r.Status != "sending" || r.Attempts != 1 {
		t.Fatalf("claimed: %+v", r)
	}
	if err := w.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if r := w.recipient(id, 1); r.Status != "unknown" || r.Reason != ReasonUnknown {
		t.Errorf("after recovery: %+v", r)
	}
	w.drain()
	if got := w.tg.chats(); !sameIDs(got, []int64{1002, 1003}) {
		t.Errorf("sent to %v: Alice must not be sent again by itself", got)
	}
	if w.status(id) != "partial" {
		t.Errorf("status %s", w.status(id))
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE outcome = 'unknown' AND student_id = 1"); n != 1 {
		t.Errorf("%d unknown attempts logged", n)
	}
}

// The crash came after the last message: recovery finishes the broadcast.
func TestRecoveryFinishesBroadcast(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindStudent, "1"}, "x")
	if cl, _, _ := w.svc.claim(ctx); cl == nil {
		t.Fatal("no claim")
	}
	if w.status(id) != "sending" {
		t.Fatalf("status %s", w.status(id))
	}
	w.svc.Recover(ctx)
	if w.status(id) != "partial" {
		t.Errorf("status %s, want partial (one result unknown)", w.status(id))
	}
}

// Cancelled, then the process died with the last message on its way.
func TestRecoveryOfCancelling(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindActive, ""}, "x")
	w.svc.claim(ctx) // Alice is "sending"
	w.svc.Cancel(ctx, id, "boss")
	if w.status(id) != "cancelling" {
		t.Fatalf("status %s", w.status(id))
	}
	w.svc.Recover(ctx)
	if w.status(id) != "cancelled" || w.recipient(id, 1).Status != "unknown" || w.recipient(id, 2).Status != "cancelled" {
		t.Errorf("after recovery: %s %+v %+v", w.status(id), w.recipient(id, 1), w.recipient(id, 2))
	}
	w.drain()
	if len(w.tg.calls) != 0 {
		t.Errorf("sent to %v", w.tg.chats())
	}
}
