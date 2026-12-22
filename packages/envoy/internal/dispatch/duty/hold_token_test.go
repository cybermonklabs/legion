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

// tokenHoldOptions are the options of a hold whose token writes a test makes: the hold renews on a
// fake clock the test never moves, so only the test's statements write the row.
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

// A token write the holder gave up on must not replace what the hold wrote after it: a try of a
// delivery intake's record of its deliver subject that ran out of its bound while its statement was
// on its way, and then the record of a take-over's start. Had the late write replaced the start,
// the next holder would read no start and create its durable after the stream's last message.
// SetToken runs each write in a transaction it commits only once the write has answered, so a write
// it gave up on before it sent the commit commits nothing later, but a commit that ended with an
// error may have landed, or may land later; the row sends the late statement itself, with the guard
// and the id the given-up write went out with, as a write that carries an older guard does. The
// hold's first write loses its commit on the way (commitfaulttest.Unsent), so the hold answers an
// error and its next guard holds that write's id (TokenGuard); the row then makes the later writes
// and sends the late statement last. In the second row the later write puts back the very token the
// hold took with, as a take-over does when a binding's every record got no answer and the take-over
// after it computes the same start (d.recorded is not advanced): a late write that compared tokens
// by value would still find a token it expected.
//
// The control is setHoldToken without its write-id guard (token_write = any($4)): the late
// statement names the hold's holder, lands, and the row fails at its read of the token.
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

// A token write tried again after a try that got no answer lands, whether or not that try reached
// the database first: a delivery intake's record of its deliver subject is tried again after a try
// that ran out of its bound, and the try may have landed while its answer was on its way. The test
// loses the answer to the hold's first write's commit once Postgres has committed it
// (commitfaulttest.LostAnswer), and then writes the next token, which must land and expect the first
// write's id beside the last answered one's.
//
// The control is SetToken's guard without the ids of its writes whose commit ended with an error
// (Hold.unanswered): the next write finds the first write's id, answers ErrHoldLost, and the row
// fails at that write.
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

// A token write of a hold whose row has lapsed, and which nobody has taken since, lands: the token
// is what the next holder reads, so a delivery intake's record of a lost durable's start sent as
// its hold runs out must reach the row rather than leave it recording no start. The test lapses the
// row on the database's clock.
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

// askedLeases is a pool for a hold's token writes (Hold.SetToken's conns) that counts the
// connections asked of it: a write that asks for none sends nothing.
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
