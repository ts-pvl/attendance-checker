package broadcast

import (
	"context"
	"testing"
	"time"
)

func TestDelete(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	done := w.create(Audience{KindStudent, "1"}, "x")
	w.drain()
	waiting := w.create(Audience{KindStudent, "2"}, "y")
	if err := w.svc.Delete(ctx, waiting, "boss"); err != ErrActive {
		t.Errorf("deleting a waiting broadcast: %v", err)
	}
	if err := w.svc.Delete(ctx, 777, "boss"); err != ErrNotFound {
		t.Errorf("deleting nothing: %v", err)
	}
	if err := w.svc.Delete(ctx, done, "boss"); err != nil {
		t.Fatal(err)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts WHERE id = ?", done); n != 0 {
		t.Error("not deleted")
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ?", done); n != 0 {
		t.Errorf("%d recipients left", n)
	}
	if n := w.count("SELECT COUNT(*) FROM audit_log WHERE action = 'broadcast.delete' AND target = ?", "broadcast:"+itoa(done)); n != 1 {
		t.Errorf("%d journal rows", n)
	}
	// What Telegram was sent is not touched, and the technical log lives on
	// until its 24 hours are over.
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE broadcast_id = ?", done); n != 1 {
		t.Errorf("%d attempts left, want the one that was logged", n)
	}
}

// The original goes, the repeat stays, and nobody who already has the
// message is sent it again.
func TestDeleteOriginalKeepsRepeatsAndWhoReceived(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	b := w.createFrom(first, Audience{KindActive, ""}, "again")
	w.drain()
	if err := w.svc.Delete(ctx, first, "boss"); err != nil {
		t.Fatal(err)
	}
	var parent *int64
	var root int64
	if err := w.db.QueryRow("SELECT parent_id, root_id FROM broadcasts WHERE id = ?", b).Scan(&parent, &root); err != nil {
		t.Fatalf("the repeat is gone: %v", err)
	}
	if parent != nil || root != first {
		t.Errorf("repeat: parent %v root %d", parent, root)
	}
	if got := w.delivered(first); !sameIDs(got, []int64{1, 2, 3}) {
		t.Errorf("delivered after deleting the original: %v", got)
	}
	// A repeat of the repeat still leaves out everyone who has it, including Alice.
	w.db.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	p, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: Audience{KindActive, ""}, ParentID: b})
	if err != nil {
		t.Fatal(err)
	}
	if !sameIDs(ids(p.Recipients), []int64{4}) {
		t.Errorf("recipients %v", ids(p.Recipients))
	}
	// Deleting the last of the chain forgets who received it.
	if err := w.svc.Delete(ctx, b, "boss"); err != nil {
		t.Fatal(err)
	}
	if got := w.delivered(first); len(got) != 0 {
		t.Errorf("delivered after the chain is gone: %v", got)
	}
}

func TestDeleteAll(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	w.createFrom(first, Audience{KindActive, ""}, "again")
	w.drain()
	cancelled := w.create(Audience{KindStudent, "1"}, "c")
	w.svc.Cancel(ctx, cancelled, "boss")
	active := w.create(Audience{KindStudent, "2"}, "still waiting")
	n, err := w.svc.DeleteAll(ctx, "boss")
	if err != nil || n != 3 {
		t.Fatalf("deleted %d (%v), want the 3 finished ones", n, err)
	}
	if got := w.count("SELECT COUNT(*) FROM broadcasts"); got != 1 || w.status(active) != "queued" {
		t.Errorf("%d broadcasts left, active is %s", got, w.status(active))
	}
	if got := w.count("SELECT COUNT(*) FROM broadcast_delivered"); got != 0 {
		t.Errorf("%d delivered rows of deleted chains", got)
	}
	if got := w.count("SELECT COUNT(*) FROM audit_log WHERE action = 'broadcast.delete_all'"); got != 1 {
		t.Errorf("%d journal rows", got)
	}
}

func TestAttemptsLogKeepsTwentyFourHours(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	at := func(ago time.Duration) int64 { return w.clock.t.Add(-ago).UnixMilli() }
	for i, ago := range []time.Duration{25 * time.Hour, 24*time.Hour + time.Minute, 24*time.Hour - time.Minute, time.Hour, 0} {
		w.db.Exec("INSERT INTO broadcast_attempts(at, broadcast_id, student_id, attempt, outcome) VALUES (?, 1, ?, 1, 'sent')", at(ago), i)
	}
	if err := w.svc.PruneAttempts(ctx); err != nil {
		t.Fatal(err)
	}
	// 25 h and 24 h 1 min are gone; 23 h 59 min, 1 h and now stay.
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts"); n != 3 {
		t.Errorf("%d rows left, want 3", n)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_attempts WHERE student_id IN (0, 1)"); n != 0 {
		t.Errorf("rows older than 24 h remain")
	}
}
