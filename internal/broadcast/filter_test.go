package broadcast

import (
	"context"
	"fmt"
	"testing"
	"time"

	"attendance/internal/store"
)

// history writes four broadcasts straight into the tables (the filters are
// plain reads, so no sending is needed). The school roster is `school`.
//
//	id  at    by     text              audience  status     recipients
//	1   1000  boss   Hello class       active    sent       s1 sent, s2 sent, s3 sent
//	2   2000  boss   Exam 100% ready   group A   partial    s1 sent, s2 failed
//	3   3000  teach  Lunch_menu        group B   queued     s3 queued
//	4   4000  teach  Bye               left      cancelled  s6 cancelled, s7 cancelled
func history(t *testing.T) *Service {
	t.Helper()
	db := newDB(t)
	school(t, db)
	type rec struct {
		student int
		status  string
	}
	for _, b := range []struct {
		id, at        int
		by, text      string
		kind, arg, st string
		recipients    []rec
	}{
		{1, 1000, "boss", "Hello class", "active", "", "sent", []rec{{1, "sent"}, {2, "sent"}, {3, "sent"}}},
		{2, 2000, "boss", "Exam 100% ready", "group", "A", "partial", []rec{{1, "sent"}, {2, "failed"}}},
		{3, 3000, "teach", "Lunch_menu", "group", "B", "queued", []rec{{3, "queued"}}},
		{4, 4000, "teach", "Bye", "left", "", "cancelled", []rec{{6, "cancelled"}, {7, "cancelled"}}},
	} {
		if _, err := db.Exec(`INSERT INTO broadcasts(id, created_at, created_by, format, text_src, text_html, audience_kind, audience_arg, status, confirm_key, root_id, total)
			VALUES (?, ?, ?, 'plain', ?, ?, ?, ?, ?, ?, ?, ?)`, b.id, b.at, b.by, b.text, b.text, b.kind, b.arg, b.st, fmt.Sprint("k", b.id), b.id, len(b.recipients)); err != nil {
			t.Fatal(err)
		}
		for i, r := range b.recipients {
			if _, err := db.Exec(`INSERT INTO broadcast_recipients(broadcast_id, student_id, chat_id, seq, status, updated_at) VALUES (?, ?, ?, ?, ?, 1)`,
				b.id, r.student, 1000+r.student, i, r.status); err != nil {
				t.Fatal(err)
			}
		}
	}
	return New(db, &fakeSender{}, nil)
}

