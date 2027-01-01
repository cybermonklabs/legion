//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startWindowCard(t *testing.T, h http.Handler, login, words string) apitest.AskedRun {
	t.Helper()
	asked := apitest.DispatchRequest(t, h, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": words}, login)
	return apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "start short card", asked, http.StatusCreated))
}

func requireWindowFrame(t *testing.T, rig testserver.GoingRoutesRig, id, expected string) {
	t.Helper()
	frames := strings.Join(rig.AwaitTerminal(t, id), "\n")
	if !strings.Contains(frames, expected) {
		t.Fatalf("card frames = %q, want %q", frames, expected)
	}
}

func TestShortCardAcceptsAnAnswerAfterThirtyOneSeconds(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Clock: clock})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "When did the ferry leave?")
	call := testwait.Receive(t, "the card's model call", model.Entered)
	defer close(call.Reply)
	clock.Advance(run.CreatedAt.Add(31 * time.Second).Sub(clock.Now()))
	if err := call.Ctx.Err(); err != nil {
		t.Fatalf("card stopped before the model answered at 31 seconds: %v", err)
	}
	if got := run.EndsAt.Sub(run.CreatedAt); got != apiMoveGoing.GoingRunLeaseForTest {
		t.Errorf("the card's recorded lease = %v, want %v, which its server renews while it works", got, apiMoveGoing.GoingRunLeaseForTest)
	}
	call.Reply <- struct{}{}
	requireWindowFrame(t, rig, run.ID, "The ferry left.")
}

func TestAShortCardHasNoTimeLimit(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Clock: clock})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "What is the slow model doing?")
	call := testwait.Receive(t, "the held model call", model.Entered)
	defer close(call.Reply)
	if deadline, bounded := call.Ctx.Deadline(); bounded {
		t.Fatalf("the card's answer works under the deadline %v, %v after it was asked; want no time limit on it",
			deadline, deadline.Sub(run.CreatedAt))
	}
	clock.Advance(2 * time.Hour)
	if err := call.Ctx.Err(); err != nil {
		t.Fatalf("the card's answer stopped within %v of its ask: %v; want no time limit on it", 2*time.Hour, err)
	}
	call.Reply <- struct{}{}
	requireWindowFrame(t, rig, run.ID, "The ferry left.")
}

// TestAShortCardKeepsItsLeaseWhileItWorks holds a card at its model for three and a half terms of
// its lease, once waiting and once holding a connection of the pool on the card's context, and
// reads its lease live and its frames free of a lapse.
func TestAShortCardKeepsItsLeaseWhileItWorks(t *testing.T) {
	t.Parallel()
	for name, holds := range map[string]bool{"waiting on its model": false, "holding a connection of the pool": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const lease = time.Second
			model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1)}
			h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, GoingRunLease: lease})
			if holds {
				model.Holding = db.Pool
			}
			rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
			run := startWindowCard(t, h, "alice", "When did the late ferry leave?")
			call := testwait.Receive(t, "the card's model call", model.Entered)
			defer close(call.Reply)
			if got := run.EndsAt.Sub(run.CreatedAt); got != lease {
				t.Fatalf("the card's recorded lease = %v, want %v", got, lease)
			}
			held := time.Now().Add(3*lease + lease/2)
			testwait.Eventually(t, "the card held for three and a half terms of its lease", func() bool { return time.Now().After(held) })
			if err := apiMoveGoing.SweepGoingRequestsForTest(t.Context(), db.Pool, nil); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			var live, leased bool
			var ending int
			if err := db.Pool.QueryRow(t.Context(), `
				select coalesce(r.lease_ends_at, r.ends_at) > now(), coalesce(r.lease_ends_at, r.ends_at) <= now() + make_interval(secs => $2), coalesce(`+graphstore.RunEndingSQL("r.id")+`, 0)
				from going_requests r where r.id = $1::uuid`, run.ID, lease.Seconds()).Scan(&live, &leased, &ending); err != nil {
				t.Fatalf("read the card's lease: %v", err)
			}
			if !live || !leased || ending != 0 {
				t.Fatalf("after %v of work under a %v lease the card's lease is live %t, at most one term ahead %t, its ending frame %d; want a live lease its server renews, and no ending",
					3*lease+lease/2, lease, live, leased, ending)
			}
			call.Reply <- struct{}{}
			frames := strings.Join(rig.AwaitTerminal(t, run.ID), "\n")
			if !strings.Contains(frames, "The ferry left.") || strings.Contains(frames, "ANSWER_DID_NOT_ARRIVE") {
				t.Fatalf("the card's frames are %q; want its answer, and no ending for a lapsed lease", frames)
			}
		})
	}
}

