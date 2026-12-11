package broadcast

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"attendance/internal/store"
)

// Sender sends one message to one chat in Telegram's HTML parse mode. The
// bot's API client is one; tests have fakes.
type Sender interface {
	SendHTML(ctx context.Context, chatID int64, html string) error
}

// Settings (in the settings table, changeable without a restart).
const (
	SettingEnabled = "broadcast_enabled" // "1": the worker sends; anything else: it waits
	SettingRate    = "broadcast_rate"    // messages per second, 1..MaxRate (default 25)
	DefaultRate    = 25
)

// Statuses of a broadcast.
const (
	StatusQueued     = "queued"     // waiting to be sent
	StatusSending    = "sending"    // being sent
	StatusCancelling = "cancelling" // a message is on its way, then it stops
	StatusCancelled  = "cancelled"
	StatusSent       = "sent"    // every message was sent
	StatusPartial    = "partial" // finished with errors
)

// Statuses of a recipient.
const (
	RecQueued    = "queued"
	RecSending   = "sending"
	RecSent      = "sent"
	RecFailed    = "failed"
	RecUnknown   = "unknown" // it may or may not have been delivered
	RecCancelled = "cancelled"
)

const activeStatuses = "'queued','sending','cancelling'"

// IsActive reports whether a broadcast with this status is still being processed.
func IsActive(status string) bool {
	return status == StatusQueued || status == StatusSending || status == StatusCancelling
}

var (
	ErrAudienceChanged = errors.New("the audience changed since the preview")
	ErrNoRecipients    = errors.New("nobody to send to")
	ErrChainBusy       = errors.New("a repeat of this broadcast is already in progress")
	ErrNotFound        = errors.New("no such broadcast")
	ErrActive          = errors.New("the broadcast is still active")
	ErrNotActive       = errors.New("the broadcast is already finished")
	ErrBadInput        = errors.New("bad broadcast")
)

// ChangedError carries the new list when the audience changed after the
// preview; the person has to look at it and confirm again.
type ChangedError struct{ Plan *Plan }

func (e *ChangedError) Error() string        { return ErrAudienceChanged.Error() }
func (e *ChangedError) Is(target error) bool { return target == ErrAudienceChanged }

type Service struct {
	DB      *store.DB
	Sender  Sender
	Log     *slog.Logger
	Now     func() time.Time
	Limiter *Limiter
	// Senders is how many messages may be on their way at once. Telegram
	// takes 100-300 ms to answer, so one sender could not reach the rate limit.
	Senders int

	wake chan struct{}
}

func New(db *store.DB, sender Sender, log *slog.Logger) *Service {
	return &Service{
		DB: db, Sender: sender, Log: log, Now: time.Now,
		Limiter: NewLimiter(DefaultRate, 5),
		Senders: 4,
		wake:    make(chan struct{}, 1),
	}
}

func (s *Service) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// ---- switch and rate ----

func (s *Service) Enabled(ctx context.Context) bool {
	v, err := store.GetSetting(ctx, s.DB, SettingEnabled)
	return err == nil && v == "1"
}

// SetEnabled turns sending on or off. Off does not lose anything: queued
// broadcasts wait.
func (s *Service) SetEnabled(ctx context.Context, on bool, actor string) error {
	v, action := "0", "broadcast.disable"
	if on {
		v, action = "1", "broadcast.enable"
	}
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		if err := store.SetSetting(ctx, tx, SettingEnabled, v); err != nil {
			return err
		}
		return store.Audit(ctx, tx, s.Now(), actor, action, "", "")
	})
	if err == nil && on {
		s.wakeUp()
	}
	return err
}

func (s *Service) rate(ctx context.Context) float64 {
	v, _ := store.GetSetting(ctx, s.DB, SettingRate)
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return DefaultRate
	}
	return float64(n)
}

// ---- planning and creating ----

// Input is what the person typed.
type Input struct {
	Format   Format
	Text     string
	Audience Audience
	ParentID int64 // a repeat of this broadcast (0: a new one)
}

// Plan is what a broadcast would be if confirmed now: the preview.
type Plan struct {
	Rendered   Rendered
	Recipients []Recipient
	Hash       string
	Excluded   int // left out because they already received the original or an earlier repeat
	ParentID   int64
	RootID     int64

	// For a list of students (picked by hand, or a saved group):
	IDs         string // the chosen students, as they are stored in the history
	GroupID     int64  // the saved group, 0 for a list that was not saved
	GroupName   string
	Unreachable int // chosen, but with no Telegram linked, so they get nothing
}

