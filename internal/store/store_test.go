package store_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

var ctx = context.Background()

func ptr[T any](v T) *T { return &v }

func open(t *testing.T, toggles ...declared.Toggle) (*store.Store, *db.Pool) {
	t.Helper()
	pool := testkit.OpenDB(t)
	s := store.Open(pool)
	if _, err := s.Reconcile(ctx, toggles); err != nil {
		t.Fatal(err)
	}
	return s, pool
}

func find(t *testing.T, s *store.Store, slug string) store.Stored {
	t.Helper()
	got, err := s.Find(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func always(value bool) func([]rules.Rule) (bool, error) {
	return func([]rules.Rule) (bool, error) { return value, nil }
}

func count(t *testing.T, pool *db.Pool, sql string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReconcile(t *testing.T) {
	s, pool := open(t, declared.Toggle{Slug: "kept", Description: "first words"}, declared.Toggle{Slug: "gone"})
	configured := []rules.Rule{
		{Kind: apigen.RuleKindUser, Value: true, UserSubjects: []string{"tok-agent-a", "user-b"}},
		{Kind: apigen.RuleKindTime, Value: true, AfterInstant: ptr(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))},
		rules.Always(false),
	}
	if err := s.ReplaceRules(ctx, "kept", 0, configured); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Evaluate(ctx, "gone", "chain", always(true)); err != nil {
		t.Fatal(err)
	}

	done, err := s.Reconcile(ctx, []declared.Toggle{
		{Slug: "new", Description: "a new one", Default: true},
		{Slug: "kept", Description: "second words", Default: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (store.Reconciled{Created: []string{"new"}, Kept: []string{"kept"}, Deleted: []string{"gone"}}); !reflect.DeepEqual(done, want) {
		t.Fatalf("reconciled %+v", done)
	}
	kept := find(t, s, "kept")
	kept.Rules[1].AfterInstant = ptr(kept.Rules[1].AfterInstant.UTC())
	if kept.Description != "second words" || !kept.DeclaredDefault || kept.Version != 1 || !reflect.DeepEqual(kept.Rules, configured) {
		t.Errorf("kept %+v", kept)
	}
	made := find(t, s, "new")
	if made.Type != "BOOLEAN" || made.Description != "a new one" || made.Version != 0 || !reflect.DeepEqual(made.Rules, []rules.Rule{rules.Always(true)}) {
		t.Errorf("created %+v", made)
	}
	if _, err := s.Find(ctx, "gone"); !errors.Is(err, store.ErrUnknown) {
		t.Errorf("a removed declaration is still there: %v", err)
	}
	if n := count(t, pool, "SELECT (SELECT count(*) FROM toggle_freeze) + (SELECT count(*) FROM toggle_rule WHERE slug = 'gone')"); n != 0 {
		t.Errorf("%d rows of a deleted toggle are left", n)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].Slug != "kept" || len(list[0].Rules) != 3 || len(list[1].Rules) != 1 {
		t.Errorf("list %+v, %v", list, err)
	}
	if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: "Bad"}}); err == nil {
		t.Error("a bad slug was reconciled")
	}
}

func TestReplicasThatStartAtOnceReconcileOneAfterTheOther(t *testing.T) {
	s, pool := open(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: "one"}, {Slug: "two"}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := count(t, pool, "SELECT count(*) FROM toggle_rule"); n != 2 {
		t.Fatalf("%d rules, want 2", n)
	}
}

func TestAReplaceNeedsTheVersionThatWasRead(t *testing.T) {
	s, _ := open(t, declared.Toggle{Slug: "kept"})
	list := []rules.Rule{rules.Always(true)}
	if err := s.ReplaceRules(ctx, "kept", 1, list); !errors.Is(err, store.ErrStale) {
		t.Errorf("a stale version: %v", err)
	}
	if err := s.ReplaceRules(ctx, "nobody", 0, list); !errors.Is(err, store.ErrUnknown) {
		t.Errorf("an unknown slug: %v", err)
	}
	// The table refuses what the check before it should have: the version does not move either.
	if err := s.ReplaceRules(ctx, "kept", 0, []rules.Rule{{Kind: apigen.RuleKindUser}}); err == nil {
		t.Error("a USER rule with no subjects was stored")
	}
	if got := find(t, s, "kept"); got.Version != 0 || got.Rules[0].Value {
		t.Errorf("a refused replace changed %+v", got)
	}
}

func TestAChainKeepsItsFirstAnswer(t *testing.T) {
	s, _ := open(t, declared.Toggle{Slug: "one", Default: true})
	first, err := s.Evaluate(ctx, "one", "chain", func(list []rules.Rule) (bool, error) {
		return rules.Decide(list, "", time.Now())
	})
	if err != nil || !first {
		t.Fatalf("first = %v, %v", first, err)
	}
	again, err := s.Evaluate(ctx, "one", "chain", func([]rules.Rule) (bool, error) {
		t.Error("a chain with an answer was decided again")
		return false, nil
	})
	if err != nil || !again {
		t.Errorf("again = %v, %v", again, err)
	}
	if other, err := s.Evaluate(ctx, "one", "another", always(false)); err != nil || other {
		t.Errorf("another chain = %v, %v", other, err)
	}
	if _, err := s.Evaluate(ctx, "nobody", "chain", always(true)); !errors.Is(err, store.ErrUnknown) {
		t.Errorf("an undeclared slug: %v", err)
	}
	broken := errors.New("broken")
	if _, err := s.Evaluate(ctx, "one", "third", func([]rules.Rule) (bool, error) { return false, broken }); !errors.Is(err, broken) {
		t.Errorf("a failed decision: %v", err)
	}
}

func TestCallsThatRaceOnOneChainAgree(t *testing.T) {
	s, pool := open(t, declared.Toggle{Slug: "one"})
	// Another call writes its answer while ours decides, and commits only while ours waits for it.
	committed := make(chan error, 1)
	got, err := s.Evaluate(ctx, "one", "chain", func([]rules.Rule) (bool, error) {
		other, err := pool.Begin(ctx)
		if err != nil {
			return false, err
		}
		if _, err := other.Exec(ctx, "INSERT INTO toggle_freeze VALUES ('one', 'chain', true, now())"); err != nil {
			return false, err
		}
		go func() {
			time.Sleep(200 * time.Millisecond)
			committed <- other.Commit(ctx)
		}()
		return false, nil
	})
	if err != nil || !got {
		t.Errorf("answered %v, %v; the answer written first is true", got, err)
	}
	if err := <-committed; err != nil {
		t.Error(err)
	}
}

func TestAToggleDeletedWhileItIsReadIsUndeclared(t *testing.T) {
	s, pool := open(t, declared.Toggle{Slug: "one"})
	_, err := s.Evaluate(ctx, "one", "chain", func([]rules.Rule) (bool, error) {
		_, err := pool.Exec(ctx, "DELETE FROM toggle")
		return true, err
	})
	if !errors.Is(err, store.ErrUnknown) {
		t.Errorf("got %v", err)
	}
}

func TestPurge(t *testing.T) {
	s, pool := open(t, declared.Toggle{Slug: "one"})
	if _, err := pool.Exec(ctx, `INSERT INTO toggle_freeze VALUES
		('one', 'old', true, now() - interval '61 minutes'), ('one', 'young', true, now() - interval '59 minutes')`); err != nil {
		t.Fatal(err)
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.KeepPurging(running, time.Hour, 10*time.Millisecond, slog.New(slog.DiscardHandler))
	}()
	for until := time.Now().Add(10 * time.Second); count(t, pool, "SELECT count(*) FROM toggle_freeze") != 1; {
		if time.Now().After(until) {
			t.Fatal("the old answer is still there")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-ended
	if n := count(t, pool, "SELECT count(*) FROM toggle_freeze WHERE origin_trace_id = 'young'"); n != 1 {
		t.Error("the young answer is gone")
	}
}

func TestAFailedPurgeIsLoggedAndTriedAgain(t *testing.T) {
	s, pool := open(t)
	if _, err := pool.Exec(ctx, "DROP TABLE toggle_freeze"); err != nil {
		t.Fatal(err)
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	var log strings.Builder
	passes := 0
	handler := slog.NewTextHandler(writer(func(p []byte) {
		log.Write(p)
		if passes++; passes == 2 {
			stop()
		}
	}), nil)
	s.KeepPurging(running, time.Hour, time.Millisecond, slog.New(handler))
	if !strings.Contains(log.String(), "could not purge") {
		t.Errorf("logged %q", log.String())
	}
}

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

func TestUsage(t *testing.T) {
	s, _ := open(t, declared.Toggle{Slug: "one"}, declared.Toggle{Slug: "two"})
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	steps := []error{
		s.MarkUsed(ctx, nil, at),
		s.SetRemovalTicket(ctx, "one", ptr("qits-1")),
		s.MarkUsed(ctx, []string{"one", "nobody"}, at),
		s.SetRemovalTicket(ctx, "two", ptr("qits-2")),
		s.SetRemovalTicket(ctx, "two", nil),
		s.SetRemovalTicket(ctx, "nobody", ptr("qits-3")),
	}
	if err := errors.Join(steps...); err != nil {
		t.Fatal(err)
	}
	one, two := find(t, s, "one"), find(t, s, "two")
	if one.LastUsedAt == nil || !one.LastUsedAt.Equal(at) || one.RemovalTicket == nil || *one.RemovalTicket != "qits-1" {
		t.Errorf("one %+v", one)
	}
	if two.LastUsedAt != nil || two.RemovalTicket != nil {
		t.Errorf("two %+v", two)
	}
}

// Every pooled connection dies while the service is in use, as when Postgres restarts.
func TestAReadSurvivesARestartOfPostgres(t *testing.T) {
	s, pool := open(t, declared.Toggle{Slug: "one", Default: true})
	admin, err := pgxpool.New(ctx, pgtest.AdminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := pool.Config().ConnConfig.Database
	sql := func(statement string) {
		t.Helper()
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Error(err)
		}
	}
	for i := range 5 {
		origin := string(rune('a' + i))
		if _, err := s.Evaluate(ctx, "one", origin, always(true)); err != nil {
			t.Fatal(err)
		}
		sql("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '" + name + "'")
		if got, err := s.Evaluate(ctx, "one", origin, always(false)); err != nil || !got {
			t.Fatalf("after its connections died: %v, %v", got, err)
		}
	}
}

func TestAReadWaitsWhilePostgresIsAway(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(pgtest.Database(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	proxy := newProxy(t, cfg)
	pool, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	migrate(t, pool)
	s := store.Open(pool)
	if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: "one", Default: true}}); err != nil {
		t.Fatal(err)
	}

	proxy.away()
	time.AfterFunc(700*time.Millisecond, proxy.back)
	started := time.Now()
	got, err := s.Evaluate(ctx, "one", "chain", always(true))
	if err != nil || !got {
		t.Fatalf("while Postgres was away: %v, %v", got, err)
	}
	if waited := time.Since(started); waited < 600*time.Millisecond || waited > 5*time.Second {
		t.Errorf("waited %s", waited)
	}

	proxy.away()
	impatient, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := s.Evaluate(impatient, "one", "chain", always(true)); err == nil {
		t.Error("answered with no database")
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("a caller that gave up kept the read waiting: %s", waited)
	}
}

func TestErrorsAreAnswered(t *testing.T) {
	for _, broken := range []string{"toggle_rule", "toggle_usage", "toggle_freeze", "toggle"} {
		t.Run(broken, func(t *testing.T) {
			s, pool := open(t, declared.Toggle{Slug: "one"})
			if _, err := pool.Exec(ctx, "ALTER TABLE "+broken+" RENAME TO broken"); err != nil {
				t.Fatal(err)
			}
			_, list := s.List(ctx)
			_, find := s.Find(ctx, "one")
			_, evaluate := s.Evaluate(ctx, "one", "chain", always(true))
			_, reconcile := s.Reconcile(ctx, []declared.Toggle{{Slug: "one"}, {Slug: "two"}})
			replace := s.ReplaceRules(ctx, "one", 0, []rules.Rule{rules.Always(true)})
			fails := map[string]error{"list": list, "find": find, "evaluate": evaluate, "reconcile": reconcile, "replace": replace}
			want := map[string][]string{
				"toggle_rule":   {"list", "find", "evaluate", "reconcile", "replace"},
				"toggle_usage":  {"list", "find"},
				"toggle_freeze": {"evaluate"},
				"toggle":        {"list", "find", "reconcile", "replace"},
			}[broken]
			for name, err := range fails {
				if (err != nil) != slices.Contains(want, name) {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}
