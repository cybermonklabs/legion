//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// No pass reads every issue, whether the loop rests or is woken.
//
// A thousand issues are counted and stamped before the loop starts. After its boot round, the
// loop makes no statement and ends no round over an hour of its clock and more than a minute of
// the real clock: the loop runs on a fake clock (Deps.Clock), so the hour passes when the test
// moves it, and a timer of the real clock, as the minute's tick of the reconciliation before the
// owed table was, is reached only by holding the real clock past it. Its pool's tracer keeps each
// statement whose context carries the loop's mark, so what it keeps is what the loop sent.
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

	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: TestHooks{Enabled: true}, Clock: fake,
		NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	started := time.Now()
	loop := runTaskProgressLoopIn(t, context.WithValue(context.Background(), loopMark{}, true), service)
	var booted loopWait
	for booted.rounds < 1 {
		booted = testwait.Receive(t, "the loop's wait after its boot round", waits)
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("after its boot round the worker reads %s, want %s", got, want)
	}
	boot := len(tracer.statements())
	if boot == 0 {
		t.Fatal("the tracer kept no statement of the boot round, so it would keep none the hour sent either")
	}

	end := fake.Now().Add(time.Hour)
	fake.Advance(time.Hour)
	if booted.ok && !booted.at.After(end) {
		testwait.Receive(t, "the loop's wait after the pass its timer ran", waits)
	}
	testwait.Span(t, time.Until(started.Add(time.Minute+5*time.Second)),
		"a loop at rest leaves no state to wait on; a timer of the real clock, which neither Deps.Clock "+
			"nor synctest.Wait reaches, the loop talking to Postgres, fires only once its minute has passed; "+
			"and no later action of the test shows a round it was not woken for")
	if sent := tracer.statements()[boot:]; len(sent) != 0 {
		t.Fatalf("an hour of the loop's clock and %s of the real one sent %d statements, want none: %v",
			time.Since(started).Round(time.Second), len(sent), sent)
	}
	if booted.ok {
		t.Fatalf("after its boot round the loop waits for a timer at %s, want a rest with none", booted.at.Format(time.RFC3339))
	}
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("an hour of the loop's clock and %s of the real one ran %d rounds after its boot round, want none",
			time.Since(started).Round(time.Second), rounds-1)
	}

	owed := keys[:3]
	for _, key := range owed {
		appendSpecVersion(t, database, key, 2, twoOfThree)
	}
	requireTaskOwed(t, database, "once three versions with no count have committed,", owed...)
	tracer.armed.Store(true)
	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round its wake ran"); rested.rounds != 2 {
		t.Fatalf("once woken the loop rested after %d rounds, want its boot round and the woken one", rested.rounds)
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
	if rested := awaitRest(t, waits, "the loop to rest after the round a wake with nothing owed ran"); rested.rounds != 3 {
		t.Fatalf("woken with nothing owed the loop rested after %d rounds, want 3", rested.rounds)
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
}
