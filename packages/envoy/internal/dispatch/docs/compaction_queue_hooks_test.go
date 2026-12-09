//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Writes through a room and joined writes leave, once the queue has checked their document, the
// fold-point row and every row younger than the tail: the queue folds a document with at least
// compactMinRows rows older than the tail after its first, and leaves each younger row as written,
// byte for byte and under the transaction that wrote it. Each way of writing notes the document
// itself, so a document written only one way is compacted too.
func TestTheCompactionQueueFoldsTheOldRowsOfADocumentItsWritesNoted(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent"}
	for _, writers := range []struct {
		name  string
		write func(t *testing.T, service *Service, artifactID string, index int)
	}{
		{"browser edits", func(t *testing.T, service *Service, artifactID string, index int) {
			editLiveTree(t, service, artifactID, appendBlocks(t, fmt.Sprintf("Paragraph %d.\n", index)))
		}},
		{"joined writes", func(t *testing.T, service *Service, artifactID string, index int) {
			if _, err := joinedReplaceText(service, artifactID, fmt.Sprintf("Replaced %d.\n", index), agent); err != nil {
				t.Fatalf("joined write %d: %v", index, err)
			}
		}},
		{"browser edits and joined writes", func(t *testing.T, service *Service, artifactID string, index int) {
			if index%2 == 0 {
				editLiveTree(t, service, artifactID, appendBlocks(t, fmt.Sprintf("Paragraph %d.\n", index)))
			} else if _, err := joinedReplaceText(service, artifactID, fmt.Sprintf("Replaced %d.\n", index), agent); err != nil {
				t.Fatalf("joined write %d: %v", index, err)
			}
		}},
	} {
		t.Run(writers.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			steps := quickCompactionQueue(service, 50*time.Millisecond)
			seedServiceText(t, service, artifactID, "First.\n")
			for index := range 20 {
				writers.write(t, service, artifactID, index)
			}
			waitForLandedAppends(t, service, artifactID)
			steps.await(t, artifactID, 0, "the queue's first check of the young rows", func(step compactionStepRecord) bool {
				return step.next.kind == compactionLater
			})
			// The queue checks a noted room at once here, so the notes of the writes below would
			// let it compact before the rows it folds are read. It is held from here until they are,
			// which drops what it holds and every note meanwhile; the document is then noted as
			// the writes' commits noted it.
			resume := service.compactions.hold(context.Background())
			old := storedRows(t, service.store, artifactID)
			if len(old) < 1+compactMinRows {
				t.Fatalf("the writes stored %d rows, want at least %d", len(old), 1+compactMinRows)
			}
			ageUpdatesThrough(t, service.store, artifactID, everyVersion, 5*time.Minute)
			for index := 20; index < 22; index++ {
				writers.write(t, service, artifactID, index)
			}
			waitForLandedAppends(t, service, artifactID)
			before, cursor := storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
			reading := storedReading(t, NewPgVersioned(service.store), artifactID)
			foldPoint := old[len(old)-1].version

			from := steps.count()
			resume()
			service.compactions.note(artifactID)
			steps.await(t, artifactID, from, "the queue to compact the document", func(step compactionStepRecord) bool {
				return step.next.kind == compactionAgain
			})
			steps.await(t, artifactID, from, "the queue's check after the compaction", func(step compactionStepRecord) bool {
				return step.next.kind == compactionLater
			})
			requireCompactedFrom(t, service.store, artifactID, before, foldPoint, cursor)
			if got := storedReading(t, NewPgVersioned(service.store), artifactID); got != reading {
				t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
			}
		})
	}
}

