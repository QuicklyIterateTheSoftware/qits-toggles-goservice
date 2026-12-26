package announce_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"

	"qits.wohlben.eu/qits-toggles-goservice/internal/announce"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

var (
	ctx   = context.Background()
	quiet = slog.New(slog.DiscardHandler)
)

// ---------------------------------------------------------------- over the real store and bus

func TestWhatIsPublished(t *testing.T) {
	env := testkit.Start(t)
	env.Exec(t, "DELETE FROM toggle_announcement")
	at := time.Date(2026, 12, 25, 12, 0, 0, 120_000_000, time.UTC)
	env.Store.Now = func() time.Time { return at }
	if err := env.Store.ReplaceRules(ctx, "toggles-smoke", 0, []rules.Rule{rules.Always(true)}); err != nil {
		t.Fatal(err)
	}
	row, err := env.Store.OldestAnnouncement(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Store.Reconcile(ctx, declared.Toggles[1:]); err != nil {
		t.Fatal(err)
	}
	sent := env.Published(t)
	if len(sent) != 2 {
		t.Fatalf("sent %+v", sent)
	}
	rulesSent := sent[0]
	if rulesSent.ID != row.ID || rulesSent.Name != "ToggleChanged" || !rulesSent.OccurredAt.Equal(at) || rulesSent.Publisher != "qits-toggles-goservice" {
		t.Errorf("sent %+v, announced as %s", rulesSent, row.ID)
	}
	for i, want := range []string{
		`{"change":"RULES","changedAt":"2026-12-25T12:00:00.12Z","slug":"toggles-smoke","version":1}`,
		`{"change":"DELETED","changedAt":"2026-12-25T12:00:00.12Z","slug":"toggles-smoke"}`,
	} {
		if sent[i].Payload != want {
			t.Errorf("payload %s, want %s", sent[i].Payload, want)
		}
	}
	if again := env.Published(t); len(again) != 0 {
		t.Errorf("published again: %+v", again)
	}
}

// forgetful stops between the publish and the delete, once.
type forgetful struct {
	*store.Store
	crashed bool
}

func (f *forgetful) Published(ctx context.Context, id string) error {
	if !f.crashed {
		f.crashed = true
		return errors.New("crashed")
	}
	return f.Store.Published(ctx, id)
}

func TestACrashRepeatsTheSameEventAndLosesNone(t *testing.T) {
	env := testkit.Start(t)
	env.Published(t)
	bus := env.Events.Bus(t, env.Pool)
	if err := env.Store.ReplaceRules(ctx, "toggles-smoke", 0, []rules.Rule{rules.Always(true)}); err != nil {
		t.Fatal(err)
	}
	// Crashed after the commit: the next start finds the row. It crashes too, after its publish.
	if err := announce.New(&forgetful{Store: env.Store}, bus.Publish, quiet).PublishAll(ctx); err == nil {
		t.Fatal("no crash")
	}
	if err := announce.New(store.Open(env.Pool), bus.Publish, quiet).PublishAll(ctx); err != nil {
		t.Fatal(err)
	}
	// qits-events takes a repeated id as the same event only when all of it is the same.
	if sent := env.Events.Take(); len(sent) != 2 || sent[0] != sent[1] {
		t.Errorf("sent %+v", sent)
	}
}

func TestAFailedPublishKeepsTheRowsAndTheirOrder(t *testing.T) {
	env := testkit.Start(t)
	env.Published(t)
	for version := range int64(3) {
		if err := env.Store.ReplaceRules(ctx, "toggles-smoke", version, []rules.Rule{rules.Always(true)}); err != nil {
			t.Fatal(err)
		}
	}
	env.Events.Answer(http.StatusForbidden)
	for range 2 {
		if err := env.Announcer.PublishAll(ctx); err == nil {
			t.Fatal("a refused publish is no error")
		}
	}
	env.Events.Answer(http.StatusCreated)
	var got []string
	for _, s := range env.Published(t) {
		got = append(got, s.Payload[len(s.Payload)-len(`"version":1}`):])
	}
	if want := []string{`"version":1}`, `"version":2}`, `"version":3}`}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------- the loops, in a fake time

// memory is a store in memory, and the qits-events behind it.
type memory struct {
	mu       sync.Mutex
	rows     []store.Announcement
	instants []time.Time // of the TIME rules
	until    time.Time
	reads    int // of the TIME rules

	failPublish, failRead bool
	began                 time.Time
	tries, sent           []string // "<since began> <id>"
}

func (m *memory) locked(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

func (m *memory) OldestAnnouncement(context.Context) (next *store.Announcement, _ error) {
	m.locked(func() {
		if len(m.rows) > 0 {
			next = new(m.rows[0])
		}
	})
	return next, nil
}

func (m *memory) Published(_ context.Context, id string) error {
	m.locked(func() {
		m.rows = slices.DeleteFunc(m.rows, func(a store.Announcement) bool { return a.ID == id })
	})
	return nil
}

func (m *memory) AnnounceMoments(context.Context) (n int64, next *time.Time, err error) {
	m.locked(func() {
		if m.reads++; m.failRead {
			err = errors.New("away")
			return
		}
		now := time.Now()
		for _, i := range m.instants {
			switch {
			case i.After(now):
				if next == nil || i.Before(*next) {
					next = &i
				}
			case i.After(m.until):
				n++
				m.rows = append(m.rows, store.Announcement{ID: "moment", Change: store.Time})
			}
		}
		m.until = now
	})
	return n, next, err
}

func (m *memory) publish(_ context.Context, e eventstream.Event) (_ string, err error) {
	m.locked(func() {
		what := fmt.Sprint(time.Since(m.began), " ", e.ID)
		if m.tries = append(m.tries, what); m.failPublish {
			err = errors.New("no answer")
			return
		}
		m.sent = append(m.sent, what)
	})
	return e.ID, err
}

func (m *memory) add(ids ...string) {
	m.locked(func() {
		for _, id := range ids {
			m.rows = append(m.rows, store.Announcement{ID: id})
		}
	})
}

// running runs an announcer on m in a bubble of fake time. stop ends it and waits for its end.
func running(t *testing.T, prepare func(m *memory), test func(t *testing.T, m *memory, a *announce.Announcer, stop func())) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		m := &memory{began: time.Now(), until: time.Now()}
		prepare(m)
		a := announce.New(m, m.publish, quiet)
		work, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			a.Run(work)
		}()
		stop := func() {
			cancel()
			<-ended
		}
		defer stop()
		synctest.Wait()
		test(t, m, a, stop)
	})
}

