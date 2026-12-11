package broadcast

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestCreate(t *testing.T) {
	w := newWorld(t)
	id := w.create(Audience{KindActive, ""}, "Hello **class**")
	var status, html, src, by, kind, key string
	var total, root int64
	var parent *int64
	err := w.db.QueryRow("SELECT status, text_html, text_src, created_by, audience_kind, confirm_key, total, root_id, parent_id FROM broadcasts WHERE id = ?", id).
		Scan(&status, &html, &src, &by, &kind, &key, &total, &root, &parent)
	if err != nil {
		t.Fatal(err)
	}
	// Alice, Bob and Carol are the students with Telegram who have not left.
	if status != "queued" || html != "Hello <b>class</b>" || src != "Hello **class**" || by != "boss" || kind != "active" || total != 3 || root != id || parent != nil {
		t.Errorf("row: %s %q %q %s %s total %d root %d parent %v", status, html, src, by, kind, total, root, parent)
	}
	// Recipients in student order, with the chat as it was at that moment.
	rows, _ := w.db.Query("SELECT student_id, chat_id, seq, status FROM broadcast_recipients WHERE broadcast_id = ? ORDER BY seq", id)
	defer rows.Close()
	want := [][3]int64{{1, 1001, 0}, {2, 1002, 1}, {3, 1003, 2}}
	i := 0
	for rows.Next() {
		var s, c, q int64
		var st string
		rows.Scan(&s, &c, &q, &st)
		if i >= len(want) || [3]int64{s, c, q} != want[i] || st != "queued" {
			t.Errorf("recipient %d: %d %d %d %s", i, s, c, q, st)
		}
		i++
	}
	if i != 3 {
		t.Errorf("%d recipients", i)
	}
	// The journal has the action, with the size of the audience but neither
	// the text of the message nor a name.
	var actor, action, target, details string
	w.db.QueryRow("SELECT actor, action, target, details FROM audit_log WHERE action = 'broadcast.create'").Scan(&actor, &action, &target, &details)
	if actor != "boss" || target != fmt.Sprintf("broadcast:%d", id) || !strings.Contains(details, "3") {
		t.Errorf("journal: %s %s %s %q", actor, action, target, details)
	}
	for _, secret := range []string{"Hello", "class", "Alice", "Bob", "Carol"} {
		if strings.Contains(details, secret) {
			t.Errorf("journal details contain %q: %q", secret, details)
		}
	}
}

func TestCreateAudienceChanged(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := Input{Format: Markdown, Text: "x", Audience: Audience{KindActive, ""}}
	p, err := w.svc.Plan(ctx, w.db, in)
	if err != nil || len(p.Recipients) != 3 {
		t.Fatalf("plan: %v %v", p, err)
	}
	// Dave links his Telegram between the preview and the confirmation.
	w.db.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	_, err = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "k1", ExpectHash: p.Hash, Actor: "boss"})
	var ce *ChangedError
	if !errors.Is(err, ErrAudienceChanged) || !errors.As(err, &ce) || len(ce.Plan.Recipients) != 4 {
		t.Fatalf("err = %v", err)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 0 {
		t.Errorf("%d broadcasts after a refused confirmation", n)
	}
	// Confirming what was just shown works.
	if _, err := w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "k2", ExpectHash: ce.Plan.Hash, Actor: "boss"}); err != nil {
		t.Fatal(err)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_recipients"); n != 4 {
		t.Errorf("%d recipients", n)
	}
}

func TestCreateTwiceWithTheSameKey(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := Input{Format: Plain, Text: "x", Audience: Audience{KindActive, ""}}
	p, _ := w.svc.Plan(ctx, w.db, in)
	ci := CreateInput{Input: in, ConfirmKey: "same", ExpectHash: p.Hash, Actor: "boss"}
	a, err := w.svc.Create(ctx, ci)
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.svc.Create(ctx, ci)
	if err != nil || a != b {
		t.Errorf("second confirmation: %d %v, want %d", b, err, a)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 1 {
		t.Errorf("%d broadcasts", n)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_recipients"); n != 3 {
		t.Errorf("%d recipients", n)
	}
	if n := w.count("SELECT COUNT(*) FROM audit_log WHERE action = 'broadcast.create'"); n != 1 {
		t.Errorf("%d journal rows for one broadcast", n)
	}
}

// Twenty clicks of the same confirmation at once make one broadcast.
func TestCreateConcurrentSameKey(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := Input{Format: Plain, Text: "x", Audience: Audience{KindActive, ""}}
	p, _ := w.svc.Plan(ctx, w.db, in)
	var wg sync.WaitGroup
	ids := make([]int64, 20)
	errs := make([]error, 20)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i], errs[i] = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "double-click", ExpectHash: p.Hash, Actor: "boss"})
		}()
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("click %d: %d %v (first %d)", i, ids[i], errs[i], ids[0])
		}
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 1 {
		t.Errorf("%d broadcasts", n)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_recipients"); n != 3 {
		t.Errorf("%d recipients", n)
	}
}

// Broadcasts created at the same time with different keys are all kept.
func TestCreateConcurrentDifferentKeys(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := Input{Format: Plain, Text: fmt.Sprint("m", i), Audience: Audience{KindGroup, "A"}}
			p, _ := w.svc.Plan(ctx, w.db, in)
			_, errs[i] = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: fmt.Sprint("k", i), ExpectHash: p.Hash, Actor: "boss"})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("create %d: %v", i, err)
		}
	}
	// Group A is Alice, Bob and the archived Frank: 3 each.
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 8 {
		t.Errorf("%d broadcasts", n)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_recipients"); n != 24 {
		t.Errorf("%d recipients", n)
	}
	if n := w.count("SELECT COUNT(DISTINCT root_id) FROM broadcasts"); n != 8 {
		t.Errorf("%d distinct roots", n)
	}
}

func TestCreateRefusals(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	create := func(in Input) error {
		_, err := w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: fmt.Sprint("r", keyN), ExpectHash: "x", Actor: "boss"})
		keyN++
		return err
	}
	var me *MarkupError
	if err := create(Input{Format: Markdown, Text: "a **b", Audience: Audience{KindActive, ""}}); !errors.As(err, &me) || me.Key != "unclosed" {
		t.Errorf("bad markup: %v", err)
	}
	if err := create(Input{Format: Plain, Text: "x", Audience: Audience{KindGroup, "C"}}); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("nobody to write to: %v", err)
	}
	if err := create(Input{Format: Plain, Text: "x", Audience: Audience{KindStudent, "4"}}); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("student without Telegram: %v", err)
	}
	if err := create(Input{Format: Plain, Text: "x", Audience: Audience{"nobody", ""}}); err == nil {
		t.Error("an unknown audience")
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 0 {
		t.Errorf("%d broadcasts left behind", n)
	}
}

func TestPositionInQueue(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a := w.create(Audience{KindStudent, "1"}, "a")
	b := w.create(Audience{KindStudent, "2"}, "b")
	c := w.create(Audience{KindStudent, "3"}, "c")
	for id, want := range map[int64]int{a: 1, b: 2, c: 3} {
		d, err := w.svc.Get(ctx, id)
		if err != nil || d.Position != want {
			t.Errorf("broadcast %d: position %d (%v), want %d", id, d.Position, err, want)
		}
	}
	w.drain()
	d, _ := w.svc.Get(ctx, c)
	if d.Position != 0 || d.Status != StatusSent {
		t.Errorf("finished broadcast: position %d status %s", d.Position, d.Status)
	}
}
