package duty_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAnEndFreesARowThatALateTakeOfItsHolderWroteOver(t *testing.T) {
	t.Parallel()
	for _, row := range holdEnds {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			db := newLateStatement(t, database.Pool, duty.TakeHold)
			holder := uuid.New()

			var logs logtest.Buffer
			fake := clocktest.New(tickDue)
			late := tokenHoldOptions("late")
			late.Clock, late.Logger = fake, slog.New(slog.NewTextHandler(&logs, nil))
			ends := tickDue.Add(2 * time.Second)
			bounded, cancel := fake.WithDeadline(context.Background(), ends)
			defer cancel()
			gaveUp := make(chan error, 1)
			go func() {
				_, err := duty.TryHoldOn(bounded, db, holdName, holder, late)
				gaveUp <- err
			}()
			testwait.Receive(t, "the first take to reach the wrapper", db.reached)
			fake.Set(ends)
			fake.AwaitArmedAt(t, "the bound of the silent take's answer", ends.Add(duty.TakeAnswerBound))
			fake.Set(ends.Add(duty.TakeAnswerBound))
			if err := testwait.Receive(t, "the silent take to answer at the bound", gaveUp); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the silent take answered %v at the bound, want its context's %v", err, context.DeadlineExceeded)
			}
			if !strings.Contains(logs.String(), "can last until the TTL") {
				t.Fatalf("no line says that the row can outlive the take:\n%s", logs.String())
			}
			hold := mustTakeHold(t, db, holder, tokenHoldOptions("live"))

			db.letGo()
			if err := testwait.Receive(t, "the given-up take to reach the database", db.landed); err != nil {
				t.Fatalf("the late take: %v", err)
			}
			if _, token, _ := holdRow(t, database.Pool); token != "late" {
				t.Fatalf("control: the row holds %q after the late take, want %q written over the live hold's", token, "late")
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

type takeTraceKey struct{}

type takeTrace struct{ sent, answered func() }

func (t takeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if query.SQL != duty.TakeHold {
		return ctx
	}
	t.sent()
	return context.WithValue(ctx, takeTraceKey{}, true)
}

func (t takeTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(takeTraceKey{}) != nil {
		t.answered()
	}
}

func TestATakeStoppedWhileItWaitsForAConnectionSendsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var sent atomic.Bool
	pool := storetest.Traced(t, storetest.SingleConnection(t, database).Pool, takeTrace{sent: func() { sent.Store(true) }, answered: func() {}}, nil)
	busy, err := pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatalf("take the pool's only connection: %v", err)
	}
	defer busy.Release()
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	waiting, answered := make(chan struct{}), make(chan error, 1)
	// The pool reads Done once to see whether the context has ended, and again as it waits for a connection.
	taking := testwait.WaitedOnRead(stopping, 2, func() { close(waiting) })
	go func() {
		_, err := duty.TryHold(taking, pool, holdName, uuid.New(), tokenHoldOptions(""))
		answered <- err
	}()
	testwait.Receive(t, "the take to wait for the connection", waiting)

	stop()
	busy.Release()

	if err := testwait.Receive(t, "the stopped take to answer", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("the stopped take answered %v, want %v", err, context.Canceled)
	}
	if sent.Load() {
		t.Fatal("the take was sent after its context had ended")
	}
}

func TestATakeThatCommitsAfterItsContextEndedLapsesItsRowOnAPoolWithNoConnectionLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	letGo := make(chan struct{})
	pool := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = takeTrace{sent: func() {}, answered: stop}
		config.AfterRelease = func(*pgx.Conn) bool {
			if stopping.Err() != nil {
				<-letGo
			}
			return true
		}
	}).Pool
	t.Cleanup(func() { close(letGo) })
	opts := tokenHoldOptions("deliver.pending start=7")
	opts.CompareToken, opts.Clock = true, nil

	hold, err := duty.TryHold(stopping, pool, holdName, uuid.New(), opts)
	if hold != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("the take whose context ended answered hold %v, error %v; want no hold and %v", hold, err, context.Canceled)
	}
	requireNameFree(t, database.Pool, second.Pool, opts, "a take that committed after its context ended")
}