// TestAShortCardKeepsNoLeaseOnceItIsStopped stops a card at shutdown while its answer goes on
// without heeding the stop: its server renews the lease no more, so the lease lapses.
func TestAShortCardKeepsNoLeaseOnceItIsStopped(t *testing.T) {
	t.Parallel()
	const lease = time.Second
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1), Deaf: true}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Lifetime: lifetime, GoingRunLease: lease})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "Does a stopped card keep its lease?")
	call := testwait.Receive(t, "the card's model call", model.Entered)
	stop()
	testwait.Receive(t, "the card's stop at shutdown", call.Ctx.Done())
	lapsed := time.Now().Add(2 * lease)
	testwait.Eventually(t, "two terms of the lease after the stop", func() bool { return time.Now().After(lapsed) })
	var live bool
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(lease_ends_at, ends_at) > clock_timestamp() from going_requests where id = $1::uuid`, run.ID).Scan(&live); err != nil {
		t.Fatalf("read the stopped card's lease: %v", err)
	}
	if live {
		t.Fatalf("two terms of a %v lease after its card was stopped, the lease is live; want no renewal once the card is stopped, whether or not its answer has returned", lease)
	}
	close(call.Reply)
	requireWindowFrame(t, rig, run.ID, "SERVER_RESTARTED")
}

// TestARenewalThatWaitsOnTheRowPastTheLeaseRenewsNothing holds the card's row while a renewal of
// its lease waits on it, until past the lease: the renewal then finds the lease lapsed, leaves it
// so, and the card ends for it.
func TestARenewalThatWaitsOnTheRowPastTheLeaseRenewsNothing(t *testing.T) {
	t.Parallel()
	const lease = 1500 * time.Millisecond
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, GoingRunLease: lease})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "Who holds the ferry's row?")
	call := testwait.Receive(t, "the card's model call", model.Entered)
	defer close(call.Reply)
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that holds the card's row: %v", err)
	}
	defer tx.Rollback(ctx)
	var holder int
	var held time.Time
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), coalesce(lease_ends_at, ends_at) from going_requests where id = $1::uuid for update`, run.ID).Scan(&holder, &held); err != nil {
		t.Fatalf("hold the card's row: %v", err)
	}
	testwait.Until(t, "a renewal of the lease to wait on the held row", func() (int, bool) {
		var waiting int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))`, holder).Scan(&waiting); err != nil {
			t.Fatalf("read the sessions the held row blocks: %v", err)
		}
		return waiting, waiting > 0
	})
	testwait.Until(t, "the lease to lapse while the renewal waits", func() (bool, bool) {
		var lapsed bool
		if err := db.Pool.QueryRow(ctx, `select clock_timestamp() > $1::timestamptz`, held).Scan(&lapsed); err != nil {
			t.Fatalf("read the database clock: %v", err)
		}
		return lapsed, lapsed
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("let go of the card's row: %v", err)
	}
	frames := strings.Join(rig.AwaitTerminal(t, run.ID), "\n")
	var ends time.Time
	if err := db.Pool.QueryRow(ctx, `select coalesce(lease_ends_at, ends_at) from going_requests where id = $1::uuid`, run.ID).Scan(&ends); err != nil {
		t.Fatalf("read the card's lease: %v", err)
	}
	if !ends.Equal(held) || !strings.Contains(frames, "ANSWER_DID_NOT_ARRIVE") {
		t.Fatalf("a renewal that waited on the card's row past its lease left it ending at %v, %v after the lease it waited on, with the frames %q; want the lapsed lease left as it was, and the card ended for it",
			ends, ends.Sub(held), frames)
	}
}

func TestShortCardSupersedesTheSamePersonsEarlierQuestion(t *testing.T) {
	t.Parallel()
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 2)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	first := startWindowCard(t, h, "alice", "When did the ferry leave?")
	old := testwait.Receive(t, "the first model call", model.Entered)
	defer close(old.Reply)
	second := startWindowCard(t, h, "alice", "When does the next ferry leave?")
	fresh := testwait.Receive(t, "the replacement model call", model.Entered)
	defer close(fresh.Reply)
	if err := context.Cause(old.Ctx); err == nil || err.Error() != "ANSWER_SUPERSEDED" {
		t.Fatalf("replacement started while the first card was not superseded: %v", err)
	}
	if fresh.Ctx.Err() != nil || first.ID == second.ID {
		t.Fatalf("the replacement did not have a live independent run: first=%s second=%s error=%v", first.ID, second.ID, fresh.Ctx.Err())
	}
	requireWindowFrame(t, rig, first.ID, "ANSWER_SUPERSEDED")
}

func TestShortCardWaitsForAFreeModelSlot(t *testing.T) {
	t.Parallel()
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 33)}
	var logins []string
	for i := range 33 {
		logins = append(logins, fmt.Sprintf("window-%d@example.test", i))
	}
	queueing := &personSlotTries{person: logins[32]}
	h, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Tracer: queueing})
	apitest.SeedPeople(t, db, logins...)
	var held []apitest.HeldCardModelCall
	defer func() {
		for _, call := range held {
			close(call.Reply)
		}
	}()
	for _, login := range logins[:32] {
		startWindowCard(t, h, login, "Can this card reach the model?")
		held = append(held, testwait.Receive(t, "a reserved model slot", model.Entered))
	}
	startWindowCard(t, h, logins[32], "Does this card wait for a slot?")
	testwait.Eventually(t, "the 33rd card to take its person's slot, the step before the model's", func() bool { return queueing.sent.Load() > 0 })
	apitest.AwaitParked(t, "the 33rd card", queueing.card.Load(), "select", "going.takeShortCardSlot", func() string {
		select {
		case call := <-model.Entered:
			held = append(held, call)
			return "33rd card reached the model while all 32 slots were held"
		default:
			return ""
		}
	})
	held[0].Reply <- struct{}{}
	queued := testwait.Receive(t, "the queued card to take the freed slot", model.Entered)
	held = append(held, queued)
	if queued.Words != "Does this card wait for a slot?" {
		t.Fatalf("unexpected model request after releasing a slot: %q", queued.Words)
	}
}

func TestShortCardStoresTheServerRestartEndingOnShutdown(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	model := &apitest.HeldWindowAnswerer{Entered: make(chan apitest.HeldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Lifetime: lifetime})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "Will this answer survive a restart?")
	call := testwait.Receive(t, "a model request before shutdown", model.Entered)
	defer close(call.Reply)
	stop()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-call.Ctx.Done():
	case <-timer.C:
		t.Fatal("server shutdown did not stop the card's model")
	}
	requireWindowFrame(t, rig, run.ID, "SERVER_RESTARTED")
}
