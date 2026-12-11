package broadcast

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// finished makes a broadcast to the active students in which Alice got the
// message, Bob blocked the bot and Carol's result is unknown.
func finishedWithProblems(w *world) int64 {
	w.tg.script[1002] = []error{apiErr(403, "Forbidden: bot was blocked by the user", 0)}
	w.tg.script[1003] = []error{errLost}
	id := w.create(Audience{KindActive, ""}, "Hello")
	w.drain()
	if w.status(id) != "partial" {
		w.t.Fatalf("setup: %s", w.status(id))
	}
	return id
}

func TestRepeatLeavesOutWhoReceived(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	p, err := w.svc.Plan(ctx, w.db, Input{Format: Markdown, Text: "Hello again", Audience: Audience{KindActive, ""}, ParentID: first})
	if err != nil {
		t.Fatal(err)
	}
	// Alice got it. Bob and Carol did not (as far as we know).
	if !sameIDs(ids(p.Recipients), []int64{2, 3}) || p.Excluded != 1 {
		t.Errorf("recipients %v excluded %d", ids(p.Recipients), p.Excluded)
	}
	b := w.createFrom(first, Audience{KindActive, ""}, "Hello again")
	var parent, root int64
	w.db.QueryRow("SELECT parent_id, root_id FROM broadcasts WHERE id = ?", b).Scan(&parent, &root)
	if parent != first || root != first {
		t.Errorf("links: parent %d root %d", parent, root)
	}
	w.drain()
	if w.status(b) != "sent" {
		t.Errorf("status %s", w.status(b))
	}
	// Alice was not sent a second time; the others now were.
	if n := len(w.tg.callsTo(1001)); n != 1 {
		t.Errorf("Alice was sent %d messages", n)
	}
	if got := w.delivered(first); !sameIDs(got, []int64{1, 2, 3}) {
		t.Errorf("delivered %v", got)
	}
	// Everybody has it now: a new repeat has nobody to send to.
	if _, err := w.tryCreate(b, Audience{KindActive, ""}, "again"); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("repeat with nobody left: %v", err)
	}
}

// The repeat may change the text and the audience: new students come in,
// those who already have it stay out.
func TestRepeatWithAnotherAudienceAndText(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	// Dave links Telegram later; the repeat goes to all students and leavers.
	w.db.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	p, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "New text", Audience: Audience{KindAll, ""}, ParentID: first})
	if err != nil {
		t.Fatal(err)
	}
	// All = Alice 1, Bob 2, Carol 3, Dave 4, Frank 6, Grace 7; Alice already has it.
	if !sameIDs(ids(p.Recipients), []int64{2, 3, 4, 6, 7}) || p.Excluded != 1 || p.Rendered.HTML != "New text" {
		t.Errorf("recipients %v excluded %d html %q", ids(p.Recipients), p.Excluded, p.Rendered.HTML)
	}
}

func TestOneActiveBroadcastPerChain(t *testing.T) {
	w := newWorld(t)
	first := finishedWithProblems(w)
	b := w.createFrom(first, Audience{KindActive, ""}, "again")
	// While the repeat waits, neither the original nor the repeat can be repeated.
	for _, parent := range []int64{first, b} {
		if _, err := w.tryCreate(parent, Audience{KindActive, ""}, "third"); !errors.Is(err, ErrChainBusy) {
			t.Errorf("repeat of %d while a repeat is active: %v", parent, err)
		}
	}
	// Another chain is not affected.
	if _, err := w.tryCreate(0, Audience{KindStudent, "1"}, "unrelated"); err != nil {
		t.Errorf("unrelated broadcast: %v", err)
	}
	w.drain()
	// Finished: the chain is free again. Everyone active has the message by
	// now, so the new repeat goes to the leavers too (Frank and Grace).
	if _, err := w.tryCreate(b, Audience{KindAll, ""}, "after"); err != nil {
		t.Errorf("repeat after the repeat finished: %v", err)
	}
}

// Two people press "repeat" at once: exactly one repeat is made.
func TestConcurrentRepeats(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	in := Input{Format: Plain, Text: "again", Audience: Audience{KindActive, ""}, ParentID: first}
	p, err := w.svc.Plan(ctx, w.db, in)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: fmt.Sprint("race", i), ExpectHash: p.Hash, Actor: "boss"})
		}()
	}
	wg.Wait()
	ok, busy := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrChainBusy):
			busy++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || busy != 5 {
		t.Errorf("%d made, %d refused as busy; want 1 and 5", ok, busy)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts WHERE parent_id = ?", first); n != 1 {
		t.Errorf("%d repeats", n)
	}
}

func TestRepeatOfAnActiveBroadcast(t *testing.T) {
	w := newWorld(t)
	id := w.create(Audience{KindActive, ""}, "x")
	if _, err := w.tryCreate(id, Audience{KindActive, ""}, "y"); !errors.Is(err, ErrChainBusy) {
		t.Errorf("%v", err)
	}
	if _, err := w.tryCreate(9999, Audience{KindActive, ""}, "y"); !errors.Is(err, ErrNotFound) {
		t.Errorf("repeat of nothing: %v", err)
	}
}

func TestBreakdown(t *testing.T) {
	w := newWorld(t)
	first := finishedWithProblems(w)
	c, err := w.svc.Counters(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	// Alice sent; Bob failed (blocked); Carol unknown.
	if c.Sent != 1 || c.Failed != 1 || c.Unknown != 1 || c.Queued != 0 || c.Cancelled != 0 || c.Total != 3 {
		t.Errorf("%+v", c)
	}
	// Blocked recipients are counted apart in the confirmation.
	if c.Blocked != 1 {
		t.Errorf("blocked %d", c.Blocked)
	}
	b := w.createFrom(first, Audience{KindActive, ""}, "again")
	kids, err := w.svc.Children(context.Background(), first)
	if err != nil || len(kids) != 1 || kids[0].ID != b {
		t.Errorf("history of repeats: %+v %v", kids, err)
	}
}

// The confirmation of a repeat says who they are: hand-counted from the scenario
// (Alice sent, Bob blocked, Carol unknown) plus Dave, who linked Telegram later.
func TestRepeatBreakdown(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	first := finishedWithProblems(w)
	w.db.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	p, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: Audience{KindActive, ""}, ParentID: first})
	if err != nil {
		t.Fatal(err)
	}
	bd, err := w.svc.Breakdown(ctx, first, p)
	if err != nil {
		t.Fatal(err)
	}
	want := Breakdown{Blocked: 1, Unknown: 1, New: 1}
	if bd != want || p.Excluded != 1 || len(p.Recipients) != 3 {
		t.Errorf("%+v excluded %d recipients %d, want %+v, 1, 3", bd, p.Excluded, len(p.Recipients), want)
	}
}