// pass lets the time pass and what is due then happen.
func pass(d time.Duration) {
	time.Sleep(d) // fake
	synctest.Wait()
}

func (m *memory) want(t *testing.T, want ...string) {
	t.Helper()
	m.locked(func() {
		if !slices.Equal(m.sent, want) {
			t.Errorf("sent %q, want %q", m.sent, want)
		}
	})
}

func TestTheStartPublishesWhatIsLeftAndAChangeWhatIsNew(t *testing.T) {
	running(t, func(m *memory) { m.add("a", "b") }, func(t *testing.T, m *memory, a *announce.Announcer, _ func()) {
		m.want(t, "0s a", "0s b")
		pass(time.Second)
		m.add("c")
		a.Changed()
		synctest.Wait()
		m.want(t, "0s a", "0s b", "1s c")
	})
}

func TestAFailedPublishIsTriedAgainAfterLongerPauses(t *testing.T) {
	running(t, func(m *memory) { m.add("a", "b"); m.failPublish = true }, func(t *testing.T, m *memory, a *announce.Announcer, _ func()) {
		pass(20 * time.Minute)
		m.locked(func() {
			// 5 s, doubled up to 5 min; b waits for a.
			want := []string{"0s a", "5s a", "15s a", "35s a", "1m15s a", "2m35s a", "5m15s a", "10m15s a", "15m15s a"}
			if !slices.Equal(m.tries, want) {
				t.Errorf("tried %q, want %q", m.tries, want)
			}
			m.failPublish = false
		})
		a.Changed() // does not cut the pause short
		pass(time.Minute)
		m.want(t, "20m15s a", "20m15s b")

		// After a success the pauses are short again.
		m.locked(func() { m.failPublish, m.tries = true, nil })
		m.add("c")
		a.Changed()
		pass(6 * time.Second)
		m.locked(func() {
			if want := []string{"21m0s c", "21m5s c"}; !slices.Equal(m.tries, want) {
				t.Errorf("tried %q, want %q", m.tries, want)
			}
		})
	})
}

