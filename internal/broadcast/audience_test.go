package broadcast

import (
	"context"
	"testing"
)

func TestResolveAudiences(t *testing.T) {
	db := newDB(t)
	school(t, db)
	ctx := context.Background()
	cases := []struct {
		name string
		a    Audience
		want []int64 // by the roster in helpers_test.go, in student id order
	}{
		{"one student", Audience{KindStudent, "2"}, []int64{2}},
		{"one student without Telegram", Audience{KindStudent, "4"}, nil},
		{"one archived student with Telegram", Audience{KindStudent, "6"}, []int64{6}},
		{"group A: Alice, Bob and the archived Frank", Audience{KindGroup, "A"}, []int64{1, 2, 6}},
		{"group B: only Carol has Telegram", Audience{KindGroup, "B"}, []int64{3}},
		{"group C: nobody linked", Audience{KindGroup, "C"}, nil},
		{"unknown group", Audience{KindGroup, "Z"}, nil},
		{"active: not archived, linked", Audience{KindActive, ""}, []int64{1, 2, 3}},
		{"left: archived, linked", Audience{KindLeft, ""}, []int64{6, 7}},
		{"all: both", Audience{KindAll, ""}, []int64{1, 2, 3, 6, 7}},
	}
	for _, c := range cases {
		rs, err := Resolve(ctx, db, c.a)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !sameIDs(ids(rs), c.want) {
			t.Errorf("%s: got %v, want %v", c.name, ids(rs), c.want)
		}
	}
	// The chat is the linked Telegram account.
	rs, _ := Resolve(ctx, db, Audience{KindStudent, "3"})
	if len(rs) != 1 || rs[0].ChatID != 1003 || rs[0].Name != "Carol" || rs[0].Group != "B" {
		t.Errorf("recipient: %+v", rs)
	}
	for _, bad := range []Audience{{KindStudent, "x"}, {KindStudent, ""}, {"nobody", ""}, {KindGroup, ""}} {
		if _, err := Resolve(ctx, db, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestAudienceHash(t *testing.T) {
	db := newDB(t)
	school(t, db)
	ctx := context.Background()
	h := func() string {
		rs, err := Resolve(ctx, db, Audience{KindActive, ""})
		if err != nil {
			t.Fatal(err)
		}
		return Hash(rs)
	}
	base := h()
	if base != h() {
		t.Fatal("the same audience hashes differently")
	}
	// Dave links Telegram: one more recipient.
	db.ExecContext(ctx, "INSERT INTO telegram_links(student_id, tg_user_id, linked_at) VALUES (4, 1004, 1)")
	withDave := h()
	if withDave == base {
		t.Error("a new recipient does not change the hash")
	}
	// Dave moves to another Telegram account: same people, different chat.
	db.ExecContext(ctx, "UPDATE telegram_links SET tg_user_id = 2004 WHERE student_id = 4")
	if h() == withDave {
		t.Error("a changed Telegram account does not change the hash")
	}
	// Carol is archived: one fewer.
	db.ExecContext(ctx, "UPDATE students SET archived = 1 WHERE id = 3")
	if h() == withDave {
		t.Error("an archived student does not change the hash")
	}
	if Hash(nil) == Hash([]Recipient{{StudentID: 1, ChatID: 5}}) {
		t.Error("empty and one recipient hash alike")
	}
}

func TestAudienceChoices(t *testing.T) {
	db := newDB(t)
	school(t, db)
	ctx := context.Background()
	// Groups with somebody to write to, with the count: A 3 (Alice, Bob,
	// archived Frank), B 1, D 1. C and E have nobody linked.
	gs, err := Groups(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want := []GroupChoice{{"A", 3}, {"B", 1}, {"D", 1}}
	if len(gs) != len(want) {
		t.Fatalf("groups %v, want %v", gs, want)
	}
	for i := range want {
		if gs[i] != want[i] {
			t.Errorf("group %d: %v, want %v", i, gs[i], want[i])
		}
	}
	counts, err := Counts(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Active != 3 || counts.Left != 2 || counts.All != 5 {
		t.Errorf("counts %+v, want active 3, left 2, all 5", counts)
	}

	// Student search: every word of the query is part of the name; only
	// students with Telegram are offered. "ali" finds Alice; "dave" nobody.
	for q, want := range map[string][]int64{"ali": {1}, "ALICE": {1}, "dave": nil, "": {1, 2, 3, 6, 7}, "r": {3, 6, 7}} {
		got, err := SearchStudents(ctx, db, q, 20)
		if err != nil {
			t.Fatal(err)
		}
		if !sameIDs(ids(got), want) {
			t.Errorf("search %q: %v, want %v", q, ids(got), want)
		}
	}
	if got, _ := SearchStudents(ctx, db, "", 2); len(got) != 2 {
		t.Errorf("limit: %d", len(got))
	}
}
