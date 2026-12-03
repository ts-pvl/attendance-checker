package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"attendance/internal/bot"
	"attendance/internal/broadcast"
)

// bcSender is a fake Telegram: it records what was sent, and fails the chats
// named in fail with the given Telegram error.
type bcSender struct {
	mu   sync.Mutex
	sent []string // "chat:html"
	fail map[int64]error
}

func (f *bcSender) SendHTML(ctx context.Context, chat int64, html string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, fmt.Sprintf("%d:%s", chat, html))
	return f.fail[chat]
}

type bcWorld struct {
	*testServer
	tg    *bcSender
	admin *http.Cookie
	csrf  string
	teach *http.Cookie
	tcsrf string
}

// newBroadcastWorld: Alice, Bob (group A) and Carol (B) have Telegram, Dave
// (B) has not, Erin (A) left and has. The service is on, sending is on.
func newBroadcastWorld(t *testing.T) *bcWorld {
	ts := newTestServer(t)
	for _, st := range []struct {
		id        int64
		name, grp string
		archived  bool
		tg        int64
	}{{1, "Alice", "A", false, 1001}, {2, "Bob", "A", false, 1002}, {3, "Carol", "B", false, 1003}, {4, "Dave", "B", false, 0}, {5, "Erin", "A", true, 1005}} {
		if _, err := ts.s.DB.Exec("INSERT INTO students(id, name, grp, archived, created_at) VALUES (?, ?, ?, ?, 1)", st.id, st.name, st.grp, st.archived); err != nil {
			t.Fatal(err)
		}
		if st.tg > 0 {
			ts.s.DB.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (?, ?, 1)", st.id, st.tg)
		}
	}
	w := &bcWorld{testServer: ts, tg: &bcSender{fail: map[int64]error{}}}
	w.s.Broadcast = broadcast.New(ts.s.DB, w.tg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.s.Broadcast.Now = ts.s.Now
	if err := w.s.Broadcast.SetEnabled(context.Background(), true, "setup"); err != nil {
		t.Fatal(err)
	}
	w.admin, w.csrf = ts.login("boss")
	w.teach, w.tcsrf = ts.login("teach")
	return w
}

func (w *bcWorld) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.s.DB.QueryRow(q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *bcWorld) get(c *http.Cookie, path string) *httptest.ResponseRecorder {
	return w.do(req{method: "GET", path: path, ip: staffIP, cookie: c})
}

func (w *bcWorld) post(c *http.Cookie, token, path string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", token)
	return w.do(req{method: "POST", path: path, ip: staffIP, cookie: c, form: form})
}

func (w *bcWorld) body(c *http.Cookie, path string) string {
	w.t.Helper()
	r := w.get(c, path)
	if r.Code != 200 {
		w.t.Fatalf("GET %s: %d", path, r.Code)
	}
	return r.Body.String()
}

// work runs the worker until nothing is left to send.
func (w *bcWorld) work() {
	w.t.Helper()
	for i := 0; i < 1000; i++ {
		did, _, err := w.s.Broadcast.Step(context.Background())
		if err != nil {
			w.t.Fatal(err)
		}
		if !did {
			return
		}
	}
}

var keyRe = regexp.MustCompile(`name="key" value="([0-9a-f]+)"`)
var hashRe = regexp.MustCompile(`name="hash" value="([0-9a-f]+)"`)

// preview posts the form and returns the page.
func (w *bcWorld) preview(form url.Values) string {
	w.t.Helper()
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/preview", form)
	if r.Code != 200 {
		w.t.Fatalf("preview: %d", r.Code)
	}
	return r.Body.String()
}

// send previews and confirms; it returns the confirmation's response.
func (w *bcWorld) send(form url.Values) *httptest.ResponseRecorder {
	w.t.Helper()
	page := w.preview(form)
	k, h := keyRe.FindStringSubmatch(page), hashRe.FindStringSubmatch(page)
	if k == nil || h == nil {
		w.t.Fatalf("no confirmation in the preview:\n%s", page)
	}
	f := url.Values{}
	for key, v := range form {
		f[key] = v
	}
	f.Set("key", k[1])
	f.Set("hash", h[1])
	return w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f)
}

