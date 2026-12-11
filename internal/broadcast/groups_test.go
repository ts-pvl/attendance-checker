package broadcast

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The roster is `school` (helpers_test.go): Alice, Bob and Frank in A (Frank
// has left), Carol and Dave in B, Erin in C, Grace in D, Heidi in E.
// Telegram: 1, 2, 3, 6 and 7 are linked; 4, 5 and 8 are not.

func TestParseIDs(t *testing.T) {
	for in, want := range map[string]string{
		"3":           "3",
		"3,1,2":       "1,2,3",
		" 3 ,3, 1\n7": "1,3,7",
		"10,9,100":    "9,10,100",
		"1 1 1":       "1",
		"007":         "7",
	} {
		got, err := ParseIDs(in)
		if err != nil || JoinIDs(got) != want {
			t.Errorf("ParseIDs(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", ",", "x", "1,x", "0", "-4", "1.5", "99999999999999999999"} {
		if got, err := ParseIDs(bad); err == nil {
			t.Errorf("ParseIDs(%q) = %v, accepted", bad, got)
		}
	}
	// 2000 are fine, 2001 are not.
	many := make([]string, MaxPicked+1)
	for i := range many {
		many[i] = fmt.Sprint(i + 1)
	}
	if _, err := ParseIDs(strings.Join(many[:MaxPicked], ",")); err != nil {
		t.Errorf("%d ids: %v", MaxPicked, err)
	}
	if _, err := ParseIDs(strings.Join(many, ",")); err == nil {
		t.Errorf("%d ids accepted", MaxPicked+1)
	}
}

func TestResolvePicked(t *testing.T) {
	db := newDB(t)
	school(t, db)
	ctx := context.Background()
	for _, c := range []struct {
		name, arg string
		want      []int64
	}{
		{"all can be written to", "1,2,3", []int64{1, 2, 3}},
		{"Dave has no Telegram", "1,2,4", []int64{1, 2}},
		{"order and repeats do not matter", " 3 ,3, 1", []int64{1, 3}},
		{"leavers can be chosen", "6,7", []int64{6, 7}},
		{"nobody can be written to", "4,5,8", nil},
		{"a student who does not exist", "1,99", []int64{1}},
	} {
		rs, err := Resolve(ctx, db, Audience{KindPicked, c.arg})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !sameIDs(ids(rs), c.want) {
			t.Errorf("%s: got %v, want %v", c.name, ids(rs), c.want)
		}
	}
	for _, bad := range []string{"", "x", "1,,x", "0"} {
		if _, err := Resolve(ctx, db, Audience{KindPicked, bad}); err == nil {
			t.Errorf("picked %q accepted", bad)
		}
	}
}

func TestDirectory(t *testing.T) {
	db := newDB(t)
	school(t, db)
	addStudent(t, db, 9, "Ivan", "", false, 1009) // no group: listed last
	addStudent(t, db, 10, "alex", "A", false, 0)  // names sort without regard to case
	got, err := Directory(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	// By group, then name: A: alex, Alice, Bob, Frank; B: Carol, Dave; C: Erin; D: Grace; E: Heidi; then Ivan.
	want := []int64{10, 1, 2, 6, 3, 4, 5, 7, 8, 9}
	var have []int64
	for _, p := range got {
		have = append(have, p.ID)
	}
	if !sameIDs(have, want) {
		t.Fatalf("order %v, want %v", have, want)
	}
	flags := map[int64][2]bool{ // archived, telegram
		1: {false, true}, 4: {false, false}, 6: {true, true}, 8: {true, false}, 9: {false, true}, 10: {false, false},
	}
	for _, p := range got {
		if f, ok := flags[p.ID]; ok && (p.Archived != f[0] || p.Telegram != f[1]) {
			t.Errorf("student %d: archived %v telegram %v, want %v", p.ID, p.Archived, p.Telegram, f)
		}
	}
}

func TestSaveGroup(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()

	// Alice, Carol, Dave and a student who does not exist: the first three are kept;
	// Alice and Carol can be written to.
	id, n, err := w.svc.SaveGroup(ctx, 0, "  Exam   retake ", []int64{1, 3, 4, 99}, "boss")
	if err != nil || n != 3 {
		t.Fatalf("create: %d people, %v", n, err)
	}
	g, err := w.svc.CustomGroup(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "Exam retake" || !sameIDs(g.Members, []int64{1, 3, 4}) || g.Reachable != 2 || g.CreatedBy != "boss" {
		t.Errorf("group: %+v", g)
	}
	// The journal has the size, not the name and not the people.
	var actor, action, target, details string
	w.db.QueryRow("SELECT actor, action, target, details FROM audit_log WHERE action = 'broadcast.group.create'").Scan(&actor, &action, &target, &details)
	if actor != "boss" || target != fmt.Sprintf("broadcast_group:%d", id) || details != "3 members" {
		t.Errorf("journal: %s %s %q", actor, target, details)
	}

	// Change the name and the people.
	if _, n, err = w.svc.SaveGroup(ctx, id, "Retake", []int64{2, 6}, "teach"); err != nil || n != 2 {
		t.Fatalf("update: %d, %v", n, err)
	}
	g, _ = w.svc.CustomGroup(ctx, id)
	if g.Name != "Retake" || !sameIDs(g.Members, []int64{2, 6}) || g.Reachable != 2 {
		t.Errorf("after the update: %+v", g)
	}
	if c := w.count("SELECT COUNT(*) FROM audit_log WHERE action = 'broadcast.group.update'"); c != 1 {
		t.Errorf("%d update rows in the journal", c)
	}
	// The same name again is not a clash with itself.
	if _, _, err = w.svc.SaveGroup(ctx, id, "RETAKE", []int64{2}, "boss"); err != nil {
		t.Errorf("renaming a group to its own name in other case: %v", err)
	}

	// Unknown group.
	if _, _, err = w.svc.SaveGroup(ctx, 999, "X", []int64{1}, "boss"); !errors.Is(err, ErrNoGroup) {
		t.Errorf("unknown group: %v", err)
	}
	if _, err = w.svc.CustomGroup(ctx, 999); !errors.Is(err, ErrNoGroup) {
		t.Errorf("read unknown: %v", err)
	}
}

func TestSaveGroupRefusals(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	keep, _, err := w.svc.SaveGroup(ctx, 0, "Keep", []int64{1}, "boss")
	if err != nil {
		t.Fatal(err)
	}
	long40 := strings.Repeat("я", 40)
	for _, c := range []struct {
		name  string
		group string
		ids   []int64
		want  error
	}{
		{"no name", "   ", []int64{1}, ErrGroupName},
		{"41 characters", long40 + "я", []int64{1}, ErrGroupName},
		{"a control character", "a\x00b", []int64{1}, ErrGroupName},
		{"nobody", "Empty", nil, ErrGroupEmpty},
		{"nobody who exists", "Ghosts", []int64{98, 99}, ErrGroupEmpty},
		{"the name of a saved group", "keep", []int64{1}, ErrGroupTaken},
		{"a school group, other case", "a", []int64{1}, ErrGroupTaken},
		{"a school group", "B", []int64{1}, ErrGroupTaken},
	} {
		_, _, err := w.svc.SaveGroup(ctx, 0, c.group, c.ids, "boss")
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// 40 characters are fine, and Cyrillic names clash whatever the case
	// (SQLite's own lower() would not see it).
	if _, _, err := w.svc.SaveGroup(ctx, 0, long40, []int64{1}, "boss"); err != nil {
		t.Errorf("40 characters: %v", err)
	}
	if _, _, err := w.svc.SaveGroup(ctx, 0, "Экзамен", []int64{1}, "boss"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.svc.SaveGroup(ctx, 0, "ЭКЗАМЕН", []int64{2}, "boss"); !errors.Is(err, ErrGroupTaken) {
		t.Errorf("a Cyrillic name in other case: %v", err)
	}
	// An update that clashes with another group changes nothing.
	if _, _, err := w.svc.SaveGroup(ctx, keep, "экзамен", []int64{2, 3}, "boss"); !errors.Is(err, ErrGroupTaken) {
		t.Errorf("update to a taken name: %v", err)
	}
	if g, _ := w.svc.CustomGroup(ctx, keep); g.Name != "Keep" || !sameIDs(g.Members, []int64{1}) {
		t.Errorf("a refused update changed the group: %+v", g)
	}
	// Three groups were made (Keep, the long one, Экзамен); the refusals made none.
	if gs, _ := w.svc.CustomGroups(ctx); len(gs) != 3 {
		t.Errorf("%d groups, want 3", len(gs))
	}
	// A name can come back after the group is gone.
	if err := w.svc.DeleteGroup(ctx, keep, "boss"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.svc.SaveGroup(ctx, 0, "Keep", []int64{2}, "boss"); err != nil {
		t.Errorf("a freed name: %v", err)
	}
}

func TestCustomGroupsAreListedByName(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for _, n := range []string{"beta", "Алфавит", "Alpha", "Гамма"} {
		if _, _, err := w.svc.SaveGroup(ctx, 0, n, []int64{1}, "boss"); err != nil {
			t.Fatal(err)
		}
	}
	gs, _ := w.svc.CustomGroups(ctx)
	var names []string
	for _, g := range gs {
		names = append(names, g.Name)
	}
	if got := strings.Join(names, ","); got != "Alpha,beta,Алфавит,Гамма" {
		t.Errorf("order: %s", got)
	}
}

func TestPlanPickedAndCustom(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gid, _, _ := w.svc.SaveGroup(ctx, 0, "Mixed", []int64{1, 3, 4, 6}, "boss") // 4 has no Telegram
	plan := func(a Audience) *Plan {
		t.Helper()
		p, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: a})
		if err != nil {
			t.Fatalf("%v: %v", a, err)
		}
		return p
	}
	p := plan(Audience{KindCustom, fmt.Sprint(gid)})
	if !sameIDs(ids(p.Recipients), []int64{1, 3, 6}) || p.Unreachable != 1 || p.GroupID != gid || p.GroupName != "Mixed" || p.IDs != "1,3,4,6" {
		t.Errorf("custom: recipients %v unreachable %d group %d %q ids %q", ids(p.Recipients), p.Unreachable, p.GroupID, p.GroupName, p.IDs)
	}
	p = plan(Audience{KindPicked, "4, 1,1"})
	if !sameIDs(ids(p.Recipients), []int64{1}) || p.Unreachable != 1 || p.GroupID != 0 || p.GroupName != "" || p.IDs != "1,4" {
		t.Errorf("picked: recipients %v unreachable %d group %d ids %q", ids(p.Recipients), p.Unreachable, p.GroupID, p.IDs)
	}
	// Lists made of everyone who can be written to have nobody unreachable.
	if p = plan(Audience{KindPicked, "1,2,3"}); p.Unreachable != 0 {
		t.Errorf("unreachable = %d", p.Unreachable)
	}
	// A school group and the wide audiences name no list.
	if p = plan(Audience{KindGroup, "A"}); p.Unreachable != 0 || p.IDs != "" || p.GroupID != 0 {
		t.Errorf("group A: %+v", p)
	}
	// Refusals.
	if _, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: Audience{KindCustom, "999"}}); !errors.Is(err, ErrNoGroup) {
		t.Errorf("deleted group: %v", err)
	}
	for _, bad := range []string{"", "x", "0"} {
		if _, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: Audience{KindPicked, bad}}); !errors.Is(err, ErrBadInput) {
			t.Errorf("picked %q: %v", bad, err)
		}
		if _, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "x", Audience: Audience{KindCustom, bad}}); !errors.Is(err, ErrBadInput) {
			t.Errorf("custom %q: %v", bad, err)
		}
	}
}