type answerLostAfterStop struct {
	duty.Holds
	stop context.CancelFunc
}

func (l answerLostAfterStop) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return lostAnswer{l.Holds.QueryRow(ctx, sql, args...), l.stop}
}

type lostAnswer struct {
	pgx.Row
	stop context.CancelFunc
}

func (l lostAnswer) Scan(dest ...any) error {
	if err := l.Row.Scan(dest...); err != nil {
		return err
	}
	l.stop()
	return io.ErrUnexpectedEOF
}

func TestATakeWhoseAnswerIsLostAfterItsContextEndedSaysThatItsRowCanLast(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var logs logtest.Buffer
	opts := tokenHoldOptions("lost")
	opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	stopping, stop := context.WithCancel(context.Background())
	defer stop()

	hold, err := duty.TryHoldOn(stopping, answerLostAfterStop{database.Pool, stop}, holdName, uuid.New(), opts)
	if hold != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("the take whose answer was lost after the stop answered hold %v, error %v; want no hold and %v", hold, err, context.Canceled)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "lost" {
		t.Fatalf("control: the row holds %q, want %q from the take whose answer was lost", token, "lost")
	}
	if !strings.Contains(logs.String(), "can last until the TTL") || !strings.Contains(logs.String(), io.ErrUnexpectedEOF.Error()) {
		t.Fatalf("no line says that the row can outlive the take, and why:\n%s", logs.String())
	}
}

type stoppedOnAnswer struct {
	duty.Holds
	stop context.CancelFunc
}

func (s stoppedOnAnswer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return stoppingRow{s.Holds.QueryRow(ctx, sql, args...), s.stop}
}

type stoppingRow struct {
	pgx.Row
	stop context.CancelFunc
}

func (s stoppingRow) Scan(dest ...any) error {
	defer s.stop()
	return s.Row.Scan(dest...)
}

func TestAGiveBackWithNoAnswerEndsAtItsBoundAndSaysThatItsRowCanLast(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, giveBack string
		compareToken   bool
	}{{"release", duty.ReleaseHold, false}, {"lapse", duty.LapseHold, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			db := newLateStatement(t, database.Pool, row.giveBack)
			var logs logtest.Buffer
			fake := clocktest.New(tickDue)
			opts := tokenHoldOptions("given back")
			opts.Clock, opts.CompareToken, opts.Logger = fake, row.compareToken, slog.New(slog.NewTextHandler(&logs, nil))
			stopping, stop := context.WithCancel(context.Background())
			defer stop()
			answered := make(chan error, 1)
			go func() {
				_, err := duty.TryHoldOn(stopping, stoppedOnAnswer{db, stop}, holdName, uuid.New(), opts)
				answered <- err
			}()
			testwait.Receive(t, "the give-back to reach the wrapper", db.reached)
			fake.AwaitArmedAt(t, "the bound of the give-back's answer", tickDue.Add(duty.TakeAnswerBound))
			fake.Set(tickDue.Add(duty.TakeAnswerBound))
			if err := testwait.Receive(t, "the take to answer at the give-back's bound", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the take answered %v, want its context's %v", err, context.Canceled)
			}
			if _, token, _ := holdRow(t, database.Pool); token != "given back" {
				t.Fatalf("control: the row holds %q, want the take's, whose give-back got no answer", token)
			}
			if !strings.Contains(logs.String(), "can last until the TTL") {
				t.Fatalf("no line says that the row can outlive the take:\n%s", logs.String())
			}
			db.letGo()
			if err := testwait.Receive(t, "the given-up give-back to reach the database", db.landed); err != nil {
				t.Fatalf("the late give-back: %v", err)
			}
		})
	}
}

func TestATakeWhoseContextHasEndedSendsNothing(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(context.Background())
	end()
	if hold, err := duty.TryHoldOn(ended, nil, holdName, uuid.New(), tokenHoldOptions("")); hold != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("the take answered hold %v, error %v; want no hold and %v", hold, err, context.Canceled)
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