func activeForm(text string) url.Values {
	return url.Values{"format": {"markdown"}, "text": {text}, "aud": {"active"}}
}

func TestBroadcastTabAccess(t *testing.T) {
	w := newBroadcastWorld(t)
	for _, c := range []*http.Cookie{w.admin, w.teach} {
		b := w.body(c, "/admin/broadcasts")
		if !strings.Contains(b, `href="/admin/broadcasts"`) || !strings.Contains(b, "Broadcasts") {
			t.Error("no Broadcasts tab")
		}
	}
	// A teacher looks but does not touch: no buttons, and 403 on every action.
	tb := w.body(w.teach, "/admin/broadcasts")
	if strings.Contains(tb, "/admin/broadcasts/new") || strings.Contains(tb, "/admin/broadcasts/enable") || !strings.Contains(tb, "only an admin") {
		t.Error("teacher sees admin buttons")
	}
	if !strings.Contains(w.body(w.admin, "/admin/broadcasts"), "/admin/broadcasts/new") {
		t.Error("admin has no New button")
	}
	for _, path := range []string{"/admin/broadcasts/new", "/admin/broadcasts/students?q=a", "/admin/broadcasts/1/retry"} {
		if r := w.get(w.teach, path); r.Code != 403 {
			t.Errorf("teacher GET %s: %d", path, r.Code)
		}
	}
	for _, path := range []string{"/admin/broadcasts/preview", "/admin/broadcasts/confirm", "/admin/broadcasts/enable", "/admin/broadcasts/delete-all", "/admin/broadcasts/1/cancel", "/admin/broadcasts/1/delete"} {
		if r := w.post(w.teach, w.tcsrf, path, activeForm("x")); r.Code != 403 {
			t.Errorf("teacher POST %s: %d", path, r.Code)
		}
		if r := w.do(req{method: "POST", path: path, ip: staffIP, cookie: w.admin, form: activeForm("x")}); r.Code != 403 {
			t.Errorf("POST %s without a CSRF token: %d", path, r.Code)
		}
	}
	// Nobody logged in is sent to the login page.
	if r := w.do(req{method: "GET", path: "/admin/broadcasts", ip: staffIP}); r.Code != http.StatusSeeOther {
		t.Errorf("not logged in: %d", r.Code)
	}
}

func TestBroadcastWithoutBot(t *testing.T) {
	w := newBroadcastWorld(t)
	w.s.Broadcast = nil
	for _, path := range []string{"/admin/broadcasts", "/admin/broadcasts/new", "/admin/broadcasts/1"} {
		if b := w.body(w.admin, path); !strings.Contains(b, "switched off on this server") {
			t.Errorf("%s: no notice", path)
		}
	}
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/preview", activeForm("x")); r.Code != 200 || !strings.Contains(r.Body.String(), "switched off") {
		t.Errorf("preview: %d", r.Code)
	}
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/1/cancel", nil); r.Code != 404 {
		t.Errorf("cancel: %d", r.Code)
	}
}

