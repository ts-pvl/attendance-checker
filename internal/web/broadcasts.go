package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"attendance/internal/broadcast"
)

// The Broadcasts tab: one message to a group of students through the bot
// (internal/broadcast). Everyone on the staff can look; only admins create,
// cancel, repeat and delete, like every other change in the panel.

func init() {
	layoutPages = append(layoutPages, "broadcasts", "broadcast_new", "broadcast")
}

const (
	broadcastPer    = 20 // broadcasts per page of the history
	recipientsPer   = 50 // results per page of a broadcast
	recentFinished  = 15 * time.Minute
	studentSearchOn = 20
)

func (s *Server) broadcastRoutes(mux *http.ServeMux) {
	mux.Handle("GET /admin/broadcasts", s.staff(s.handleBroadcasts))
	mux.Handle("GET /admin/broadcasts/new", s.admin(s.handleBroadcastNew))
	mux.Handle("GET /admin/broadcasts/students", s.admin(s.handleBroadcastStudents))
	mux.Handle("POST /admin/broadcasts/preview", s.admin(s.handleBroadcastPreview))
	mux.Handle("POST /admin/broadcasts/confirm", s.admin(s.handleBroadcastConfirm))
	mux.Handle("POST /admin/broadcasts/enable", s.admin(s.handleBroadcastEnable))
	mux.Handle("POST /admin/broadcasts/delete-all", s.admin(s.handleBroadcastDeleteAll))
	mux.Handle("GET /admin/broadcasts/{id}", s.staff(s.handleBroadcast))
	mux.Handle("GET /admin/broadcasts/{id}/progress", s.staff(s.handleBroadcastProgress))
	mux.Handle("GET /admin/broadcasts/{id}/retry", s.admin(s.handleBroadcastRetry))
	mux.Handle("POST /admin/broadcasts/{id}/cancel", s.admin(s.handleBroadcastCancel))
	mux.Handle("POST /admin/broadcasts/{id}/delete", s.admin(s.handleBroadcastDelete))
}

// ---- helpers ----

func (s *Server) broadcastError(err error) string {
	var me *broadcast.MarkupError
	switch {
	case errors.As(err, &me):
		if me.Key == "empty_text" || me.Key == "too_long" {
			return s.t("bc.err." + me.Key)
		}
		return s.t("bc.err."+me.Key, me.Pos+1) // people count from 1
	case errors.Is(err, broadcast.ErrNoRecipients):
		return s.t("bc.err.no_recipients")
	case errors.Is(err, broadcast.ErrChainBusy):
		return s.t("bc.err.chain_busy")
	case errors.Is(err, broadcast.ErrBadInput):
		return s.t("bc.err.bad_input")
	case errors.Is(err, broadcast.ErrNotFound):
		return s.t("bc.err.not_found")
	case errors.Is(err, broadcast.ErrActive):
		return s.t("bc.err.active")
	case errors.Is(err, broadcast.ErrNotActive):
		return s.t("bc.err.not_active")
	}
	return s.t("c.error", err.Error())
}

// audienceLabel says who a broadcast went to, in words.
func (s *Server) audienceLabel(r *http.Request, a broadcast.Audience) string {
	switch a.Kind {
	case broadcast.KindStudent:
		var name string
		if err := s.DB.QueryRowContext(r.Context(), "SELECT name FROM students WHERE id = ?", a.Arg).Scan(&name); err != nil {
			name = "#" + a.Arg
		}
		return s.t("bc.aud_label.student", name)
	case broadcast.KindGroup:
		return s.t("bc.aud_label.group", a.Arg)
	}
	return s.t("bc.aud_label." + string(a.Kind))
}

type bcRow struct {
	broadcast.Detail
	Label string
	Pill  string
}

func pillFor(status string) string {
	switch status {
	case broadcast.StatusSent:
		return "ok"
	case broadcast.StatusPartial:
		return "warn"
	}
	return ""
}

func (s *Server) bcRow(r *http.Request, d broadcast.Detail) bcRow {
	return bcRow{d, s.audienceLabel(r, d.Audience), pillFor(d.Status)}
}

