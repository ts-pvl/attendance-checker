package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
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
	broadcastPer   = 20 // broadcasts per page of the history
	recipientsPer  = 50 // results per page of a broadcast
	recentFinished = 15 * time.Minute
)

func (s *Server) broadcastRoutes(mux *http.ServeMux) {
	mux.Handle("GET /admin/broadcasts", s.staff(s.handleBroadcasts))
	mux.Handle("GET /admin/broadcasts/new", s.admin(s.handleBroadcastNew))
	mux.Handle("POST /admin/broadcasts/preview", s.admin(s.handleBroadcastPreview))
	mux.Handle("POST /admin/broadcasts/confirm", s.admin(s.handleBroadcastConfirm))
	mux.Handle("POST /admin/broadcasts/groups/save", s.admin(s.handleBroadcastGroupSave))
	mux.Handle("POST /admin/broadcasts/groups/delete", s.admin(s.handleBroadcastGroupDelete))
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
	case errors.Is(err, broadcast.ErrGroupName):
		return s.t("bc.err.group_name", broadcast.MaxGroupName)
	case errors.Is(err, broadcast.ErrGroupTaken):
		return s.t("bc.err.group_taken")
	case errors.Is(err, broadcast.ErrGroupEmpty):
		return s.t("bc.err.group_empty")
	case errors.Is(err, broadcast.ErrNoGroup):
		return s.t("bc.err.group_missing")
	case errors.Is(err, broadcast.ErrActive):
		return s.t("bc.err.active")
	case errors.Is(err, broadcast.ErrNotActive):
		return s.t("bc.err.not_active")
	}
	return s.t("c.error", err.Error())
}

// audienceLabel says who a broadcast went to, in words. A list of students
// is a saved group (groupName is its name) or one made for the occasion.
func (s *Server) audienceLabel(r *http.Request, a broadcast.Audience, groupName string) string {
	switch a.Kind {
	case broadcast.KindStudent:
		var name string
		if err := s.DB.QueryRowContext(r.Context(), "SELECT name FROM students WHERE id = ?", a.Arg).Scan(&name); err != nil {
			name = "#" + a.Arg
		}
		return s.t("bc.aud_label.student", name)
	case broadcast.KindGroup:
		return s.t("bc.aud_label.group", a.Arg)
	case broadcast.KindPicked:
		if groupName != "" {
			return s.t("bc.aud_label.custom", groupName)
		}
		return s.t("bc.aud_label.picked", strings.Count(a.Arg, ",")+1)
	}
	return s.t("bc.aud_label." + string(a.Kind))
}

type bcRow struct {
	broadcast.Detail
	Label   string
	Pill    string
	Snippet string // the start of the text, on one line
	BarSent int    // percent of the recipients who got it
	BarBad  int    // percent who did not (failed or unknown)
}

var mdLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
var mdMarks = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "", "*", "")

// snippet is the first words of a message on one line, without the markup
// of a Markdown message.
func snippet(format broadcast.Format, text string) string {
	if format == broadcast.Markdown {
		text = mdMarks.Replace(mdLink.ReplaceAllString(text, "$1"))
	}
	line := strings.Join(strings.Fields(text), " ")
	if r := []rune(line); len(r) > 90 {
		return string(r[:90]) + "…"
	}
	return line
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
	row := bcRow{Detail: d, Label: s.audienceLabel(r, d.Audience, d.GroupName), Pill: pillFor(d.Status), Snippet: snippet(d.Format, d.TextSrc)}
	if d.Total > 0 {
		row.BarSent = d.Sent * 100 / d.Total
		row.BarBad = (d.Failed + d.Unknown) * 100 / d.Total
	}
	return row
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
	Status    string // "", sent, partial, active or cancelled
	Kind      string // "" or an audience kind
	Group     string
	Cgroup    int64 // a saved group of chosen students
	By        string
	Q         string
	Groups    []string // groups that have been written to
	Customs   []broadcast.CustomGroup
	Authors   []string
	Presets   []bcPreset
	Sum       broadcast.Summary
	Rate      int  // percent of the recipients who got their message; -1 when nobody was tried
	Filtered  bool // any filter is set
	Self      string
}

// bcPreset is a quick choice of period.
type bcPreset struct {
	Key, URL string
	Current  bool
}

// bcStatusGroups maps the status choices of the filter to statuses.
var bcStatusGroups = map[string][]string{
	"sent":      {broadcast.StatusSent},
	"partial":   {broadcast.StatusPartial},
	"cancelled": {broadcast.StatusCancelled},
	"active":    {"queued", "sending", "cancelling"},
}