func TestBroadcastFlow(t *testing.T) {
	w := newBroadcastWorld(t)
	form := w.body(w.admin, "/admin/broadcasts/new")
	// Alice, Bob and Carol have not left and have Telegram; Erin left.
	for _, want := range []string{"Students (3)", "Leavers (1)", "Everyone (students and leavers) (4)", `name="text"`, "A (3)", "B (1)"} {
		if !strings.Contains(form, want) {
			t.Errorf("form lacks %q", want)
		}
	}
	page := w.preview(activeForm("Hi **all**, see [here](https://example.com/a?b=1&c=2)"))
	for _, want := range []string{
		`Hi <b>all</b>, see <a href="https://example.com/a?b=1&amp;c=2">here</a>`,
		"3 people will receive this message: Students.", "Send to 3 people",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 0 {
		t.Fatalf("a preview made %d broadcasts", n)
	}

	r := w.send(activeForm("Hi **all**"))
	if r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/admin/broadcasts/1" {
		t.Fatalf("confirm: %d %s", r.Code, r.Header().Get("Location"))
	}
	if msg, isErr := flashOf(r); isErr || msg != "Broadcast #1 is queued." {
		t.Errorf("flash %q", msg)
	}

	card := w.body(w.admin, "/admin/broadcasts/1")
	for _, want := range []string{"Waiting to be sent", "#1 in the queue", `hx-trigger="every 2s"`, `hx-get="/admin/broadcasts/1/progress"`, "/admin/broadcasts/1/cancel", "<b>all</b>"} {
		if !strings.Contains(card, want) {
			t.Errorf("waiting card lacks %q", want)
		}
	}
	if !strings.Contains(w.body(w.admin, "/admin/broadcasts"), "#1 in the queue") {
		t.Error("the list does not show the position")
	}

	w.work()
	// Alice, Bob, Carol: each got the converted text.
	if len(w.tg.sent) != 3 || w.tg.sent[0] != "1001:Hi <b>all</b>" || w.tg.sent[2] != "1003:Hi <b>all</b>" {
		t.Errorf("sent %v", w.tg.sent)
	}
	done := w.body(w.admin, "/admin/broadcasts/1")
	for _, want := range []string{">Sent<", "Finished: 3 sent, 0 errors, 0 with unknown result, 0 not sent.", "Alice", "Bob", "Carol"} {
		if !strings.Contains(done, want) {
			t.Errorf("finished card lacks %q", want)
		}
	}
	if strings.Contains(done, "hx-trigger") || strings.Contains(done, "/cancel") {
		t.Error("a finished broadcast keeps refreshing or offers to cancel")
	}
	// The refresh fragment is the same block, without the page around it.
	frag := w.body(w.admin, "/admin/broadcasts/1/progress")
	if strings.Contains(frag, "<html") || !strings.Contains(frag, `id="bc-progress"`) {
		t.Errorf("fragment: %.200s", frag)
	}
	// After it finished the list says so.
	if l := w.body(w.admin, "/admin/broadcasts"); !strings.Contains(l, "Broadcast #1 finished: 3 sent, 0 with errors.") {
		t.Error("no note about the finished broadcast")
	}
	// A teacher sees the results, and no buttons.
	tc := w.body(w.teach, "/admin/broadcasts/1")
	if !strings.Contains(tc, "Alice") || strings.Contains(tc, "/admin/broadcasts/1/delete") || strings.Contains(tc, "/admin/broadcasts/1/cancel") {
		t.Error("teacher's card")
	}
	// The journal has it, without the text.
	j := w.body(w.admin, "/admin/journal")
	if !strings.Contains(j, "broadcast.create") || !strings.Contains(j, "broadcast:1") || strings.Contains(j, "Hi **all**") {
		t.Error("journal")
	}
}

// Clicking "send" twice makes one broadcast.
func TestBroadcastDoubleConfirmation(t *testing.T) {
	w := newBroadcastWorld(t)
	form := activeForm("once")
	page := w.preview(form)
	f := url.Values{"key": {keyRe.FindStringSubmatch(page)[1]}, "hash": {hashRe.FindStringSubmatch(page)[1]}}
	for k, v := range form {
		f[k] = v
	}
	a := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f)
	b := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f)
	if a.Header().Get("Location") != "/admin/broadcasts/1" || b.Header().Get("Location") != "/admin/broadcasts/1" {
		t.Errorf("locations %s %s", a.Header().Get("Location"), b.Header().Get("Location"))
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 1 {
		t.Errorf("%d broadcasts", n)
	}
	if !strings.Contains(w.body(w.admin, "/admin/broadcasts/new"), "data-once") {
		t.Error("the form does not stop a second click")
	}
}

