package delivery

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	openHeadsMarked     = "dispatch delivery: marked every issue with an open head after the bind"
	openHeadsNotMarked  = "dispatch delivery: mark every issue with an open head after the bind; it tries again"
	waitingMarkingQuery = `from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like '%check_states_owe(owed.issue_key)%'`
)

func awaitOpenHeadsMarked(t *testing.T, logs func() []map[string]any, times int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the marking of %d binds to end", times), func() (int, bool) {
		marked := len(messagesOf(logs(), openHeadsMarked))
		return marked, marked >= times
	})
}

func storeOpenHeadOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (issue string) {
	t.Helper()
	issue = seedHeadIssue(t, ctx, pool, number)
	storeMarksHead(t, ctx, pool, repo, number, fmt.Sprintf("%040x", number), "open", issue)
	clearMarks(t, ctx, pool)
	return issue
}

type blockedMarks struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	issue   string
	release func()
}

func blockMarksOf(t *testing.T, ctx context.Context, pool *store.Pool, issue string) *blockedMarks {
	t.Helper()
	for _, statement := range []string{
		`create table held_marks (issue_key text primary key)`,
		`create function hold_marks() returns trigger language plpgsql as $$
			begin perform from held_marks where issue_key = new.issue_key for share; return new; end $$`,
		`create trigger hold_marks before insert on check_states_owed for each row execute function hold_marks()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the marks of %s wait: %v\n%s", issue, err, statement)
		}
	}
	if _, err := pool.Exec(ctx, `insert into held_marks values ($1)`, issue); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select from held_marks for update`); err != nil {
		t.Fatalf("hold the marks of %s: %v", issue, err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	t.Cleanup(release)
	return &blockedMarks{t: t, ctx: ctx, pool: pool, issue: issue, release: release}
}

func (b *blockedMarks) count() int {
	b.t.Helper()
	return marksByIssue(b.t, b.ctx, b.pool)[b.issue]
}

func (b *blockedMarks) awaitWaiting() {
	b.t.Helper()
	testwait.Until(b.t, "the marking to wait for the marks of "+b.issue, func() (int, bool) {
		var waiting int
		if err := b.pool.QueryRow(b.ctx, `select count(*) `+waitingMarkingQuery).Scan(&waiting); err != nil {
			b.t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

func (b *blockedMarks) cancelWaiting() {
	b.t.Helper()
	var cancelled int
	if err := b.pool.QueryRow(b.ctx, `select count(pg_cancel_backend(pid)) `+waitingMarkingQuery).Scan(&cancelled); err != nil || cancelled == 0 {
		b.t.Fatalf("cancelled %d markings (%v), want the one that waits", cancelled, err)
	}
}

func (b *blockedMarks) requireMarkedAfterRelease(logs func() []map[string]any) {
	b.t.Helper()
	if marks := b.count(); marks != 0 {
		b.t.Fatalf("%s holds %d marks while its marks are blocked, want none", b.issue, marks)
	}
	b.release()
	awaitOpenHeadsMarked(b.t, logs, 1)
	if marks := b.count(); marks == 0 {
		b.t.Fatalf("%s holds no mark once the marking ended, want its open head marked owed", b.issue)
	}
}

func TestATakeOverDeliversWhileItsMarkingIsBlockedAndEachTakeOverMarks(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	publisher := intakeTestClient(t)
	marks := blockMarksOf(t, ctx, pool, storeOpenHeadOf(t, ctx, pool, marksRepo, 42))
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	process := startIntakeProcessWithDayLongRows(t, pool, testnats.URL(t), nil, func(intake *Intake) { intake.holdClock = holdClock })
	bound := awaitPushBound(t, publisher, "", "the intake never bound its durable beside a blocked marking")
	marks.awaitWaiting()

	const merged = 7
	publishMergedPullRequest(t, publisher, merged)
	waitFor(t, func() bool { return process.fetches(merged) == 1 }, func() string {
		return "the intake handled no event beside its blocked marking: " + consumerState(publisher)
	})
	marks.cancelWaiting()
	testwait.Until(t, "the marking that failed to be logged", func() (int, bool) {
		failed := len(messagesOf(logs(), openHeadsNotMarked))
		return failed, failed == 1
	})
	marks.awaitWaiting()
	marks.requireMarkedAfterRelease(logs)

	clearMarks(t, ctx, pool)
	if err := publisher.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	holdClock.AwaitArmedAt(t, "the intake's check of its durable", start.Add(intakeHoldRenew))
	moveTicks(t, holdClock, durableBindInterval, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != bound.Config.DeliverSubject
	}, func() string { return "the intake never took its lost durable over again: " + consumerState(publisher) })
	awaitOpenHeadsMarked(t, logs, 2)
	if holds := len(messagesOf(logs(), "dispatch delivery: took the intake's hold")); holds != 1 {
		t.Fatalf("the intake took its hold %d times, want both take-overs under one hold", holds)
	}
	if left := marks.count(); left == 0 {
		t.Fatalf("the second take-over under one hold left %s unmarked", marks.issue)
	}
}

func TestAnIntakeThatStopsInItsMarkingEndsItAndLeavesItToTheNextHolder(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	intakeTestClient(t)
	marks := blockMarksOf(t, ctx, pool, storeOpenHeadOf(t, ctx, pool, marksRepo, 43))
	first := startIntakeProcess(t, pool, natsURL, nil)
	marks.awaitWaiting()

	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	first.intake.openHeads.running.Go(func() { <-gate })
	stopped := make(chan struct{})
	go func() {
		first.stop()
		close(stopped)
	}()
	requireStopWaitsForMarking(t, ctx, pool, consumernames.DispatchDeliveryDurable, stopped, open)

	startIntakeProcess(t, pool, natsURL, nil)
	marks.awaitWaiting()
	marks.requireMarkedAfterRelease(logs)
}

func requireStopWaitsForMarking(t *testing.T, ctx context.Context, pool *store.Pool, durable string, stopped <-chan struct{}, end func()) {
	t.Helper()
	testwait.Until(t, "the stopping intake to let its hold go", func() (string, bool) {
		remaining, held, err := duty.Expiry(ctx, pool, intakeHoldName(durable))
		return fmt.Sprintf("held %t for %s, %v", held, remaining, err), err == nil && (!held || remaining <= 0)
	})
	select {
	case <-stopped:
		t.Fatal("the intake's Run returned while a marking of its bind still ran on the pool")
	case <-time.After(200 * time.Millisecond):
	}
	end()
	testwait.Receive(t, "the intake's Run to return once the marking ended", stopped)
}

func TestTheCIIntakeAppliesWhileItsMarkingIsBlocked(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	logs := func() []map[string]any { return loggedRecords(r.logs) }
	marks := blockMarksOf(t, ctx, r.pool, storeOpenHeadOf(t, ctx, r.pool, "octo-org/octo-repo", 44))
	first, stop := r.start()
	marks.awaitWaiting()

	r.awaitAckFloor(r.publishDelivery(contracts.GithubCheckRun, "delivery-beside-marking", checkRunBodyAt(961, fmt.Sprintf("%040x", 961), "success")))
	marks.cancelWaiting()
	testwait.Until(t, "the marking that failed to be logged", func() (int, bool) {
		failed := len(messagesOf(logs(), openHeadsNotMarked))
		return failed, failed == 1
	})
	marks.awaitWaiting()

	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	first.openHeads.running.Go(func() { <-gate })
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	requireStopWaitsForMarking(t, ctx, r.pool, envoybustest.DispatchCIDurable, stopped, open)

	r.start()
	marks.awaitWaiting()
	marks.requireMarkedAfterRelease(logs)
}