// Plan renders the text and lists the recipients. For a repeat it leaves out
// everyone in the chain who already received the message, and refuses while
// another broadcast of the chain is active (two repeats at once would send
// to the same people twice).
func (s *Service) Plan(ctx context.Context, q store.Querier, in Input) (*Plan, error) {
	if in.Format != Plain && in.Format != Markdown {
		return nil, ErrBadInput
	}
	r, err := Render(in.Text, in.Format)
	if err != nil {
		return nil, err
	}
	p := &Plan{Rendered: r}
	chosen := 0 // how many people a list names
	switch in.Audience.Kind {
	case KindCustom:
		gid, err := strconv.ParseInt(in.Audience.Arg, 10, 64)
		if err != nil || gid <= 0 {
			return nil, fmt.Errorf("%w: bad group", ErrBadInput)
		}
		g, err := loadGroup(ctx, q, gid)
		if err != nil {
			return nil, err
		}
		p.GroupID, p.GroupName, p.IDs, chosen = g.ID, g.Name, JoinIDs(g.Members), len(g.Members)
	case KindPicked:
		ids, err := ParseIDs(in.Audience.Arg)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadInput, err)
		}
		p.IDs, chosen = JoinIDs(ids), len(ids)
	}
	rs, err := Resolve(ctx, q, in.Audience)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	if chosen > 0 {
		p.Unreachable = max(chosen-len(rs), 0)
	}
	if in.ParentID != 0 {
		var root int64
		err := q.QueryRowContext(ctx, "SELECT root_id FROM broadcasts WHERE id = ?", in.ParentID).Scan(&root)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		var busy int
		if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcasts WHERE root_id = ? AND status IN ("+activeStatuses+")", root).Scan(&busy); err != nil {
			return nil, err
		}
		if busy > 0 {
			return nil, ErrChainBusy
		}
		have := map[int64]bool{}
		rows, err := q.QueryContext(ctx, "SELECT student_id FROM broadcast_delivered WHERE root_id = ?", root)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			have[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		rows.Close()
		var left []Recipient
		for _, x := range rs {
			if have[x.StudentID] {
				p.Excluded++
				continue
			}
			left = append(left, x)
		}
		rs, p.ParentID, p.RootID = left, in.ParentID, root
	}
	p.Recipients, p.Hash = rs, Hash(rs)
	return p, nil
}

// CreateInput is a confirmed preview. ConfirmKey is a one-time key issued
// with the preview: confirming twice (a double click, a repeated request)
// finds the first broadcast instead of making a second. ExpectHash is the
// preview's Plan.Hash.
type CreateInput struct {
	Input
	ConfirmKey string
	ExpectHash string
	Actor      string
}