func TestAMomentIsPublishedWhenItComes(t *testing.T) {
	running(t, func(m *memory) {
		m.instants = []time.Time{m.began.Add(26 * time.Hour), m.began.Add(time.Hour)}
	}, func(t *testing.T, m *memory, _ *announce.Announcer, _ func()) {
		pass(time.Hour - time.Nanosecond)
		m.want(t)
		pass(time.Nanosecond)
		m.want(t, "1h0m0s moment")
		pass(100 * time.Hour)
		m.want(t, "1h0m0s moment", "26h0m0s moment")
	})
}

func TestAMomentThatPassedWhileDownIsPublishedAtTheStart(t *testing.T) {
	running(t, func(m *memory) {
		m.until, m.instants = m.began.Add(-time.Hour), []time.Time{m.began.Add(-time.Minute)}
	}, func(t *testing.T, m *memory, _ *announce.Announcer, _ func()) {
		m.want(t, "0s moment")
	})
}

func TestARuleChangedWhileTheTimerSleepsCounts(t *testing.T) {
	for name, tc := range map[string]struct {
		moment time.Duration
		want   string
	}{"earlier": {30 * time.Minute, "30m0s moment"}, "later": {2 * time.Hour, "2h0m0s moment"}} {
		t.Run(name, func(t *testing.T) {
			running(t, func(m *memory) { m.instants = []time.Time{m.began.Add(time.Hour)} }, func(t *testing.T, m *memory, a *announce.Announcer, _ func()) {
				pass(10 * time.Minute)
				m.locked(func() { m.instants = []time.Time{m.began.Add(tc.moment)} })
				a.Changed()
				pass(10 * time.Hour)
				m.want(t, tc.want)
			})
		})
	}
}

// While a new instance starts, the old one may write a rule and stop before it published that. The
// new one is not told, and reads once more after two minutes. Without a rule it never reads again.
func TestTheStartReadsOnceMoreAndThenOnlyWhenThereIsAReason(t *testing.T) {
	running(t, func(*memory) {}, func(t *testing.T, m *memory, _ *announce.Announcer, _ func()) {
		pass(time.Minute)
		m.add("left behind")
		m.locked(func() { m.instants = []time.Time{m.began.Add(time.Hour)} })
		pass(1000 * time.Hour)
		m.want(t, "2m0s left behind", "1h0m0s moment")
		m.locked(func() {
			if m.reads != 3 { // the start, two minutes later, the moment
				t.Errorf("%d reads", m.reads)
			}
		})
	})
}

func TestAFailedReadOfTheRulesIsTriedAgain(t *testing.T) {
	running(t, func(m *memory) {
		m.failRead, m.instants = true, []time.Time{m.began.Add(time.Second)}
	}, func(t *testing.T, m *memory, _ *announce.Announcer, _ func()) {
		pass(6 * time.Second)
		m.locked(func() { m.failRead = false })
		pass(time.Hour)
		m.want(t, "15s moment")
	})
}

func TestAStopPublishesWhatIsLeft(t *testing.T) {
	running(t, func(*memory) {}, func(t *testing.T, m *memory, _ *announce.Announcer, stop func()) {
		m.add("late")
		stop()
		m.want(t, "0s late")
	})
	running(t, func(m *memory) { m.add("a"); m.failPublish = true }, func(t *testing.T, m *memory, _ *announce.Announcer, stop func()) {
		stop() // in the middle of a pause
		m.locked(func() {
			if len(m.rows) != 1 || len(m.tries) != 2 {
				t.Errorf("left %v, tried %q", m.rows, m.tries)
			}
		})
	})
}
