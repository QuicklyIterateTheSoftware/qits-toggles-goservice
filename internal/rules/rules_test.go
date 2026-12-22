package rules

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func TestDecide(t *testing.T) {
	user := func(v bool, s ...string) Rule { return Rule{Kind: User, Value: v, UserSubjects: s} }
	after := func(v bool, at time.Time) Rule { return Rule{Kind: Time, Value: v, AfterInstant: &at} }
	for _, tc := range []struct {
		name, subject string
		rules         []Rule
		want          bool
	}{
		{"static", "", []Rule{Always(true)}, true},
		{"a named user", "alice", []Rule{user(true, "bob", "alice"), Always(false)}, true},
		{"another user", "carol", []Rule{user(true, "bob", "alice"), Always(false)}, false},
		{"nobody", "", []Rule{user(true, ""), Always(false)}, false},
		{"at the instant", "", []Rule{after(true, now), Always(false)}, true},
		{"before the instant", "", []Rule{after(true, now.Add(time.Nanosecond)), Always(false)}, false},
		{"the first match wins", "alice", []Rule{user(false, "alice"), after(true, now), Always(true)}, false},
	} {
		got, err := Decide(tc.rules, tc.subject, now)
		if err != nil || got != tc.want {
			t.Errorf("%s = %v, %v", tc.name, got, err)
		}
	}
	if _, err := Decide([]Rule{user(true, "bob")}, "alice", now); err == nil {
		t.Error("a list with no STATIC rule decided")
	}
}

func TestCheckRefuses(t *testing.T) {
	static := Sent{Kind: ptr(Static), Value: ptr(false)}
	user := func(s ...string) Sent { return Sent{Kind: ptr(User), Value: ptr(true), UserSubjects: s} }
	long := func(n int) []Sent { return slices.Repeat([]Sent{static}, n) }
	const badSubject = "a user subject is blank, longer than 255 characters or carries control characters"
	for _, tc := range []struct {
		sent     []Sent
		position int // -1: the whole list
		want     string
	}{
		{nil, -1, "the rule list is empty: it needs its STATIC rule, last"},
		{long(101), -1, "a toggle has at most 100 rules"},
		{[]Sent{{}, static}, 0, "the rule has no kind: USER, TIME or STATIC"},
		{[]Sent{{Kind: ptr("PERCENT"), Value: ptr(true)}, static}, 0, "the rule's kind 'PERCENT' is not USER, TIME or STATIC"},
		{[]Sent{{Kind: ptr(Static)}}, 0, "the rule has no value: true or false"},
		{[]Sent{static, static}, 0, "the STATIC rule must be the last one"},
		{[]Sent{user("a"), {Kind: ptr(Static), Value: ptr(true), UserSubjects: []string{"a"}}}, 1, "a STATIC rule has no user subjects and no instant"},
		{[]Sent{{Kind: ptr(Static), Value: ptr(true), AfterInstant: &now}}, 0, "a STATIC rule has no user subjects and no instant"},
		{[]Sent{user("a")}, 0, "the last rule must be the STATIC one"},
		{[]Sent{user(), static}, 0, "a USER rule needs at least one user subject"},
		{[]Sent{user(slices.Repeat([]string{"a"}, 1001)...), static}, 0, "a USER rule names at most 1000 subjects"},
		{[]Sent{user("a", " "), static}, 0, badSubject},
		{[]Sent{user(strings.Repeat("ä", 256)), static}, 0, badSubject},
		{[]Sent{user("a\x00b"), static}, 0, badSubject},
		{[]Sent{{Kind: ptr(User), Value: ptr(true), UserSubjects: []string{"a"}, AfterInstant: &now}, static}, 0, "a USER rule has no instant"},
		{[]Sent{{Kind: ptr(Time), Value: ptr(true)}, static}, 0, "a TIME rule needs its instant"},
		{[]Sent{{Kind: ptr(Time), Value: ptr(true), AfterInstant: &now, UserSubjects: []string{"a"}}, static}, 0, "a TIME rule has no user subjects"},
	} {
		_, p := Check(tc.sent)
		if p == nil || p.Text != tc.want {
			t.Errorf("got %+v, want %q", p, tc.want)
			continue
		}
		if (p.Position == nil) != (tc.position < 0) || p.Position != nil && *p.Position != tc.position {
			t.Errorf("%q names position %v, want %d", tc.want, p.Position, tc.position)
		}
	}
}

func TestCheckAccepts(t *testing.T) {
	got, p := Check([]Sent{
		{Kind: ptr(User), Value: ptr(true), UserSubjects: []string{strings.Repeat("ä", 255)}},
		{Kind: ptr(Time), Value: ptr(true), AfterInstant: &now, UserSubjects: []string{}},
		{Kind: ptr(Static), Value: ptr(false), UserSubjects: []string{}},
	})
	if p != nil || len(got) != 3 {
		t.Fatalf("%v %+v", got, p)
	}
	if got[1].UserSubjects != nil || got[2].UserSubjects != nil {
		t.Error("an empty subject list is stored on a rule that has none")
	}
}
