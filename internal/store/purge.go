package store

import (
	"context"
	"log/slog"
	"time"
)

// KeepPurging deletes frozen answers older than ttl, once per interval, until ctx ends. Every
// replica may run it at once.
func (s *Store) KeepPurging(ctx context.Context, ttl, interval time.Duration, log *slog.Logger) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if _, err := s.PurgeFreezes(ctx, time.Now().Add(-ttl)); err != nil && ctx.Err() == nil {
			log.Warn("could not purge the frozen answers; the next pass tries again", "error", err)
		}
	}
}
