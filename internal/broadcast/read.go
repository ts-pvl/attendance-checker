package broadcast

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"attendance/internal/store"
)

// Broadcast is one row of the history.
type Broadcast struct {
	ID              int64
	CreatedAt       time.Time
	CreatedBy       string
	Format          Format
	TextSrc         string
	TextHTML        string
	Audience        Audience
	Status          string
	CancelRequested bool
	ParentID        int64 // 0 for a first broadcast, or when the original was deleted
	RootID          int64
	Planned         int // recipients when it was queued
	StartedAt       time.Time
	FinishedAt      time.Time
	StopReason      string
	GroupID         int64  // the saved group it went to; 0 if none, or if the group was deleted since
	GroupName       string // the name the group had then; "" for a list that was not saved
}

// Counters count the recipients by what happened to them.
type Counters struct {
	Total, Queued, Sending, Sent, Failed, Unknown, Cancelled int
	Blocked                                                  int // of Failed: blocked the bot
}

// Done is how many recipients have a final answer.
func (c Counters) Done() int { return c.Sent + c.Failed + c.Unknown + c.Cancelled }

// Detail is a broadcast with its counters and, while it waits, its place in the queue.
type Detail struct {
	Broadcast
	Counters
	Position int // 1 = next in the queue; 0 unless the broadcast is waiting
}

const broadcastCols = `id, created_at, created_by, format, text_src, text_html, audience_kind, audience_arg, status,
	cancel_requested, parent_id, root_id, total, started_at, finished_at, stop_reason, group_id, group_name`

type scanner interface{ Scan(...any) error }

func scanBroadcast(sc scanner) (Broadcast, error) {
	var b Broadcast
	var created int64
	var parent, started, finished, group sql.NullInt64
	var format, kind string
	err := sc.Scan(&b.ID, &created, &b.CreatedBy, &format, &b.TextSrc, &b.TextHTML, &kind, &b.Audience.Arg, &b.Status,
		&b.CancelRequested, &parent, &b.RootID, &b.Planned, &started, &finished, &b.StopReason, &group, &b.GroupName)
	if err != nil {
		return b, err
	}
	b.CreatedAt, b.Format, b.Audience.Kind = store.FromMs(created), Format(format), Kind(kind)
	b.ParentID, b.GroupID = parent.Int64, group.Int64
	// Several students, chosen by hand or saved as a group, are stored as "student".
	if b.Audience.Kind == KindStudent && (b.GroupName != "" || strings.Contains(b.Audience.Arg, ",")) {
		b.Audience.Kind = KindPicked
	}
	if started.Valid {
		b.StartedAt = store.FromMs(started.Int64)
	}
	if finished.Valid {
		b.FinishedAt = store.FromMs(finished.Int64)
	}
	return b, nil
}

