package broadcast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"attendance/internal/core"
	"attendance/internal/store"
)

// Kind is who a broadcast goes to. One broadcast, one audience.
type Kind string

const (
	KindStudent Kind = "student" // Arg: the student id
	KindGroup   Kind = "group"   // Arg: the group name
	KindAll     Kind = "all"     // students and leavers
	KindActive  Kind = "active"  // students who have not left (not archived)
	KindLeft    Kind = "left"    // archived students
)

type Audience struct {
	Kind Kind
	Arg  string
}

// Recipient is a student who can be written to: one with a linked Telegram
// account. Students without one are never part of an audience.
type Recipient struct {
	StudentID int64
	ChatID    int64
	Name      string
	Group     string
	Archived  bool
}

const recipientSelect = `SELECT s.id, l.tg_user_id, s.name, s.grp, s.archived
	FROM students s JOIN telegram_links l ON l.student_id = s.id`

// Resolve lists the audience in student id order. "Students" are the ones
// not archived, "left" the archived ones (a leaver keeps the Telegram link).
func Resolve(ctx context.Context, q store.Querier, a Audience) ([]Recipient, error) {
	where, args := "", []any(nil)
	switch a.Kind {
	case KindStudent:
		id, err := strconv.ParseInt(a.Arg, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("bad student %q", a.Arg)
		}
		where, args = " WHERE s.id = ?", []any{id}
	case KindGroup:
		if a.Arg == "" {
			return nil, fmt.Errorf("no group")
		}
		where, args = " WHERE s.grp = ?", []any{a.Arg}
	case KindAll:
	case KindActive:
		where = " WHERE s.archived = 0"
	case KindLeft:
		where = " WHERE s.archived = 1"
	default:
		return nil, fmt.Errorf("unknown audience %q", a.Kind)
	}
	rows, err := q.QueryContext(ctx, recipientSelect+where+" ORDER BY s.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecipients(rows)
}

type rowScanner interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func scanRecipients(rows rowScanner) ([]Recipient, error) {
	var out []Recipient
	for rows.Next() {
		var r Recipient
		if err := rows.Scan(&r.StudentID, &r.ChatID, &r.Name, &r.Group, &r.Archived); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Hash identifies a list of recipients (who, and on which Telegram account).
// The preview carries it; confirming a changed list needs a new look.
func Hash(rs []Recipient) string {
	cp := append([]Recipient(nil), rs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].StudentID < cp[j].StudentID })
	h := sha256.New()
	for _, r := range cp {
		fmt.Fprintf(h, "%d:%d\n", r.StudentID, r.ChatID)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

type GroupChoice struct {
	Name  string
	Count int // recipients with Telegram
}

// Groups lists the groups that have at least one recipient.
func Groups(ctx context.Context, q store.Querier) ([]GroupChoice, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.grp, COUNT(*) FROM students s JOIN telegram_links l ON l.student_id = s.id
		WHERE s.grp <> '' GROUP BY s.grp ORDER BY s.grp`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupChoice
	for rows.Next() {
		var g GroupChoice
		if err := rows.Scan(&g.Name, &g.Count); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// AudienceCounts is how many people each of the three wide audiences has.
type AudienceCounts struct{ Active, Left, All int }

func Counts(ctx context.Context, q store.Querier) (AudienceCounts, error) {
	var c AudienceCounts
	err := q.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(s.archived = 0), 0), COALESCE(SUM(s.archived = 1), 0), COUNT(*)
		FROM students s JOIN telegram_links l ON l.student_id = s.id`).Scan(&c.Active, &c.Left, &c.All)
	return c, err
}

// SearchStudents finds students who have Telegram by name: every word typed
// must be part of a word of the name, compared as core.NameWords folds names.
func SearchStudents(ctx context.Context, q store.Querier, term string, limit int) ([]Recipient, error) {
	rows, err := q.QueryContext(ctx, recipientSelect+" ORDER BY s.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all, err := scanRecipients(rows)
	if err != nil {
		return nil, err
	}
	want := core.NameWords(strings.TrimSpace(term))
	var out []Recipient
	for _, r := range all {
		if matchesWords(core.NameWords(r.Name), want) {
			out = append(out, r)
			if limit > 0 && len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func matchesWords(name, want []string) bool {
	for _, w := range want {
		found := false
		for _, n := range name {
			if strings.Contains(n, w) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
