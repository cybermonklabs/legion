package duty_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func tokenHoldOptions(token string) duty.HoldOptions {
	return duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: token, Clock: clocktest.New(tickDue)}
}

// faultedTokenWrites is a pool on database's database for a hold's token writes (Hold.SetToken's
// conns), whose connections are on the wire of the fault it returns (commitfaulttest), so a test
// can lose a token write's commit, or its answer.
func faultedTokenWrites(t *testing.T, database *store.Store) (*commitfaulttest.Fault, *store.Pool) {
	t.Helper()
	fault := commitfaulttest.New()
	faulted := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
	})
	return fault, faulted.Pool
}

func TestATokenWriteAHoldGaveUpLeavesTheTokenItWroteLater(t *testing.T) {
	t.Parallel()
	const took = "deliver.old start=3"
	for _, row := range []struct {
		name  string
		later []string
	}{
		{"a later start", []string{"deliver.new", "deliver.new start=7"}},
		{"the token the hold took with, written back", []string{took}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			fault, conns := faultedTokenWrites(t, database)
			ctx := context.Background()
			holder := uuid.New()
			hold := mustTakeHold(t, database.Pool, holder, tokenHoldOptions(took))

			before := hold.TokenGuard()
			fault.Arm(commitfaulttest.Unsent, "")
			if err := hold.SetToken(ctx, conns, "deliver.new", testwait.PastTheRun); err == nil {
				t.Fatal("control: the given-up token write answered no error, so it was not given up")
			}
			if _, token, _ := holdRow(t, database.Pool); token != took {
				t.Fatalf("control: token = %q after the given-up write, want %q: its commit reached the database", token, took)
			}
			after := hold.TokenGuard()
			if len(after) != len(before)+1 || !slices.Equal(after[:len(before)], before) {
				t.Fatalf("control: the hold's guard is %v after the given-up write, want %v and that write's id", after, before)
			}
			givenUp := after[len(after)-1]

			for _, token := range row.later {
				if err := hold.SetToken(ctx, conns, token, testwait.PastTheRun); err != nil {
					t.Fatalf("write %q: %v", token, err)
				}
			}
			last := row.later[len(row.later)-1]

			if _, err := database.Pool.Exec(ctx, duty.SetHoldToken, holdName, holder, "deliver.new", before, givenUp); err != nil {
				t.Fatalf("the late token write: %v", err)
			}
			if _, token, _ := holdRow(t, database.Pool); token != last {
				t.Fatalf("token = %q after the given-up write landed last, want %q, which the hold wrote after it", token, last)
			}
		})
	}
}

func TestATokenWriteTriedAgainAfterATryThatGotNoAnswerButLandedLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fault, conns := faultedTokenWrites(t, database)
	ctx := context.Background()
	hold := mustTakeHold(t, database.Pool, uuid.New(), tokenHoldOptions("deliver.old start=3"))

	fault.Arm(commitfaulttest.LostAnswer, "")
	if err := hold.SetToken(ctx, conns, "deliver.new", testwait.PastTheRun); err == nil {
		t.Fatal("control: the token write whose commit's answer was lost answered no error")
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.new" {
		t.Fatalf("control: token = %q after the write whose commit's answer was lost, want %q: the commit did not land", token, "deliver.new")
	}

	const start = "deliver.new start=7"
	if err := hold.SetToken(ctx, conns, start, testwait.PastTheRun); err != nil {
		t.Fatalf("the write after a try that got no answer but landed: %v; want it to land", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != start {
		t.Fatalf("token = %q, want %q", token, start)
	}
}

func TestATokenWriteToItsOwnLapsedRowLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	hold := mustTakeHold(t, database.Pool, uuid.New(), tokenHoldOptions("deliver.old"))
	if _, err := database.Pool.Exec(ctx, `update duty_holds set expires_at = now() - interval '1 second' where name = $1`, holdName); err != nil {
		t.Fatalf("lapse the row: %v", err)
	}
	const start = "deliver.old start=7"
	if err := hold.SetToken(ctx, database.Pool, start, testwait.PastTheRun); err != nil {
		t.Fatalf("a token write to the hold's own lapsed row: %v; want it to land", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != start {
		t.Fatalf("token = %q, want %q", token, start)
	}
}

type askedLeases struct {
	duty.Leases
	asked atomic.Int32
}

func (l *askedLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	l.asked.Add(1)
	return l.Leases.Acquire(ctx)
}

// A token write queued behind an earlier one of its hold returns within its own budget, its within
// plus SetTokenMargin on the hold's clock, and sends nothing: a delivery intake's take-over gives
// its consumer lease up only once its token write returns, which it counts on by SetTokenMargin
// past the write's budget, and a write that waited on for an earlier one the database holds would
// keep the lease past that. The hold's first write waits for its connection (lateLeases), and so
// holds the hold's token writes; the second, with a within of 2 s, waits behind it. The test moves
// the hold's clock to the second's within plus SetTokenMargin and takes its answer, and only then
// lets the first go, which lands within its own budget, testwait.PastTheRun. The hold renews hourly,
// so no renewal falls due in the span the test moves its clock.
//
// The control is SetToken waiting for the earlier write on a sync.Mutex: the second write waits
// however far the clock moves, and the row fails at its wait for the second write's answer.
func TestATokenWriteQueuedBehindAnotherReturnsWithinItsBudgetAndSendsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	fake := clocktest.New(tickDue)
	hold := mustTakeHold(t, database.Pool, uuid.New(), duty.HoldOptions{
		TTL: testwait.PastTheRun, Renew: time.Hour, Margin: time.Second, Token: "deliver.old", Clock: fake,
	})

	entered, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	first := lateLeases{Leases: database.Pool, entered: entered, release: release}
	var firstErr error
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		firstErr = hold.SetToken(ctx, first, "deliver.first", testwait.PastTheRun)
	}()
	t.Cleanup(func() {
		letGo()
		testwait.Receive(t, "the first token write to return", firstDone)
	})
	testwait.Receive(t, "the first token write to wait for its connection", entered)

	const within = 2 * time.Second
	bound := tickDue.Add(within + duty.SetTokenMargin)
	second := &askedLeases{Leases: database.Pool}
	var secondErr error
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		secondErr = hold.SetToken(ctx, second, "deliver.second", within)
	}()
	t.Cleanup(func() {
		letGo()
		testwait.Receive(t, "the second token write to return", secondDone)
	})
	fake.AwaitArmedAt(t, "the second token write's context, its within plus SetTokenMargin", bound)
	fake.Set(bound)
	testwait.Receive(t, "the second token write to return at its within plus SetTokenMargin, while the first holds the hold's token writes", secondDone)
	if !errors.Is(secondErr, context.DeadlineExceeded) {
		t.Fatalf("the token write queued behind another = %v, want its context's deadline", secondErr)
	}
	if asked := second.asked.Load(); asked != 0 {
		t.Fatalf("the token write queued behind another asked for %d connections, want none", asked)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.old" {
		t.Fatalf("token = %q once the queued write returned, want the take's %q", token, "deliver.old")
	}

	letGo()
	testwait.Receive(t, "the first token write to return once its connection came", firstDone)
	if firstErr != nil {
		t.Fatalf("the first token write: %v; want it to land within its own budget", firstErr)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.first" {
		t.Fatalf("token = %q, want the first write's %q", token, "deliver.first")
	}
}