var bcKinds = map[string]broadcast.Kind{
	"active": broadcast.KindActive, "left": broadcast.KindLeft, "all": broadcast.KindAll,
	"group": broadcast.KindGroup, "picked": broadcast.KindPicked, "custom": broadcast.KindCustom,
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
	if sts, ok := bcStatusGroups[q.Get("status")]; ok {
		f.Statuses, d.Status = sts, q.Get("status")
	}
	if k, ok := bcKinds[q.Get("kind")]; ok {
		f.Kind, d.Kind = k, q.Get("kind")
	}
	d.Group, f.Group = q.Get("group"), q.Get("group")
	if id, err := strconv.ParseInt(q.Get("cg"), 10, 64); err == nil && id > 0 {
		d.Cgroup, f.CustomGroup = id, id
	}
	d.By, f.By = q.Get("by"), q.Get("by")
	if t := strings.TrimSpace(q.Get("q")); t != "" {
		t = string([]rune(t)[:min(len([]rune(t)), 100)])
		d.Q, f.Query = t, t
	}
	d.Filtered = d.From != "" || d.To != "" || d.Status != "" || d.Kind != "" || d.Group != "" || d.Cgroup != 0 || d.By != "" || d.Q != ""

	// values builds the query of a link that keeps the filters; the period
	// can be replaced (a preset) and the page chosen.
	values := func(from, to string) url.Values {
		v := url.Values{}
		for k, x := range map[string]string{"from": from, "to": to, "status": d.Status, "kind": d.Kind, "group": d.Group, "by": d.By, "q": d.Q} {
			if x != "" {
				v.Set(k, x)
			}
		}
		if d.Cgroup != 0 {
			v.Set("cg", strconv.FormatInt(d.Cgroup, 10))
		}
		return v
	}
	href := func(v url.Values, p int) string {
		if p > 1 {
			v.Set("page", strconv.Itoa(p))
		}
		if len(v) == 0 {
			return "/admin/broadcasts"
		}
		return "/admin/broadcasts?" + v.Encode()
	}
	link := func(p int) string { return href(values(d.From, d.To), p) }
	d.Self = link(parsePage(q.Get("page")))

	// Quick periods: today, the last 7 days, the last 30 days, all time.
	today := s.Now().In(loc)
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	for _, p := range []struct {
		key  string
		from string
	}{{"today", day(0)}, {"7", day(6)}, {"30", day(29)}, {"all", ""}} {
		to := day(0)
		if p.from == "" {
			to = ""
		}
		d.Presets = append(d.Presets, bcPreset{p.key, href(values(p.from, to), 1), d.From == p.from && d.To == to})
	}

	// The count first, then the page it asks for.
	cf := f
	cf.Limit = 1
	_, total, err := s.Broadcast.List(ctx, cf)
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
	if d.Sum, err = s.Broadcast.Summarize(ctx, f); err != nil {
		s.serverError(w, err)
		return
	}
	d.Rate = -1
	if n := d.Sum.Sent + d.Sum.NotSent; n > 0 {
		d.Rate = d.Sum.Sent * 100 / n
	}
	if d.Groups, err = s.Broadcast.HistoryGroups(ctx); err != nil {
		s.serverError(w, err)
		return
	}
	if d.Customs, err = s.Broadcast.CustomGroups(ctx); err != nil {
		s.serverError(w, err)
		return
	}
	if d.Authors, err = s.Broadcast.Authors(ctx); err != nil {
		s.serverError(w, err)
		return
	}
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
	Unreachable int // chosen people with no Telegram, who get nothing
	Breakdown   *broadcast.Breakdown
	Label       string
	Changed     bool
	UnknownWarn bool
}

// bcPerson is a line of the picker.
type bcPerson struct {
	broadcast.Person
	Checked bool
	Q       string // what the search looks at: lower case, "е" for "ё"
}

// bcPickGroup is one group of the school in the picker.
type bcPickGroup struct {
	Name    string
	People  []bcPerson
	Total   int // of them, who can be written to
	Checked int
}

// bcCustom is a saved group, as the form shows it.
type bcCustom struct {
	broadcast.CustomGroup
	IDs      string
	Names    []string // the members, in the order of the picker
	Selected bool
}

