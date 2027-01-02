package writequeue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type refusal struct{ reason string }

func (r *refusal) Error() string { return r.reason }

func openProbe(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	createProbe(t, database)
	return database
}

func createProbe(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table write_queue_probe (step int primary key, at_commit int unique deferrable initially deferred)
	`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
}

func probedSteps(t *testing.T, database *store.Store) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select step from write_queue_probe order by step`)
	if err != nil {
		t.Fatalf("read the probe table: %v", err)
	}
	steps, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the probe table: %v", err)
	}
	return steps
}

func probeStep(n int, ran *[]int) Step {
	return func(b *store.WriteBatch) error {
		b.Queue("probe", `insert into write_queue_probe (step) values ($1)`, n).Exec(func(pgconn.CommandTag) error {
			*ran = append(*ran, n)
			return nil
		})
		return nil
	}
}

func refusingStep(refused error) Step {
	return func(b *store.WriteBatch) error {
		b.Queue("refused probe", `update write_queue_probe set step = step where step < 0`).Exec(func(pgconn.CommandTag) error {
			return refused
		})
		return nil
	}
}

func failingAtCommit(b *store.WriteBatch) error {
	b.Queue("two rows the commit refuses", `insert into write_queue_probe (step, at_commit) values (101, 1), (102, 1)`)
	return nil
}

func begin(t *testing.T, database *store.Store, hooks Hooks) (pgx.Tx, *Writes) {
	t.Helper()
	return beginAs(t, context.Background(), database, hooks)
}

func beginAs(t *testing.T, ctx context.Context, database *store.Store, hooks Hooks) (pgx.Tx, *Writes) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx, New(tx, hooks)
}

func queueAll(t *testing.T, writes *Writes, steps ...Step) {
	t.Helper()
	for _, step := range steps {
		if err := writes.Queue(step); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}
}

func requireRolledBack(t *testing.T, database *store.Store, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("a commit of the transaction after the failure: %v, want pgx.ErrTxClosed: Commit rolled it back", err)
	}
	if got := probedSteps(t, database); len(got) != 0 {
		t.Fatalf("the failure left rows %v", got)
	}
}

func TestQueuedStepsRunInOrderAtCommit(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	_, writes := begin(t, database, Hooks{})
	var ran []int
	queueAll(t, writes, probeStep(3, &ran), probeStep(1, &ran), probeStep(2, &ran))
	if len(ran) != 0 {
		t.Fatalf("steps ran when queued: %v", ran)
	}
	var lateErr error
	queueAll(t, writes, func(*store.WriteBatch) error {
		lateErr = writes.Queue(probeStep(9, &ran))
		return nil
	})
	if err := writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !errors.Is(lateErr, ErrSealed) {
		t.Fatalf("a step queued during the write phase: %v, want ErrSealed", lateErr)
	}
	if !slices.Equal(ran, []int{3, 1, 2}) {
		t.Fatalf("steps ran in order %v, want the queue's order [3 1 2]", ran)
	}
	if got := probedSteps(t, database); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("committed rows %v, want [1 2 3]", got)
	}
	if err := writes.Queue(probeStep(4, &ran)); !errors.Is(err, ErrSealed) {
		t.Fatalf("a step queued after Commit: %v, want ErrSealed", err)
	}
}

func TestCommitStopsAtTheFirstFailureAndRollsBack(t *testing.T) {
	t.Parallel()
	refused := &refusal{"the step's own refusal"}
	for _, test := range []struct {
		name  string
		steps func(ran *[]int) []Step
		want  func(error) bool
	}{
		{
			name: "a step that fails as it is built",
			steps: func(ran *[]int) []Step {
				return []Step{probeStep(1, ran), func(*store.WriteBatch) error { return refused }, probeStep(2, ran)}
			},
			want: func(err error) bool { return err == error(refused) },
		},
		{
			name: "a callback that refuses its statement's answer",
			steps: func(ran *[]int) []Step {
				return []Step{probeStep(1, ran), refusingStep(refused), probeStep(2, ran)}
			},
			want: func(err error) bool { return err == error(refused) },
		},
		{
			name: "a statement that fails before a callback that refuses",
			steps: func(ran *[]int) []Step {
				return []Step{probeStep(1, ran), probeStep(1, ran), refusingStep(refused), probeStep(2, ran)}
			},
			want: func(err error) bool {
				return store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) && !errors.Is(err, refused)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openProbe(t)
			tx, writes := begin(t, database, Hooks{})
			var ran []int
			queueAll(t, writes, test.steps(&ran)...)
			if err := writes.Commit(context.Background()); !test.want(err) {
				t.Fatalf("commit returned %v, want the first failure unchanged", err)
			}
			if !slices.Equal(ran, []int{1}) {
				t.Fatalf("callbacks that ran: %v, want only the one before the failure", ran)
			}
			requireRolledBack(t, database, tx)
			if err := writes.Queue(probeStep(3, &ran)); !errors.Is(err, ErrSealed) {
				t.Fatalf("a step queued after a failed Commit: %v, want ErrSealed", err)
			}
		})
	}
}

