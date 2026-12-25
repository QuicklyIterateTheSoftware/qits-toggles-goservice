package store_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// at opens a store whose clock stands at noon, with its time mark there and nothing announced. The
// function sets the clock.
func at(t *testing.T, toggles ...declared.Toggle) (*store.Store, *db.Pool, func(time.Time)) {
	t.Helper()
	s, pool := open(t, toggles...)
	var clock atomic.Pointer[time.Time]
	set := func(now time.Time) { clock.Store(&now) }
	set(noon)
	s.Now = func() time.Time { return *clock.Load() }
	run(t, pool, "DELETE FROM toggle_announcement")
	run(t, pool, "UPDATE toggle_time_mark SET announced_until = $1", noon)
	return s, pool, set
}

func run(t *testing.T, pool *db.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func trueFrom(instants ...time.Time) []rules.Rule {
	var list []rules.Rule
	for _, i := range instants {
		list = append(list, rules.Rule{Kind: apigen.RuleKindTime, Value: true, AfterInstant: &i})
	}
	return append(list, rules.Always(false))
}

// announced takes every announcement, as "slug version change changedAt".
func announced(t *testing.T, s *store.Store) string {
	t.Helper()
	var out []string
	for {
		a, err := s.OldestAnnouncement(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if a == nil {
			return strings.Join(out, ", ")
		}
		version := "-"
		if a.Version != nil {
			version = fmt.Sprint(*a.Version)
		}
		out = append(out, fmt.Sprintf("%s %s %s %s", a.Slug, version, a.Change, a.ChangedAt.Format("15:04:05.999999")))
		if err := s.Published(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func moments(t *testing.T, s *store.Store) (int64, *time.Time) {
	t.Helper()
	n, next, err := s.AnnounceMoments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n, next
}

func TestEachChangeIsAnnounced(t *testing.T) {
	s, _, set := at(t, declared.Toggle{Slug: "gone"}, declared.Toggle{Slug: "kept"})
	if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: "kept", Description: "other words"}, {Slug: "new"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := announced(t, s), "new 0 CREATED 12:00:00, gone - DELETED 12:00:00"; got != want {
		t.Errorf("a reconcile announced %q, want %q", got, want)
	}
	if err := s.ReplaceRules(ctx, "kept", 0, trueFrom(noon.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	set(noon.Add(2 * time.Hour))
	moments(t, s)
	if got, want := announced(t, s), "kept 1 RULES 12:00:00, kept 1 TIME 13:00:00"; got != want {
		t.Errorf("announced %q, want %q", got, want)
	}
	if err := s.ReplaceRules(ctx, "kept", 0, trueFrom()); !errors.Is(err, store.ErrStale) {
		t.Errorf("a stale version: %v", err)
	}
	if err := s.ReplaceRules(ctx, "nobody", 0, trueFrom()); !errors.Is(err, store.ErrUnknown) {
		t.Errorf("an unknown slug: %v", err)
	}
	if got := announced(t, s); got != "" {
		t.Errorf("a refused change announced %q", got)
	}
}

func TestNoChangeWithoutItsAnnouncement(t *testing.T) {
	s, pool, _ := at(t, declared.Toggle{Slug: "kept"})
	run(t, pool, "ALTER TABLE toggle_announcement RENAME TO broken")
	if err := s.ReplaceRules(ctx, "kept", 0, trueFrom()); err == nil {
		t.Error("the rules were replaced")
	}
	if _, err := s.Reconcile(ctx, []declared.Toggle{{Slug: "new"}}); err == nil {
		t.Error("the toggles were reconciled")
	}
	if got := find(t, s, "kept"); got.Version != 0 {
		t.Errorf("kept is at version %d", got.Version)
	}
	if _, err := s.Find(ctx, "new"); !errors.Is(err, store.ErrUnknown) {
		t.Errorf("new: %v", err)
	}
}

func TestTheStoreTellsOfEveryTryToReplace(t *testing.T) {
	s, _, _ := at(t, declared.Toggle{Slug: "kept"})
	told := 0
	s.OnChange = func() { told++ }
	_ = s.ReplaceRules(ctx, "kept", 0, trueFrom())
	_ = s.ReplaceRules(ctx, "kept", 0, trueFrom()) // stale; it may as well be a commit whose answer was lost
	if told != 2 {
		t.Errorf("told %d times, want 2", told)
	}
}

func TestAMomentIsAnnouncedOnceAndNeverEarly(t *testing.T) {
	s, _, set := at(t, declared.Toggle{Slug: "one"}, declared.Toggle{Slug: "two"})
	first, last := noon.Add(time.Minute), noon.Add(time.Hour)
	if err := s.ReplaceRules(ctx, "one", 0, trueFrom(last, first)); err != nil {
		t.Fatal(err)
	}
	announced(t, s)
	for _, step := range []struct {
		now  time.Time
		want string
		next *time.Time
	}{
		{noon, "", &first},
		{first.Add(-time.Nanosecond), "", &first},
		{first, "one 1 TIME 12:01:00", &last},
		{first.Add(time.Second), "", &last},
		{first.Add(-time.Second), "", &last}, // the clock of another instance is behind
		{last.Add(time.Millisecond), "one 1 TIME 13:00:00", nil},
		{last.Add(time.Hour), "", nil},
	} {
		set(step.now)
		_, next := moments(t, s)
		if got := announced(t, s); got != step.want {
			t.Errorf("at %s: announced %q, want %q", step.now, got, step.want)
		}
		if (next == nil) != (step.next == nil) || next != nil && !next.Equal(*step.next) {
			t.Errorf("at %s: the next is %v, want %v", step.now, next, step.next)
		}
	}
}

func TestMomentsThatPassedWhileDownAreOneAnnouncementPerToggle(t *testing.T) {
	s, _, set := at(t, declared.Toggle{Slug: "one"}, declared.Toggle{Slug: "two"})
	if err := errors.Join(
		s.ReplaceRules(ctx, "one", 0, trueFrom(noon.Add(3*time.Minute), noon.Add(time.Minute))),
		s.ReplaceRules(ctx, "two", 0, trueFrom(noon.Add(2*time.Minute))),
	); err != nil {
		t.Fatal(err)
	}
	announced(t, s)
	set(noon.Add(time.Hour))
	if n, next := moments(t, s); n != 2 || next != nil {
		t.Errorf("%d announced, the next is %v", n, next)
	}
	if got, want := announced(t, s), "two 1 TIME 12:02:00, one 1 TIME 12:03:00"; got != want {
		t.Errorf("announced %q, want %q", got, want)
	}
}

func TestInstancesThatAnnounceAtOnceAnnounceAMomentOnce(t *testing.T) {
	s, pool, set := at(t, declared.Toggle{Slug: "one"})
	if err := s.ReplaceRules(ctx, "one", 0, trueFrom(noon.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	announced(t, s)
	set(noon.Add(time.Minute))
	var all atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		other := store.Open(pool)
		other.Now = s.Now
		wg.Go(func() {
			n, _, err := other.AnnounceMoments(ctx)
			if err != nil {
				t.Error(err)
			}
			all.Add(n)
		})
	}
	wg.Wait()
	if got := announced(t, s); all.Load() != 1 || got != "one 1 TIME 12:01:00" {
		t.Errorf("%d announced: %q", all.Load(), got)
	}
}

// A replace announces what came with the old rules, and an instant in the past of the new ones is
// no moment.
func TestAReplaceAroundAMoment(t *testing.T) {
	s, _, set := at(t, declared.Toggle{Slug: "one"}, declared.Toggle{Slug: "two"})
	if err := s.ReplaceRules(ctx, "one", 0, trueFrom(noon.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	announced(t, s)
	set(noon.Add(time.Hour))
	if err := s.ReplaceRules(ctx, "two", 0, trueFrom(noon.Add(2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	moments(t, s)
	if got, want := announced(t, s), "one 1 TIME 12:01:00, two 1 RULES 13:00:00"; got != want {
		t.Errorf("announced %q, want %q", got, want)
	}
}

func TestAnnouncementsNeedTheirTables(t *testing.T) {
	for _, broken := range []string{"toggle_time_mark", "toggle_announcement", "toggle_rule"} {
		s, pool, set := at(t, declared.Toggle{Slug: "one"})
		set(noon.Add(time.Minute))
		run(t, pool, "ALTER TABLE "+broken+" RENAME TO broken")
		if _, _, err := s.AnnounceMoments(ctx); err == nil {
			t.Errorf("no %s, and no error", broken)
		}
		if _, err := s.OldestAnnouncement(ctx); (err != nil) != (broken == "toggle_announcement") {
			t.Errorf("no %s: %v", broken, err)
		}
	}
}
