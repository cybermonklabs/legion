package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< ours
// A load notes the document it read, through a room's load or a cold read, and the queue compacts
// it exactly when it is due: at least compactMinRows rows older than the tail after its first row,
// or any row after its first older than compactMaxTailAge. A document that is not due keeps its
// rows as stored, and is checked again when it will be.
||||||| base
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
			resume := service.compactions.pause(context.Background())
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

// A load notes the document it read, through a room's load or a cold read, and the queue compacts
// it exactly when it is due: at least compactMinRows rows older than the tail after its first row,
// or any row after its first older than compactMaxTailAge. A document that is not due keeps its
// rows as stored, and is checked again when it will be.
=======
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
			resume := service.compactions.pause(context.Background())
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

// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestTheCompactionQueueCompactsALoadedDocumentOnlyWhenItIsDue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	loads := map[string]func(t *testing.T, artifactID string){
		"a room load": func(t *testing.T, artifactID string) { liveTree(t, service, artifactID) },
		"a cold read": func(t *testing.T, artifactID string) {
			if _, err := service.Text(context.Background(), artifactID); err != nil {
				t.Fatalf("read the document: %v", err)
			}
		},
	}
	for _, test := range []struct {
		name  string
		rows  int
		age   time.Duration
		dueIn time.Duration
	}{
		{name: "nine rows five minutes old after the first", rows: 10, age: 5 * time.Minute, dueIn: 10 * time.Minute},
		{name: "fifteen rows five minutes old after the first", rows: 16, age: 5 * time.Minute, dueIn: 10 * time.Minute},
		{name: "sixteen rows five minutes old after the first", rows: 17, age: 5 * time.Minute},
		{name: "twenty rows a minute old after the first", rows: 21, age: time.Minute, dueIn: time.Minute},
		{name: "two rows twenty minutes old after the first", rows: 3, age: 20 * time.Minute},
	} {
		for loadName, load := range loads {
			t.Run(test.name+" noted by "+loadName, func(t *testing.T) {
				artifactID := storeAgedRows(t, database, test.rows, test.age)
				before := storedRows(t, database, artifactID)
				reading := storedReading(t, NewPgVersioned(database), artifactID)
				from := steps.count()
				load(t, artifactID)
				if test.dueIn == 0 {
					steps.await(t, artifactID, from, "the queue to compact the due document", func(step compactionStepRecord) bool {
						return step.next.kind == compactionAgain
					})
					steps.await(t, artifactID, from, "the queue to drop the compacted document", func(step compactionStepRecord) bool {
						return step.next.kind == compactionDone
					})
					after := storedRows(t, database, artifactID)
					if len(after) != 1 || after[0].version != before[len(before)-1].version {
						t.Fatalf("the compacted document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
					}
					if got := storedReading(t, NewPgVersioned(database), artifactID); got != reading {
						t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
					}
					return
				}
				step := steps.await(t, artifactID, from, "the queue's check of the document", func(step compactionStepRecord) bool {
					return step.next.kind == compactionLater
				})
				if wait := step.next.after; wait > test.dueIn || wait < test.dueIn-30*time.Second {
					t.Fatalf("the queue checks the document again in %s, want about %s, when it is due", wait, test.dueIn)
				}
				requireRowsAsStored(t, database, artifactID, before)
			})
		}
	}
}

<<<<<<< ours
// A document whose rows are all younger than the tail is checked again when they come of age: the
// queue schedules it for when its oldest row after the first passes compactMaxTailAge, and that
// check compacts it.
||||||| base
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
		run               func(t *testing.T, issue *restoreIssue, step *DecisionStep, service *Service)
		compacts          bool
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

// A document whose rows are all younger than the tail is checked again when they come of age: the
// queue schedules it for when its oldest row after the first passes compactMaxTailAge, and that
// check compacts it.
=======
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
		run               func(t *testing.T, issue *restoreIssue, step *DecisionStep, service *Service)
		compacts          bool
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

// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestTheCompactionQueueComesBackToADocumentWhenItsRowsComeOfAge(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	seedServiceText(t, service, artifactID, "First.\n")
	for _, paragraph := range []string{"Second.\n", "Third.\n", "Fourth.\n"} {
		editLiveTree(t, service, artifactID, appendBlocks(t, paragraph))
	}
	waitForLandedAppends(t, service, artifactID)
	step := steps.await(t, artifactID, 0, "the queue's check of the young rows", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	if wait := step.next.after; wait > compactMaxTailAge || wait < compactMaxTailAge-time.Minute {
		t.Fatalf("the queue checks the young rows again in %s, want about %s", wait, compactMaxTailAge)
	}
	waitFor(t, 10*time.Second, "the queue to schedule the young rows' check", func() bool {
		return queueWaitsOn(service, artifactID)
	})
	before := storedRows(t, service.store, artifactID)

	ageUpdatesThrough(t, service.store, artifactID, everyVersion, compactMaxTailAge+time.Minute)
	from := steps.count()
	recheckNow(service)
	steps.await(t, artifactID, from, "the queue to compact the rows come of age", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	after := storedRows(t, service.store, artifactID)
	if len(after) != 1 || after[0].version != before[len(before)-1].version {
		t.Fatalf("the compacted document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCompactionQueueRetriesACompactionAPruneDropped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	backoff := 50 * time.Millisecond
	steps := quickCompactionQueue(service, backoff)
	artifactID := storeAgedRows(t, database, 6, 20*time.Minute)
	var pruned LoadedDocument
	duringCompactionFold(persist, artifactID, func() {
		if err := persist.PruneAfter(context.Background(), artifactID, 4, nil); err != nil {
			t.Errorf("prune to version 4: %v", err)
		}
		var err error
		if pruned, err = NewPgVersioned(database).LoadDocument(context.Background(), artifactID); err != nil {
			t.Errorf("load the pruned document: %v", err)
		}
	})

	if _, err := persist.Load(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	steps.await(t, artifactID, 0, "the queue to drop the compacted document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionDone
	})
	got := steps.of(artifactID)
	want := []compactionStepRecord{
		{room: artifactID, next: compactionNext{kind: compactionRetry}},
		{room: artifactID, retry: backoff, next: compactionNext{kind: compactionAgain}},
		{room: artifactID, next: compactionNext{kind: compactionDone}},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the queue's steps = %v, want the dropped compaction retried after %s and then compacted: %v", got, backoff, want)
	}
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != 4 {
		t.Fatalf("the document holds rows %v after the retry, want the pruned rows folded into version 4", rowVersions(after))
	}
	prunedReading := docMarkdown(pruned.Doc) + "\n" + rawReading(t, pruned.Doc)
	if reading := storedReading(t, NewPgVersioned(database), artifactID); reading != prunedReading {
		t.Fatalf("the document reads\n%s\nwant the pruned one\n%s", reading, prunedReading)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCompactionQueueRetriesABusyDocumentUntilItsLockIsFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	backoff := 20 * time.Millisecond
	steps := quickCompactionQueue(service, backoff)
	artifactID := storeAgedRows(t, database, 4, 20*time.Minute)
	before := storedRows(t, database, artifactID)
	unlock := holdDocumentLock(t, database, artifactID)

	loadStored(t, service, artifactID)
	steps.await(t, artifactID, 0, "four retries of the busy document", func(step compactionStepRecord) bool {
		return step.retry == 4*backoff && step.next.kind == compactionRetry
	})
	requireRowsAsStored(t, database, artifactID, before)
	var retries []time.Duration
	for _, step := range steps.of(artifactID) {
		retries = append(retries, step.retry)
	}
	if want := []time.Duration{0, backoff, 2 * backoff, 4 * backoff}; fmt.Sprint(retries[:4]) != fmt.Sprint(want) {
		t.Fatalf("the busy document's steps ran after backoffs %v, want %v", retries, want)
	}

	from := steps.count()
	unlock()
	steps.await(t, artifactID, from, "the retry after the lock is free to compact", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != before[len(before)-1].version {
		t.Fatalf("the document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCompactionQueueComesBackToARetriedDocumentWhenItsYoungRowsComeDue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 20*time.Millisecond)
	artifactID := storeAgedRows(t, database, 4, 20*time.Minute)
	unlock := holdDocumentLock(t, database, artifactID)

	release := holdAfterStep(t, service, artifactID, func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionRetry
	})
	loadStored(t, service, artifactID)
	steps.await(t, artifactID, 0, "a retry of the busy document", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionRetry
	})
	ageUpdatesThrough(t, database, artifactID, everyVersion, 0)
	young := storedRows(t, database, artifactID)
	release()
	step := steps.await(t, artifactID, 0, "the retry that finds no old row to check the document again later", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionLater
	})
	if wait := step.next.after; wait > compactMaxTailAge || wait < compactMaxTailAge-time.Minute {
		t.Fatalf("the queue checks the young rows again in %s, want about %s, when they are due", wait, compactMaxTailAge)
	}
	waitFor(t, 10*time.Second, "the queue to schedule the document's check", func() bool {
		return queueWaitsOn(service, artifactID)
	})
	requireRowsAsStored(t, database, artifactID, young)

	unlock()
	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	from := steps.count()
	recheckNow(service)
	steps.await(t, artifactID, from, "the check once the rows are due to compact them", func(step compactionStepRecord) bool {
		return step.retry == 0 && step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != young[len(young)-1].version {
		t.Fatalf("the document holds rows %v, want the head %d alone", rowVersions(after), young[len(young)-1].version)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCompactionQueueKeepsANoteThatComesWhileItsDocumentsStepRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	artifactID := createDocument(t, database, "renoted")
	writer := newProofHistory(t, 101)
	appendUpdates(t, NewPgVersioned(database), artifactID, writer.write("Row 0.\n"), writer.write("Row 1.\n"), writer.write("Row 2.\n"))
	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	late := writer.write("Row 3.\n")
	appended := make(chan error, 1)
	var once sync.Once
	record := service.compactions.afterStep
	service.compactions.afterStep = func(room string, retry time.Duration, next compactionNext) {
		if room == artifactID && next.kind == compactionDone {
			once.Do(func() {
				_, err := persist.AppendUpdate(context.Background(), artifactID, late)
				appended <- err
			})
		}
		record(room, retry, next)
	}

	loadStored(t, service, artifactID)
	steps.await(t, artifactID, 0, "the queue to compact the document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	steps.await(t, artifactID, 0, "the check after the compaction to find no row after the first", func(step compactionStepRecord) bool {
		return step.next.kind == compactionDone
	})
	if err := <-appended; err != nil {
		t.Fatalf("append while the step was in flight: %v", err)
	}
	step := steps.await(t, artifactID, 0, "the check the note in flight queued", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	if wait := step.next.after; wait > compactMaxTailAge || wait < compactMaxTailAge-time.Minute {
		t.Fatalf("the queue checks the appended row again in %s, want about %s, when it is due", wait, compactMaxTailAge)
	}
	waitFor(t, 10*time.Second, "the queue to schedule the document's check", func() bool {
		return queueWaitsOn(service, artifactID)
	})
	before := storedRows(t, database, artifactID)
	if len(before) != 2 {
		t.Fatalf("the document holds rows %v, want the compacted row and the appended one", rowVersions(before))
	}

	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	from := steps.count()
	recheckNow(service)
	steps.await(t, artifactID, from, "the check once the appended row is due to compact it", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != before[1].version {
		t.Fatalf("the document holds rows %v, want the appended head %d alone", rowVersions(after), before[1].version)
	}
}

// If this test fails because it is brittle, delete it.
func TestABurstAfterAQuietCheckBringsTheDocumentsCheckForward(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	artifactID := createDocument(t, database, "burst")
	writer := newProofHistory(t, 101)
	quiet := NewPgVersioned(database)
	for index := range 4 {
		appendUpdates(t, quiet, artifactID, writer.write(fmt.Sprintf("Quiet %d.\n", index)))
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, 5*time.Minute)

	loadStored(t, service, artifactID)
	step := steps.await(t, artifactID, 0, "the quiet check", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	if wait := step.next.after; wait < 9*time.Minute {
		t.Fatalf("the quiet check schedules the next in %s, want about 10 minutes, the oldest row's age rule", wait)
	}
	waitFor(t, 10*time.Second, "the queue to schedule the quiet document's check", func() bool {
		return queueWaitsOn(service, artifactID)
	})

	from := steps.count()
	for index := range 20 {
		appendUpdates(t, persist, artifactID, writer.write(fmt.Sprintf("Burst %d.\n", index)))
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, 5*time.Minute)
	appendUpdates(t, persist, artifactID, writer.write("Young.\n"))
	steps.await(t, artifactID, from, "a check the burst's notes brought forward to compact it", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 2 {
		t.Fatalf("the document holds rows %v, want the fold point and the young row alone", rowVersions(after))
	}
}

func TestWritesReturnWhileTheCompactionQueueIsInsideTheirDocumentsFold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	persist := service.persistence.(*PgVersioned)
	held, release := holdCompactionFold(t, persist, artifactID)
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	waitForLandedAppends(t, service, artifactID)
	steps.await(t, artifactID, 0, "the queue's check of the young rows", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, 20*time.Minute)
	rows := storedRows(t, service.store, artifactID)
	foldPoint := rows[len(rows)-1].version

	recheckNow(service)
	<-held
	wrote := make(chan error, 1)
	go func() {
		_, err := joinedReplaceText(service, artifactID, "Replaced.\n", model.Actor{Kind: "session", ID: "agent"})
		wrote <- err
	}()
	if err := testwait.Receive(t, "the joined write to return while the queue's compaction was inside its fold", wrote); err != nil {
		t.Fatalf("the joined write: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "After.\n"))
	waitForLandedAppends(t, service, artifactID)
	written, cursor := storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	if len(written) < len(rows)+2 {
		t.Fatalf("the writes stored %d rows over the %d before them, want both of theirs", len(written), len(rows))
	}

	from := steps.count()
	release()
	steps.await(t, artifactID, from, "the held compaction to compact", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	requireCompactedFrom(t, service.store, artifactID, written, foldPoint, cursor)
	if got := docMarkdown(loadDocument(t, persist, artifactID).Doc); got != "Replaced.\n\nAfter.\n" {
		t.Fatalf("the compacted document reads %q, want the joined write's and the browser's", got)
	}
}

func TestShutdownFinishesTheCompactionQueuesCompactionAndStopsItsWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	later := storeAgedRows(t, database, 4, 20*time.Minute)
	untouched := storedRows(t, database, later)
	held, release := holdCompactionFold(t, persist, compacting)

	if _, err := persist.Load(context.Background(), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	<-held
	shutdown := make(chan error, 1)
	ids := make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		shutdown <- service.Shutdown(context.Background())
	}()
	shutdownID := testwait.Receive(t, "Shutdown's goroutine to start", ids)
	waitFor(t, 10*time.Second, "Shutdown to stop the queue's intake", func() bool {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return service.compactions.shut
	})
	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document: %v", err)
	}
	if queueHolds(service, later) {
		t.Fatal("the queue took a note after Shutdown began")
	}
	own := fmt.Sprintf("goroutine %d ", shutdownID)
	testwait.Until(t, "Shutdown to wait for the queue's worker while the queue's compaction was inside its fold", func() (string, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) while the queue's compaction was inside its fold", err)
		default:
		}
		var trace string
		for _, each := range goroutinetest.Traces() {
			if strings.HasPrefix(each, own) {
				trace = each
				break
			}
		}
		header, frames, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(header, " [select") && strings.Contains(frames, "(*compactionQueue).awaitStopped(")
	})

	release()
	if err := testwait.Receive(t, "Shutdown to return once the queue's compaction was released", shutdown); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	select {
	case <-service.compactions.done:
	default:
		t.Fatal("the queue's worker is still running after Shutdown returned")
	}
	if rows := storedUpdateCount(t, database, compacting); rows != 1 {
		t.Fatalf("the document held %d rows when Shutdown returned, want the compaction in flight committed", rows)
	}
	if got := steps.of(compacting); len(got) != 1 || got[0].next.kind != compactionAgain {
		t.Fatalf("the queue's steps of the compacted document = %v, want its one compaction and no check after Shutdown", got)
	}
	requireRowsAsStored(t, database, later, untouched)
}

<<<<<<< ours
// The rooms Shutdown closes compact as they close, and leave every row younger than the tail as
// written, byte for byte and under the transaction that wrote it.
||||||| base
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
		return service.compactions.paused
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

// The rooms Shutdown closes compact as they close, and leave every row younger than the tail as
// written, byte for byte and under the transaction that wrote it.
=======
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
		return service.compactions.paused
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

// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestShutdownsCompactionLeavesTheYoungRowsAsWritten(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	waitForLandedAppends(t, service, artifactID)
	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	old := storedRows(t, database, artifactID)
	editLiveTree(t, service, artifactID, appendBlocks(t, "Third.\n"))
	editLiveTree(t, service, artifactID, appendBlocks(t, "Fourth.\n"))
	waitForLandedAppends(t, service, artifactID)
	young := storedRows(t, database, artifactID)[len(old):]
	if len(young) < 2 {
		t.Fatalf("the young edits stored %d rows, want two", len(young))
	}

	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	after := storedRows(t, database, artifactID)
	if after[0].version != old[len(old)-1].version {
		t.Fatalf("the document holds rows %v after Shutdown, want the old rows folded into version %d", rowVersions(after), old[len(old)-1].version)
	}
	for _, row := range young {
		found := false
		for _, stands := range after {
			found = found || sameRow(stands, row)
		}
		if !found {
			t.Fatalf("young row %d was rewritten or deleted at Shutdown; rows now %v", row.version, rowVersions(after))
		}
	}
}

type compactionStepRecord struct {
	room  string
	retry time.Duration
	next  compactionNext
}

type compactionSteps struct {
	mu    sync.Mutex
	steps []compactionStepRecord
}

func quickCompactionQueue(service *Service, backoff time.Duration) *compactionSteps {
	steps := recordCompactionSteps(service)
	q := service.compactions
	q.mu.Lock()
	q.timing = compactionTiming{backoff: backoff, backoffCap: 4 * backoff}
	q.mu.Unlock()
	return steps
}

func recordCompactionSteps(service *Service) *compactionSteps {
	steps := &compactionSteps{}
	service.compactions.afterStep = func(room string, retry time.Duration, next compactionNext) {
		steps.mu.Lock()
		defer steps.mu.Unlock()
		steps.steps = append(steps.steps, compactionStepRecord{room: room, retry: retry, next: next})
	}
	return steps
}

func (s *compactionSteps) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steps)
}

func (s *compactionSteps) of(room string) []compactionStepRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var steps []compactionStepRecord
	for _, step := range s.steps {
		if step.room == room {
			steps = append(steps, step)
		}
	}
	return steps
}

func (s *compactionSteps) await(t *testing.T, room string, from int, description string, want func(compactionStepRecord) bool) compactionStepRecord {
	t.Helper()
	var found compactionStepRecord
	if !testwait.Holds(30*time.Second, 5*time.Millisecond, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, step := range s.steps[min(from, len(s.steps)):] {
			if step.room == room && want(step) {
				found = step
				return true
			}
		}
		return false
	}) {
		s.gaveUp(t, room, description)
	}
	return found
}

func (s *compactionSteps) gaveUp(t *testing.T, room, description string) {
	t.Helper()
	for index, step := range s.of(room) {
		t.Logf("the queue's step %d of the room: retry %s, next %+v", index, step.retry, step.next)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func recheckNow(service *Service) {
	q := service.compactions
	q.mu.Lock()
	now := time.Now()
	for _, entry := range q.due {
		entry.at = now
	}
	q.mu.Unlock()
	q.signal()
}

func queueHolds(service *Service, room string) bool {
	service.compactions.mu.Lock()
	defer service.compactions.mu.Unlock()
	return service.compactions.rooms[room] != nil
}

func queuedRooms(service *Service) []string {
	q := service.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Sorted(maps.Keys(q.rooms))
}

func queueWaitsOn(service *Service, room string) bool {
	q := service.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, entry := range q.due {
		if entry.room == room {
			return true
		}
	}
	return false
}

func holdCompactionFold(t *testing.T, versioned *PgVersioned, artifactID string) (<-chan struct{}, func()) {
	t.Helper()
	held, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	testcleanup.Add(t, release)
	duringCompactionFold(versioned, artifactID, func() {
		close(held)
		<-released
	})
	return held, release
}

func holdAfterStep(t *testing.T, service *Service, room string, want func(compactionStepRecord) bool) func() {
	t.Helper()
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	q := service.compactions
	record := q.afterStep
	holding := false
	q.afterStep = func(stepRoom string, retry time.Duration, next compactionNext) {
		record(stepRoom, retry, next)
		if holding || stepRoom != room || !want(compactionStepRecord{room: stepRoom, retry: retry, next: next}) {
			return
		}
		holding = true
		<-released
	}
	return release
}

func storeAgedRows(t *testing.T, database *store.Store, rows int, age time.Duration) string {
	t.Helper()
	artifactID := createDocument(t, database, "aged")
	versioned := NewPgVersioned(database)
	writer := newProofHistory(t, 101)
	for index := range rows {
		appendUpdates(t, versioned, artifactID, writer.write(fmt.Sprintf("Row %d.\n", index)))
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, age)
	return artifactID
}

func loadStored(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if _, err := service.persistence.Load(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document: %v", err)
	}
}