func TestDiscardRunsNothingItQueued(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	tx, writes := begin(t, database, Hooks{})
	var ran []int
	queueAll(t, writes, probeStep(1, &ran))
	if err := writes.AfterWrites(probeStep(2, &ran)); err != nil {
		t.Fatalf("queue a step after the writes: %v", err)
	}
	writes.Discard()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the bare transaction: %v", err)
	}
	if got := probedSteps(t, database); len(ran) != 0 || len(got) != 0 {
		t.Fatalf("Discard ran steps %v and left rows %v", ran, got)
	}
	if err := writes.Queue(probeStep(3, &ran)); !errors.Is(err, ErrSealed) {
		t.Fatalf("a step queued after Discard: %v, want ErrSealed", err)
	}
	if err := writes.AfterWrites(probeStep(3, &ran)); !errors.Is(err, ErrSealed) {
		t.Fatalf("a step queued after the writes, after Discard: %v, want ErrSealed", err)
	}
}

type hookedCommit struct {
	database *store.Store
	writes   *Writes
	ran      []int
	steps    []string
	failAt   string
	refused  error
}

func (c *hookedCommit) step(name string) error {
	c.steps = append(c.steps, name)
	if c.failAt == name {
		return c.refused
	}
	return nil
}

func newHookedCommit(t *testing.T, failAt string) *hookedCommit {
	t.Helper()
	c := &hookedCommit{database: openProbe(t), failAt: failAt, refused: &refusal{"refused at " + failAt}}
	type markKey struct{}
	_, c.writes = begin(t, c.database, Hooks{
		Reads: func(ctx context.Context) context.Context { return context.WithValue(ctx, markKey{}, c) },
		LastWrites: func(ctx context.Context) error {
			if ctx.Value(markKey{}) != c {
				t.Error("the last writes run without the context for reads")
			}
			if err := c.writes.Write(ctx, probeStep(2, &c.ran)); err != nil {
				return err
			}
			if len(c.ran) != 0 {
				t.Errorf("the batch went before the last writes were in it: %v ran", c.ran)
			}
			return c.step("last writes")
		},
		AroundCommit: func(ctx context.Context, commit func(context.Context) error) error {
			if got := probedSteps(t, c.database); len(got) != 0 {
				t.Errorf("another transaction reads %v before the commit", got)
			}
			_ = c.step("before commit")
			err := commit(ctx)
			_ = c.step("after commit")
			return err
		},
		Discarded: func() { _ = c.step("discarded") },
	})
	queueAll(t, c.writes, probeStep(1, &c.ran))
	if err := c.writes.AfterWrites(func(b *store.WriteBatch) error {
		if err := probeStep(3, &c.ran)(b); err != nil {
			return err
		}
		return c.step("after writes")
	}); err != nil {
		t.Fatalf("queue a step after the writes: %v", err)
	}
	return c
}