func TestCreatePickedKeepsTheListInTheHistoryOnly(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.create(Audience{KindPicked, "3, 1,2,4"}, "Hello") // Dave (4) has no Telegram
	var kind, arg, name string
	var group *int64
	var total int
	if err := w.db.QueryRow("SELECT audience_kind, audience_arg, group_id, group_name, total FROM broadcasts WHERE id = ?", id).Scan(&kind, &arg, &group, &name, &total); err != nil {
		t.Fatal(err)
	}
	// Stored as a list of students (the table's CHECK allows "student"), the ids
	// sorted, Dave still on the list; three people can get it.
	if kind != "student" || arg != "1,2,3,4" || group != nil || name != "" || total != 3 {
		t.Errorf("row: %s %q group %v %q total %d", kind, arg, group, name, total)
	}
	d, err := w.svc.Get(ctx, id)
	if err != nil || d.Audience.Kind != KindPicked || d.Audience.Arg != "1,2,3,4" || d.GroupName != "" || d.GroupID != 0 {
		t.Errorf("read back: %+v %v", d.Audience, err)
	}
	// It is not a group: nothing was saved.
	if gs, _ := w.svc.CustomGroups(ctx); len(gs) != 0 {
		t.Errorf("%d groups after an unsaved list", len(gs))
	}
	if c := w.count("SELECT COUNT(*) FROM broadcast_groups"); c != 0 {
		t.Errorf("%d rows in broadcast_groups", c)
	}
	// The journal has the size and no ids, no names.
	var details string
	w.db.QueryRow("SELECT details FROM audit_log WHERE action = 'broadcast.create'").Scan(&details)
	if details != "audience picked, 3 recipients" {
		t.Errorf("journal: %q", details)
	}
	for _, secret := range []string{"1,2", "Alice", "Dave"} {
		if strings.Contains(details, secret) {
			t.Errorf("journal details contain %q", secret)
		}
	}
	// A list of one is the same as one student.
	one := w.create(Audience{KindPicked, "2"}, "Hi")
	d, _ = w.svc.Get(ctx, one)
	if d.Audience.Kind != KindStudent || d.Audience.Arg != "2" {
		t.Errorf("a list of one reads back as %+v", d.Audience)
	}
	// What was stored is what repeating it resolves.
	if rs, _ := Resolve(ctx, w.db, Audience{KindPicked, "1,2,3,4"}); !sameIDs(ids(rs), []int64{1, 2, 3}) {
		t.Errorf("resolved: %v", ids(rs))
	}
}

