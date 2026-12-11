package broadcast

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"attendance/internal/store"
)

// Groups of chosen students. A group is a named list kept between
// broadcasts; a list that is not saved lives only in the history of the one
// broadcast it was made for (kind "picked"), and never shows up here.

// MaxGroupName is the longest name of a group, in characters.
const MaxGroupName = 40

var (
	ErrGroupName  = errors.New("bad group name")
	ErrGroupTaken = errors.New("group name is taken")
	ErrGroupEmpty = errors.New("group has nobody in it")
	ErrNoGroup    = errors.New("no such group")
)

// CustomGroup is a saved group.
type CustomGroup struct {
	ID        int64
	Name      string
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
	Members   []int64 // student ids, in order
	Reachable int     // of the members, how many have Telegram
}

// CleanGroupName trims a name, folds runs of spaces and checks it.
func CleanGroupName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > MaxGroupName {
		return "", ErrGroupName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrGroupName
		}
	}
	return name, nil
}

// CustomGroups lists the saved groups by name.
func (s *Service) CustomGroups(ctx context.Context) ([]CustomGroup, error) {
	return loadGroups(ctx, s.DB, 0)
}

// CustomGroup reads one saved group.
func (s *Service) CustomGroup(ctx context.Context, id int64) (CustomGroup, error) {
	return loadGroup(ctx, s.DB, id)
}

func loadGroup(ctx context.Context, q store.Querier, id int64) (CustomGroup, error) {
	gs, err := loadGroups(ctx, q, id)
	if err != nil {
		return CustomGroup{}, err
	}
	if len(gs) == 0 {
		return CustomGroup{}, ErrNoGroup
	}
	return gs[0], nil
}

// loadGroups reads every group, or only the one with this id.
func loadGroups(ctx context.Context, q store.Querier, only int64) ([]CustomGroup, error) {
	query := `SELECT g.id, g.name, g.created_by, g.created_at, g.updated_at, m.student_id, l.student_id IS NOT NULL
		FROM broadcast_groups g
		LEFT JOIN broadcast_group_members m ON m.group_id = g.id
		LEFT JOIN telegram_links l ON l.student_id = m.student_id`
	args := []any(nil)
	if only != 0 {
		query += " WHERE g.id = ?"
		args = append(args, only)
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY g.id, m.student_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CustomGroup
	for rows.Next() {
		var g CustomGroup
		var created, updated int64
		var member sql.NullInt64
		var reachable bool
		if err := rows.Scan(&g.ID, &g.Name, &g.CreatedBy, &created, &updated, &member, &reachable); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].ID != g.ID {
			g.CreatedAt, g.UpdatedAt = store.FromMs(created), store.FromMs(updated)
			out = append(out, g)
		}
		cur := &out[len(out)-1]
		if member.Valid {
			cur.Members = append(cur.Members, member.Int64)
			if reachable {
				cur.Reachable++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// SaveGroup creates a group (id 0) or replaces the name and the members of
// one. The name must be new among the saved groups and must not be the name
// of a group of the school, or the two could not be told apart. Only existing
// students are kept. It returns the id and how many people the group has.
func (s *Service) SaveGroup(ctx context.Context, id int64, name string, ids []int64, actor string) (int64, int, error) {
	name, err := CleanGroupName(name)
	if err != nil {
		return 0, 0, err
	}
	if len(ids) > MaxPicked {
		return 0, 0, ErrBadInput
	}
	var members []int64
	err = s.DB.InTx(ctx, func(tx *sql.Tx) error {
		if id != 0 {
			if _, err := loadGroup(ctx, tx, id); err != nil {
				return err
			}
		}
		// Names compare in any case, Cyrillic too (SQLite's lower() is ASCII only).
		taken := map[string]bool{}
		rows, err := tx.QueryContext(ctx, "SELECT id, name FROM broadcast_groups UNION ALL SELECT -1, grp FROM (SELECT DISTINCT grp FROM students WHERE grp <> '')")
		if err != nil {
			return err
		}
		for rows.Next() {
			var gid int64
			var n string
			if err := rows.Scan(&gid, &n); err != nil {
				rows.Close()
				return err
			}
			if gid != id {
				taken[strings.ToLower(n)] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if taken[strings.ToLower(name)] {
			return ErrGroupTaken
		}
		// Keep the people who exist.
		members = members[:0]
		for _, sid := range ids {
			var one int64
			err := tx.QueryRowContext(ctx, "SELECT id FROM students WHERE id = ?", sid).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			members = append(members, one)
		}
		if len(members) == 0 {
			return ErrGroupEmpty
		}
		now := store.Ms(s.Now())
		action := "broadcast.group.update"
		if id == 0 {
			res, err := tx.ExecContext(ctx, "INSERT INTO broadcast_groups(name, created_at, created_by, updated_at) VALUES (?, ?, ?, ?)", name, now, actor, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			action = "broadcast.group.create"
		} else {
			if _, err := tx.ExecContext(ctx, "UPDATE broadcast_groups SET name = ?, updated_at = ? WHERE id = ?", name, now, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM broadcast_group_members WHERE group_id = ?", id); err != nil {
				return err
			}
		}
		for _, sid := range members {
			if _, err := tx.ExecContext(ctx, "INSERT INTO broadcast_group_members(group_id, student_id) VALUES (?, ?)", id, sid); err != nil {
				return err
			}
		}
		// The journal gets the size, never the name of the group or of a student.
		return store.Audit(ctx, tx, s.Now(), actor, action, fmt.Sprintf("broadcast_group:%d", id), fmt.Sprintf("%d members", len(members)))
	})
	if err != nil {
		return 0, 0, err
	}
	return id, len(members), nil
}

// DeleteGroup removes a saved group. Broadcasts already sent to it stay in
// the history, with the name it had.
func (s *Service) DeleteGroup(ctx context.Context, id int64, actor string) error {
	return s.DB.InTx(ctx, func(tx *sql.Tx) error {
		g, err := loadGroup(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM broadcast_groups WHERE id = ?", id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, s.Now(), actor, "broadcast.group.delete", fmt.Sprintf("broadcast_group:%d", id), fmt.Sprintf("%d members", len(g.Members)))
	})
}