func TestBroadcastPreviewRefusals(t *testing.T) {
	w := newBroadcastWorld(t)
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"unclosed bold", activeForm("a **b"), "The mark that starts at character 3 is never closed."},
		{"javascript link", activeForm("[x](javascript:alert(1))"), "The address of the link at character 1 is not valid"},
		{"empty", activeForm("  "), "Write a message."},
		{"too long", activeForm(strings.Repeat("a", 4097)), "longer than 4096 characters"},
		{"nobody: Dave has no Telegram", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"student"}, "student": {"4"}}, "Nobody to send to"},
		{"group missing", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"group"}}, "Choose who gets the message."},
	}
	for _, c := range cases {
		page := w.preview(c.form)
		if !strings.Contains(page, c.want) {
			t.Errorf("%s: no %q", c.name, c.want)
		}
		if strings.Contains(page, "/admin/broadcasts/confirm") {
			t.Errorf("%s: a confirmation is offered", c.name)
		}
		if !strings.Contains(page, `name="text"`) {
			t.Errorf("%s: the form is gone", c.name)
		}
	}
	// What the person typed stays in the box so they can fix it.
	if page := w.preview(activeForm("a **b")); !strings.Contains(page, "a **b</textarea>") {
		t.Error("the text was lost")
	}
	// Confirming a broken text is refused too, even if someone skips the preview.
	f := activeForm("a **b")
	f.Set("key", "k")
	f.Set("hash", "h")
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f); r.Code != 200 || w.count("SELECT COUNT(*) FROM broadcasts") != 0 {
		t.Errorf("confirm of a broken text: %d", r.Code)
	}
}

// What the admin types can never become markup of its own in the preview.
func TestBroadcastPreviewIsSafe(t *testing.T) {
	w := newBroadcastWorld(t)
	page := w.preview(url.Values{"format": {"markdown"}, "text": {`<script>alert(1)</script> <img src=x onerror=alert(1)> **b**`}, "aud": {"active"}})
	if strings.Contains(page, "<script>alert") || strings.Contains(page, "<img src=x") {
		t.Error("typed HTML reached the page")
	}
	if !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(page, "<b>b</b>") {
		t.Errorf("preview: %s", page)
	}
	// A link address with quotes cannot break out of its attribute.
	page = w.preview(url.Values{"format": {"markdown"}, "text": {`[x](https://a.b/"onmouseover="alert(1))`}, "aud": {"active"}})
	if strings.Contains(page, `onmouseover="alert`) {
		t.Error("attribute injection through an address")
	}
}

func TestBroadcastAudienceChangedAfterPreview(t *testing.T) {
	w := newBroadcastWorld(t)
	form := activeForm("hello")
	page := w.preview(form)
	// Dave links Telegram while the admin reads the preview.
	w.s.DB.Exec("INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	f := url.Values{"key": {keyRe.FindStringSubmatch(page)[1]}, "hash": {hashRe.FindStringSubmatch(page)[1]}}
	for k, v := range form {
		f[k] = v
	}
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f)
	b := r.Body.String()
	if r.Code != 200 || !strings.Contains(b, "The audience changed while you were reading: now 4 people.") || !strings.Contains(b, "Send to 4 people") {
		t.Errorf("%d %s", r.Code, b)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 0 {
		t.Errorf("%d broadcasts were made without a new confirmation", n)
	}
	// The new preview has its own hash: confirming it works.
	f.Set("hash", hashRe.FindStringSubmatch(b)[1])
	f.Set("key", keyRe.FindStringSubmatch(b)[1])
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f); r.Code != http.StatusSeeOther {
		t.Errorf("second confirmation: %d", r.Code)
	}
}

func TestBroadcastAudiencesAndStudentSearch(t *testing.T) {
	w := newBroadcastWorld(t)
	// Group A has Alice, Bob and Erin (who left): 3. One student: Carol.
	for form, people := range map[string]string{
		"group A": "3", "left": "1", "all": "4", "student 3": "1",
	} {
		f := url.Values{"format": {"plain"}, "text": {"x"}}
		switch form {
		case "group A":
			f.Set("aud", "group")
			f.Set("group", "A")
		case "student 3":
			f.Set("aud", "student")
			f.Set("student", "3")
		default:
			f.Set("aud", form)
		}
		if page := w.preview(f); !strings.Contains(page, "Send to "+people+" people") {
			t.Errorf("%s: want %s people", form, people)
		}
	}
	// The picked student stays ticked on the page.
	page := w.preview(url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"student"}, "student": {"3"}})
	if !strings.Contains(page, `value="3" checked`) || !strings.Contains(page, "Carol") {
		t.Error("the chosen student is not shown")
	}
	// Search: only students with Telegram, by part of the name.
	b := w.body(w.admin, "/admin/broadcasts/students?q=ali")
	if !strings.Contains(b, "Alice") || strings.Contains(b, "Bob") || strings.Contains(b, "<html") {
		t.Errorf("search: %s", b)
	}
	if b := w.body(w.admin, "/admin/broadcasts/students?q=dave"); strings.Contains(b, "Dave") || !strings.Contains(b, "Type a name") {
		t.Errorf("student without Telegram: %s", b)
	}
}

