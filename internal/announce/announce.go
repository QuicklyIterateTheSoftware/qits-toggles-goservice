// Package announce publishes the event ToggleChanged for each change that can move a toggle's value:
// it was declared, its rules were replaced, a TIME rule's instant came, or it is no longer declared.
//
// The store writes an announcement in the transaction of the change. Here each is published under
// its own id and then deleted, so a crash in between repeats the same event and loses none.
package announce

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"

	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

// Event is the name of the event.
const Event = "ToggleChanged"

// Keep is how long qits-events keeps it. The publisher decides: the events consumers rebuild their
// state from are for good, and every other one is kept at least 8 days, as waits read 7 days back
// (qits-5391). No consumer rebuilds from this one.
var Keep = eventstream.KeepDays(30)

// ToggleChanged is its payload. It names no value: that depends on who asks. A reader asks for it,
// in a call chain of its own, since a chain keeps the first answer it got.
type ToggleChanged struct {
	Slug string `json:"slug"`
	// Version is that of the rules. A deleted toggle has none, and the member is absent.
	Version *int64       `json:"version,omitempty"`
	Change  store.Change `json:"change"`
	// ChangedAt is when the value could change; for TIME, the rule's instant.
	ChangedAt time.Time `json:"changedAt"`
}

const (
	firstPause = 5 * time.Second
	lastPause  = 5 * time.Minute
	// readAgainAfter: while a new instance starts, the old one still answers and may write rules or
	// leave an announcement behind that nobody here is told of.
	readAgainAfter = 2 * time.Minute
	// lastPass bounds the pass a stopping service makes.
	lastPass = 5 * time.Second
)

// Store is what the announcer needs of internal/store.
type Store interface {
	OldestAnnouncement(ctx context.Context) (*store.Announcement, error)
	Published(ctx context.Context, id string) error
	AnnounceMoments(ctx context.Context) (announced int64, next *time.Time, err error)
}

// Announcer publishes what the store announces, and has it announce the instants of TIME rules.
type Announcer struct {
	store   Store
	publish func(context.Context, eventstream.Event) (string, error)
	log     *slog.Logger

	// Each holds one signal: there may be something new to publish, or another next instant.
	unpublished, moved chan struct{}
}

// New returns an announcer that hands its events to publish, a Bus's Publish.
func New(s Store, publish func(context.Context, eventstream.Event) (string, error), log *slog.Logger) *Announcer {
	return &Announcer{store: s, publish: publish, log: log, unpublished: make(chan struct{}, 1), moved: make(chan struct{}, 1)}
}

// Changed says that rules may have changed.
func (a *Announcer) Changed() {
	signal(a.unpublished)
	signal(a.moved)
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default: // one is waiting already
	}
}

// Run works until ctx ends, and then publishes once more what is left, within a few seconds. What
// it cannot publish stays in the store for the next start.
func (a *Announcer) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { a.watchMoments(ctx) })
	wg.Go(func() { a.keepPublishing(ctx) })
	wg.Wait()
	last, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastPass)
	defer cancel()
	if err := a.PublishAll(last); err != nil {
		a.log.Warn("could not publish every toggle change before the stop; the next start does", "error", err)
	}
}

// PublishAll publishes every announcement, oldest first. It stops at the first that fails, so that
// a toggle's events keep their order.
func (a *Announcer) PublishAll(ctx context.Context) error {
	for ctx.Err() == nil {
		next, err := a.store.OldestAnnouncement(ctx)
		if err != nil || next == nil {
			return err
		}
		_, err = a.publish(ctx, eventstream.Event{
			ID: next.ID, Name: Event, OccurredAt: next.ChangedAt, Keep: Keep,
			Payload: ToggleChanged{Slug: next.Slug, Version: next.Version, Change: next.Change, ChangedAt: next.ChangedAt},
		})
		if err != nil {
			return err
		}
		// Published is published, also when the service stops just now.
		forget, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastPass)
		err = a.store.Published(forget, next.ID)
		cancel()
		if err != nil {
			return err
		}
		a.log.Info("toggle change published", "toggle", next.Slug, "change", next.Change, "event", next.ID)
	}
	return ctx.Err()
}

func (a *Announcer) keepPublishing(ctx context.Context) {
	var pause time.Duration
	for {
		if err := a.PublishAll(ctx); err != nil && ctx.Err() == nil {
			pause = longer(pause)
			a.log.Warn("could not publish a toggle change; it is tried again", "in", pause, "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			continue
		}
		pause = 0
		select {
		case <-ctx.Done():
			return
		case <-a.unpublished:
		}
	}
}

// watchMoments has the store announce the instants of TIME rules: at the start those that came
// while no instance ran, then each when it comes. With none ahead it waits without a timer.
func (a *Announcer) watchMoments(ctx context.Context) {
	again := time.After(readAgainAfter)
	var pause time.Duration
	for {
		var due <-chan time.Time
		announced, next, err := a.store.AnnounceMoments(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			pause = longer(pause)
			a.log.Warn("could not read the TIME rules; it is tried again", "in", pause, "error", err)
			due = time.After(pause)
		default:
			pause = 0
			if next != nil {
				due = time.After(time.Until(*next))
			}
		}
		if announced > 0 {
			signal(a.unpublished)
		}
		select {
		case <-ctx.Done():
			return
		case <-due:
		case <-a.moved:
		case <-again:
			signal(a.unpublished)
		}
	}
}

// longer is the pause after one more failure.
func longer(pause time.Duration) time.Duration {
	if pause == 0 {
		return firstPause
	}
	return min(2*pause, lastPause)
}