type bcFormData struct {
	Title     string
	Format    string
	Text      string
	Kind      string // the audience: active, left, all, group, custom, picked
	Group     string // the group of the school
	IDs       string // the people chosen by hand, as broadcast.ParseIDs reads them
	Cgroup    int64  // the saved group chosen
	Gid       int64  // the saved group being changed in the picker; 0 for a new one
	Gname     string // the name typed to save the list under
	Parent    int64
	Groups    []broadcast.GroupChoice
	Counts    broadcast.AudienceCounts
	Max       int // Telegram's limit for one message
	Pick      []bcPickGroup
	PickedN   int // how many are ticked in the picker
	Customs   []bcCustom
	Info, Err string
	Plan      *bcPlanView
}

// foldSearch is how the picker compares what is typed with a name.
func foldSearch(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }

func (s *Server) formData(r *http.Request, fd *bcFormData) error {
	ctx := r.Context()
	fd.Max = broadcast.MaxLen
	var err error
	if fd.Groups, err = broadcast.Groups(ctx, s.DB); err != nil {
		return err
	}
	if fd.Counts, err = broadcast.Counts(ctx, s.DB); err != nil {
		return err
	}
	chosen := map[int64]bool{}
	if ids, err := broadcast.ParseIDs(fd.IDs); err == nil {
		for _, id := range ids {
			chosen[id] = true
		}
	}
	people, err := broadcast.Directory(ctx, s.DB)
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for _, p := range people {
		names[p.ID] = p.Name
		bp := bcPerson{Person: p, Checked: chosen[p.ID] && p.Telegram, Q: foldSearch(p.Name + " " + p.Group)}
		if n := len(fd.Pick); n == 0 || fd.Pick[n-1].Name != p.Group {
			fd.Pick = append(fd.Pick, bcPickGroup{Name: p.Group})
		}
		g := &fd.Pick[len(fd.Pick)-1]
		g.People = append(g.People, bp)
		if p.Telegram {
			g.Total++
		}
		if bp.Checked {
			g.Checked++
			fd.PickedN++
		}
	}
	groups, err := s.Broadcast.CustomGroups(ctx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		c := bcCustom{CustomGroup: g, IDs: broadcast.JoinIDs(g.Members), Selected: g.ID == fd.Cgroup}
		for _, p := range people { // in the order of the picker
			for _, m := range g.Members {
				if m == p.ID {
					c.Names = append(c.Names, names[m])
					break
				}
			}
		}
		fd.Customs = append(fd.Customs, c)
	}
	return nil
}

// formIDs gathers the chosen people: the ticked boxes, or a list written with commas.
func formIDs(r *http.Request) string {
	raw := strings.Join(r.PostForm["ids"], ",")
	if ids, err := broadcast.ParseIDs(raw); err == nil {
		return broadcast.JoinIDs(ids)
	}
	return strings.TrimSpace(raw) // refused later, as a bad list
}

// bcInput reads the form into what Plan and Create take.
func bcInput(r *http.Request) (broadcast.Input, bcFormData) {
	r.ParseForm()
	fd := bcFormData{
		Format: r.PostFormValue("format"), Text: r.PostFormValue("text"), Kind: r.PostFormValue("aud"),
		Group: r.PostFormValue("group"), IDs: formIDs(r), Gname: strings.TrimSpace(r.PostFormValue("gname")),
	}
	fd.Parent, _ = strconv.ParseInt(r.PostFormValue("parent"), 10, 64)
	fd.Cgroup, _ = strconv.ParseInt(r.PostFormValue("cgroup"), 10, 64)
	fd.Gid, _ = strconv.ParseInt(r.PostFormValue("gid"), 10, 64)
	if fd.Format != string(broadcast.Plain) {
		fd.Format = string(broadcast.Markdown)
	}
	a := broadcast.Audience{Kind: broadcast.Kind(fd.Kind)}
	switch a.Kind {
	case broadcast.KindGroup:
		a.Arg = fd.Group
	case broadcast.KindPicked:
		a.Arg = fd.IDs
	case broadcast.KindCustom:
		a.Arg = strconv.FormatInt(fd.Cgroup, 10)
	}
	return broadcast.Input{Format: broadcast.Format(fd.Format), Text: fd.Text, Audience: a, ParentID: fd.Parent}, fd
}

// userError says whether err is something to show next to the form (a mistake
// of the person) rather than a fault of the server.
func userError(err error) bool {
	var me *broadcast.MarkupError
	return errors.As(err, &me) || errors.Is(err, broadcast.ErrBadInput) || errors.Is(err, broadcast.ErrNotFound) ||
		errors.Is(err, broadcast.ErrNoGroup) || errors.Is(err, broadcast.ErrNoRecipients)
}

