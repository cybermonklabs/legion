package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func tokenHoldOptions(token string) duty.HoldOptions {
	return duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: token, Clock: clocktest.New(tickDue)}
}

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
