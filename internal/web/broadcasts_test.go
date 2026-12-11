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
	for _, path := range []string{"/admin/broadcasts/new", "/admin/broadcasts/1/retry"} {
		if r := w.get(w.teach, path); r.Code != 403 {
			t.Errorf("teacher GET %s: %d", path, r.Code)
		}
	}
	for _, path := range []string{"/admin/broadcasts/preview", "/admin/broadcasts/confirm", "/admin/broadcasts/enable", "/admin/broadcasts/delete-all", "/admin/broadcasts/1/cancel", "/admin/broadcasts/1/delete", "/admin/broadcasts/groups/save", "/admin/broadcasts/groups/delete?id=1"} {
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
	for _, want := range []string{
		`Students</span><span class="count">3</span>`, `Leavers</span><span class="count">1</span>`,
		`Everyone (students and leavers)</span><span class="count">4</span>`, `name="text"`, `data-max="4096"`, "A (3)", "B (1)",
	} {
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
		{"nobody: Dave has no Telegram", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"picked"}, "ids": {"4"}}, "Nobody to send to"},
		{"nobody chosen", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"picked"}}, "Choose who gets the message."},
		{"a list that is not a list", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"picked"}, "ids": {"1,'; DROP TABLE students;--"}}, "Choose who gets the message."},
		{"a group that is not there", url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"custom"}, "cgroup": {"99"}}, "That group no longer exists."},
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