// broadcastsOff answers the page and returns true when the bot is switched
// off, so there is no service to ask.
func (s *Server) broadcastsOff(w http.ResponseWriter, r *http.Request) bool {
	if s.Broadcast != nil {
		return false
	}
	s.render(w, r, http.StatusOK, "broadcasts", bcListData{})
	return true
}

func newKey() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- the history ----

type bcListData struct {
	Available bool
	CanEdit   bool
	Enabled   bool
	Rows      []bcRow
	Recent    []broadcast.Detail
	Pager     pager
	From, To  string
	Self      string
}

func (s *Server) handleBroadcasts(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	loc := s.Cfg.Timezone
	var f broadcast.ListFilter
	d := bcListData{Available: true, CanEdit: staffFrom(r).IsAdmin(), Enabled: s.Broadcast.Enabled(ctx)}
	if t, err := time.ParseInLocation("2006-01-02", q.Get("from"), loc); err == nil {
		f.From, d.From = t, q.Get("from")
	}
	if t, err := time.ParseInLocation("2006-01-02", q.Get("to"), loc); err == nil {
		f.To, d.To = t.AddDate(0, 0, 1), q.Get("to") // the whole last day
	}
	link := func(p int) string {
		v := url.Values{}
		if d.From != "" {
			v.Set("from", d.From)
		}
		if d.To != "" {
			v.Set("to", d.To)
		}
		if p > 1 {
			v.Set("page", strconv.Itoa(p))
		}
		if len(v) == 0 {
			return "/admin/broadcasts"
		}
		return "/admin/broadcasts?" + v.Encode()
	}
	d.Self = link(parsePage(q.Get("page")))
	// The count first, then the page it asks for.
	_, total, err := s.Broadcast.List(ctx, broadcast.ListFilter{From: f.From, To: f.To, Limit: 1})
	if err != nil {
		s.serverError(w, err)
		return
	}
	pg, lo, hi := paginate(total, parsePage(q.Get("page")), broadcastPer, link)
	f.Limit, f.Offset = hi-lo, lo
	rows, _, err := s.Broadcast.List(ctx, f)
	if err != nil {
		s.serverError(w, err)
		return
	}
	for _, x := range rows {
		d.Rows = append(d.Rows, s.bcRow(r, x))
	}
	d.Pager = pg
	if d.Recent, err = s.Broadcast.Recent(ctx, s.Now().Add(-recentFinished)); err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "broadcasts", d)
}

func (s *Server) handleBroadcastEnable(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	on := r.PostFormValue("on") == "1"
	if err := s.Broadcast.SetEnabled(r.Context(), on, staffFrom(r).Username); err != nil {
		s.serverError(w, err)
		return
	}
	msg := s.t("bc.f.off")
	if on {
		msg = s.t("bc.f.on")
	}
	back(w, r, "/admin/broadcasts", msg, false)
}

func (s *Server) handleBroadcastDeleteAll(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	n, err := s.Broadcast.DeleteAll(r.Context(), staffFrom(r).Username)
	if err != nil {
		s.serverError(w, err)
		return
	}
	back(w, r, "/admin/broadcasts", s.t("bc.f.deleted_all", n), false)
}

// ---- the form, the preview, the confirmation ----

type bcPlanView struct {
	Count       int
	Preview     template.HTML // Telegram HTML made by broadcast.Render: only its five tags, all text escaped
	Hash, Key   string
	Excluded    int
	Breakdown   *broadcast.Breakdown
	Label       string
	Changed     bool
	UnknownWarn bool
}

// bcStudent is a line of the student picker.
type bcStudent struct {
	broadcast.Recipient
	Chosen bool
}

type bcFormData struct {
	Title    string
	Format   string
	Text     string
	Kind     string // the audience: active, left, all, group, student
	Group    string
	Student  string
	Parent   int64
	Groups   []broadcast.GroupChoice
	Counts   broadcast.AudienceCounts
	Selected []bcStudent // the chosen student, shown ticked
	Err      string
	Plan     *bcPlanView
}

