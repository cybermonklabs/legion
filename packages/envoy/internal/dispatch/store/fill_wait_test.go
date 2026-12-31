package store

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func startBlockedFill(t *testing.T, s *Store, what string, fill func(context.Context) error) chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	filled := make(chan error, 1)
	wg.Go(func() { filled <- fill(ctx) })
	if ended := testwait.Until(t, "the fill to wait on "+what, func() (bool, bool) {
		if len(filled) == 1 {
			return true, true
		}
		var waits bool
		if err := s.Pool.QueryRow(ctx, `
			select exists (select from pg_locks l join pg_stat_activity a on a.pid = l.pid
			               where not l.granted and a.datname = current_database())`).Scan(&waits); err != nil {
			t.Fatalf("read whether a backend waits for a lock: %v", err)
		}
		return false, waits
	}); ended {
		t.Fatalf("the fill ended before it waited on %s: %v", what, <-filled)
	}
	return filled
}
