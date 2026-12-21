package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A test hook holds one process's re-check: held, at the row's own 100 ms window, the process runs
// no pass, counts each tick it lets go by, and closes no socket, though creation is held by the roll
// since its page was admitted while it was allowed; released, its next pass is counted and closes
// that page.
func TestAHeldRecheckRunsNoPassUntilReleased(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, pageCheckSeed, nil)
	s.schemaRecheckWindow = 100 * time.Millisecond
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	held, err := s.HoldSchemaRecheck()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.RunSchemaAdmission(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	registerTheRoll(t, s.store)
	testwait.Until(t, "the held re-check to let three ticks go by", func() (int64, bool) {
		counts, err := s.SchemaRechecks()
		return counts.Skipped, err == nil && counts.Skipped >= held.Skipped+3
	})
	if counts, _ := s.SchemaRechecks(); counts.Passes != held.Passes || counts.Closed != 0 {
		t.Fatalf("the held re-check counted %d passes and %d closed sockets, want %d and none", counts.Passes, counts.Closed, held.Passes)
	}
	requireAdmitted(t, p, true)
	released, err := s.ReleaseSchemaRecheck()
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a pass of the released re-check", func() (int64, bool) {
		counts, err := s.SchemaRechecks()
		return counts.Passes, err == nil && counts.Passes > released.Passes
	})
	readToTheEndWithin(t, p, "the released re-check's pass")
	if counts, _ := s.SchemaRechecks(); counts.Closed != 1 {
		t.Fatalf("the released re-check closed %d sockets, want the page's", counts.Closed)
	}
}
