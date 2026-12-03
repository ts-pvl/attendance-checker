package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// A database written by the previous version (user_version 3, with data)
// opens under this version: user_version becomes 4, the old rows are
// untouched, the broadcast tables exist.
func TestMigrationBroadcastKeepsData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")

	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("old migration %d: %v", i+1, err)
		}
	}
	if _, err := raw.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO students(id, name, grp, created_at) VALUES (1, 'Alice', 'A', 1000), (2, 'Bob', 'B', 1000)",
		"INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (1, 501, 1000)",
		"INSERT INTO settings(key, value) VALUES ('k', 'v')",
		"INSERT INTO points(student_id, points, reason, actor, created_at) VALUES (1, 5, 'r', 'a', 1000)",
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var v int
	db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != len(migrations) || v != 4 {
		t.Fatalf("user_version = %d, migrations = %d, want 4", v, len(migrations))
	}
	count := func(table string) int {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		return n
	}
	// 2 students, 1 link, 1 setting, 1 points row: exactly what was written.
	for table, want := range map[string]int{"students": 2, "telegram_links": 1, "settings": 1, "points": 1,
		"broadcasts": 0, "broadcast_recipients": 0, "broadcast_attempts": 0, "broadcast_delivered": 0} {
		if got := count(table); got != want {
			t.Errorf("%s: %d rows, want %d", table, got, want)
		}
	}

	// Reopening changes nothing.
	db.Close()
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	db2.QueryRow("PRAGMA user_version").Scan(&v)
	if v != 4 {
		t.Errorf("after reopening: user_version %d", v)
	}
}

func TestBroadcastSchemaRules(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) error { _, err := db.ExecContext(ctx, q, args...); return err }
	must := func(q string, args ...any) {
		t.Helper()
		if err := exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	must("INSERT INTO students(id, name, created_at) VALUES (1, 'A', 1), (2, 'B', 1)")
	ins := `INSERT INTO broadcasts(id, created_at, created_by, format, text_src, text_html, audience_kind, status, confirm_key, parent_id, root_id, total)
	        VALUES (?, 1, 'boss', 'plain', 't', 't', 'all', ?, ?, ?, ?, 2)`
	must(ins, 1, "queued", "k1", nil, 1)
	// Unknown status, unknown format, unknown audience are refused.
	if exec(ins, 2, "weird", "k2", nil, 2) == nil {
		t.Error("an unknown status was accepted")
	}
	if exec("UPDATE broadcasts SET format = 'html' WHERE id = 1") == nil {
		t.Error("an unknown format was accepted")
	}
	if exec("UPDATE broadcasts SET audience_kind = 'x' WHERE id = 1") == nil {
		t.Error("an unknown audience kind was accepted")
	}
	// The confirmation key is unique: a double click cannot make two.
	if exec(ins, 3, "queued", "k1", nil, 3) == nil {
		t.Error("a repeated confirm_key was accepted")
	}
	// A repeat points at its original; deleting the original keeps the repeat.
	must(ins, 4, "queued", "k4", 1, 1)
	must(`INSERT INTO broadcast_recipients(broadcast_id, student_id, chat_id, seq, status, updated_at) VALUES (1, 1, 501, 0, 'queued', 1), (1, 2, 502, 1, 'queued', 1)`)
	if exec(`INSERT INTO broadcast_recipients(broadcast_id, student_id, chat_id, seq, status, updated_at) VALUES (1, 1, 501, 2, 'queued', 1)`) == nil {
		t.Error("a student twice in one broadcast")
	}
	if exec(`UPDATE broadcast_recipients SET status = 'done' WHERE broadcast_id = 1`) == nil {
		t.Error("an unknown recipient status was accepted")
	}
	must("DELETE FROM broadcasts WHERE id = 1")
	var n int
	db.QueryRow("SELECT COUNT(*) FROM broadcast_recipients").Scan(&n)
	if n != 0 {
		t.Errorf("recipients of a deleted broadcast remain: %d", n)
	}
	var parent sql.NullInt64
	var root int64
	db.QueryRow("SELECT parent_id, root_id FROM broadcasts WHERE id = 4").Scan(&parent, &root)
	if parent.Valid || root != 1 {
		t.Errorf("repeat after deleting the original: parent %v root %d, want NULL and 1", parent, root)
	}
}