func TestBroadcastCancelAndDelete(t *testing.T) {
	w := newBroadcastWorld(t)
	w.send(activeForm("first"))
	w.send(activeForm("second"))
	// While waiting a broadcast cannot be deleted.
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/1/delete", nil)
	if msg, isErr := flashOf(r); !isErr || !strings.Contains(msg, "cannot be deleted") || w.count("SELECT COUNT(*) FROM broadcasts") != 2 {
		t.Errorf("delete of a waiting broadcast: %q", msg)
	}
	r = w.post(w.admin, w.csrf, "/admin/broadcasts/1/cancel", nil)
	if msg, isErr := flashOf(r); isErr || msg != "Broadcast #1 is cancelled." || r.Header().Get("Location") != "/admin/broadcasts/1" {
		t.Errorf("cancel: %q %v %s", msg, isErr, r.Header().Get("Location"))
	}
	card := w.body(w.admin, "/admin/broadcasts/1")
	if !strings.Contains(card, "Cancelled") || strings.Contains(card, "/admin/broadcasts/1/cancel") || !strings.Contains(card, "/admin/broadcasts/1/delete") || !strings.Contains(card, "/admin/broadcasts/1/retry") {
		t.Error("cancelled card")
	}
	// The second one is not touched: it goes out.
	w.work()
	if len(w.tg.sent) != 3 || !strings.HasSuffix(w.tg.sent[0], ":second") {
		t.Errorf("sent %v", w.tg.sent)
	}
	// Delete one; then delete all results.
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/1/delete", nil); r.Header().Get("Location") != "/admin/broadcasts" {
		t.Errorf("delete: %d %s", r.Code, r.Header().Get("Location"))
	}
	if r := w.get(w.admin, "/admin/broadcasts/1"); r.Code != 404 {
		t.Errorf("deleted broadcast: %d", r.Code)
	}
	w.send(activeForm("third, still waiting"))
	r = w.post(w.admin, w.csrf, "/admin/broadcasts/delete-all", nil)
	if msg, _ := flashOf(r); msg != "1 broadcasts deleted." || w.count("SELECT COUNT(*) FROM broadcasts") != 1 {
		t.Errorf("delete all: %q, %d left", msg, w.count("SELECT COUNT(*) FROM broadcasts"))
	}
	if !strings.Contains(w.body(w.admin, "/admin/broadcasts"), "data-confirm=") {
		t.Error("delete-all asks for no confirmation")
	}
}

