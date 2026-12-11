package broadcast

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"attendance/internal/bot"
	"attendance/internal/store"
)

// fakeTelegram answers sendMessage like the real one and records who got what.
type fakeTelegram struct {
	delay time.Duration // how long Telegram takes to answer
	srv   *httptest.Server
	mu    sync.Mutex
	got   map[int64]int // chat -> messages received
	n     atomic.Int64
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{got: map[int64]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ChatID    int64  `json:"chat_id"`
			Text      string `json:"text"`
			ParseMode string `json:"parse_mode"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &m)
		if r.URL.Path != "/bot1:T/sendMessage" || m.ParseMode != "HTML" {
			http.Error(w, `{"ok":false,"error_code":400,"description":"Bad Request"}`, 400)
			return
		}
		time.Sleep(f.delay)
		f.mu.Lock()
		f.got[m.ChatID]++
		f.mu.Unlock()
		f.n.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTelegram) api() *bot.API { return bot.NewAPIAt(f.srv.URL + "/bot1:T") }

// maxPerChat is the most messages any one chat received.
func (f *fakeTelegram) maxPerChat() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := 0
	for _, n := range f.got {
		m = max(m, n)
	}
	return m
}

func (f *fakeTelegram) chats() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

const bigAudience = 500

// bigSchool has 500 students with Telegram and returns the service that sends
// through the fake Telegram. The rate limiter's clock is fake (it does not
// wait) so the test takes seconds, not the 20 s the real limit would.
func bigSchool(t *testing.T, tg *fakeTelegram, db *store.DB) *Service {
	t.Helper()
	ctx := context.Background()
	err := db.InTx(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= bigAudience; i++ {
			if _, err := tx.Exec("INSERT INTO students(id, name, grp, created_at) VALUES (?, ?, ?, 1)", i, fmt.Sprint("Student ", i), fmt.Sprint("G", i%10)); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (?, ?, 1)", i, 100000+i); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return newBigService(t, tg, db)
}

func newBigService(t *testing.T, tg *fakeTelegram, db *store.DB) *Service {
	svc := New(db, tg.api(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	clock := &fakeClock{t: time.Now()}
	svc.Limiter.now, svc.Limiter.sleep = clock.Now, clock.Sleep
	if err := store.SetSetting(context.Background(), db, SettingEnabled, "1"); err != nil {
		t.Fatal(err)
	}
	return svc
}

func createAll(t *testing.T, svc *Service) int64 {
	t.Helper()
	ctx := context.Background()
	in := Input{Format: Markdown, Text: "Hello **everyone**", Audience: Audience{KindActive, ""}}
	p, err := svc.Plan(ctx, svc.DB, in)
	if err != nil || len(p.Recipients) != bigAudience {
		t.Fatalf("plan: %v %v", err, p)
	}
	id, err := svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "big", ExpectHash: p.Hash, Actor: "boss"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func status(db *store.DB, id int64) string {
	var s string
	db.QueryRow("SELECT status FROM broadcasts WHERE id = ?", id).Scan(&s)
	return s
}

// 500 people through the real client and the real worker, while the database
// is also written to all the time (QR scans at the start of a lesson).
func TestFiveHundredRecipients(t *testing.T) {
	db := newDB(t)
	tg := newFakeTelegram(t)
	svc := bigSchool(t, tg, db)
	id := createAll(t, svc)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)

	var worst atomic.Int64 // slowest write by someone else, in ms
	var writes atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			start := time.Now()
			if _, err := db.Exec("INSERT INTO events(at, kind, host) VALUES (?, 'heartbeat', 'PC-01')", i); err != nil {
				t.Errorf("a write failed while broadcasting: %v", err)
				return
			}
			writes.Add(1)
			if ms := time.Since(start).Milliseconds(); ms > worst.Load() {
				worst.Store(ms)
			}
			time.Sleep(time.Millisecond)
		}
	}()

	waitFor(t, "the broadcast to finish", 60*time.Second, func() bool { return status(db, id) == "sent" })
	close(stop)
	wg.Wait()

	if tg.chats() != bigAudience || tg.maxPerChat() != 1 || tg.n.Load() != bigAudience {
		t.Errorf("%d chats got %d messages, at most %d each; want 500 / 500 / 1", tg.chats(), tg.n.Load(), tg.maxPerChat())
	}
	var sent, delivered, attempts int
	db.QueryRow("SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ? AND status = 'sent'", id).Scan(&sent)
	db.QueryRow("SELECT COUNT(*) FROM broadcast_delivered WHERE root_id = ?", id).Scan(&delivered)
	db.QueryRow("SELECT COUNT(*) FROM broadcast_attempts WHERE broadcast_id = ? AND outcome = 'sent'", id).Scan(&attempts)
	if sent != bigAudience || delivered != bigAudience || attempts != bigAudience {
		t.Errorf("sent %d, delivered %d, attempts logged %d", sent, delivered, attempts)
	}
	// With no pauses at all between messages (the fake limiter) the worker
	// takes the write lock back to back. That never happens for real (the
	// limit is 25 a second), so only the outcome is checked here: nobody's
	// write failed (the writer above reports any error). The next test
	// checks the delay at the real rate.
	if writes.Load() == 0 {
		t.Error("the concurrent writer never got in")
	}
	t.Logf("unthrottled: %d concurrent writes during the broadcast, slowest %d ms", writes.Load(), worst.Load())
}

// At the real rate (25 a second, so 40 ms between messages) other writers,
// such as QR scans, go through at once and the worker does not slow them.
func TestScansAreNotSlowedAtTheRealRate(t *testing.T) {
	db := newDB(t)
	tg := newFakeTelegram(t)
	svc := bigSchool(t, tg, db)
	svc.Limiter = NewLimiter(25, 5) // the real clock
	id := createAll(t, svc)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	var worst int64
	writes := 0
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); writes++ {
		start := time.Now()
		if _, err := db.Exec("INSERT INTO events(at, kind, host) VALUES (?, 'scan', 'PC-01')", writes); err != nil {
			t.Fatal(err)
		}
		worst = max(worst, time.Since(start).Milliseconds())
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
	sent := int(tg.n.Load())
	// 5 at once and 25 a second for 2 s: about 55, and never more than 60.
	if sent < 40 || sent > 60 {
		t.Errorf("%d messages in 2 s at 25 a second", sent)
	}
	if writes < 100 || worst > 500 { // the database would wait up to 5000 ms
		t.Errorf("%d writes in 2 s, the slowest took %d ms", writes, worst)
	}
	if s := status(db, id); s != "sending" {
		t.Errorf("status %s", s)
	}
	t.Logf("%d messages sent; %d writes by others, slowest %d ms", sent, writes, worst)
}

// The server stops in the middle of a broadcast and starts again: nobody gets
// the message twice, nobody is forgotten, and the one message that was on its
// way is "unknown", not repeated.
func TestRestartInTheMiddle(t *testing.T) {
	db := newDB(t)
	tg := newFakeTelegram(t)
	svc1 := bigSchool(t, tg, db)
	id := createAll(t, svc1)

	ctx1, cancel1 := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc1.Run(ctx1); close(done) }()
	waitFor(t, "100 messages", 30*time.Second, func() bool { return tg.n.Load() >= 100 })
	cancel1()
	<-done
	if s := status(db, id); s == "sent" {
		t.Skip("the broadcast finished before the stop; nothing to test")
	}

	// A new process: same database, new service.
	svc2 := newBigService(t, tg, db)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go svc2.Run(ctx2)
	waitFor(t, "the broadcast to finish", 60*time.Second, func() bool {
		s := status(db, id)
		return s == "sent" || s == "partial"
	})

	if tg.maxPerChat() != 1 {
		t.Errorf("somebody got the message %d times", tg.maxPerChat())
	}
	var sent, unknown, other int
	db.QueryRow("SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ? AND status = 'sent'", id).Scan(&sent)
	db.QueryRow("SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ? AND status = 'unknown'", id).Scan(&unknown)
	db.QueryRow("SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ? AND status NOT IN ('sent','unknown')", id).Scan(&other)
	// Everyone has an answer; at most the messages that were on their way are unknown.
	if sent+unknown != bigAudience || other != 0 || unknown > svc1.Senders {
		t.Errorf("sent %d, unknown %d, others %d", sent, unknown, other)
	}
	// Every chat the fake Telegram saw is accounted for: sent, or an unknown one that did arrive.
	if got := tg.chats(); got < sent || got > sent+unknown {
		t.Errorf("Telegram saw %d chats, the database says %d sent and %d unknown", got, sent, unknown)
	}
	t.Logf("sent %d, unknown %d (the message that was on its way when the server stopped)", sent, unknown)
}

// Telegram takes time to answer (here 30 ms). One sender would manage about
// 33 a second at best, in practice less; several senders sharing the one
// limiter keep up with the limit. Each person still gets exactly one message.
func TestSendersWorkInParallel(t *testing.T) {
	db := newDB(t)
	tg := newFakeTelegram(t)
	tg.delay = 30 * time.Millisecond
	svc := bigSchool(t, tg, db)
	if svc.Senders < 2 {
		t.Fatalf("%d senders", svc.Senders)
	}
	id := createAll(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	go svc.Run(ctx)
	waitFor(t, "the broadcast to finish", 60*time.Second, func() bool { return status(db, id) == "sent" })
	took := time.Since(start)
	// One sender needs 500 x 30 ms = 15 s; four need about 4 s (up to 11 s under the race detector).
	if took > 13*time.Second {
		t.Errorf("500 messages took %v with %d senders", took, svc.Senders)
	}
	if tg.chats() != bigAudience || tg.maxPerChat() != 1 {
		t.Errorf("%d chats, at most %d messages each", tg.chats(), tg.maxPerChat())
	}
	var sent, tries int
	db.QueryRow("SELECT COUNT(*), SUM(attempts) FROM broadcast_recipients WHERE broadcast_id = ? AND status = 'sent'", id).Scan(&sent, &tries)
	if sent != bigAudience || tries != bigAudience {
		t.Errorf("sent %d with %d attempts", sent, tries)
	}
	t.Logf("500 messages in %v with %d senders", took, svc.Senders)
}