func TestBroadcastAudiences(t *testing.T) {
	w := newBroadcastWorld(t)
	// Group A has Alice, Bob and Erin (who left): 3. Chosen by hand: Carol alone, or Alice and Bob with Dave (no Telegram).
	for form, people := range map[string]string{
		"group A": "3", "left": "1", "all": "4", "one chosen": "1", "three chosen": "2",
	} {
		f := url.Values{"format": {"plain"}, "text": {"x"}}
		switch form {
		case "group A":
			f.Set("aud", "group")
			f.Set("group", "A")
		case "one chosen":
			f.Set("aud", "picked")
			f.Set("ids", "3")
		case "three chosen":
			f.Set("aud", "picked")
			f.Set("ids", "1")
			f.Add("ids", "2")
			f.Add("ids", "4")
		default:
			f.Set("aud", form)
		}
		if page := w.preview(f); !strings.Contains(page, "Send to "+people+" people") {
			t.Errorf("%s: want %s people", form, people)
		}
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
	if b := w.body(w.admin, "/admin/broadcasts?from=2026-02-01&to=2026-02-28"); !strings.Contains(b, "No broadcasts match these filters.") {
		t.Error("no empty message")
	}
	if b := w.body(w.admin, "/admin/broadcasts?from=2026-03-10&to=2026-03-10"); strings.Contains(b, "No broadcasts match") {
		t.Error("an empty message although there are broadcasts")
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
	for _, path := range []string{"/admin/broadcasts", "/admin/broadcasts/new", "/admin/broadcasts/1", "/admin/broadcasts/1/progress"} {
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
		"/admin/broadcasts/1/retry",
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

// Three broadcasts, all waiting in the queue:
//
//	id  by     text   audience
//	1   boss   alpha  group A (Alice, Bob)
//	2   teach  beta   group B (Carol)
//	3   boss   gamma  students (Alice, Bob, Carol)
func TestBroadcastHistoryFilters(t *testing.T) {
	w := newBroadcastWorld(t)
	ctx := context.Background()
	for i, c := range []struct {
		by, text string
		aud      broadcast.Audience
	}{
		{"boss", "alpha", broadcast.Audience{Kind: broadcast.KindGroup, Arg: "A"}},
		{"teach", "beta", broadcast.Audience{Kind: broadcast.KindGroup, Arg: "B"}},
		{"boss", "gamma", broadcast.Audience{Kind: broadcast.KindActive}},
	} {
		in := broadcast.Input{Format: broadcast.Plain, Text: c.text, Audience: c.aud}
		p, _ := w.s.Broadcast.Plan(ctx, w.s.DB, in)
		if _, err := w.s.Broadcast.Create(ctx, broadcast.CreateInput{Input: in, ConfirmKey: fmt.Sprint("k", i), ExpectHash: p.Hash, Actor: c.by}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(path string) string {
		b := w.body(w.admin, path)
		var out []string
		for _, m := range regexp.MustCompile(`<a href="/admin/broadcasts/(\d+)">\d+</a></td>`).FindAllStringSubmatch(b, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, ",")
	}
	for path, want := range map[string]string{
		"/admin/broadcasts":                    "3,2,1",
		"/admin/broadcasts?group=A":            "1",
		"/admin/broadcasts?group=B":            "2",
		"/admin/broadcasts?kind=active":        "3",
		"/admin/broadcasts?kind=group":         "2,1",
		"/admin/broadcasts?by=teach":           "2",
		"/admin/broadcasts?q=GAM":              "3",
		"/admin/broadcasts?status=active":      "3,2,1", // all three are waiting
		"/admin/broadcasts?status=sent":        "",
		"/admin/broadcasts?by=boss&kind=group": "1",
		"/admin/broadcasts?status=nonsense":    "3,2,1", // an unknown choice filters nothing
		"/admin/broadcasts?kind=nonsense":      "3,2,1",
	} {
		if got := ids(path); got != want {
			t.Errorf("%s: rows %q, want %q", path, got, want)
		}
	}
	// Text that looks like SQL is only text.
	if r := w.get(w.admin, "/admin/broadcasts?q=%27%3B+DROP+TABLE+broadcasts%3B--&group=%27&by=%27"); r.Code != 200 {
		t.Errorf("hostile filter: %d", r.Code)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcasts"); n != 3 {
		t.Fatalf("%d broadcasts left", n)
	}
	page := w.body(w.admin, "/admin/broadcasts")
	for _, want := range []string{`<option value="A"`, `<option value="B"`, `name="by"`, "Today", "7 days", "30 days", "All time"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, ">Reset<") {
		t.Error("a reset button with no filter")
	}
	if b := w.body(w.admin, "/admin/broadcasts?group=A"); !strings.Contains(b, ">Reset<") || !strings.Contains(b, `<option value="A" selected>`) {
		t.Error("the chosen filter is not shown")
	}
	// Nothing was sent yet, so the delivery rate is a dash, not 0%.
	if !strings.Contains(page, "<b>—</b>") {
		t.Error("no dash for the delivery rate")
	}
}

func TestSnippet(t *testing.T) {
	long := strings.Repeat("ab ", 60)
	for _, c := range []struct {
		format broadcast.Format
		in     string
		want   string
	}{
		{broadcast.Markdown, "Hi **all**, see [here](https://example.com/a)!", "Hi all, see here!"},
		{broadcast.Markdown, "a\n\n  b  *c* ~~d~~ `e` __f__", "a b c d e f"},
		{broadcast.Plain, "2 * 3 = 6 and **this stays**", "2 * 3 = 6 and **this stays**"}, // plain text is not markup
		{broadcast.Plain, long, strings.TrimSpace(long)[:90] + "…"},
		{broadcast.Plain, "Привет, мир", "Привет, мир"},
	} {
		if got := snippet(c.format, c.in); got != c.want {
			t.Errorf("snippet(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := snippet(broadcast.Plain, strings.Repeat("я", 200)); len([]rune(got)) != 91 {
		t.Errorf("a long Russian text is cut at %d characters, want 90 and a dot", len([]rune(got))-1)
	}
}

// ---- lists of chosen people and saved groups ----
// The world: Alice (1), Bob (2) and Erin (5, left) are in group A; Carol (3)
// and Dave (4) in group B. Everyone has Telegram but Dave.

func (w *bcWorld) groupForm(extra url.Values) url.Values {
	f := url.Values{"format": {"markdown"}, "text": {"Draft text"}, "aud": {"picked"}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func (w *bcWorld) save(f url.Values) string {
	w.t.Helper()
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/groups/save", f)
	if r.Code != 200 {
		w.t.Fatalf("save group: %d", r.Code)
	}
	return r.Body.String()
}

func TestBroadcastPicker(t *testing.T) {
	w := newBroadcastWorld(t)
	page := w.body(w.admin, "/admin/broadcasts/new")
	// Everyone is in the list; Dave cannot be ticked, and says why; Erin is marked as having left.
	for _, want := range []string{
		`data-picker`, `name="ids" value="1"`, `name="ids" value="3"`, `Carol`,
		`data-pk-group="A" aria-pressed="false">A <span>3</span>`, `data-pk-group="B" aria-pressed="false">B <span>1</span>`, // who can be written to, per group
		`no Telegram`, `data-left`,
		`never appears among your groups`, // what "not saved" means
		`no saved groups yet`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if !regexp.MustCompile(`name="ids" value="4"\s+disabled`).MatchString(page) {
		t.Error("Dave, with no Telegram, can be ticked")
	}
	if !regexp.MustCompile(`name="ids" value="5"\s*>`).MatchString(page) {
		t.Error("Erin, who has left but has Telegram, cannot be ticked")
	}
	if strings.Contains(page, `name="ids" value="1" checked`) {
		t.Error("someone is ticked on a new form")
	}
	// The old one-student search is gone.
	if r := w.get(w.admin, "/admin/broadcasts/students?q=a"); r.Code != 404 {
		t.Errorf("the old search answers: %d", r.Code)
	}

	// The preview keeps the ticks, says who cannot be reached and carries the list to the confirmation.
	f := w.groupForm(url.Values{"ids": {"1", "2", "4"}})
	pv := w.preview(f)
	for _, want := range []string{
		"Send to 2 people", "2 people will receive this message: Chosen by hand: 3.",
		"1 of the chosen people have no Telegram linked and will not get it.",
		`name="ids" value="1" checked`, `name="ids" value="2" checked`, `name="ids" value="1,2,4"`,
		`>Draft text</textarea>`,
	} {
		if !strings.Contains(pv, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	if strings.Contains(pv, `name="ids" value="3" checked`) {
		t.Error("Carol is ticked")
	}
}

// A list made for one broadcast: in the history, never in the groups.
func TestBroadcastAnonymousList(t *testing.T) {
	w := newBroadcastWorld(t)
	f := w.groupForm(url.Values{"ids": {"1", "3"}})
	r := w.send(f)
	if r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/admin/broadcasts/1" {
		t.Fatalf("confirm: %d %s", r.Code, r.Header().Get("Location"))
	}
	w.work()
	if n := w.count("SELECT COUNT(*) FROM broadcast_groups"); n != 0 {
		t.Fatalf("%d groups were made", n)
	}
	// The history says who it was for, and the card lists the people.
	if hist := w.body(w.admin, "/admin/broadcasts"); !strings.Contains(hist, "Chosen by hand: 2") {
		t.Error("the history does not describe the list")
	}
	card := w.body(w.admin, "/admin/broadcasts/1")
	for _, want := range []string{"Chosen by hand: 2", "Alice", "Carol"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q", want)
		}
	}
	if strings.Contains(card, "Bob") {
		t.Error("Bob is on the card")
	}
	// It is not among the groups of the form or of the filters.
	if form := w.body(w.admin, "/admin/broadcasts/new"); strings.Contains(form, "Chosen by hand: 2") || !strings.Contains(form, "no saved groups yet") {
		t.Error("the list appears among the groups")
	}
	for path, want := range map[string]int{"/admin/broadcasts?kind=picked": 1, "/admin/broadcasts?kind=custom": 0} {
		got := len(regexp.MustCompile(`<a href="/admin/broadcasts/\d+">\d+</a></td>`).FindAllString(w.body(w.admin, path), -1))
		if got != want {
			t.Errorf("%s: %d rows, want %d", path, got, want)
		}
	}
	// The journal has the size, not the people.
	var details string
	w.s.DB.QueryRow("SELECT details FROM audit_log WHERE action = 'broadcast.create'").Scan(&details)
	if details != "audience picked, 2 recipients" {
		t.Errorf("journal: %q", details)
	}
}

func TestBroadcastGroupLifecycle(t *testing.T) {
	w := newBroadcastWorld(t)

	// Save: the form comes back with the message as typed and the new group chosen. Nothing is sent.
	page := w.save(w.groupForm(url.Values{"ids": {"1", "3", "4"}, "gname": {"  Retake "}}))
	for _, want := range []string{
		"Group “Retake” saved: 3 people.", `>Draft text</textarea>`,
		`value="custom" checked`, `<option value="1" selected>Retake (2)</option>`, // 2 of the 3 can be written to
		`/admin/broadcasts/new?edit=1`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("after saving the page lacks %q", want)
		}
	}
	if w.count("SELECT COUNT(*) FROM broadcasts") != 0 {
		t.Fatal("saving a group sent something")
	}
	var members int
	w.s.DB.QueryRow("SELECT COUNT(*) FROM broadcast_group_members WHERE group_id = 1").Scan(&members)
	if members != 3 {
		t.Errorf("%d members", members)
	}

	// Send to it.
	pv := w.preview(url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"custom"}, "cgroup": {"1"}})
	for _, want := range []string{"Send to 2 people", "Group “Retake”", "1 of the chosen people have no Telegram"} {
		if !strings.Contains(pv, want) {
			t.Errorf("preview of the group lacks %q", want)
		}
	}
	if r := w.send(url.Values{"format": {"plain"}, "text": {"x"}, "aud": {"custom"}, "cgroup": {"1"}}); r.Code != http.StatusSeeOther {
		t.Fatalf("send to the group: %d", r.Code)
	}
	w.work()
	for path, want := range map[string]int{"/admin/broadcasts?kind=custom": 1, "/admin/broadcasts?cg=1": 1, "/admin/broadcasts?cg=2": 0, "/admin/broadcasts?kind=picked": 0} {
		got := len(regexp.MustCompile(`<a href="/admin/broadcasts/\d+">\d+</a></td>`).FindAllString(w.body(w.admin, path), -1))
		if got != want {
			t.Errorf("%s: %d rows, want %d", path, got, want)
		}
	}
	if hist := w.body(w.admin, "/admin/broadcasts"); !strings.Contains(hist, "Group “Retake”") || !strings.Contains(hist, `<option value="1" `) {
		t.Error("the history does not show the group or offer it as a filter")
	}

	// Change it: the picker opens with the group's people ticked and its name filled in.
	edit := w.body(w.admin, "/admin/broadcasts/new?edit=1")
	for _, want := range []string{
		`value="picked" checked`, `name="ids" value="1" checked`, `name="ids" value="3" checked`, `value="Retake"`,
		`name="gid" value="1"`, `data-pk-save-new hidden`,
	} {
		if !strings.Contains(edit, want) {
			t.Errorf("the edit page lacks %q", want)
		}
	}
	if strings.Contains(edit, `data-pk-save-upd hidden`) || strings.Contains(edit, `name="ids" value="2" checked`) {
		t.Error("the edit page is wrong: the update button is hidden or Bob is ticked")
	}
	// A link to a group that is not there is an ordinary empty form.
	if b := w.body(w.admin, "/admin/broadcasts/new?edit=99"); !strings.Contains(b, `name="gid" value=""`) {
		t.Error("editing an unknown group did not give a new form")
	}
	page = w.save(w.groupForm(url.Values{"ids": {"1", "2", "3"}, "gname": {"Retake 2"}, "gid": {"1"}}))
	if !strings.Contains(page, "Group “Retake 2” saved: 3 people.") || !strings.Contains(page, "Retake 2 (3)") {
		t.Error("the change is not shown")
	}
	// The history keeps the name the group had.
	if card := w.body(w.admin, "/admin/broadcasts/1"); !strings.Contains(card, "Group “Retake”") || strings.Contains(card, "Retake 2") {
		t.Error("renaming the group rewrote the history")
	}

	// Delete it from the form: the message stays, the history keeps the name, the group is gone.
	r := w.post(w.admin, w.csrf, "/admin/broadcasts/groups/delete?id=1", w.groupForm(url.Values{"text": {"keep me"}, "gid": {"1"}}))
	if r.Code != 200 || !strings.Contains(r.Body.String(), "Group deleted.") || !strings.Contains(r.Body.String(), ">keep me</textarea>") {
		t.Fatalf("delete: %d", r.Code)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_groups"); n != 0 {
		t.Errorf("%d groups left", n)
	}
	if card := w.body(w.admin, "/admin/broadcasts/1"); !strings.Contains(card, "Group “Retake”") {
		t.Error("deleting the group lost the name in the history")
	}
	if hist := w.body(w.admin, "/admin/broadcasts?kind=custom"); !strings.Contains(hist, "/admin/broadcasts/1") {
		t.Error("a broadcast to a deleted group is not found among the groups")
	}
	// Deleting twice says so.
	r = w.post(w.admin, w.csrf, "/admin/broadcasts/groups/delete?id=1", w.groupForm(nil))
	if !strings.Contains(r.Body.String(), "That group no longer exists.") {
		t.Error("no message for a group that is gone")
	}
	// The journal has sizes only.
	var names string
	w.s.DB.QueryRow("SELECT group_concat(action || ' ' || details, '; ') FROM audit_log WHERE action LIKE 'broadcast.group.%'").Scan(&names)
	if names != "broadcast.group.create 3 members; broadcast.group.update 3 members; broadcast.group.delete 3 members" {
		t.Errorf("journal: %q", names)
	}
}

func TestBroadcastGroupRefusals(t *testing.T) {
	w := newBroadcastWorld(t)
	w.save(w.groupForm(url.Values{"ids": {"1"}, "gname": {"Taken"}}))
	for _, c := range []struct {
		name string
		form url.Values
		want string
	}{
		{"no name", w.groupForm(url.Values{"ids": {"1"}, "gname": {"  "}}), "Enter a name for the group, up to 40 characters."},
		{"a name that is too long", w.groupForm(url.Values{"ids": {"1"}, "gname": {strings.Repeat("x", 41)}}), "up to 40 characters"},
		{"nobody", w.groupForm(url.Values{"gname": {"Empty"}}), "Choose at least one person for the group."},
		{"a name in use, other case", w.groupForm(url.Values{"ids": {"1"}, "gname": {"TAKEN"}}), "A group with this name already exists"},
		{"the name of a group of the school", w.groupForm(url.Values{"ids": {"1"}, "gname": {"b"}}), "A group with this name already exists"},
		{"a group that is gone", w.groupForm(url.Values{"ids": {"1"}, "gname": {"Gone"}, "gid": {"99"}}), "That group no longer exists."},
	} {
		page := w.save(c.form)
		if !strings.Contains(page, c.want) {
			t.Errorf("%s: no %q", c.name, c.want)
		}
		// The form stays open on the picker with the message and the ticks as they were.
		if !strings.Contains(page, `value="picked" checked`) || !strings.Contains(page, ">Draft text</textarea>") {
			t.Errorf("%s: the form was not kept", c.name)
		}
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_groups"); n != 1 {
		t.Errorf("%d groups, want only the first", n)
	}
	// A teacher can neither save nor delete.
	for _, path := range []string{"/admin/broadcasts/groups/save", "/admin/broadcasts/groups/delete?id=1"} {
		if r := w.post(w.teach, w.tcsrf, path, w.groupForm(url.Values{"ids": {"1"}, "gname": {"T"}})); r.Code != 403 {
			t.Errorf("teacher POST %s: %d", path, r.Code)
		}
	}
	// And without the page's token nothing is saved.
	if r := w.post(w.admin, "wrong", "/admin/broadcasts/groups/save", w.groupForm(url.Values{"ids": {"1"}, "gname": {"NoToken"}})); r.Code == 200 {
		t.Errorf("a save without the token: %d", r.Code)
	}
	if n := w.count("SELECT COUNT(*) FROM broadcast_groups"); n != 1 {
		t.Errorf("%d groups after a refused save", n)
	}
}

// A repeat to a list goes to whoever did not get it: a list made by hand as the
// history kept it, a saved group as it is now, or as the history kept it if it is gone.
func TestBroadcastRepeatOfLists(t *testing.T) {
	w := newBroadcastWorld(t)
	w.tg.fail[1002] = &bot.APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	w.save(w.groupForm(url.Values{"ids": {"1", "2"}, "gname": {"Pair"}}))

	// By hand: Alice and Bob; Bob blocked the bot.
	w.send(w.groupForm(url.Values{"ids": {"1", "2"}}))
	w.work()
	page := w.body(w.admin, "/admin/broadcasts/1/retry")
	for _, want := range []string{`value="picked" checked`, `name="ids" value="1,2"`, "Send to 1 people", "1 already received it"} {
		if !strings.Contains(page, want) {
			t.Errorf("repeat of a list lacks %q", want)
		}
	}

	// A saved group.
	w.send(url.Values{"format": {"plain"}, "text": {"again"}, "aud": {"custom"}, "cgroup": {"1"}})
	w.work()
	page = w.body(w.admin, "/admin/broadcasts/2/retry")
	for _, want := range []string{`value="custom" checked`, `name="cgroup" value="1"`, "Group “Pair”"} {
		if !strings.Contains(page, want) {
			t.Errorf("repeat of a group lacks %q", want)
		}
	}
	// The group is gone: the repeat is for the people the history kept.
	w.post(w.admin, w.csrf, "/admin/broadcasts/groups/delete?id=1", w.groupForm(nil))
	page = w.body(w.admin, "/admin/broadcasts/2/retry")
	for _, want := range []string{`value="picked" checked`, `name="ids" value="1,2"`, "Send to 1 people"} {
		if !strings.Contains(page, want) {
			t.Errorf("repeat after the group was deleted lacks %q", want)
		}
	}
}