func (s *Service) Counters(ctx context.Context, id int64) (Counters, error) {
	var c Counters
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(status = 'queued'), 0), COALESCE(SUM(status = 'sending'), 0), COALESCE(SUM(status = 'sent'), 0),
		COALESCE(SUM(status = 'failed'), 0), COALESCE(SUM(status = 'unknown'), 0), COALESCE(SUM(status = 'cancelled'), 0),
		COALESCE(SUM(status = 'failed' AND reason = 'blocked'), 0)
		FROM broadcast_recipients WHERE broadcast_id = ?`, id).
		Scan(&c.Total, &c.Queued, &c.Sending, &c.Sent, &c.Failed, &c.Unknown, &c.Cancelled, &c.Blocked)
	return c, err
}

func (s *Service) detail(ctx context.Context, b Broadcast) (Detail, error) {
	c, err := s.Counters(ctx, b.ID)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Broadcast: b, Counters: c}
	if b.Status == StatusQueued {
		var ahead int
		if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcasts WHERE status IN ("+activeStatuses+") AND id < ?", b.ID).Scan(&ahead); err != nil {
			return Detail{}, err
		}
		d.Position = ahead + 1
	}
	return d, nil
}

func (s *Service) Get(ctx context.Context, id int64) (Detail, error) {
	b, err := scanBroadcast(s.DB.QueryRowContext(ctx, "SELECT "+broadcastCols+" FROM broadcasts WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Detail{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, err
	}
	return s.detail(ctx, b)
}

// ListFilter selects a period (From inclusive, To exclusive; zero = open),
// what the history shows and a page. Every field left empty selects everything.
type ListFilter struct {
	From, To      time.Time
	Statuses      []string // any of these statuses
	Kind          Kind     // one kind of audience
	Group         string   // broadcasts to exactly this group of the school (implies Kind group)
	CustomGroup   int64    // broadcasts to this saved group of chosen students
	By            string   // the staff member who created them
	Query         string   // a piece of the text, any case
	Limit, Offset int
}

// likeEscape makes text safe to put between % signs in a LIKE pattern.
func likeEscape(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
}

func (f ListFilter) where() (string, []any) {
	w, args := " WHERE 1=1", []any(nil)
	if !f.From.IsZero() {
		w += " AND broadcasts.created_at >= ?"
		args = append(args, store.Ms(f.From))
	}
	if !f.To.IsZero() {
		w += " AND broadcasts.created_at < ?"
		args = append(args, store.Ms(f.To))
	}
	if len(f.Statuses) > 0 {
		w += " AND broadcasts.status IN (?" + strings.Repeat(",?", len(f.Statuses)-1) + ")"
		for _, st := range f.Statuses {
			args = append(args, st)
		}
	}
	switch {
	case f.CustomGroup != 0:
		w += " AND broadcasts.group_id = ?"
		args = append(args, f.CustomGroup)
	case f.Group != "":
		w += " AND broadcasts.audience_kind = 'group' AND broadcasts.audience_arg = ?"
		args = append(args, f.Group)
	case f.Kind == KindPicked: // chosen by hand and not saved (one student is such a list too)
		w += " AND broadcasts.audience_kind = 'student' AND broadcasts.group_name = ''"
	case f.Kind == KindCustom: // any saved group, even one deleted since
		w += " AND broadcasts.group_name <> ''"
	case f.Kind != "":
		w += " AND broadcasts.audience_kind = ?"
		args = append(args, string(f.Kind))
	}
	if f.By != "" {
		w += " AND broadcasts.created_by = ?"
		args = append(args, f.By)
	}
	if f.Query != "" {
		w += ` AND broadcasts.text_src LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscape(f.Query)+"%")
	}
	return w, args
}

// Summary adds up the broadcasts a filter selects: how many there are and
// how their recipients ended up.
type Summary struct {
	Broadcasts int
	Sent       int // recipients who got the message
	NotSent    int // failed or unknown
}

