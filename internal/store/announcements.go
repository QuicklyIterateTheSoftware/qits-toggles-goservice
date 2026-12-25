package store

import (
	"context"
	"time"
)

// Change is why a toggle's value can have changed.
type Change string

const (
	Created Change = "CREATED" // newly declared
	Rules   Change = "RULES"   // its rules were replaced
	Time    Change = "TIME"    // a TIME rule's instant came
	Deleted Change = "DELETED" // no longer declared
)

// Announcement is a change that is still to be published. It is written in the transaction of the
// change, and Published deletes it.
type Announcement struct {
	ID        string // the event's id, the same at every try
	Slug      string
	Version   *int64 // that of the rules; nil for Deleted
	Change    Change
	ChangedAt time.Time
}

// OldestAnnouncement is the next one to publish, nil when there is none.
func (s *Store) OldestAnnouncement(ctx context.Context) (*Announcement, error) {
	var rows []OldestAnnouncementRow
	err := retry(ctx, func(ctx context.Context) (err error) {
		rows, err = s.q.OldestAnnouncement(ctx)
		return err
	})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	r := rows[0]
	return &Announcement{ID: r.ID, Slug: r.Slug, Version: r.Version, Change: Change(r.Change), ChangedAt: r.ChangedAt.UTC()}, nil
}

// Published forgets the announcement with that id.
func (s *Store) Published(ctx context.Context, id string) error {
	return retry(ctx, func(ctx context.Context) error { return s.q.DeleteAnnouncement(ctx, id) })
}

// AnnounceMoments announces each toggle with a TIME rule whose instant came since the last call of
// any instance, and says how many those are and when the next instant is, nil for never.
func (s *Store) AnnounceMoments(ctx context.Context) (announced int64, next *time.Time, err error) {
	err = s.inTx(ctx, func(q *Queries) error {
		until, n, err := s.announceMoments(ctx, q)
		if err != nil {
			return err
		}
		moments, err := q.NextMoment(ctx, until)
		if err != nil {
			return err
		}
		announced, next = n, nil
		if len(moments) > 0 {
			next = &moments[0]
		}
		return nil
	})
	return announced, next, err
}

// announceMoments does so in q's transaction, and says up to when all is announced now. It holds the
// lock on the time mark until the transaction ends.
func (s *Store) announceMoments(ctx context.Context, q *Queries) (until time.Time, announced int64, err error) {
	after, err := q.LockTimeMark(ctx)
	if err != nil {
		return after, 0, err
	}
	// Read with the lock held: another instance may just have moved the mark. In Postgres' precision,
	// cut and never rounded up, so that nothing is announced before its instant.
	now := s.Now().Truncate(time.Microsecond)
	if !now.After(after) {
		return after, 0, nil
	}
	announced, err = q.AnnounceMoments(ctx, AnnounceMomentsParams{After: after, Until: now})
	if err != nil {
		return after, 0, err
	}
	return now, announced, q.MoveTimeMark(ctx, now)
}

func (s *Store) announce(ctx context.Context, q *Queries, slug string, version *int64, change Change) error {
	return q.Announce(ctx, AnnounceParams{Slug: slug, Version: version, Change: string(change), ChangedAt: s.Now()})
}