// Quiesce waits for the queue's compaction in flight, takes no note while it runs and drops what the
// queue held, and the queue takes notes again once it returns.
func TestQuiesceWaitsForTheCompactionQueueAndReopensIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	young := storeAgedRows(t, database, 4, 0)
	later := storeAgedRows(t, database, 4, 20*time.Minute)
	held, release := holdCompactionFold(t, persist, compacting)

	if _, err := persist.Load(context.Background(), young); err != nil {
		t.Fatalf("load the young document: %v", err)
	}
	steps.await(t, young, 0, "the queue's check of the young document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	if _, err := persist.Load(context.Background(), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	<-held
	quiesced := make(chan error, 1)
	go func() { quiesced <- service.Quiesce(context.Background()) }()
	waitFor(t, 10*time.Second, "Quiesce to pause the queue", func() bool {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return service.compactions.pause.held()
	})
	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document: %v", err)
	}
	if queueHolds(service, later) {
		t.Fatal("the queue took a note while Quiesce ran")
	}
	select {
	case err := <-quiesced:
		t.Fatalf("Quiesce returned (%v) while the queue's compaction was inside its fold", err)
	case <-time.After(200 * time.Millisecond):
	}

	release()
	select {
	case err := <-quiesced:
		if err != nil {
			t.Fatalf("quiesce: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Quiesce did not return once the queue's compaction was released")
	}
	if rows := storedUpdateCount(t, database, compacting); rows != 1 {
		t.Fatalf("the document held %d rows when Quiesce returned, want the compaction in flight committed", rows)
	}
	service.compactions.mu.Lock()
	queued := len(service.compactions.rooms)
	service.compactions.mu.Unlock()
	if queued != 0 {
		t.Fatalf("the queue holds %d documents after Quiesce, want none", queued)
	}

	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document after Quiesce: %v", err)
	}
	waitFor(t, 30*time.Second, "the queue to compact a document noted after Quiesce", func() bool {
		return storedUpdateCount(t, database, later) == 1
	})
}

