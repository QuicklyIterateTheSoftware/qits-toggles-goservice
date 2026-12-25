package retirement_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	. "qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const (
	slug = "retire-test"
	path = "/toggles/api/toggle/" + slug + "/boolean"
)

var ctx = context.Background()

type fixture struct {
	*Run
	peers *testkit.Peers
	exec  func(sql string, args ...any)
	t     *testing.T
}

func setUp(t *testing.T) fixture {
	t.Helper()
	pool := testkit.OpenDB(t)
	s, peers := store.Open(pool), &testkit.Peers{}
	peers.Reset()
	if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: slug}}); err != nil {
		t.Fatal(err)
	}
	return fixture{
		Run:   &Run{Store: s, Peers: peers, After: 72 * time.Hour, Project: "qits", Log: slog.New(slog.DiscardHandler)},
		peers: peers,
		exec: func(sql string, args ...any) {
			t.Helper()
			if _, err := pool.Exec(ctx, sql, args...); err != nil {
				t.Fatal(err)
			}
		},
		t: t,
	}
}

func (f fixture) declaredDaysAgo(days int) {
	f.exec("UPDATE toggle SET first_declared_at = now() - $1 * interval '1 day'", days)
}

func (f fixture) usedDaysAgo(days int) {
	f.exec("INSERT INTO toggle_usage (slug, last_used_at) SELECT slug, now() - $1 * interval '1 day' FROM toggle ON CONFLICT (slug) DO UPDATE SET last_used_at = excluded.last_used_at", days)
}

