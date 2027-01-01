//go:build testhooks

package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func (s *laneScene) publishAsAnEarlierHolder(t *testing.T, written []model.Event) {
	t.Helper()
	window := s.client.WindowUntil(nil)
	for _, event := range written {
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range subjects {
			item.Topic = subject
			if err := testwait.Receive(t, "the earlier holder's stored, unmarked send", window.PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func (s *laneScene) stopWithItsBatchUnanswered(t *testing.T) []model.Event {
	t.Helper()
	held := s.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
	defer held.Drop()
	written := s.append(t, 20, 0, 0, 0)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	run := s.scanUntil(ctx)
	testwait.Receive(t, "the lane's 40 sends stored with the commit's answer withheld", held.Held())
	stop()
	testwait.Receive(t, "the stopped holder's scan to return", run.done)
	s.assertStored(t, written, "")
	s.requireUnmarked(t, written[len(written)-1:])
	return written
}

func TestEveryEventCommittedBeforeATakeGoesAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		next func(t *testing.T, scene *laneScene) (*Outbox, []model.Event)
	}{
		{"a holder that died with its batch unmarked", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.stopWithItsBatchUnanswered(t)
			lapseHold(t, scene.database, scene.outbox.instance)
			return New(scene.outbox.deps), written
		}},
		{"a holder that released its hold", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.append(t, 20, 0, 0, 0)
			scene.publishAsAnEarlierHolder(t, written)
			if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
				t.Fatal(err)
			}
			return New(scene.outbox.deps), written
		}},
		{"the same process, whose row still names it", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.append(t, 20, 0, 0, 0)
			scene.publishAsAnEarlierHolder(t, written)
			return scene.outbox, written
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			next, written := row.next(t, scene)
			before := scene.mark()
			atRest := restReading(t, next)
			stop := runOn(t, next)
			defer stop()
			scene.waitForMarks(t, written)
			scene.requireSentAlone(t, before, written)
			scene.assertStored(t, written, "")
			atRest("the next holder resting once the earlier holder's events are marked")
			fresh := scene.append(t, 5, 20, 0, 0)
			scene.waitForMarks(t, fresh)
			scene.requireOneCoveredBatch(t, before.calls, fresh)
			scene.assertStored(t, append(written, fresh...), "")
		})
	}
}

func TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	lapseHold(t, scene.database, scene.outbox.instance)
	var written []model.Event
	for take := range 2 {
		other := New(scene.outbox.deps)
		otherHold := takeHold(t, other)
		lane := scene.append(t, 5, len(written), 0, 0)
		scene.publishAsAnEarlierHolder(t, lane[:1])
		if err := otherHold.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		scene.requireUnmarked(t, lane)
		before := scene.mark()
		hold := takeHold(t, scene.outbox)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ended := make(chan holdEnd, 1)
		go func() { ended <- scene.outbox.publish(ctx, hold) }()
		scene.waitForMarks(t, lane)
		stop()
		if end := testwait.Receive(t, "the process giving the hold up", ended); end != stopping {
			t.Fatalf("take %d ended %q, want %q", take+1, end, stopping)
		}
		scene.requireSentAlone(t, before, lane)
		written = append(written, lane...)
		scene.assertStored(t, written, "")
	}
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestATakeThatWaitedCountsWhatItsHolderSentMeanwhile(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	ending, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer ending.Rollback(context.Background())
	var holderPID uint32
	if err := ending.QueryRow(t.Context(), `
		update duty_holds set expires_at = now() - interval '1 second' where name = $1 returning pg_backend_pid()
	`, publisherHold).Scan(&holderPID); err != nil {
		t.Fatalf("lapse the earlier holder's row, uncommitted: %v", err)
	}
	next := New(scene.outbox.deps)
	taken := make(chan *duty.Hold, 1)
	go func() {
		hold, _ := next.tryHold(t.Context())
		taken <- hold
	}()
	waitFor(t, "the take waiting on the hold's row", func() bool {
		var waiting bool
		if err := scene.database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, holderPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	written := scene.append(t, 20, 0, 0, 0)
	scene.publishAsAnEarlierHolder(t, written)
	scene.requireUnmarked(t, written)
	if err := ending.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	hold := testwait.Receive(t, "the take that waited", taken)
	if hold == nil {
		t.Fatal("the take that waited did not take the lapsed hold")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	before := scene.mark()
	ended := make(chan holdEnd, 1)
	go func() { ended <- next.publish(ctx, hold) }()
	scene.waitForMarks(t, written)
	stop()
	testwait.Receive(t, "the turn to end", ended)
	scene.requireSentAlone(t, before, written)
	scene.assertStored(t, written, "")
}

func TestATakeThatCannotReadThePriorSendsSendsNothing(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	written := scene.append(t, 20, 0, 0, 0)
	scene.publishAsAnEarlierHolder(t, written[:10])
	lapseHold(t, scene.database, scene.outbox.instance)
	failing := &failingRead{fragment: "max(id)", failed: make(chan struct{})}
	deps := scene.outbox.deps
	deps.Store = tracedStore(t, deps.Store, failing)
	next := New(deps)
	fake := clocktest.New(time.Time{})
	next.clock = fake
	stop := runOn(t, next)
	defer stop()
	testwait.Receive(t, "the read after the take failing", failing.failed)
	if !failing.bounded {
		t.Fatal("the read after the take has no time limit, so a connection that never answers keeps the hold and sends nothing")
	}
	retryAt := fake.Now().Add(holdRetry)
	fake.AwaitArmedAt(t, "the wait before the next take", retryAt)
	waitFor(t, "the turn's hold released", func() bool {
		var holds int
		if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from duty_holds where name = $1`, publisherHold).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds == 0
	})
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 0 || next.claims.Load() != 0 {
		t.Fatalf("the turn whose read failed sent %d batches and %d single publishes in %d scans, want none", len(calls), len(singles), next.claims.Load())
	}
	fake.Set(retryAt)
	scene.waitForMarks(t, written)
	scene.requireSentAlone(t, laneMark{}, written)
	scene.assertStored(t, written, "")
}
