package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// tokenHoldOptions are the options of a hold whose token writes a test makes: the hold renews on a
// fake clock the test never moves, so only the test's statements write the row.
func tokenHoldOptions(token string) duty.HoldOptions {
	return duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: token, Clock: clocktest.New(tickDue)}
}

// giveUpFirstTokenWrite sends hold's first SetToken, of token, through db, a lateStatement holding
// back the token write, and gives it up once its statement has reached db: the SetToken must then
// answer an error, and its statement waits in db until the test lets it go.
func giveUpFirstTokenWrite(t *testing.T, hold *duty.Hold, db *lateStatement, token string) {
	t.Helper()
	abandoned, giveUp := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- hold.SetToken(abandoned, token) }()
	testwait.Receive(t, "the hold's first token write to reach the wrapper", db.reached)
	giveUp()
	if err := testwait.Receive(t, "the given-up token write to answer", gaveUp); err == nil {
		t.Fatal("control: the given-up token write answered no error, so it was not given up")
	}
}

// A token write the holder gave up on can still reach the database after later writes of the same
// hold: a try of a delivery intake's record of its deliver subject that ran out of its bound while
// its statement was on its way, and then the record of a take-over's start. The late write must not
// replace the start: the next holder would read no start and create its durable after the stream's
// last message. The test gives up the hold's first write and lets it reach the database last, after
// the rows' later writes. In the second row the later write puts back the very token the hold took
// with, as a take-over does when a binding's every record got no answer and the take-over after it
// computes the same start (d.recorded is not advanced): a late write that compared tokens by value
// would still find a token it expected.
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
			db := newLateStatement(t, database.Pool, duty.SetHoldToken)
			ctx := context.Background()
			hold := mustTakeHold(t, db, uuid.New(), tokenHoldOptions(took))

			giveUpFirstTokenWrite(t, hold, db, "deliver.new")
			for _, token := range row.later {
				if err := hold.SetToken(ctx, token); err != nil {
					t.Fatalf("write %q: %v", token, err)
				}
			}
			last := row.later[len(row.later)-1]

			db.letGo()
			if err := testwait.Receive(t, "the given-up token write to reach the database", db.landed); err != nil {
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
// gives up the hold's first write, lets it reach the database, and then writes the next token,
// which must land and expect the first write's id beside the last answered one's.
func TestATokenWriteTriedAgainAfterATryThatGotNoAnswerButLandedLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	db := newLateStatement(t, database.Pool, duty.SetHoldToken)
	ctx := context.Background()
	hold := mustTakeHold(t, db, uuid.New(), tokenHoldOptions("deliver.old start=3"))

	giveUpFirstTokenWrite(t, hold, db, "deliver.new")
	db.letGo()
	if err := testwait.Receive(t, "the given-up token write to reach the database", db.landed); err != nil {
		t.Fatalf("the given-up token write: %v", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.new" {
		t.Fatalf("control: token = %q after the given-up write landed, want %q", token, "deliver.new")
	}

	const start = "deliver.new start=7"
	if err := hold.SetToken(ctx, start); err != nil {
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
	if err := hold.SetToken(ctx, start); err != nil {
		t.Fatalf("a token write to the hold's own lapsed row: %v; want it to land", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != start {
		t.Fatalf("token = %q, want %q", token, start)
	}
}
