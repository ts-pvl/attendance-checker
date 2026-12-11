package broadcast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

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

	// A list of students. It is stored as kind "student" with the ids in the
	// argument (see Plan), so the table's CHECK never needed to change.
	KindPicked Kind = "picked" // Arg: student ids, "3,7,12" - a hand-made list, kept in the history only
	KindCustom Kind = "custom" // Arg: the id of a saved group; its members as they are now
)

// MaxPicked is the most students one list can hold.
const MaxPicked = 2000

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
	case KindPicked:
		ids, err := ParseIDs(a.Arg)
		if err != nil {
			return nil, err
		}
		where, args = " WHERE s.id IN (?"+strings.Repeat(",?", len(ids)-1)+")", idArgs(ids)
	case KindCustom:
		id, err := strconv.ParseInt(a.Arg, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("bad group %q", a.Arg)
		}
		where, args = " WHERE s.id IN (SELECT student_id FROM broadcast_group_members WHERE group_id = ?)", []any{id}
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

// ParseIDs reads student ids written with commas, spaces or both
// ("3, 7,12") into a sorted list without repeats. An empty list is an error.
func ParseIDs(s string) ([]int64, error) {
	seen := map[int64]bool{}
	var out []int64
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("bad student %q", f)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no students")
	}
	if len(out) > MaxPicked {
		return nil, fmt.Errorf("more than %d students", MaxPicked)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// JoinIDs writes ids the way ParseIDs reads them.
func JoinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func idArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// Person is one student in the list the picker shows.
type Person struct {
	ID       int64
	Name     string
	Group    string
	Archived bool
	Telegram bool // can be written to
}

// Directory lists every student for the picker: by group, then by name, with
// the students who have no group last.
func Directory(ctx context.Context, q store.Querier) ([]Person, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id, s.name, s.grp, s.archived, l.student_id IS NOT NULL
		FROM students s LEFT JOIN telegram_links l ON l.student_id = s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Person
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Group, &p.Archived, &p.Telegram); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Group == "") != (b.Group == "") {
			return a.Group != ""
		}
		if ga, gb := strings.ToLower(a.Group), strings.ToLower(b.Group); ga != gb {
			return ga < gb
		}
		if na, nb := strings.ToLower(a.Name), strings.ToLower(b.Name); na != nb {
			return na < nb
		}
		return a.ID < b.ID
	})
	return out, nil
}