func (s *Server) formData(r *http.Request, fd *bcFormData) error {
	ctx := r.Context()
	var err error
	if fd.Groups, err = broadcast.Groups(ctx, s.DB); err != nil {
		return err
	}
	if fd.Counts, err = broadcast.Counts(ctx, s.DB); err != nil {
		return err
	}
	if fd.Kind == string(broadcast.KindStudent) && fd.Student != "" {
		if id, err := strconv.ParseInt(fd.Student, 10, 64); err == nil {
			rs, err := broadcast.Resolve(ctx, s.DB, broadcast.Audience{Kind: broadcast.KindStudent, Arg: strconv.FormatInt(id, 10)})
			if err != nil {
				return err
			}
			for _, x := range rs {
				fd.Selected = append(fd.Selected, bcStudent{x, true})
			}
		}
	}
	return nil
}

// bcInput reads the form into what Plan and Create take.
func bcInput(r *http.Request) (broadcast.Input, bcFormData) {
	fd := bcFormData{
		Format: r.PostFormValue("format"), Text: r.PostFormValue("text"), Kind: r.PostFormValue("aud"),
		Group: r.PostFormValue("group"), Student: r.PostFormValue("student"),
	}
	fd.Parent, _ = strconv.ParseInt(r.PostFormValue("parent"), 10, 64)
	if fd.Format != string(broadcast.Plain) {
		fd.Format = string(broadcast.Markdown)
	}
	a := broadcast.Audience{Kind: broadcast.Kind(fd.Kind)}
	switch a.Kind {
	case broadcast.KindStudent:
		a.Arg = fd.Student
	case broadcast.KindGroup:
		a.Arg = fd.Group
	}
	return broadcast.Input{Format: broadcast.Format(fd.Format), Text: fd.Text, Audience: a, ParentID: fd.Parent}, fd
}

func (s *Server) planView(r *http.Request, in broadcast.Input, p *broadcast.Plan) (*bcPlanView, error) {
	v := &bcPlanView{
		Count: len(p.Recipients), Preview: template.HTML(p.Rendered.HTML), Hash: p.Hash, Key: newKey(),
		Excluded: p.Excluded, Label: s.audienceLabel(r, in.Audience),
	}
	if in.ParentID != 0 {
		bd, err := s.Broadcast.Breakdown(r.Context(), in.ParentID, p)
		if err != nil {
			return nil, err
		}
		v.Breakdown, v.UnknownWarn = &bd, bd.Unknown > 0
	}
	return v, nil
}

func (s *Server) renderForm(w http.ResponseWriter, r *http.Request, fd bcFormData) {
	if fd.Title == "" {
		fd.Title = s.t("bc.new_title")
		if fd.Parent != 0 {
			fd.Title = s.t("bc.repeat_title", fd.Parent)
		}
	}
	if err := s.formData(r, &fd); err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "broadcast_new", fd)
}

func (s *Server) handleBroadcastNew(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	s.renderForm(w, r, bcFormData{Format: string(broadcast.Markdown), Kind: string(broadcast.KindActive)})
}

func (s *Server) handleBroadcastStudents(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	found, err := broadcast.SearchStudents(r.Context(), s.DB, r.URL.Query().Get("q"), studentSearchOn)
	if err != nil {
		s.serverError(w, err)
		return
	}
	var list []bcStudent
	for _, x := range found {
		list = append(list, bcStudent{Recipient: x})
	}
	s.renderBlock(w, r, http.StatusOK, "broadcast_new", "students_block", list)
}

func (s *Server) handleBroadcastPreview(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	in, fd := bcInput(r)
	p, err := s.Broadcast.Plan(r.Context(), s.DB, in)
	switch {
	case err == nil && len(p.Recipients) == 0:
		fd.Err = s.broadcastError(broadcast.ErrNoRecipients)
	case errors.Is(err, broadcast.ErrChainBusy):
		back(w, r, "/admin/broadcasts", s.broadcastError(err), true)
		return
	case err != nil:
		var me *broadcast.MarkupError
		if !errors.As(err, &me) && !errors.Is(err, broadcast.ErrBadInput) && !errors.Is(err, broadcast.ErrNotFound) {
			s.serverError(w, err)
			return
		}
		fd.Err = s.broadcastError(err)
	default:
		if fd.Plan, err = s.planView(r, in, p); err != nil {
			s.serverError(w, err)
			return
		}
	}
	s.renderForm(w, r, fd)
}