func (f fixture) run(dryRun bool) Report {
	f.t.Helper()
	got, err := f.Do(ctx, dryRun)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// kept runs and wants the one toggle to be kept for that reason, with that ticket.
func (f fixture) kept(reason apigen.KeptReason, ticket string) {
	f.t.Helper()
	got := f.run(false)
	if len(got.Kept) != 1 || got.Kept[0].Reason != reason || deref(got.Kept[0].Ticket) != ticket {
		f.t.Errorf("got %+v, want it kept as %s with ticket %q", got, reason, ticket)
	}
}

func (f fixture) stored() store.Stored {
	f.t.Helper()
	got, err := f.Store.Find(ctx, slug)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestAnUnusedToggleGetsOneTicket(t *testing.T) {
	f := setUp(t)
	f.declaredDaysAgo(4)
	if got := f.run(true); len(got.Filed) != 1 || got.Filed[0].Ticket != nil || f.stored().RemovalTicket != nil || len(f.peers.Calls()) != 0 {
		t.Fatalf("a dry run: %+v, calls %v", got, f.peers.Calls())
	}
	if got := f.run(false); len(got.Filed) != 1 || deref(got.Filed[0].Ticket) != "qits-100" {
		t.Fatalf("filed %+v", got)
	}
	call := f.peers.Calls()[0]
	for _, want := range []string{"file qits | remove toggle retire-test | ", "since it was first declared", "no held deployment waits for it", "internal/declared/declared.go"} {
		if !strings.Contains(call, want) {
			t.Errorf("the ticket lacks %q: %s", want, call)
		}
	}
	if s := f.stored(); deref(s.RemovalTicket) != "qits-100" || s.LastUsedAt != nil {
		t.Errorf("stored %+v", s)
	}
	f.kept(apigen.KeptReasonTicketOpen, "qits-100")
	f.peers.SetTicket("qits-100", "DONE")
	f.kept(apigen.KeptReasonTicketClosed, "qits-100")
	if n := len(f.peers.Calls()); n != 1 {
		t.Errorf("%d ticket calls, want only the first", n)
	}
	f.exec("UPDATE toggle_usage SET removal_ticket = 'qits-404'")
	if got := f.run(false); len(got.Filed) != 1 || deref(f.stored().RemovalTicket) != "qits-101" {
		t.Errorf("a ticket that is gone is not filed anew: %+v", got)
	}
}

func TestTheWindowCountsFromTheLastUse(t *testing.T) {
	f := setUp(t)
	f.declaredDaysAgo(2)
	f.kept(apigen.KeptReasonRecent, "")
	f.declaredDaysAgo(10)
	f.usedDaysAgo(1)
	f.kept(apigen.KeptReasonRecent, "")
	f.usedDaysAgo(4)
	if got := f.run(false); len(got.Filed) != 1 || !strings.Contains(f.peers.Calls()[0], "has used toggle `retire-test` since 20") {
		t.Errorf("got %+v, calls %v", got, f.peers.Calls())
	}
}

func TestAToggleUsedAgainLosesItsTicket(t *testing.T) {
	f := setUp(t)
	f.declaredDaysAgo(4)
	f.run(false)
	f.peers.Hold(Interaction{Path: path})

	if got := f.run(true); len(got.Dropped) != 1 || deref(f.stored().RemovalTicket) != "qits-100" || f.stored().LastUsedAt != nil {
		t.Errorf("a dry run: %+v, stored %+v", got, f.stored())
	}
	got := f.run(false)
	if want := []Dropped{{Slug: slug, Ticket: "qits-100"}}; !reflect.DeepEqual(got.Dropped, want) || !reflect.DeepEqual(got.Used, []string{slug}) {
		t.Errorf("got %+v", got)
	}
	calls := f.peers.Calls()
	if len(calls) != 3 || !strings.Contains(calls[1], "is used again") || calls[2] != "drop qits-100" {
		t.Errorf("calls %v", calls)
	}
	if s := f.stored(); s.RemovalTicket != nil || s.LastUsedAt == nil {
		t.Errorf("stored %+v", s)
	}
	f.kept(apigen.KeptReasonUsed, "")

	// A ticket that somebody closed already needs no call.
	f.exec("UPDATE toggle_usage SET removal_ticket = 'qits-100'")
	f.kept(apigen.KeptReasonUsed, "")
	if len(f.peers.Calls()) != 3 || f.stored().RemovalTicket != nil {
		t.Errorf("calls %v, stored %+v", f.peers.Calls(), f.stored())
	}
}

func TestWhatCountsAsUse(t *testing.T) {
	state := func(value any) Interaction {
		var i Interaction
		i.ProviderStates = append(i.ProviderStates, struct {
			Params map[string]any `json:"params"`
		}{map[string]any{"slug": value}})
		return i
	}
	with := func(i Interaction, path, operation string) Interaction {
		i.Path, i.OperationID = path, operation
		return i
	}
	for _, tc := range []struct {
		name string
		held Interaction
		want bool
	}{
		{"its path", Interaction{Path: path}, true},
		{"its path with a query", Interaction{Path: path + "?x=1"}, true},
		{"the state of a path with a placeholder", with(state(slug), "/toggles/api/toggle/%7Bslug%7D/boolean", ""), true},
		{"the state of an evaluation", with(state(slug), "", "getToggleBoolean"), true},
		{"a state with no text", with(state(7), "", "getToggleBoolean"), false},
		{"a read of its rules", with(state(slug), "/toggles/api/toggles/"+slug, "getToggle"), false},
		{"a change of its rules", with(state(slug), "/toggles/api/toggles/"+slug+"/rules", "putToggleRules"), false},
		{"the pact of a service that reads any toggle", Interaction{Consumer: "qits-deployments-goservice", Path: path}, false},
		{"the same pact of another service", Interaction{Consumer: "qits-release-service", Path: path}, true},
		{"another toggle", Interaction{Path: "/toggles/api/toggle/another/boolean"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setUp(t)
			f.declaredDaysAgo(4)
			f.peers.Hold(tc.held)
			if got := f.run(true); (len(got.Used) == 1) != tc.want {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestAToggleAHeldDeploymentWaitsForIsUsed(t *testing.T) {
	f := setUp(t)
	f.declaredDaysAgo(4)
	f.run(false)
	f.peers.Wait("not-declared", slug, slug)

	if got := f.run(true); len(got.Dropped) != 1 || len(f.peers.Calls()) != 1 || deref(f.stored().RemovalTicket) != "qits-100" || f.stored().LastUsedAt != nil {
		t.Errorf("a dry run: %+v, calls %v, stored %+v", got, f.peers.Calls(), f.stored())
	}
	got := f.run(false)
	if want := []Dropped{{Slug: slug, Ticket: "qits-100"}}; !reflect.DeepEqual(got.Dropped, want) || !reflect.DeepEqual(got.Used, []string{slug}) ||
		len(got.Filed)+len(got.Kept)+len(got.Failed) != 0 {
		t.Errorf("got %+v", got)
	}
	calls := f.peers.Calls()
	if len(calls) != 3 || !strings.Contains(calls[1], "a held deployment waits for it") || calls[2] != "drop qits-100" {
		t.Errorf("calls %v", calls)
	}
	if s := f.stored(); s.RemovalTicket != nil || s.LastUsedAt == nil {
		t.Errorf("stored %+v", s)
	}

	// Nobody waits any more: the window counts from the last run that saw somebody wait.
	f.peers.Wait()
	f.kept(apigen.KeptReasonRecent, "")
	f.usedDaysAgo(4)
	if got := f.run(false); len(got.Filed) != 1 || deref(f.stored().RemovalTicket) != "qits-101" {
		t.Errorf("got %+v, stored %+v", got, f.stored())
	}
}

// The one answer without the other is half the knowledge, so nothing is written.
func TestAFailedReadDecidesNothing(t *testing.T) {
	for name, fail := range map[string]func(*testkit.Peers){
		"the pacts":       func(p *testkit.Peers) { p.Wait(slug); p.FailReads(errors.New("HTTP 503")) },
		"who waits":       func(p *testkit.Peers) { p.FailWaits(errors.New("HTTP 503")) },
		"who waits, read": func(p *testkit.Peers) { p.Hold(Interaction{Path: path}); p.FailWaits(errors.New("HTTP 503")) },
	} {
		t.Run(name, func(t *testing.T) {
			f := setUp(t)
			f.declaredDaysAgo(4)
			fail(f.peers)
			if _, err := f.Do(ctx, false); !errors.As(err, new(ReadFailed)) {
				t.Errorf("got %v", err)
			}
			if s := f.stored(); len(f.peers.Calls()) != 0 || s.RemovalTicket != nil || s.LastUsedAt != nil {
				t.Errorf("calls %v, stored %+v", f.peers.Calls(), s)
			}
		})
	}
}

func TestAFailedTicketCallKeepsTheRunGoing(t *testing.T) {
	f := setUp(t)
	f.declaredDaysAgo(4)
	failed := func(when string) {
		t.Helper()
		f.peers.FailCalls(errors.New("no answer"))
		defer f.peers.FailCalls(nil)
		if got := f.run(false); !reflect.DeepEqual(got.Failed, []Failed{{Slug: slug, Error: "no answer"}}) {
			t.Errorf("%s: %+v", when, got)
		}
	}
	failed("filing")
	f.run(false)
	failed("reading an open ticket")
	f.peers.Hold(Interaction{Path: path})
	failed("reading the ticket of a used toggle")

	for _, call := range []string{"comment", "drop"} {
		f.Peers = failing{f.peers, call}
		if got := f.run(false); len(got.Failed) != 1 || deref(f.stored().RemovalTicket) != "qits-100" {
			t.Errorf("%s: %+v, stored %+v", call, got, f.stored())
		}
	}
}

// failing lets one kind of call fail.
type failing struct {
	*testkit.Peers
	call string
}

func (f failing) Comment(ctx context.Context, ticket, text string) error {
	if f.call == "comment" {
		return errors.New("refused")
	}
	return f.Peers.Comment(ctx, ticket, text)
}

func (f failing) Drop(context.Context, string) error { return errors.New("refused") }

func TestAFailedWriteEndsTheRun(t *testing.T) {
	const refuse = `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''no''; END'`
	for _, tc := range []struct {
		name, trigger string
		used          bool
	}{
		{"the use", "INSERT", true},
		{"a filed ticket", "INSERT", false},
		{"a dropped ticket", "UPDATE OF removal_ticket", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setUp(t)
			f.declaredDaysAgo(4)
			if tc.used {
				f.peers.Hold(Interaction{Path: path})
			}
			if tc.trigger != "INSERT" {
				f.exec("INSERT INTO toggle_usage (slug, removal_ticket) VALUES ($1, 'qits-9')", slug)
			}
			f.exec(refuse)
			f.exec("CREATE TRIGGER refuse BEFORE " + tc.trigger + " ON toggle_usage FOR EACH ROW EXECUTE FUNCTION refuse()")
			if _, err := f.Do(ctx, false); err == nil || errors.As(err, new(ReadFailed)) {
				t.Errorf("got %v", err)
			}
		})
	}
	f := setUp(t)
	f.exec("DROP TABLE toggle_usage")
	if _, err := f.Do(ctx, false); err == nil {
		t.Error("a run with no store passed")
	}
}
