//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (p explainedPlan) relationsRead() []string {
	var relations []string
	p.hasNode(func(node planNode) bool {
		if node.RelationName != "" && node.ActualLoops > 0 && !slices.Contains(relations, node.RelationName) {
			relations = append(relations, node.RelationName)
		}
		return false
	})
	slices.Sort(relations)
	return relations
}

// No pass reads every issue, whether the loop rests or is woken.
//
// A thousand issues are counted and stamped before the loop starts. After its boot round, the
// loop makes no statement and ends no round over an hour on its injected clock and more than
// a minute on Go's synthetic clock. An accidental wall-clock ticker still fires inside the bubble.
// The pool's tracer keeps each statement whose context carries the loop's mark.
//
// Then three of the issues are owed, by versions written with no count, and the loop is woken.
// Each statement the woken pass sends runs first under `explain (analyze)` on its own connection,
// in a savepoint rolled back before it runs (loopTracer), so each plan reads the state the
// statement runs on, the owed rows its transaction has not yet deleted included. Every scan of
// issues in those plans examines at most the three owed issues' rows. A wake with nothing owed
// then sends one statement, which reads task_progress_owed alone.
//
// Control: a statement in the publish, before its write, that counts every issue while
// task_progress_owed holds a row, fails this test on its scan of issues.
func TestNoPassReadsEveryIssueWhileNothingIsOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedCountedIssues(t, database, 1000)
	requireTaskOwed(t, database, "once the counted issues have committed,")

	bounds := publishBoundsOff(testwait.UntilGiveUp(t))
	tracer := &loopTracer{control: tracerControl(bounds)}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	// Initialize the pool's connection and cancellation channel outside the bubble.
	conn, err := traced.Pool.AcquireJudged(context.Background())
	if err != nil {
		t.Fatalf("open the traced connection: %v", err)
	}
	conn.Release()

	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
		_, logger := testLogger(slog.LevelInfo)
		service := New(Deps{
			Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake,
			NoCompactionQueue: true,
		})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		waits := make(chan loopWait, 64)
		service.taskProgressTest = &taskProgressTest{bounds: bounds, taskProgressSeams: taskProgressSeams{waiting: recordWaits(service, waits)}}
		loop := runTaskProgressLoopIn(t, context.WithValue(t.Context(), loopMark{}, true), service)
		lastWait := func() loopWait {
			synctest.Wait()
			var wait loopWait
			for {
				select {
				case wait = <-waits:
				default:
					return wait
				}
			}
		}
		booted := lastWait()
		if booted.rounds != 1 {
			t.Fatalf("the loop reported a wait after %d rounds, want its boot round", booted.rounds)
		}
		if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
			t.Fatalf("after its boot round the worker reads %s, want %s", got, want)
		}
		boot := len(tracer.statements())
		if boot == 0 {
			t.Fatal("the tracer kept no statement of the boot round, so it would keep none the hour sent either")
		}

		fake.Advance(time.Hour)
		// This sleep advances only the bubble's clock. Wait for any work it woke to finish.
		time.Sleep(time.Minute + 5*time.Second)
		synctest.Wait()
		if sent := tracer.statements()[boot:]; len(sent) != 0 {
			t.Fatalf("an hour of the loop's clock and a minute of Go time sent %d statements, want none: %v", len(sent), sent)
		}
		if booted.ok {
			t.Fatalf("after its boot round the loop waits for a timer at %s, want a rest with none", booted.at.Format(time.RFC3339))
		}
		if rounds := readWorker(t, service).Rounds; rounds != 1 {
			t.Fatalf("an hour of the loop's clock and a minute of Go time ran %d rounds after its boot round, want none", rounds-1)
		}

		owed := keys[:3]
		for _, key := range owed {
			appendSpecVersion(t, database, key, 2, twoOfThree)
		}
		requireTaskOwed(t, database, "once three versions with no count have committed,", owed...)
		tracer.armed.Store(true)
		loop.wake()
		if rested := lastWait(); rested.ok || rested.rounds != 2 {
			t.Fatalf("once woken the loop waited after %d rounds, timer=%t; want two rounds and no timer", rested.rounds, rested.ok)
		}
		for _, key := range owed {
			requireCounted(t, database, key, 2, 3, 2)
		}
		woken, failures := tracer.since(0)
		if len(failures) > 0 {
			t.Fatalf("explaining the woken pass's statements failed: %v", failures)
		}
		if len(woken) == 0 {
			t.Fatal("the tracer explained no statement of the woken pass")
		}
		for _, statement := range woken {
			if read, scans := statement.plan.rowsRead("issues"); read > float64(len(owed)) {
				t.Errorf("a statement of the woken pass examined %v rows of issues through %v, want at most the %d owed: %s\n%s",
					read, scans, len(owed), statement.sql, statement.plan.text)
			}
		}

		first := tracer.count()
		loop.wake()
		if rested := lastWait(); rested.ok || rested.rounds != 3 {
			t.Fatalf("woken with nothing owed the loop waited after %d rounds, timer=%t; want three rounds and no timer", rested.rounds, rested.ok)
		}
		idle, failures := tracer.since(first)
		if len(failures) > 0 {
			t.Fatalf("explaining the statements of the wake with nothing owed failed: %v", failures)
		}
		if len(idle) != 1 {
			t.Fatalf("a wake with nothing owed sent %d statements besides its begin and commit, want the owed table's read alone: %v", len(idle), idle)
		}
		if read := idle[0].plan.relationsRead(); !slices.Equal(read, []string{"task_progress_owed"}) {
			t.Errorf("a wake with nothing owed read %v, want task_progress_owed alone: %s\n%s", read, idle[0].sql, idle[0].plan.text)
		}
	})
}