func (s *Server) handleBroadcastRetry(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, err := s.Broadcast.Get(r.Context(), id)
	if err != nil {
		back(w, r, "/admin/broadcasts", s.broadcastError(err), true)
		return
	}
	if broadcast.IsActive(d.Status) {
		back(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), s.broadcastError(broadcast.ErrChainBusy), true)
		return
	}
	fd := bcFormData{Format: string(d.Format), Text: d.TextSrc, Kind: string(d.Audience.Kind), Parent: id}
	switch d.Audience.Kind {
	case broadcast.KindGroup:
		fd.Group = d.Audience.Arg
	case broadcast.KindStudent:
		fd.Student = d.Audience.Arg
	}
	in := broadcast.Input{Format: d.Format, Text: d.TextSrc, Audience: d.Audience, ParentID: id}
	p, err := s.Broadcast.Plan(r.Context(), s.DB, in)
	switch {
	case errors.Is(err, broadcast.ErrChainBusy):
		back(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), s.broadcastError(err), true)
		return
	case err != nil:
		fd.Err = s.broadcastError(err)
	case len(p.Recipients) == 0:
		fd.Err = s.broadcastError(broadcast.ErrNoRecipients)
	default:
		if fd.Plan, err = s.planView(r, in, p); err != nil {
			s.serverError(w, err)
			return
		}
	}
	s.renderForm(w, r, fd)
}

func (s *Server) handleBroadcastConfirm(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	in, fd := bcInput(r)
	id, err := s.Broadcast.Create(r.Context(), broadcast.CreateInput{
		Input: in, ConfirmKey: r.PostFormValue("key"), ExpectHash: r.PostFormValue("hash"), Actor: staffFrom(r).Username,
	})
	var ce *broadcast.ChangedError
	switch {
	case err == nil:
		back(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), s.t("bc.f.created", id), false)
		return
	case errors.As(err, &ce):
		// The people changed since the preview: show the new list and ask again.
		if fd.Plan, err = s.planView(r, in, ce.Plan); err != nil {
			s.serverError(w, err)
			return
		}
		fd.Plan.Changed = true
	case errors.Is(err, broadcast.ErrChainBusy):
		back(w, r, "/admin/broadcasts", s.broadcastError(err), true)
		return
	default:
		var me *broadcast.MarkupError
		if !errors.As(err, &me) && !errors.Is(err, broadcast.ErrNoRecipients) && !errors.Is(err, broadcast.ErrBadInput) && !errors.Is(err, broadcast.ErrNotFound) {
			s.serverError(w, err)
			return
		}
		fd.Err = s.broadcastError(err)
	}
	s.renderForm(w, r, fd)
}

// ---- one broadcast ----

type bcCardData struct {
	bcRow
	Preview    template.HTML
	Rows       []broadcast.RecipientRow
	Pager      pager
	Filter     string // recipient status shown ("" = all)
	Parent     *bcRow // the broadcast this repeats, if it still exists
	OrigGone   bool
	Children   []bcRow
	CanEdit    bool
	Active     bool
	CanCancel  bool
	CanRepeat  bool
	CanDelete  bool
	StopMarkup bool
	Self       string // the page, for return fields
	Progress   string // address of the 2-second refresh
}

