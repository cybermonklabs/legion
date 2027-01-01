package duty_test

import (
	"context"
	"errors"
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

var holdEnds = []struct {
	name, statement string
	end             func(*duty.Hold, context.Context) error
}{
	{"release", duty.ReleaseHold, (*duty.Hold).Release},
	{"lapse", duty.LapseHold, (*duty.Hold).Lapse},
}

func requireNoTimeLeft(t *testing.T, db duty.Holds, what string) {
	t.Helper()
	if token, left, err := duty.HoldToken(context.Background(), db, holdName); err != nil || left > 0 {
		t.Fatalf("%s: the name is held under %q for %s more, error %v; want it free", what, token, left, err)
	}
}

func TestAnEndAHoldGaveUpLeavesItsHoldersLaterTakeAlone(t *testing.T) {
	t.Parallel()
	for _, row := range holdEnds {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			db := newLateStatement(t, database.Pool, row.statement)
			holder := uuid.New()
			first := mustTakeHold(t, db, holder, tokenHoldOptions("first"))

			abandoned, giveUp := context.WithCancel(context.Background())
			gaveUp := make(chan error, 1)
			go func() { gaveUp <- row.end(first, abandoned) }()
			testwait.Receive(t, "the first hold's "+row.name+" to reach the wrapper", db.reached)
			giveUp()
			if err := testwait.Receive(t, "the given-up "+row.name+" to answer", gaveUp); err == nil {
				t.Fatalf("control: the given-up %s answered no error, so it was not given up", row.name)
			}
			mustTakeHold(t, db, holder, tokenHoldOptions("second"))

			db.letGo()
			if err := testwait.Receive(t, "the given-up "+row.name+" to reach the database", db.landed); err != nil {
				t.Fatalf("the late %s: %v", row.name, err)
			}
			if token, left, err := duty.HoldToken(context.Background(), database.Pool, holdName); err != nil || token != "second" || left <= 0 {
				t.Fatalf("after the first hold's late %s the row holds %q with %s left, error %v; want the second hold's, still live", row.name, token, left, err)
			}
		})
	}
}

func TestALateTakeAndItsLapseLeaveItsHoldersLaterHoldAlone(t *testing.T) {
	t.Parallel()
	for _, row := range holdEnds {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			take := newLateStatement(t, database.Pool, duty.TakeHold)
			lapse := newLateStatement(t, take, duty.LapseTake)
			holder := uuid.New()

			abandoned, giveUp := context.WithCancel(context.Background())
			gaveUp := make(chan error, 1)
			go func() {
				_, err := duty.TryHold(abandoned, lapse, holdName, holder, tokenHoldOptions("late"))
				gaveUp <- err
			}()
			testwait.Receive(t, "the first take to reach the wrapper", take.reached)
			giveUp()
			testwait.Receive(t, "the first take's lapse to reach the wrapper", lapse.reached)
			if err := testwait.Receive(t, "the given-up take to answer", gaveUp); err == nil {
				t.Fatal("control: the given-up take answered no error, so it was not given up")
			}
			hold := mustTakeHold(t, database.Pool, holder, tokenHoldOptions("live"))

			for _, late := range []struct {
				what      string
				statement *lateStatement
			}{{"take", take}, {"lapse", lapse}} {
				late.statement.letGo()
				if err := testwait.Receive(t, "the given-up "+late.what+" to reach the database", late.statement.landed); err != nil {
					t.Fatalf("the late %s: %v", late.what, err)
				}
				requireLiveHold(t, database.Pool, holder, "live")
			}
			if err := hold.SetToken(context.Background(), "written"); err != nil {
				t.Fatalf("the live hold's token write after the late statements: %v; want it to land", err)
			}
			if err := row.end(hold, context.Background()); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			requireNoTimeLeft(t, database.Pool, row.name+" after a late take of the same holder")
		})
	}
}

func TestAnEndFreesTheRowATokenWriteWithNoAnswerYetHasWritten(t *testing.T) {
	t.Parallel()
	for _, row := range holdEnds {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			db := newLateStatement(t, database.Pool, duty.SetHoldToken)
			hold := mustTakeHold(t, db, uuid.New(), tokenHoldOptions("taken"))

			waiting, giveUp := context.WithCancel(context.Background())
			defer giveUp()
			written := make(chan error, 1)
			go func() { written <- hold.SetToken(waiting, "written") }()
			testwait.Receive(t, "the token write to reach the wrapper", db.reached)
			db.letGo()
			if err := testwait.Receive(t, "the token write to reach the database", db.landed); err != nil {
				t.Fatalf("the token write: %v", err)
			}
			if _, token, _ := holdRow(t, database.Pool); token != "written" {
				t.Fatalf("control: the row holds %q, want %q from the token write that has no answer yet", token, "written")
			}

			ended := make(chan error, 1)
			go func() { ended <- row.end(hold, context.Background()) }()
			if err := testwait.Receive(t, "the "+row.name+" to return while the token write waits for its answer", ended); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			requireNoTimeLeft(t, database.Pool, row.name+" during a token write that has no answer yet")
			giveUp()
			if err := testwait.Receive(t, "the given-up token write to answer", written); err == nil {
				t.Fatal("control: the token write got an answer, so it was not waiting for one")
			}
		})
	}
}

func TestAnEndAfterARefusedTokenWriteLeavesItsHoldersLaterTakeAlone(t *testing.T) {
	t.Parallel()
	for _, row := range holdEnds {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			holder := uuid.New()
			first := mustTakeHold(t, database.Pool, holder, tokenHoldOptions("first"))
			second := mustTakeHold(t, database.Pool, holder, tokenHoldOptions("second"))

			if err := first.SetToken(ctx, "refused"); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("control: the first hold's token write after the second take answered %v, want %v", err, duty.ErrHoldLost)
			}
			if err := row.end(first, ctx); err != nil {
				t.Fatalf("the first hold's %s: %v", row.name, err)
			}
			if token, left, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || token != "second" || left <= 0 {
				t.Fatalf("after the first hold's %s the row holds %q with %s left, error %v; want the second hold's, still live", row.name, token, left, err)
			}
			if err := second.SetToken(ctx, "written"); err != nil {
				t.Fatalf("the second hold's token write after the first hold's %s: %v; want it to land", row.name, err)
			}
		})
	}
}
