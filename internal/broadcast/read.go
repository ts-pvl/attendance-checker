package broadcast

import (
	"context"
	"database/sql"
	"errors"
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
	cancel_requested, parent_id, root_id, total, started_at, finished_at, stop_reason`

type scanner interface{ Scan(...any) error }

func scanBroadcast(sc scanner) (Broadcast, error) {
	var b Broadcast
	var created int64
	var parent, started, finished sql.NullInt64
	var format, kind string
	err := sc.Scan(&b.ID, &created, &b.CreatedBy, &format, &b.TextSrc, &b.TextHTML, &kind, &b.Audience.Arg, &b.Status,
		&b.CancelRequested, &parent, &b.RootID, &b.Planned, &started, &finished, &b.StopReason)
	if err != nil {
		return b, err
	}
	b.CreatedAt, b.Format, b.Audience.Kind = store.FromMs(created), Format(format), Kind(kind)
	b.ParentID = parent.Int64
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

// ListFilter selects a period (From inclusive, To exclusive; zero = open) and a page.
type ListFilter struct {
	From, To      time.Time
	Limit, Offset int
}

func (f ListFilter) where() (string, []any) {
	w, args := " WHERE 1=1", []any(nil)
	if !f.From.IsZero() {
		w += " AND created_at >= ?"
		args = append(args, store.Ms(f.From))
	}
	if !f.To.IsZero() {
		w += " AND created_at < ?"
		args = append(args, store.Ms(f.To))
	}
	return w, args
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