// Create queues a broadcast in one transaction: it renders the text and
// reads the audience again, and refuses with a *ChangedError if the audience
// is no longer the one that was previewed.
func (s *Service) Create(ctx context.Context, in CreateInput) (int64, error) {
	if in.ConfirmKey == "" {
		return 0, ErrBadInput
	}
	var id int64
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT id FROM broadcasts WHERE confirm_key = ?", in.ConfirmKey).Scan(&id)
		if err == nil {
			return nil // already confirmed
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		p, err := s.Plan(ctx, tx, in.Input)
		if err != nil {
			return err
		}
		if len(p.Recipients) == 0 {
			return ErrNoRecipients
		}
		if p.Hash != in.ExpectHash {
			return &ChangedError{p}
		}
		now := store.Ms(s.Now())
		kind, arg := in.Audience.Kind, in.Audience.Arg
		if kind == KindPicked || kind == KindCustom {
			kind, arg = KindStudent, p.IDs // a list of students is stored as "student" with the ids
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO broadcasts(created_at, created_by, format, text_src, text_html, audience_kind, audience_arg,
			status, confirm_key, parent_id, root_id, total, group_id, group_name) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?)`,
			now, in.Actor, string(in.Format), in.Text, p.Rendered.HTML, string(kind), arg,
			in.ConfirmKey, nullID(in.ParentID), p.RootID, len(p.Recipients), nullID(p.GroupID), p.GroupName)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if p.RootID == 0 { // the first of a chain is its own root
			if _, err := tx.ExecContext(ctx, "UPDATE broadcasts SET root_id = id WHERE id = ?", id); err != nil {
				return err
			}
		}
		for i, r := range p.Recipients {
			if _, err := tx.ExecContext(ctx, `INSERT INTO broadcast_recipients(broadcast_id, student_id, chat_id, seq, status, updated_at)
				VALUES (?, ?, ?, ?, 'queued', ?)`, id, r.StudentID, r.ChatID, i, now); err != nil {
				return err
			}
		}
		// The journal gets the size of a list, never who is on it.
		audience := fmt.Sprintf("%s %s", in.Audience.Kind, in.Audience.Arg)
		if in.Audience.Kind == KindPicked || in.Audience.Kind == KindCustom {
			audience = string(in.Audience.Kind)
			if p.GroupID != 0 {
				audience += fmt.Sprintf(" group:%d", p.GroupID)
			}
		}
		action, details := "broadcast.create", fmt.Sprintf("audience %s, %d recipients", audience, len(p.Recipients))
		if in.ParentID != 0 {
			action, details = "broadcast.retry", details+fmt.Sprintf(", repeat of %d, %d left out", in.ParentID, p.Excluded)
		}
		return store.Audit(ctx, tx, s.Now(), in.Actor, action, fmt.Sprintf("broadcast:%d", id), details)
	})
	if err != nil {
		return 0, err
	}
	s.wakeUp()
	return id, nil
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// ---- cancel and delete ----

// Cancel stops a waiting or running broadcast. What was sent stays sent,
// what was not sent is not sent. A message already on its way is finished
// first (it cannot be called back), so the broadcast is "cancelling" until
// then. Cancelling twice is harmless.
func (s *Service) Cancel(ctx context.Context, id int64, actor string) error {
	return s.DB.InTx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, "SELECT status FROM broadcasts WHERE id = ?", id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch status {
		case StatusCancelled, StatusCancelling:
			return nil
		case StatusSent, StatusPartial:
			return ErrNotActive
		}
		if _, err := tx.ExecContext(ctx, "UPDATE broadcasts SET cancel_requested = 1 WHERE id = ?", id); err != nil {
			return err
		}
		var inFlight int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcast_recipients WHERE broadcast_id = ? AND status = 'sending'", id).Scan(&inFlight); err != nil {
			return err
		}
		if inFlight > 0 {
			if _, err := tx.ExecContext(ctx, "UPDATE broadcasts SET status = 'cancelling' WHERE id = ?", id); err != nil {
				return err
			}
		} else if _, err := s.finalize(ctx, tx, id, s.Now()); err != nil {
			return err
		}
		return store.Audit(ctx, tx, s.Now(), actor, "broadcast.cancel", fmt.Sprintf("broadcast:%d", id), "")
	})
}

// dropForgotten removes the "who received it" rows of chains that no longer
// have any broadcast.
const dropForgotten = "DELETE FROM broadcast_delivered WHERE root_id NOT IN (SELECT root_id FROM broadcasts)"

// Delete removes a finished broadcast with its recipients. Repeats of it
// stay; who received the message stays known while any of the chain exists.
// Messages already sent in Telegram are not touched, and the technical log
// keeps its rows until their 24 hours are over.
func (s *Service) Delete(ctx context.Context, id int64, actor string) error {
	return s.DB.InTx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, "SELECT status FROM broadcasts WHERE id = ?", id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if IsActive(status) {
			return ErrActive
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM broadcasts WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, dropForgotten); err != nil {
			return err
		}
		return store.Audit(ctx, tx, s.Now(), actor, "broadcast.delete", fmt.Sprintf("broadcast:%d", id), "")
	})
}

// DeleteAll removes every finished broadcast; active ones stay.
func (s *Service) DeleteAll(ctx context.Context, actor string) (int, error) {
	n := 0
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM broadcasts WHERE status NOT IN ("+activeStatuses+")")
		if err != nil {
			return err
		}
		c, _ := res.RowsAffected()
		n = int(c)
		if _, err := tx.ExecContext(ctx, dropForgotten); err != nil {
			return err
		}
		return store.Audit(ctx, tx, s.Now(), actor, "broadcast.delete_all", "", fmt.Sprintf("%d broadcasts", n))
	})
	return n, err
}

// PruneAttempts deletes technical log rows older than 24 hours.
func (s *Service) PruneAttempts(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM broadcast_attempts WHERE at < ?", store.Ms(s.Now().Add(-24*time.Hour)))
	return err
}
