package broadcast

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"attendance/internal/store"
)

// MaxAttempts is the first try and three automatic repeats.
const MaxAttempts = 4

// backoff[n] is the wait after attempt n+1 failed temporarily.
var backoff = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second}

// claimed is the recipient the worker took, marked "sending" in the database.
type claimed struct {
	broadcast, student, chat, root int64
	html                           string
	attempts                       int // including this one
}

// Run recovers from a stop and then sends until ctx ends. It never gives up:
// an error in one round is logged and the next round tries again.
func (s *Service) Run(ctx context.Context) {
	if err := s.Recover(ctx); err != nil {
		s.Log.Error("broadcast recovery", "err", err)
	}
	var wg sync.WaitGroup
	for i := 1; i < max(s.Senders, 1); i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.loop(ctx, false) }()
	}
	s.loop(ctx, true) // the first sender also cleans up the log
	wg.Wait()
}

func (s *Service) loop(ctx context.Context, housekeeping bool) {
	var lastPrune time.Time
	for ctx.Err() == nil {
		if housekeeping && s.Now().Sub(lastPrune) >= time.Hour {
			if err := s.PruneAttempts(ctx); err != nil {
				s.Log.Error("broadcast log cleanup", "err", err)
			}
			lastPrune = s.Now()
		}
		did, wait, err := s.Step(ctx)
		if err != nil && ctx.Err() == nil {
			s.Log.Error("broadcast worker", "err", err)
			wait = 5 * time.Second
		}
		if did {
			continue
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// Step does one unit of work: it takes the next recipient in the queue,
// sends the message and records the result. did is false when there was
// nothing to send; wait says how long to rest before looking again.
func (s *Service) Step(ctx context.Context) (did bool, wait time.Duration, err error) {
	s.Limiter.SetRate(s.rate(ctx))
	if !s.Enabled(ctx) {
		return false, time.Second, nil
	}
	cl, wait, err := s.claim(ctx)
	if err != nil || cl == nil {
		return false, wait, err
	}
	// Whatever happens next is written even if the server is shutting down.
	bg := context.WithoutCancel(ctx)
	if err := s.Limiter.Wait(ctx); err != nil {
		return false, time.Second, s.release(bg, cl)
	}
	if !s.stillWanted(ctx, cl) { // cancelled while waiting for the rate limit
		return true, 0, s.release(bg, cl)
	}
	res := Classify(s.Sender.SendHTML(ctx, cl.chat, cl.html))
	if res.Outcome == OutRateLimited {
		s.Limiter.Pause(res.RetryAfter + time.Second)
	}
	return true, 0, s.record(bg, cl, res)
}

// claim takes the oldest broadcast's next recipient that is due and marks
// it "sending", in one short transaction. The send itself happens outside it.
func (s *Service) claim(ctx context.Context) (*claimed, time.Duration, error) {
	wait := time.Second
	var active int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM broadcasts WHERE status IN ("+activeStatuses+")").Scan(&active); err != nil {
		return nil, wait, err
	}
	if active == 0 {
		return nil, wait, nil // nothing to do: no write lock taken
	}
	var cl *claimed
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		cl, wait = nil, time.Second
		now := s.Now()
		ms := store.Ms(now)
		type brow struct {
			id, root int64
			cancel   bool
			html     string
		}
		rows, err := tx.QueryContext(ctx, "SELECT id, root_id, cancel_requested, text_html FROM broadcasts WHERE status IN ("+activeStatuses+") ORDER BY id")
		if err != nil {
			return err
		}
		var bs []brow
		for rows.Next() {
			var b brow
			if err := rows.Scan(&b.id, &b.root, &b.cancel, &b.html); err != nil {
				rows.Close()
				return err
			}
			bs = append(bs, b)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, b := range bs {
			if b.cancel {
				if _, err := s.finalize(ctx, tx, b.id, now); err != nil {
					return err
				}
				continue
			}
			var student, chat int64
			var attempts int
			err := tx.QueryRowContext(ctx, `SELECT student_id, chat_id, attempts FROM broadcast_recipients
				WHERE broadcast_id = ? AND status = 'queued' AND next_attempt_at <= ? ORDER BY seq LIMIT 1`, b.id, ms).Scan(&student, &chat, &attempts)
			if errors.Is(err, sql.ErrNoRows) {
				var open int
				var next sql.NullInt64
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(CASE WHEN status = 'queued' THEN next_attempt_at END)
					FROM broadcast_recipients WHERE broadcast_id = ? AND status IN ('queued','sending')`, b.id).Scan(&open, &next); err != nil {
					return err
				}
				if open == 0 {
					if _, err := s.finalize(ctx, tx, b.id, now); err != nil {
						return err
					}
				} else if next.Valid && next.Int64 > ms {
					wait = min(wait, time.Duration(next.Int64-ms)*time.Millisecond)
				}
				continue
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE broadcast_recipients SET status = 'sending', attempts = attempts + 1, updated_at = ? WHERE broadcast_id = ? AND student_id = ?", ms, b.id, student); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE broadcasts SET status = 'sending', started_at = COALESCE(started_at, ?) WHERE id = ? AND status = 'queued'", ms, b.id); err != nil {
				return err
			}
			cl = &claimed{broadcast: b.id, student: student, chat: chat, root: b.root, html: b.html, attempts: attempts + 1}
			return nil
		}
		return nil
	})
	if err != nil {
		return nil, time.Second, err
	}
	return cl, wait, nil
}

func (s *Service) stillWanted(ctx context.Context, cl *claimed) bool {
	var cancel bool
	if err := s.DB.QueryRowContext(ctx, "SELECT cancel_requested FROM broadcasts WHERE id = ?", cl.broadcast).Scan(&cancel); err != nil {
		return true
	}
	return !cancel
}

// release gives a claimed recipient back without counting an attempt: the
// message was never sent.
func (s *Service) release(ctx context.Context, cl *claimed) error {
	return s.DB.InTx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		if _, err := tx.ExecContext(ctx, `UPDATE broadcast_recipients SET status = 'queued', attempts = attempts - 1, updated_at = ?
			WHERE broadcast_id = ? AND student_id = ? AND status = 'sending'`, store.Ms(now), cl.broadcast, cl.student); err != nil {
			return err
		}
		_, err := s.finalize(ctx, tx, cl.broadcast, now)
		return err
	})
}

// record writes the result of one attempt: the recipient's new state, the
// technical log, who has received the message, and the broadcast's end if
// this was the last one.
func (s *Service) record(ctx context.Context, cl *claimed, res Result) error {
	return s.DB.InTx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		ms := store.Ms(now)
		outcome := "failed"
		set := func(status, reason string, next int64) error {
			_, err := tx.ExecContext(ctx, `UPDATE broadcast_recipients SET status = ?, reason = ?, next_attempt_at = ?, updated_at = ?
				WHERE broadcast_id = ? AND student_id = ?`, status, reason, next, ms, cl.broadcast, cl.student)
			return err
		}
		var err error
		switch res.Outcome {
		case OutSent:
			outcome = "sent"
			if err = set(RecSent, "", 0); err == nil {
				_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO broadcast_delivered(root_id, student_id) VALUES (?, ?)", cl.root, cl.student)
			}
		case OutRateLimited:
			outcome = "retry"
			// Telegram refused the message: not an attempt.
			if _, err = tx.ExecContext(ctx, "UPDATE broadcast_recipients SET attempts = attempts - 1 WHERE broadcast_id = ? AND student_id = ?", cl.broadcast, cl.student); err == nil {
				err = set(RecQueued, "", ms)
			}
		case OutRetry:
			if cl.attempts < MaxAttempts {
				outcome = "retry"
				err = set(RecQueued, "", ms+backoff[cl.attempts-1].Milliseconds())
			} else {
				err = set(RecFailed, res.Reason, 0)
			}
		case OutUnknown:
			outcome = "unknown"
			err = set(RecUnknown, res.Reason, 0)
		default: // OutFailed
			if err = set(RecFailed, res.Reason, 0); err == nil && res.Markup {
				// Telegram cannot read the text: it will fail for everyone.
				if _, err = tx.ExecContext(ctx, "UPDATE broadcast_recipients SET status = 'failed', reason = ?, updated_at = ? WHERE broadcast_id = ? AND status = 'queued'", ReasonMarkup, ms, cl.broadcast); err == nil {
					_, err = tx.ExecContext(ctx, "UPDATE broadcasts SET stop_reason = 'markup_error' WHERE id = ?", cl.broadcast)
				}
			}
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO broadcast_attempts(at, broadcast_id, student_id, attempt, outcome, code, detail) VALUES (?, ?, ?, ?, ?, ?, ?)",
			ms, cl.broadcast, cl.student, cl.attempts, outcome, res.Code, res.Detail); err != nil {
			return err
		}
		_, err = s.finalize(ctx, tx, cl.broadcast, now)
		return err
	})
}

// finalize ends a broadcast when nothing is left to send. A cancelled one
// first drops what was still waiting. It returns whether the broadcast is
// finished.
func (s *Service) finalize(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (bool, error) {
	var status string
	var cancel bool
	if err := tx.QueryRowContext(ctx, "SELECT status, cancel_requested FROM broadcasts WHERE id = ?", id).Scan(&status, &cancel); err != nil {
		return false, err
	}
	if !IsActive(status) {
		return true, nil
	}
	ms := store.Ms(now)
	if cancel {
		if _, err := tx.ExecContext(ctx, "UPDATE broadcast_recipients SET status = 'cancelled', updated_at = ? WHERE broadcast_id = ? AND status = 'queued'", ms, id); err != nil {
			return false, err
		}
	}
	var open, bad int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(status IN ('queued','sending')), 0), COALESCE(SUM(status IN ('failed','unknown','cancelled')), 0)
		FROM broadcast_recipients WHERE broadcast_id = ?`, id).Scan(&open, &bad); err != nil {
		return false, err
	}
	if open > 0 {
		return false, nil
	}
	final := StatusSent
	switch {
	case cancel:
		final = StatusCancelled
	case bad > 0:
		final = StatusPartial
	}
	_, err := tx.ExecContext(ctx, "UPDATE broadcasts SET status = ?, finished_at = ? WHERE id = ?", final, ms, id)
	return true, err
}

// Recover runs at start. A recipient still "sending" belongs to a message
// that was on its way when the process stopped: it may have been delivered,
// so its result is "unknown" and it is not sent again by itself.
func (s *Service) Recover(ctx context.Context) error {
	n := 0
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		ms := store.Ms(now)
		rows, err := tx.QueryContext(ctx, "SELECT broadcast_id, student_id, attempts FROM broadcast_recipients WHERE status = 'sending'")
		if err != nil {
			return err
		}
		type item struct {
			b, st int64
			att   int
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.b, &it.st, &it.att); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		touched := map[int64]bool{}
		for _, it := range items {
			if _, err := tx.ExecContext(ctx, "UPDATE broadcast_recipients SET status = 'unknown', reason = ?, updated_at = ? WHERE broadcast_id = ? AND student_id = ?", ReasonUnknown, ms, it.b, it.st); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO broadcast_attempts(at, broadcast_id, student_id, attempt, outcome, detail) VALUES (?, ?, ?, ?, 'unknown', 'the server stopped while sending')", ms, it.b, it.st, it.att); err != nil {
				return err
			}
			touched[it.b] = true
		}
		n = len(items)
		// A cancel that was waiting for such a message can complete now.
		crows, err := tx.QueryContext(ctx, "SELECT id FROM broadcasts WHERE status IN ("+activeStatuses+") AND cancel_requested = 1")
		if err != nil {
			return err
		}
		for crows.Next() {
			var id int64
			if err := crows.Scan(&id); err != nil {
				crows.Close()
				return err
			}
			touched[id] = true
		}
		crows.Close()
		for id := range touched {
			if _, err := s.finalize(ctx, tx, id, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && n > 0 {
		s.Log.Warn("broadcast messages were on their way when the server stopped; their result is unknown", "messages", n)
	}
	return err
}