func TestCreateCustomGroupKeepsItsNameInTheHistory(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gid, _, _ := w.svc.SaveGroup(ctx, 0, "Exam", []int64{1, 2, 4}, "boss")
	id := w.create(Audience{KindCustom, fmt.Sprint(gid)}, "Hello")
	d, _ := w.svc.Get(ctx, id)
	if d.GroupID != gid || d.GroupName != "Exam" || d.Audience.Kind != KindPicked || d.Audience.Arg != "1,2,4" || d.Total != 2 {
		t.Errorf("row: group %d %q %+v total %d", d.GroupID, d.GroupName, d.Audience, d.Total)
	}
	var details string
	w.db.QueryRow("SELECT details FROM audit_log WHERE action = 'broadcast.create'").Scan(&details)
	if details != fmt.Sprintf("audience custom group:%d, 2 recipients", gid) || strings.Contains(details, "Exam") {
		t.Errorf("journal: %q", details)
	}

	// Renaming or changing the group does not rewrite the history.
	if _, _, err := w.svc.SaveGroup(ctx, gid, "Exam 2", []int64{3}, "boss"); err != nil {
		t.Fatal(err)
	}
	d, _ = w.svc.Get(ctx, id)
	if d.GroupName != "Exam" || d.Audience.Arg != "1,2,4" || d.GroupID != gid {
		t.Errorf("after a rename: %q %q group %d", d.GroupName, d.Audience.Arg, d.GroupID)
	}
	// Deleting the group keeps the broadcast, its recipients and the name; only the link goes.
	if err := w.svc.DeleteGroup(ctx, gid, "boss"); err != nil {
		t.Fatal(err)
	}
	d, err := w.svc.Get(ctx, id)
	if err != nil || d.GroupID != 0 || d.GroupName != "Exam" || d.Audience.Arg != "1,2,4" || d.Total != 2 {
		t.Errorf("after deleting the group: %+v %v", d.Broadcast, err)
	}
	if err := w.svc.DeleteGroup(ctx, gid, "boss"); !errors.Is(err, ErrNoGroup) {
		t.Errorf("deleting twice: %v", err)
	}
	// The group had one member left after the update, and the journal says so.
	var details2 string
	w.db.QueryRow("SELECT details FROM audit_log WHERE action = 'broadcast.group.delete'").Scan(&details2)
	if details2 != "1 members" {
		t.Errorf("delete journal: %q", details2)
	}
}