// Summarize counts the broadcasts a filter selects (Limit and Offset are ignored).
func (s *Service) Summarize(ctx context.Context, f ListFilter) (Summary, error) {
	w, args := f.where()
	var sum Summary
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(DISTINCT broadcasts.id),
		COALESCE(SUM(r.status = 'sent'), 0), COALESCE(SUM(r.status IN ('failed','unknown')), 0)
		FROM broadcasts LEFT JOIN broadcast_recipients r ON r.broadcast_id = broadcasts.id`+w, args...).
		Scan(&sum.Broadcasts, &sum.Sent, &sum.NotSent)
	return sum, err
}

// HistoryGroups lists the groups that have been written to, in alphabetical order.
func (s *Service) HistoryGroups(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT DISTINCT audience_arg FROM broadcasts WHERE audience_kind = 'group' ORDER BY audience_arg")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Authors lists the staff who have created a broadcast, in alphabetical order.
func (s *Service) Authors(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT DISTINCT created_by FROM broadcasts ORDER BY created_by")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// List returns the page of the history, newest first, and the number of
// broadcasts in the period.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Detail, int, error) {
	w, args := f.where()
	var total int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcasts"+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT "+broadcastCols+" FROM broadcasts"+w+" ORDER BY id DESC LIMIT ? OFFSET ?", append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	var bs []Broadcast
	for rows.Next() {
		b, err := scanBroadcast(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		bs = append(bs, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, 0, err
	}
	rows.Close()
	out := make([]Detail, 0, len(bs))
	for _, b := range bs {
		d, err := s.detail(ctx, b)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	return out, total, nil
}

// Recent lists broadcasts that finished after since, newest first.
func (s *Service) Recent(ctx context.Context, since time.Time) ([]Detail, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+broadcastCols+" FROM broadcasts WHERE finished_at >= ? ORDER BY finished_at DESC", store.Ms(since))
	if err != nil {
		return nil, err
	}
	var bs []Broadcast
	for rows.Next() {
		b, err := scanBroadcast(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		bs = append(bs, b)
	}
	rows.Close()
	var out []Detail
	for _, b := range bs {
		d, err := s.detail(ctx, b)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// Children lists the repeats made directly from a broadcast.
func (s *Service) Children(ctx context.Context, id int64) ([]Detail, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+broadcastCols+" FROM broadcasts WHERE parent_id = ? ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	var bs []Broadcast
	for rows.Next() {
		b, err := scanBroadcast(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		bs = append(bs, b)
	}
	rows.Close()
	var out []Detail
	for _, b := range bs {
		d, err := s.detail(ctx, b)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// RecipientRow is one student's result.
type RecipientRow struct {
	StudentID int64
	Name      string
	Group     string
	Status    string
	Reason    string
	Attempts  int
	UpdatedAt time.Time
}

// Recipients pages through a broadcast's results; status filters ("" = all).
func (s *Service) Recipients(ctx context.Context, id int64, status string, limit, offset int) ([]RecipientRow, int, error) {
	where, args := " WHERE r.broadcast_id = ?", []any{id}
	if status != "" {
		where += " AND r.status = ?"
		args = append(args, status)
	}
	var total int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcast_recipients r"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.student_id, s.name, s.grp, r.status, r.reason, r.attempts, r.updated_at
		FROM broadcast_recipients r JOIN students s ON s.id = r.student_id`+where+" ORDER BY r.seq LIMIT ? OFFSET ?",
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []RecipientRow
	for rows.Next() {
		var r RecipientRow
		var at int64
		if err := rows.Scan(&r.StudentID, &r.Name, &r.Group, &r.Status, &r.Reason, &r.Attempts, &at); err != nil {
			return nil, 0, err
		}
		r.UpdatedAt = store.FromMs(at)
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// Breakdown says who the people of a repeat are, by what happened to them in
// the broadcast it repeats; the confirmation shows it.
type Breakdown struct {
	Failed  int // failed for a reason that may pass (not blocked)
	Blocked int // blocked the bot
	Unknown int // the earlier result is unknown: the message may already be there
	Unsent  int // never tried (the broadcast was cancelled)
	New     int // not in the earlier broadcast
}

func (s *Service) Breakdown(ctx context.Context, parentID int64, p *Plan) (Breakdown, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT student_id, status, reason FROM broadcast_recipients WHERE broadcast_id = ?", parentID)
	if err != nil {
		return Breakdown{}, err
	}
	defer rows.Close()
	type st struct{ status, reason string }
	was := map[int64]st{}
	for rows.Next() {
		var id int64
		var x st
		if err := rows.Scan(&id, &x.status, &x.reason); err != nil {
			return Breakdown{}, err
		}
		was[id] = x
	}
	if err := rows.Err(); err != nil {
		return Breakdown{}, err
	}
	var b Breakdown
	for _, r := range p.Recipients {
		x, ok := was[r.StudentID]
		switch {
		case !ok:
			b.New++
		case x.status == RecFailed && x.reason == ReasonBlocked:
			b.Blocked++
		case x.status == RecFailed:
			b.Failed++
		case x.status == RecUnknown:
			b.Unknown++
		case x.status == RecCancelled || x.status == RecQueued || x.status == RecSending:
			b.Unsent++
		}
	}
	return b, nil
}