func (s *Server) cardData(r *http.Request) (*bcCardData, int) {
	id, ok := pathID(r)
	if !ok {
		return nil, http.StatusNotFound
	}
	ctx := r.Context()
	d, err := s.Broadcast.Get(ctx, id)
	if errors.Is(err, broadcast.ErrNotFound) {
		return nil, http.StatusNotFound
	}
	if err != nil {
		s.Log.Error("broadcast", "err", err)
		return nil, http.StatusInternalServerError
	}
	q := r.URL.Query()
	c := &bcCardData{bcRow: s.bcRow(r, d), Preview: template.HTML(d.TextHTML), Filter: q.Get("rs"), CanEdit: staffFrom(r).IsAdmin()}
	switch c.Filter {
	case "", broadcast.RecSent, broadcast.RecFailed, broadcast.RecUnknown, broadcast.RecCancelled, broadcast.RecQueued:
	default:
		c.Filter = ""
	}
	c.Active = broadcast.IsActive(d.Status)
	c.CanCancel = c.CanEdit && c.Active && d.Status != broadcast.StatusCancelling
	c.CanRepeat = c.CanEdit && (d.Status == broadcast.StatusPartial || d.Status == broadcast.StatusCancelled)
	c.CanDelete = c.CanEdit && !c.Active
	c.StopMarkup = d.StopReason == "markup_error"
	base := fmt.Sprintf("/admin/broadcasts/%d", id)
	link := func(p int) string {
		v := url.Values{}
		if c.Filter != "" {
			v.Set("rs", c.Filter)
		}
		if p > 1 {
			v.Set("page", strconv.Itoa(p))
		}
		if len(v) == 0 {
			return base
		}
		return base + "?" + v.Encode()
	}
	page := parsePage(q.Get("page"))
	c.Self = link(page)
	c.Progress = base + "/progress"
	if enc := strings.TrimPrefix(c.Self, base); enc != "" {
		c.Progress += enc
	}
	_, total, err := s.Broadcast.Recipients(ctx, id, c.Filter, 1, 0)
	if err != nil {
		s.Log.Error("broadcast recipients", "err", err)
		return nil, http.StatusInternalServerError
	}
	pg, lo, hi := paginate(total, page, recipientsPer, link)
	if c.Rows, _, err = s.Broadcast.Recipients(ctx, id, c.Filter, hi-lo, lo); err != nil {
		s.Log.Error("broadcast recipients", "err", err)
		return nil, http.StatusInternalServerError
	}
	c.Pager = pg
	if d.ParentID != 0 {
		if p, err := s.Broadcast.Get(ctx, d.ParentID); err == nil {
			row := s.bcRow(r, p)
			c.Parent = &row
		}
	} else if d.RootID != d.ID {
		c.OrigGone = true
	}
	kids, err := s.Broadcast.Children(ctx, id)
	if err != nil {
		s.Log.Error("broadcast repeats", "err", err)
		return nil, http.StatusInternalServerError
	}
	for _, k := range kids {
		c.Children = append(c.Children, s.bcRow(r, k))
	}
	return c, http.StatusOK
}

func (s *Server) handleBroadcast(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	c, status := s.cardData(r)
	if c == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	s.render(w, r, http.StatusOK, "broadcast", c)
}

// handleBroadcastProgress is what the page asks for every 2 seconds while the
// broadcast is active: the status, the counters and the results.
func (s *Server) handleBroadcastProgress(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	c, status := s.cardData(r)
	if c == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	s.renderBlock(w, r, http.StatusOK, "broadcast", "progress", c)
}

func (s *Server) handleBroadcastCancel(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	dest := fmt.Sprintf("/admin/broadcasts/%d", id)
	if err := s.Broadcast.Cancel(r.Context(), id, staffFrom(r).Username); err != nil {
		if errors.Is(err, broadcast.ErrNotFound) || errors.Is(err, broadcast.ErrNotActive) {
			back(w, r, dest, s.broadcastError(err), true)
			return
		}
		s.serverError(w, err)
		return
	}
	d, _ := s.Broadcast.Get(r.Context(), id)
	msg := s.t("bc.f.cancelled", id)
	if d.Status == broadcast.StatusCancelling {
		msg = s.t("bc.f.cancelling", id)
	}
	back(w, r, dest, msg, false)
}

func (s *Server) handleBroadcastDelete(w http.ResponseWriter, r *http.Request) {
	if s.Broadcast == nil {
		http.NotFound(w, r)
		return
	}
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := s.Broadcast.Delete(r.Context(), id, staffFrom(r).Username); err != nil {
		if errors.Is(err, broadcast.ErrNotFound) || errors.Is(err, broadcast.ErrActive) {
			back(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), s.broadcastError(err), true)
			return
		}
		s.serverError(w, err)
		return
	}
	back(w, r, "/admin/broadcasts", s.t("bc.f.deleted", id), false)
}