func (s *Server) planView(r *http.Request, in broadcast.Input, p *broadcast.Plan) (*bcPlanView, error) {
	aud := in.Audience
	if aud.Kind == broadcast.KindCustom { // the list the group had when the preview was made
		aud = broadcast.Audience{Kind: broadcast.KindPicked, Arg: p.IDs}
	}
	v := &bcPlanView{
		Count: len(p.Recipients), Preview: template.HTML(p.Rendered.HTML), Hash: p.Hash, Key: newKey(),
		Excluded: p.Excluded, Unreachable: p.Unreachable, Label: s.audienceLabel(r, aud, p.GroupName),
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
	fd := bcFormData{Format: string(broadcast.Markdown), Kind: string(broadcast.KindActive)}
	// A link to change a saved group opens the picker with its people ticked.
	if id, err := strconv.ParseInt(r.URL.Query().Get("edit"), 10, 64); err == nil && id > 0 {
		if g, err := s.Broadcast.CustomGroup(r.Context(), id); err == nil {
			fd.Kind, fd.Gid, fd.Gname, fd.IDs = string(broadcast.KindPicked), g.ID, g.Name, broadcast.JoinIDs(g.Members)
		}
	}
	s.renderForm(w, r, fd)
}

// handleBroadcastGroupSave saves the people ticked in the picker as a group,
// or changes the group being edited. Nothing is sent; the form comes back
// with the text as it was and the group chosen.
func (s *Server) handleBroadcastGroupSave(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	_, fd := bcInput(r)
	ids, _ := broadcast.ParseIDs(fd.IDs) // a bad list is an empty one
	id, n, err := s.Broadcast.SaveGroup(r.Context(), fd.Gid, fd.Gname, ids, staffFrom(r).Username)
	switch {
	case err == nil:
		g, err := s.Broadcast.CustomGroup(r.Context(), id)
		if err != nil {
			s.serverError(w, err)
			return
		}
		fd.Kind, fd.Cgroup, fd.Gid, fd.Gname = string(broadcast.KindCustom), id, 0, ""
		fd.Info = s.t("bc.grp.saved", g.Name, n)
	case errors.Is(err, broadcast.ErrGroupName), errors.Is(err, broadcast.ErrGroupTaken), errors.Is(err, broadcast.ErrGroupEmpty):
		fd.Kind, fd.Err = string(broadcast.KindPicked), s.broadcastError(err)
	case errors.Is(err, broadcast.ErrNoGroup): // deleted by someone else while it was open
		fd.Kind, fd.Gid, fd.Err = string(broadcast.KindPicked), 0, s.broadcastError(err)
	default:
		s.serverError(w, err)
		return
	}
	s.renderForm(w, r, fd)
}

// handleBroadcastGroupDelete deletes a saved group (its id is in the address)
// and brings the form back, text and all.
func (s *Server) handleBroadcastGroupDelete(w http.ResponseWriter, r *http.Request) {
	if s.broadcastsOff(w, r) {
		return
	}
	_, fd := bcInput(r)
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	err := s.Broadcast.DeleteGroup(r.Context(), id, staffFrom(r).Username)
	switch {
	case err == nil:
		fd.Info = s.t("bc.grp.deleted")
	case errors.Is(err, broadcast.ErrNoGroup):
		fd.Err = s.broadcastError(err)
	default:
		s.serverError(w, err)
		return
	}
	fd.Kind, fd.Cgroup, fd.Gid, fd.Gname = string(broadcast.KindActive), 0, 0, ""
	s.renderForm(w, r, fd)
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
		if !userError(err) {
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
	aud := d.Audience
	switch d.Audience.Kind {
	case broadcast.KindGroup:
		fd.Group = d.Audience.Arg
	case broadcast.KindStudent: // one student: a list of one in the picker
		fd.Kind, fd.IDs = string(broadcast.KindPicked), d.Audience.Arg
	case broadcast.KindPicked:
		fd.Kind, fd.IDs = string(broadcast.KindPicked), d.Audience.Arg
		// A saved group that still exists is asked again as it is now; one that
		// was deleted, or a list made by hand, is the list the history kept.
		if d.GroupID != 0 {
			if g, err := s.Broadcast.CustomGroup(r.Context(), d.GroupID); err == nil {
				fd.Kind, fd.Cgroup = string(broadcast.KindCustom), g.ID
				aud = broadcast.Audience{Kind: broadcast.KindCustom, Arg: strconv.FormatInt(g.ID, 10)}
			}
		}
	}
	in := broadcast.Input{Format: d.Format, Text: d.TextSrc, Audience: aud, ParentID: id}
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
		if !userError(err) {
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