func TestBroadcastRepeat(t *testing.T) {
	w := newBroadcastWorld(t)
	w.tg.fail[1002] = &bot.APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	w.send(activeForm("news"))
	w.work()
	card := w.body(w.admin, "/admin/broadcasts/1")
	for _, want := range []string{"Finished with errors", "Bob", "The student blocked the bot or left Telegram.", "Repeat unsent", "Finished: 2 sent, 1 errors"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q", want)
		}
	}
	// The repeat page: who they are, and a confirmation.
	rp := w.body(w.admin, "/admin/broadcasts/1/retry")
	for _, want := range []string{"Repeat of broadcast #1", "1 people will receive this message", "2 already received it and are left out.", "1 could not be reached (1 blocked the bot)", "Send to 1 people"} {
		if !strings.Contains(rp, want) {
			t.Errorf("repeat page lacks %q", want)
		}
	}
	delete(w.tg.fail, 1002)
	page := w.preview(url.Values{"format": {"markdown"}, "text": {"news, again"}, "aud": {"active"}, "parent": {"1"}})
	f := url.Values{"format": {"markdown"}, "text": {"news, again"}, "aud": {"active"}, "parent": {"1"},
		"key": {keyRe.FindStringSubmatch(page)[1]}, "hash": {hashRe.FindStringSubmatch(page)[1]}}
	if r := w.post(w.admin, w.csrf, "/admin/broadcasts/confirm", f); r.Header().Get("Location") != "/admin/broadcasts/2" {
		t.Fatalf("confirm repeat: %d %s", r.Code, r.Header().Get("Location"))
	}
	// While it waits another repeat is refused with a message.
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/preview", url.Values{"format": {"markdown"}, "text": {"again"}, "aud": {"active"}, "parent": {"1"}})
	if msg, isErr := flashOf(r); r.Code != http.StatusSeeOther || !isErr || !strings.Contains(msg, "already waiting or being sent") {
		t.Errorf("second repeat: %d %q", r.Code, msg)
	}
	w.work()
	// Only Bob was sent the repeat; the first card lists it.
	if last := w.tg.sent[len(w.tg.sent)-1]; last != "1002:news, again" || len(w.tg.sent) != 4 {
		t.Errorf("sent %v", w.tg.sent)
	}
	first := w.body(w.admin, "/admin/broadcasts/1")
	if !strings.Contains(first, "Repeats") || !strings.Contains(first, `href="/admin/broadcasts/2"`) {
		t.Error("the history of repeats is not on the original's card")
	}
	second := w.body(w.admin, "/admin/broadcasts/2")
	if !strings.Contains(second, `href="/admin/broadcasts/1"`) || !strings.Contains(second, "Repeat of broadcast") {
		t.Error("the repeat does not link to the original")
	}
	// Deleting the original keeps the repeat.
	w.post(w.admin, w.csrf, "/admin/broadcasts/1/delete", nil)
	if b := w.body(w.admin, "/admin/broadcasts/2"); !strings.Contains(b, "The original broadcast was deleted.") {
		t.Error("no note about the deleted original")
	}
}

func TestBroadcastHistoryPagesAndPeriod(t *testing.T) {
	w := newBroadcastWorld(t)
	ctx := context.Background()
	for i := 1; i <= 25; i++ {
		in := broadcast.Input{Format: broadcast.Plain, Text: fmt.Sprint("m", i), Audience: broadcast.Audience{Kind: broadcast.KindStudent, Arg: "1"}}
		p, _ := w.s.Broadcast.Plan(ctx, w.s.DB, in)
		if _, err := w.s.Broadcast.Create(ctx, broadcast.CreateInput{Input: in, ConfirmKey: fmt.Sprint("k", i), ExpectHash: p.Hash, Actor: "boss"}); err != nil {
			t.Fatal(err)
		}
	}
	// Ids 1-10 were made on 1 March, 11-25 on 10 March (Almaty).
	w.s.DB.Exec("UPDATE broadcasts SET created_at = ? WHERE id <= 10", w.now.AddDate(0, 0, -9).UnixMilli())
	rows := func(path string) []string {
		b := w.body(w.admin, path)
		return regexp.MustCompile(`<a href="/admin/broadcasts/(\d+)">\d+</a></td>`).FindAllString(b, -1)
	}
	if got := rows("/admin/broadcasts"); len(got) != 20 || !strings.Contains(got[0], "/25\"") || !strings.Contains(got[19], "/6\"") {
		t.Errorf("page 1: %d rows, first %v", len(got), got)
	}
	if got := rows("/admin/broadcasts?page=2"); len(got) != 5 || !strings.Contains(got[0], "/5\"") || !strings.Contains(got[4], "/1\"") {
		t.Errorf("page 2: %v", got)
	}
	// A period of your own: from 5 to 12 March includes only ids 11-25.
	if got := rows("/admin/broadcasts?from=2026-03-05&to=2026-03-12"); len(got) != 15 {
		t.Errorf("period: %d rows", len(got))
	}
	// The last day counts whole: to=1 March includes 1 March.
	if got := rows("/admin/broadcasts?from=2026-03-01&to=2026-03-01"); len(got) != 10 {
		t.Errorf("one day: %d rows", len(got))
	}
	if got := rows("/admin/broadcasts?from=2026-02-01&to=2026-02-28"); len(got) != 0 {
		t.Errorf("empty period: %d rows", len(got))
	}
	if b := w.body(w.admin, "/admin/broadcasts?from=2026-02-01&to=2026-02-28"); !strings.Contains(b, "No broadcasts in this period.") {
		t.Error("no empty message")
	}
}