// A group changed between the preview and the confirmation is a different
// list: the confirmation must ask again, as it does for a school group.
func TestCustomGroupChangedAfterPreview(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gid, _, _ := w.svc.SaveGroup(ctx, 0, "Exam", []int64{1, 2}, "boss")
	in := Input{Format: Plain, Text: "x", Audience: Audience{KindCustom, fmt.Sprint(gid)}}
	p, err := w.svc.Plan(ctx, w.db, in)
	if err != nil || len(p.Recipients) != 2 {
		t.Fatalf("plan: %v", err)
	}
	w.svc.SaveGroup(ctx, gid, "Exam", []int64{1, 2, 3}, "boss")
	_, err = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "late", ExpectHash: p.Hash, Actor: "boss"})
	var ce *ChangedError
	if !errors.As(err, &ce) || len(ce.Plan.Recipients) != 3 {
		t.Errorf("confirming a changed group: %v", err)
	}
	if c := w.count("SELECT COUNT(*) FROM broadcasts"); c != 0 {
		t.Errorf("%d broadcasts were made", c)
	}
	// A group deleted after the preview cannot be confirmed.
	w.svc.DeleteGroup(ctx, gid, "boss")
	if _, err = w.svc.Create(ctx, CreateInput{Input: in, ConfirmKey: "gone", ExpectHash: p.Hash, Actor: "boss"}); !errors.Is(err, ErrNoGroup) {
		t.Errorf("confirming a deleted group: %v", err)
	}
}

// A repeat of a list reaches the people who did not get it, and nobody twice.
func TestRepeatOfAPickedList(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.tg.script[1002] = []error{apiErr(403, "Forbidden: bot was blocked by the user", 0)} // Bob has blocked the bot
	id := w.create(Audience{KindPicked, "1,2,3"}, "Hello")
	w.drain()
	d, _ := w.svc.Get(ctx, id)
	if d.Status != StatusPartial || d.Sent != 2 || d.Failed != 1 {
		t.Fatalf("first send: %s sent %d failed %d", d.Status, d.Sent, d.Failed)
	}
	// The repeat is made from the list the history kept.
	p, err := w.svc.Plan(ctx, w.db, Input{Format: Plain, Text: "Hello", Audience: d.Audience, ParentID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !sameIDs(ids(p.Recipients), []int64{2}) || p.Excluded != 2 {
		t.Errorf("repeat: %v, %d left out; want Bob only, 2 left out", ids(p.Recipients), p.Excluded)
	}
}
