package rules

import (
	"slices"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func TestDecide(t *testing.T) {
	user := func(v bool, s ...string) Rule { return Rule{Kind: apigen.RuleKindUser, Value: v, UserSubjects: s} }
	after := func(v bool, at time.Time) Rule { return Rule{Kind: apigen.RuleKindTime, Value: v, AfterInstant: &at} }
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
	static := apigen.RuleSent{Kind: ptr("STATIC"), Value: ptr(false)}
	user := func(s ...string) apigen.RuleSent {
		return apigen.RuleSent{Kind: ptr("USER"), Value: ptr(true), UserSubjects: s}
	}
	long := func(n int) []apigen.RuleSent { return slices.Repeat([]apigen.RuleSent{static}, n) }
	const badSubject = "a user subject is blank, longer than 255 characters or carries control characters"
	for _, tc := range []struct {
		sent     []apigen.RuleSent
		position int // -1: the whole list
		want     string
	}{
		{nil, -1, "the rule list is empty: it needs its STATIC rule, last"},
		{long(101), -1, "a toggle has at most 100 rules"},
		{[]apigen.RuleSent{{}, static}, 0, "the rule has no kind: USER, TIME or STATIC"},
		{[]apigen.RuleSent{{Kind: ptr("PERCENT"), Value: ptr(true)}, static}, 0, "the rule's kind 'PERCENT' is not USER, TIME or STATIC"},
		{[]apigen.RuleSent{{Kind: ptr("STATIC")}}, 0, "the rule has no value: true or false"},
		{[]apigen.RuleSent{static, static}, 0, "the STATIC rule must be the last one"},
		{[]apigen.RuleSent{user("a"), {Kind: ptr("STATIC"), Value: ptr(true), UserSubjects: []string{"a"}}}, 1, "a STATIC rule has no user subjects and no instant"},
		{[]apigen.RuleSent{{Kind: ptr("STATIC"), Value: ptr(true), AfterInstant: &now}}, 0, "a STATIC rule has no user subjects and no instant"},
		{[]apigen.RuleSent{user("a")}, 0, "the last rule must be the STATIC one"},
		{[]apigen.RuleSent{user(), static}, 0, "a USER rule needs at least one user subject"},
		{[]apigen.RuleSent{user(slices.Repeat([]string{"a"}, 1001)...), static}, 0, "a USER rule names at most 1000 subjects"},
		{[]apigen.RuleSent{user("a", " "), static}, 0, badSubject},
		{[]apigen.RuleSent{user(strings.Repeat("ä", 256)), static}, 0, badSubject},
		{[]apigen.RuleSent{user("a\x00b"), static}, 0, badSubject},
		{[]apigen.RuleSent{{Kind: ptr("USER"), Value: ptr(true), UserSubjects: []string{"a"}, AfterInstant: &now}, static}, 0, "a USER rule has no instant"},
		{[]apigen.RuleSent{{Kind: ptr("TIME"), Value: ptr(true)}, static}, 0, "a TIME rule needs its instant"},
		{[]apigen.RuleSent{{Kind: ptr("TIME"), Value: ptr(true), AfterInstant: &now, UserSubjects: []string{"a"}}, static}, 0, "a TIME rule has no user subjects"},
	} {
		_, p := Check(tc.sent)
		if p == nil || p.Text != tc.want {
			t.Errorf("got %+v, want %q", p, tc.want)
			continue
		}
		if (p.Position == nil) != (tc.position < 0) || p.Position != nil && int(*p.Position) != tc.position {
			t.Errorf("%q names position %v, want %d", tc.want, p.Position, tc.position)
		}
	}
}

func TestCheckAccepts(t *testing.T) {
	got, p := Check([]apigen.RuleSent{
		{Kind: ptr("USER"), Value: ptr(true), UserSubjects: []string{strings.Repeat("ä", 255)}},
		{Kind: ptr("TIME"), Value: ptr(true), AfterInstant: &now, UserSubjects: []string{}},
		{Kind: ptr("STATIC"), Value: ptr(false), UserSubjects: []string{}},
	})
	if p != nil || len(got) != 3 {
		t.Fatalf("%v %+v", got, p)
	}
	if got[1].UserSubjects != nil || got[2].UserSubjects != nil {
		t.Error("an empty subject list is stored on a rule that has none")
	}
}