// The decisions step's dry runs, restore-answered-asks' and convert-decisions' (RunByHand with
// dryRun), leave every row of the documents' storage as stored (storetest.DocumentStorage),
// through the moment the compaction of what they read comes due and through their document
// service's Shutdown. Each dry run loads DOC-1's spec (newConversionIssue), whose rows are an hour
// old on the database's clock, and a load notes its document to its service's compaction queue
// (PgVersioned.loadStored), whose compaction commits on a transaction of its own, which no rollback
// of the dry run's reaches. A service built as the dry run builds it (Deps.NoCompactionQueue)
// schedules none; a service whose queue runs is refused the dry run before it reads anything
// (ErrDryRunSchedulesCompaction). In each case the fake clock the service runs on is moved past
// the queue's first check of every document the case noted, the test waits until the queue has
// run each one's steps to their end, and the service is then shut down. The last case is the
// control: a load of the spec, as a dry run's cold fork makes it (coldFork), through a service
// whose queue runs, folds the spec into its head once the fake reaches that check, so the first
// two cases' rows standing as stored are their services scheduling nothing, not a drive that
// missed a compaction.
func TestDecisionDryRunsLeaveDocumentStorageUnchanged(t *testing.T) {
	t.Parallel()
	dryRuns := func(t *testing.T, _ *restoreIssue, step *DecisionStep, _ *Service) {
		for _, convert := range []bool{false, true} {
			pass, err := step.RunByHand(context.Background(), "DOC", convert, true)
			if err != nil || len(pass.Left) > 0 || len(pass.Failed) > 0 || len(pass.Done) != 1 || len(pass.Done[0].Restored) != 2 || pass.Done[0].Retired != convert {
				t.Fatalf("the dry run converting %t answered %v, touched %+v, left %+v and failed %+v; want DOC-1 touched, its two answered asks restored and its decisions document retired by the conversion alone",
					convert, err, pass.Done, pass.Left, pass.Failed)
			}
		}
	}
	for _, test := range []struct {
		name              string
		noCompactionQueue bool
		// run is what the case does through its service.
		run func(t *testing.T, issue *restoreIssue, step *DecisionStep, service *Service)
		// compacts is whether run leaves the service a compaction of the spec to make; the cases
		// that leave none require every row of the storage as stored.
		compacts bool
	}{
		{name: "a dry run through a service built as the dry run builds it", noCompactionQueue: true, run: dryRuns},
		{name: "a dry run through a service whose compaction queue runs is refused", run: func(t *testing.T, _ *restoreIssue, step *DecisionStep, _ *Service) {
			for _, convert := range []bool{false, true} {
				pass, err := step.RunByHand(context.Background(), "DOC", convert, true)
				if !errors.Is(err, ErrDryRunSchedulesCompaction) || len(pass.Done) > 0 || len(pass.Left) > 0 || len(pass.Failed) > 0 {
					t.Fatalf("the dry run converting %t through a service whose compaction queue runs answered %v, touched %+v, left %+v and failed %+v; want ErrDryRunSchedulesCompaction and nothing touched",
						convert, err, pass.Done, pass.Left, pass.Failed)
				}
			}
		}},
		{name: "the control, a load of the spec through a service whose compaction queue runs", run: func(t *testing.T, issue *restoreIssue, _ *DecisionStep, service *Service) {
			loadStored(t, service, issue.spec)
		}, compacts: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			issue, _, _, _ := newConversionIssue(t)
			// The seeding service closes its rooms and drops what its compaction queue held, so
			// nothing of it folds the rows aged below. Phase 1 then states the rows the fixtures
			// wrote below the store, as a server's boot does, since a dry run refuses a database that
			// owes it any (ErrDryRunOwesBackfill).
			if err := issue.service.Quiesce(ctx); err != nil {
				t.Fatalf("quiesce the seeding service: %v", err)
			}
			step := NewDecisionStep(issue.database, "", nil)
			if err := step.Boot(ctx); err != nil {
				t.Fatalf("run the decisions step's first phase: %v", err)
			}
			if _, err := issue.database.Pool.Exec(ctx, `update doc_updates set created_at = now() - interval '1 hour'`); err != nil {
				t.Fatalf("age the documents' rows: %v", err)
			}
			specRows := storedRows(t, issue.database, issue.spec)
			if len(specRows) < 2 {
				t.Fatalf("the spec holds %d rows, want more than one: a load notes only a document with rows to fold", len(specRows))
			}
			before := storetest.DocumentStorage(t, issue.database)

			start := time.Now()
			fake := clocktest.New(start)
			service := New(Deps{Store: issue.database, Events: events.NewBroker(), Origins: testOrigins, Clock: fake, NoCompactionQueue: test.noCompactionQueue})
			testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
			service.SetFormGate(formKept)
			steps := recordCompactionSteps(service)
			step.UseDocuments(service)
			test.run(t, issue, step, service)

			// What the case left its service to do on its own, its compaction queue holds: each
			// document a load noted, due its first check firstCheck from the note on the fake. The
			// fake is moved there once the queue's worker has armed that check, and on to the oldest
			// row's compactMaxTailAge, and the test waits until the queue has run each noted
			// document's steps to their end, so every compaction the service makes on its own by
			// then has committed before the service is shut down and the rows are read.
			noted := queuedRooms(service)
			if len(noted) > 0 {
				fake.AwaitArmedAt(t, "the compaction queue's first check of the documents the row loaded", start.Add(defaultCompactionTiming.firstCheck))
			}
			fake.Advance(compactMaxTailAge)
			for _, room := range noted {
				steps.await(t, room, 0, "the compaction queue to end its steps of "+room, func(step compactionStepRecord) bool {
					return step.next.kind == compactionDone
				})
			}
			if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
				t.Fatalf("shut the row's document service down: %v", err)
			}
			if !test.compacts {
				storetest.RequireDocumentStorageAsStored(t, issue.database, before, "the dry runs, the fake clock's move past their documents' compaction and their service's Shutdown")
				return
			}
			head := specRows[len(specRows)-1].version
			if after := storedRows(t, issue.database, issue.spec); !slices.Contains(noted, issue.spec) || len(after) != 1 || after[0].version != head {
				t.Fatalf("the control's compaction queue held %v and left the spec rows %v, want the spec noted and its %d rows folded into its head %d",
					noted, rowVersions(after), len(specRows), head)
			}
		})
	}
}
