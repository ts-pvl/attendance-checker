package broadcast

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"attendance/internal/bot"
	"attendance/internal/store"
)

func newDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// addStudent inserts an invented student; tg > 0 links that Telegram account.
func addStudent(t *testing.T, db *store.DB, id int64, name, group string, archived bool, tg int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "INSERT INTO students(id, name, grp, archived, created_at) VALUES (?, ?, ?, ?, 1)", id, name, group, archived); err != nil {
		t.Fatal(err)
	}
	if tg > 0 {
		if _, err := db.ExecContext(ctx, "INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (?, ?, 1)", id, tg); err != nil {
			t.Fatal(err)
		}
	}
}

// school is the roster used by the audience tests:
//
//	id name   group archived telegram
//	1  Alice  A     no       yes (1001)
//	2  Bob    A     no       yes (1002)
//	3  Carol  B     no       yes (1003)
//	4  Dave   B     no       NO
//	5  Erin   C     no       NO        (group C: nobody can be written to)
//	6  Frank  A     YES      yes (1006)
//	7  Grace  D     YES      yes (1007)
//	8  Heidi  E     YES      NO
func school(t *testing.T, db *store.DB) {
	t.Helper()
	addStudent(t, db, 1, "Alice", "A", false, 1001)
	addStudent(t, db, 2, "Bob", "A", false, 1002)
	addStudent(t, db, 3, "Carol", "B", false, 1003)
	addStudent(t, db, 4, "Dave", "B", false, 0)
	addStudent(t, db, 5, "Erin", "C", false, 0)
	addStudent(t, db, 6, "Frank", "A", true, 1006)
	addStudent(t, db, 7, "Grace", "D", true, 1007)
	addStudent(t, db, 8, "Heidi", "E", true, 0)
}

func ids(rs []Recipient) []int64 {
	var out []int64
	for _, r := range rs {
		out = append(out, r.StudentID)
	}
	return out
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- the fake world of the service tests ----

// fakeSender answers each chat from a script: the n-th call to a chat gets
// script[chat][n]; once the script runs out the call succeeds.
type fakeSender struct {
	mu     sync.Mutex
	script map[int64][]error
	calls  []sentCall
	hook   func(chatID int64) // runs inside SendHTML, before it answers
	clock  *fakeClock
}

type sentCall struct {
	chat int64
	html string
	at   time.Time
}

func (f *fakeSender) SendHTML(ctx context.Context, chatID int64, html string) error {
	f.mu.Lock()
	n := 0
	for _, c := range f.calls {
		if c.chat == chatID {
			n++
		}
	}
	f.calls = append(f.calls, sentCall{chatID, html, f.clock.Now()})
	var err error
	if s := f.script[chatID]; n < len(s) {
		err = s[n]
	}
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(chatID)
	}
	return err
}

func (f *fakeSender) chats() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int64
	for _, c := range f.calls {
		out = append(out, c.chat)
	}
	return out
}

func (f *fakeSender) callsTo(chat int64) []sentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sentCall
	for _, c := range f.calls {
		if c.chat == chat {
			out = append(out, c)
		}
	}
	return out
}

func apiErr(code int, desc string, retry int) error {
	return &bot.APIError{Code: code, Description: desc, RetryAfter: retry}
}

var errLost = &bot.SendError{Safe: false, Err: errors.New("connection reset")}

type world struct {
	t     *testing.T
	db    *store.DB
	svc   *Service
	tg    *fakeSender
	clock *fakeClock
}

// newWorld is a service on an empty database with the roster of school(),
// a fake Telegram, a fake clock and sending switched on.
func newWorld(t *testing.T) *world {
	t.Helper()
	db := newDB(t)
	school(t, db)
	clock := &fakeClock{t: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	tg := &fakeSender{script: map[int64][]error{}, clock: clock}
	svc := New(db, tg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.Now = clock.Now
	svc.Limiter.now, svc.Limiter.sleep = clock.Now, clock.Sleep
	if err := store.SetSetting(context.Background(), db, SettingEnabled, "1"); err != nil {
		t.Fatal(err)
	}
	return &world{t, db, svc, tg, clock}
}

var keyN int

// create queues a broadcast to a, with a fresh confirmation key.
func (w *world) create(a Audience, text string) int64 {
	w.t.Helper()
	return w.createFrom(0, a, text)
}

func (w *world) createFrom(parent int64, a Audience, text string) int64 {
	w.t.Helper()
	id, err := w.tryCreate(parent, a, text)
	if err != nil {
		w.t.Fatalf("create %v: %v", a, err)
	}
	return id
}

func (w *world) tryCreate(parent int64, a Audience, text string) (int64, error) {
	w.t.Helper()
	ctx := context.Background()
	in := Input{Format: Markdown, Text: text, Audience: a, ParentID: parent}
	p, err := w.svc.Plan(ctx, w.db, in)
	if err != nil {
		return 0, err
	}
	keyN++
	return w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: fmt.Sprintf("key-%d", keyN), ExpectHash: p.Hash, Actor: "boss"})
}

// drain steps the worker until nothing is left to do, moving the fake clock
// over every wait for a retry.
func (w *world) drain() {
	w.t.Helper()
	ctx := context.Background()
	for i := 0; i < 20000; i++ {
		did, wait, err := w.svc.Step(ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if did {
			continue
		}
		var active int
		w.db.QueryRow("SELECT COUNT(*) FROM broadcasts WHERE status IN ('queued','sending','cancelling')").Scan(&active)
		if active == 0 {
			return
		}
		w.clock.t = w.clock.t.Add(wait)
	}
	w.t.Fatal("the worker never finished")
}

func (w *world) status(id int64) string {
	var s string
	if err := w.db.QueryRow("SELECT status FROM broadcasts WHERE id = ?", id).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	return s
}

type recState struct {
	Status, Reason string
	Attempts       int
}

func (w *world) recipient(id, student int64) recState {
	var r recState
	if err := w.db.QueryRow("SELECT status, reason, attempts FROM broadcast_recipients WHERE broadcast_id = ? AND student_id = ?", id, student).Scan(&r.Status, &r.Reason, &r.Attempts); err != nil {
		w.t.Fatalf("recipient %d/%d: %v", id, student, err)
	}
	return r
}

func (w *world) count(q string, args ...any) int {
	var n int
	if err := w.db.QueryRow(q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *world) delivered(root int64) []int64 {
	rows, err := w.db.Query("SELECT student_id FROM broadcast_delivered WHERE root_id = ? ORDER BY student_id", root)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

func itoa(i int64) string { return strconv.FormatInt(i, 10) }