func TestBroadcastSwitch(t *testing.T) {
	w := newBroadcastWorld(t)
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/enable", url.Values{"on": {"0"}, "return": {"/admin/broadcasts"}})
	if msg, _ := flashOf(r); msg != "Sending is off." || w.s.Broadcast.Enabled(context.Background()) {
		t.Errorf("switch off: %q", msg)
	}
	if b := w.body(w.admin, "/admin/broadcasts"); !strings.Contains(b, "Sending is off") || !strings.Contains(b, "Turn sending on") {
		t.Error("the page does not show it")
	}
	w.send(activeForm("waits"))
	w.work()
	if len(w.tg.sent) != 0 {
		t.Errorf("sent while off: %v", w.tg.sent)
	}
	w.post(w.admin, w.csrf, "/admin/broadcasts/enable", url.Values{"on": {"1"}})
	w.work()
	if len(w.tg.sent) != 3 {
		t.Errorf("after switching on: %v", w.tg.sent)
	}
	if n := w.count("SELECT COUNT(*) FROM audit_log WHERE action IN ('broadcast.disable', 'broadcast.enable')"); n != 3 {
		t.Errorf("%d journal rows", n) // setup, off, on
	}
}

// The strict CSP: no inline script, no style attribute, in any broadcast page.
func TestBroadcastPagesHaveNoInlineScriptOrStyle(t *testing.T) {
	w := newBroadcastWorld(t)
	w.send(activeForm("x"))
	w.work()
	inline := regexp.MustCompile(`(?i)<script(\s[^>]*)?>|\sstyle=|\son[a-z]+=`)
	for _, path := range []string{"/admin/broadcasts", "/admin/broadcasts/new", "/admin/broadcasts/1", "/admin/broadcasts/1/progress", "/admin/broadcasts/students?q=a"} {
		b := w.body(w.admin, path)
		for _, m := range inline.FindAllString(b, -1) {
			if !strings.Contains(m, "src=") {
				t.Errorf("%s: inline %q", path, m)
			}
		}
	}
	if b := w.body(w.admin, "/admin/broadcasts/new"); !strings.Contains(b, "/static/broadcast.js") {
		t.Error("the form's script is not loaded")
	}
	if b := w.body(w.admin, "/admin/broadcasts"); strings.Contains(b, "/static/broadcast.js") {
		t.Error("the script is loaded on pages that do not use it")
	}
}

// In Russian every text is translated: no raw key such as "bc.st.queued" is left on any page.
func TestBroadcastPagesInRussian(t *testing.T) {
	w := newBroadcastWorld(t)
	w.tg.fail[1002] = &bot.APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	w.send(activeForm("Привет, **мир**"))
	w.work()
	w.send(activeForm("ещё одна"))
	w.s.Cfg.Lang = "ru"
	if err := w.s.parseTemplates(); err != nil {
		t.Fatal(err)
	}
	raw := regexp.MustCompile(`\b(bc|nav)\.[a-z_]+(\.[a-z_]+)*\b`)
	for _, path := range []string{
		"/admin/broadcasts", "/admin/broadcasts/new", "/admin/broadcasts/1", "/admin/broadcasts/2", "/admin/broadcasts/1/progress",
		"/admin/broadcasts/1/retry", "/admin/broadcasts/students?q=al",
	} {
		b := w.body(w.admin, path)
		if m := raw.FindString(b); m != "" {
			t.Errorf("%s: untranslated %q", path, m)
		}
	}
	if b := w.body(w.admin, "/admin/broadcasts/1"); !strings.Contains(b, "Завершена с ошибками") || !strings.Contains(b, "Ученик заблокировал бота") {
		t.Error("the card is not in Russian")
	}
	if b := w.body(w.admin, "/admin/broadcasts/2"); !strings.Contains(b, "Ожидает отправки") || !strings.Contains(b, "1-я в очереди") {
		t.Error("the waiting card is not in Russian")
	}
	if b := w.body(w.admin, "/admin/broadcasts"); !strings.Contains(b, ">Рассылки<") {
		t.Error("no Russian tab name")
	}
	page := w.preview(url.Values{"format": {"markdown"}, "text": {"a **b"}, "aud": {"active"}})
	if !strings.Contains(page, "не закрыта") {
		t.Error("the markup error is not in Russian")
	}
}