func (c *hookedCommit) commit() error {
	return c.writes.CommitReading(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into write_queue_probe (step) select max(step) + 1 from write_queue_probe`); err != nil {
			return err
		}
		return c.step("read")
	})
}

func TestTheHooksRunAroundACommitInOrder(t *testing.T) {
	t.Parallel()
	c := newHookedCommit(t, "")
	if err := c.commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if want := []string{"last writes", "after writes", "read", "before commit", "after commit"}; !slices.Equal(c.steps, want) {
		t.Fatalf("the commit ran %v, want %v", c.steps, want)
	}
	if !slices.Equal(c.ran, []int{1, 2, 3}) {
		t.Fatalf("the writes ran as %v, want the queue's, the last ones, then those after the writes", c.ran)
	}
	if got := probedSteps(t, c.database); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Fatalf("committed rows %v, want [1 2 3 4]", got)
	}
}

func TestAFailureBeforeTheCommitRollsBackAndDiscards(t *testing.T) {
	t.Parallel()
	for failAt, want := range map[string][]string{
		"last writes":  {"last writes", "discarded"},
		"after writes": {"last writes", "after writes", "discarded"},
		"read":         {"last writes", "after writes", "read", "discarded"},
	} {
		t.Run(failAt, func(t *testing.T) {
			t.Parallel()
			c := newHookedCommit(t, failAt)
			if err := c.commit(); err != c.refused {
				t.Fatalf("commit returned %v, want %v unchanged", err, c.refused)
			}
			if !slices.Equal(c.steps, want) {
				t.Fatalf("the commit ran %v, want %v", c.steps, want)
			}
			requireRolledBack(t, c.database, c.writes.Tx())
		})
	}
}

func TestAFailedCommitReturnsItsErrorAndDiscardsNothing(t *testing.T) {
	t.Parallel()
	c := newHookedCommit(t, "")
	queueAll(t, c.writes, failingAtCommit)
	if err := c.commit(); !store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("commit returned %v, want the commit's own unique violation", err)
	}
	if want := []string{"last writes", "after writes", "read", "before commit", "after commit"}; !slices.Equal(c.steps, want) {
		t.Fatalf("the commit ran %v, want %v", c.steps, want)
	}
	if got := probedSteps(t, c.database); len(got) != 0 {
		t.Fatalf("a refused commit left rows %v", got)
	}
}

func TestSendRefusesAStepThatOnlyCommitRuns(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	_, writes := begin(t, database, Hooks{})
	var ran []int
	queueAll(t, writes, probeStep(1, &ran))
	if err := writes.AfterWrites(probeStep(2, &ran)); err != nil {
		t.Fatalf("queue a step after the writes: %v", err)
	}
	if err := writes.Send(context.Background()); !errors.Is(err, errAfterWrites) {
		t.Fatalf("send with a step after the writes: %v, want its refusal", err)
	}
	if len(ran) != 0 {
		t.Fatalf("a refused Send ran %v", ran)
	}
	if err := writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit after the refused Send: %v", err)
	}
	if got := probedSteps(t, database); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("committed rows %v, want [1 2]", got)
	}
}

func TestStepsQueuedSinceAMarkWriteForNoRun(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	_, writes := begin(t, database, Hooks{})
	named := map[string]string{}
	step := func(name string) Step {
		return func(b *store.WriteBatch) error {
			named[name] = b.Run()
			return nil
		}
	}
	after := func(name string) {
		t.Helper()
		if err := writes.AfterWrites(step(name)); err != nil {
			t.Fatalf("queue %s: %v", name, err)
		}
	}
	queueAll(t, writes, step("before"))
	after("after the writes, before")
	mark := writes.Mark()
	queueAll(t, writes, step("since"), step("since too"))
	after("after the writes, since")
	writes.WithoutRunSince(mark)
	queueAll(t, writes, step("later"))
	after("after the writes, later")
	if err := writes.Commit(store.WithRun(context.Background(), "the-run")); err != nil {
		t.Fatalf("commit: %v", err)
	}
	want := map[string]string{
		"before": "the-run", "since": "", "since too": "", "later": "the-run",
		"after the writes, before": "the-run", "after the writes, since": "", "after the writes, later": "the-run",
	}
	if !maps.Equal(named, want) {
		t.Fatalf("the steps named the runs %q, want %q", named, want)
	}
}

func TestAConditionThatDoesNotHoldFailsTheSend(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	_, writes := begin(t, database, Hooks{})
	unmet := errors.New("the event was not queued")
	writes.Require(func() error { return unmet })
	if err := writes.Send(context.Background()); !errors.Is(err, unmet) {
		t.Fatalf("send while a condition does not hold: %v, want its error", err)
	}
}

func TestAWriteAfterTheQueueWentRunsAtOnce(t *testing.T) {
	t.Parallel()
	database := openProbe(t)
	tx, writes := begin(t, database, Hooks{})
	ctx := context.Background()
	var ran []int
	if err := writes.Write(ctx, probeStep(1, &ran)); err != nil {
		t.Fatalf("write with the queue open: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("a write with the queue open ran at once: %v", ran)
	}
	if !writes.Holds(tx) {
		t.Fatal("the open queue does not hold its transaction's writes")
	}
	if err := writes.Send(ctx); err != nil {
		t.Fatalf("send the queue: %v", err)
	}
	if writes.Holds(tx) {
		t.Fatal("the queue holds its transaction's writes after it went")
	}
	if err := writes.Write(ctx, probeStep(2, &ran)); err != nil {
		t.Fatalf("write after the queue went: %v", err)
	}
	if !slices.Equal(ran, []int{1, 2}) {
		t.Fatalf("writes that ran before the commit: %v, want the queued one, then the later one at once", ran)
	}
	if got := probedSteps(t, database); len(got) != 0 {
		t.Fatalf("Send committed the rows %v", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if got := probedSteps(t, database); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("committed rows %v, want [1 2]", got)
	}
}

// TestTheStepsQueuedForTheOwnerRunAsTheTablesOwner: the queue goes long after AsOwner has returned, and a step that was queued
// outside it keeps the role of the request.
func TestTheStepsQueuedForTheOwnerRunAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	const rule ownerrule.Rule = "record who writes"
	requests := storetest.RequestAsReleased(t, storetest.Open(t))
	reader := store.WithViewer(context.Background(), store.Viewer{Person: "alice@example.com", Open: true})
	ctx := store.WithOwnerRules(reader, "PUT /probe", []ownerrule.Rule{rule})
	type step struct {
		name    string
		asOwner bool
	}
	var ran []step
	tells := func(name string) Step {
		return func(b *store.WriteBatch) error {
			b.Queue("the role of "+name, `select current_user::text`).QueryRow(func(row pgx.Row) error {
				var role string
				err := row.Scan(&role)
				ran = append(ran, step{name, role != store.OpenRole})
				return err
			})
			return nil
		}
	}
	queue := func(t *testing.T, ctx context.Context) *Writes {
		t.Helper()
		ran = nil
		_, writes := beginAs(t, ctx, requests, Hooks{})
		queueAll(t, writes, tells("a step before"))
		err := writes.AsOwner(rule, func() error {
			queueAll(t, writes, tells("the owner's step"))
			return writes.AfterWrites(tells("the owner's last step"))
		})
		if err != nil {
			t.Fatalf("queue the owner's steps: %v", err)
		}
		queueAll(t, writes, tells("a step behind"))
		if err := writes.AfterWrites(tells("a last step")); err != nil {
			t.Fatalf("queue a last step: %v", err)
		}
		return writes
	}

	writes := queue(t, ctx)
	if err := writes.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	want := []step{{"a step before", false}, {"the owner's step", true}, {"a step behind", false}, {"the owner's last step", true}, {"a last step", false}}
	if !slices.Equal(ran, want) {
		t.Errorf("the steps ran as %v, want %v", ran, want)
	}
	if err := writes.AsOwner(rule, func() error { t.Error("a queue that went took the owner's steps"); return nil }); !errors.Is(err, ErrSealed) {
		t.Errorf("the owner's steps for a queue that went: %v, want ErrSealed", err)
	}

	undeclared := store.WithOwnerRules(reader, "PUT /probe", nil)
	if err := queue(t, undeclared).Commit(undeclared); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("a commit of the owner's steps under a rule that the route does not declare: %v, want ErrOwnerRuleNotDeclared", err)
	}

	_, refused := beginAs(t, ctx, requests, Hooks{})
	reason := errors.New("the repair is refused")
	if err := refused.AsOwner(rule, func() error { return reason }); !errors.Is(err, reason) {
		t.Errorf("AsOwner answers %v, want the refusal of what it ran", err)
	}
}

func TestNowIsTheTransactionsTimeUntilOneIsSeeded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, writes := begin(t, database, Hooks{})
	var started time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatalf("read the transaction's time: %v", err)
	}
	if now, err := writes.Now(ctx); err != nil || !now.Equal(started) {
		t.Fatalf("Now = %v, %v, want the transaction's %v", now, err, started)
	}
	seeded := started.Add(-time.Hour)
	writes.SeedNow(seeded)
	if now, err := writes.Now(ctx); err != nil || !now.Equal(started) {
		t.Fatalf("Now after a late seed = %v, %v, want the time already answered, %v", now, err, started)
	}
	_, other := begin(t, database, Hooks{})
	other.SeedNow(seeded)
	if now, err := other.Now(ctx); err != nil || !now.Equal(seeded) {
		t.Fatalf("Now of a seeded queue = %v, %v, want the seed %v", now, err, seeded)
	}
}