func TestListFilters(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		f    ListFilter
		want []int64 // newest first
	}{
		{"everything", ListFilter{}, []int64{4, 3, 2, 1}},
		{"two statuses", ListFilter{Statuses: []string{"sent", "partial"}}, []int64{2, 1}},
		{"one status", ListFilter{Statuses: []string{"queued"}}, []int64{3}},
		{"group A", ListFilter{Group: "A"}, []int64{2}},
		{"group B", ListFilter{Group: "B"}, []int64{3}},
		{"a group nobody wrote to", ListFilter{Group: "C"}, nil},
		{"the group beats the kind", ListFilter{Group: "A", Kind: KindLeft}, []int64{2}},
		{"kind left", ListFilter{Kind: KindLeft}, []int64{4}},
		{"kind group", ListFilter{Kind: KindGroup}, []int64{3, 2}},
		{"author", ListFilter{By: "teach"}, []int64{4, 3}},
		{"text in any case", ListFilter{Query: "hELLo"}, []int64{1}},
		{"a percent sign is a percent sign", ListFilter{Query: "%"}, []int64{2}},
		{"an underscore is an underscore", ListFilter{Query: "e_a"}, nil},
		{"a real underscore", ListFilter{Query: "ch_me"}, []int64{3}},
		{"filters add up", ListFilter{By: "boss", Statuses: []string{"partial"}}, []int64{2}},
		{"period, end exclusive", ListFilter{From: ms(2000), To: ms(4000)}, []int64{3, 2}},
		{"a page", ListFilter{Limit: 2, Offset: 1}, []int64{3, 2}},
	} {
		rows, _, err := s.List(ctx, c.f)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []int64
		for _, d := range rows {
			got = append(got, d.ID)
		}
		if !sameIDs(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// The total ignores the page, so the pager can count.
	if _, total, _ := s.List(ctx, ListFilter{Limit: 2, Offset: 1}); total != 4 {
		t.Errorf("total = %d, want 4", total)
	}
}

func TestSummarize(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		f    ListFilter
		want Summary
	}{
		// sent: 3 + 1; failed: 1; the queued and cancelled ones count as neither.
		{"everything", ListFilter{}, Summary{Broadcasts: 4, Sent: 4, NotSent: 1}},
		{"sent and partial", ListFilter{Statuses: []string{"sent", "partial"}}, Summary{2, 4, 1}},
		{"by teach", ListFilter{By: "teach"}, Summary{2, 0, 0}},
		{"nothing matches", ListFilter{Query: "zzz"}, Summary{}},
	} {
		got, err := s.Summarize(ctx, c.f)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestAuthors(t *testing.T) {
	s := history(t)
	got, err := s.Authors(context.Background())
	if err != nil || len(got) != 2 || got[0] != "boss" || got[1] != "teach" {
		t.Errorf("authors = %v, %v", got, err)
	}
}

func TestHistoryGroups(t *testing.T) {
	s := history(t)
	got, err := s.HistoryGroups(context.Background())
	if err != nil || len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Errorf("groups = %v, %v", got, err)
	}
}

func ms(n int64) time.Time { return store.FromMs(n) }

// historyWithLists adds three broadcasts to a list of students to `history`:
//
//	id  at    audience
//	5   5000  chosen by hand, not saved (1,2)
//	6   6000  the saved group "Exam" (1,3)
//	7   7000  a saved group that was deleted since: group_id NULL, name kept ("Old", 2,3)
func historyWithLists(t *testing.T) *Service {
	t.Helper()
	s := history(t)
	if _, err := s.DB.Exec(`INSERT INTO broadcast_groups(id, name, created_at, created_by, updated_at) VALUES (1, 'Exam', 1, 'boss', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id, at     int
		arg, gname string
		gid        any
	}{
		{5, 5000, "1,2", "", nil},
		{6, 6000, "1,3", "Exam", 1},
		{7, 7000, "2,3", "Old", nil},
	} {
		if _, err := s.DB.Exec(`INSERT INTO broadcasts(id, created_at, created_by, format, text_src, text_html, audience_kind, audience_arg, status, confirm_key, root_id, total, group_id, group_name)
			VALUES (?, ?, 'boss', 'plain', 'list', 'list', 'student', ?, 'sent', ?, ?, 2, ?, ?)`, b.id, b.at, b.arg, fmt.Sprint("k", b.id), b.id, b.gid, b.gname); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestListFiltersForLists(t *testing.T) {
	s := historyWithLists(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		f    ListFilter
		want []int64
	}{
		{"everything", ListFilter{}, []int64{7, 6, 5, 4, 3, 2, 1}},
		{"chosen by hand and not saved", ListFilter{Kind: KindPicked}, []int64{5}},
		{"any saved group, even a deleted one", ListFilter{Kind: KindCustom}, []int64{7, 6}},
		{"one saved group", ListFilter{CustomGroup: 1}, []int64{6}},
		{"a group that does not exist", ListFilter{CustomGroup: 9}, nil},
		{"every list of students", ListFilter{Kind: KindStudent}, []int64{7, 6, 5}},
		{"a school group is not a saved group", ListFilter{Group: "A"}, []int64{2}},
		{"the saved group beats the others", ListFilter{CustomGroup: 1, Group: "A", Kind: KindLeft}, []int64{6}},
		{"lists and an author", ListFilter{Kind: KindCustom, By: "boss"}, []int64{7, 6}},
	} {
		rows, _, err := s.List(ctx, c.f)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []int64
		for _, d := range rows {
			got = append(got, d.ID)
		}
		if !sameIDs(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// How the history reads them back.
	for _, c := range []struct {
		id   int64
		kind Kind
		arg  string
		gid  int64
		name string
	}{
		{5, KindPicked, "1,2", 0, ""},
		{6, KindPicked, "1,3", 1, "Exam"},
		{7, KindPicked, "2,3", 0, "Old"},
	} {
		d, err := s.Get(ctx, c.id)
		if err != nil || d.Audience.Kind != c.kind || d.Audience.Arg != c.arg || d.GroupID != c.gid || d.GroupName != c.name {
			t.Errorf("broadcast %d: %+v group %d %q, %v; want %s %s group %d %q", c.id, d.Audience, d.GroupID, d.GroupName, err, c.kind, c.arg, c.gid, c.name)
		}
	}
}
