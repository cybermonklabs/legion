package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Writes through a room and joined writes leave, once the queue has checked their document, the
// fold-point row and every row younger than the tail: the queue folds a document with at least
// compactMinRows rows older than the tail after its first, and leaves each younger row as written,
// byte for byte and under the transaction that wrote it. Each way of writing notes the document
// itself, so a document written only one way is compacted too. Each way writes a document of its
// own, on an issue of its own, through a service of its own, so the three run beside each other on
// one database, which the test sets up once with their documents.
func TestTheCompactionQueueFoldsTheOldRowsOfADocumentItsWritesNoted(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent"}
	database := storetest.Open(t)
	for issue, writers := range []struct {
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
		artifactID := createIssueDocument(t, database, issue+1, "# First")
		t.Run(writers.name, func(t *testing.T) {
			t.Parallel()
			service := newQueueTestService(t, database, nil)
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
			var resume func()
			testwait.Returns(t, "the queue's pause to wait for its step in flight", func() {
				resume = service.compactions.pause(context.Background())
			})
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
// rows as stored, and is checked again when it will be. Each case loads a document of its own, so
// the cases run beside each other on the one service. The service runs on a fake that nothing
// moves: the queue checks a noted document at once and checks a compacted one again at once, so
// no step the cases read waits on the clock, and no bound of a load on it ends.
func TestTheCompactionQueueCompactsALoadedDocumentOnlyWhenItIsDue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newQueueTestService(t, database, clocktest.New(queueClockStart))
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
		name string
		rows int
		age  time.Duration
		// dueIn is how long until the document is due, zero for one due now.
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
				t.Parallel()
				// The check reads the rows' age on the database's clock, read here before they are
				// stored and aged, and again once the check's step is recorded.
				aged := databaseClock(t, database)
				artifactID := storeAgedRows(t, database, test.rows, test.age)
				before := storedRows(t, database, artifactID)
				reading := storedReading(t, NewPgVersioned(database), artifactID)
				from := steps.count()
				load(t, artifactID)
				step := steps.await(t, artifactID, from, "the queue's check of the document", func(step compactionStepRecord) bool {
					return step.next.kind == compactionLater || step.next.kind == compactionAgain
				})
				if step.next.kind == compactionAgain {
					// The document is due dueIn after its rows were aged, so a stall that long between
					// the aging and the check makes it due, and the compaction is then the one it is
					// owed; one that comes before dueIn has passed on that clock comes early.
					if passed := databaseClock(t, database).Sub(aged); passed < test.dueIn {
						t.Fatalf("the queue compacted the document %s after its rows were aged, before it was due %s after", passed, test.dueIn)
					}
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
				if test.dueIn == 0 {
					t.Fatalf("the queue checks the due document again in %s rather than compacting it", step.next.after)
				}
				requireDueIn(t, database, "the document", step.next.after, test.dueIn, aged)
				requireRowsAsStored(t, database, artifactID, before)
			})
		}
	}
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

// A document whose rows are all younger than the tail is checked again when they come of age: the
// queue schedules it for when its oldest row after the first passes compactMaxTailAge, and that
// check compacts it. The queue waits for that check on the service's clock, a fake the test moves
// to the check's time once the queue waits on it.
func TestTheCompactionQueueComesBackToADocumentWhenItsRowsComeOfAge(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newQueueTestService(t, database, fake)
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	// The rows are written, each created on the database's clock, after this read of it.
	written := databaseClock(t, database)
	seedServiceText(t, service, artifactID, "First.\n")
	for _, paragraph := range []string{"Second.\n", "Third.\n", "Fourth.\n"} {
		editLiveTree(t, service, artifactID, appendBlocks(t, paragraph))
	}
	waitForLandedAppends(t, service, artifactID)
	step := steps.await(t, artifactID, 0, "the queue's check of the young rows", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	requireDueIn(t, service.store, "the young rows", step.next.after, compactMaxTailAge, written)
	// Every write noted the document, and each check of it scheduled the next for when it said the
	// rows come of age, the last of them standing. The queue then runs no step until the test moves
	// its clock, so the rows are read and aged between two of its steps.
	next := steps.scheduled(t, fake, service, artifactID)
	if next.last.next.kind != compactionLater || next.wait != next.last.next.after {
		t.Fatalf("the queue checks the young rows again %s after a step that decided %v, want when that check said they are due", next.wait, next.last)
	}
	before := storedRows(t, service.store, artifactID)

	ageUpdatesThrough(t, service.store, artifactID, everyVersion, compactMaxTailAge+time.Minute)
	from := steps.count()
	fake.Set(next.at)
	steps.await(t, artifactID, from, "the queue to compact the rows come of age", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	after := storedRows(t, service.store, artifactID)
	if len(after) != 1 || after[0].version != before[len(before)-1].version {
		t.Fatalf("the compacted document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
	}
}

// A compaction another writer drops - a prune between its read and its write - is retried after the
// queue's backoff, on the service's clock, and the retry folds the rows the prune left.
func TestTheCompactionQueueRetriesACompactionAPruneDropped(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour, Clock: fake})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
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
	if next := steps.stepWhenDue(t, fake, service, artifactID); next.wait != backoff || next.last.next.kind != compactionRetry {
		t.Fatalf("the queue retries the dropped compaction %s after a step that decided %v, want %s after a retry", next.wait, next.last, backoff)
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
	if !slices.Equal(got, want) {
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

// A document whose lock another holder has is retried, the backoff doubling to its cap and staying
// there, each retry that backoff after the step before it on the service's clock, and compacts on
// the first retry after the lock is free.
func TestTheCompactionQueueRetriesABusyDocumentUntilItsLockIsFree(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Clock: fake})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	backoff := 20 * time.Millisecond
	steps := quickCompactionQueue(service, backoff)
	artifactID := storeAgedRows(t, database, 4, 20*time.Minute)
	before := storedRows(t, database, artifactID)
	unlock := holdDocumentLock(t, database, artifactID)

	loadStored(t, service, artifactID)
	for index, want := range []time.Duration{backoff, 2 * backoff, 4 * backoff} {
		if next := steps.stepWhenDue(t, fake, service, artifactID); next.wait != want || next.last.next.kind != compactionRetry {
			t.Fatalf("retry %d of the busy document comes %s after a step that decided %v, want %s after a retry", index+1, next.wait, next.last, want)
		}
	}
	steps.await(t, artifactID, 0, "four retries of the busy document", func(step compactionStepRecord) bool {
		return step.retry == 4*backoff && step.next.kind == compactionRetry
	})
	requireRowsAsStored(t, database, artifactID, before)
	var retries []time.Duration
	for _, step := range steps.of(artifactID) {
		retries = append(retries, step.retry)
	}
	if want := []time.Duration{0, backoff, 2 * backoff, 4 * backoff}; !slices.Equal(retries, want) {
		t.Fatalf("the busy document's steps ran after backoffs %v, want %v", retries, want)
	}

	from := steps.count()
	unlock()
	if next := steps.stepWhenDue(t, fake, service, artifactID); next.wait != 4*backoff || next.last.retry != 4*backoff {
		t.Fatalf("the retry after the lock is free comes %s after a step that decided %v, want the backoff's cap, %s, after a retry under it", next.wait, next.last, 4*backoff)
	}
	steps.await(t, artifactID, from, "the retry after the lock is free to compact", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != before[len(before)-1].version {
		t.Fatalf("the document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
	}
}

// A retry finds the document has no row older than the tail after its first, and the queue stops
// retrying it but does not drop it: the young rows stay as stored, and the queue checks the
// document again for when they come due, which compacts it.
func TestTheCompactionQueueComesBackToARetriedDocumentWhenItsYoungRowsComeDue(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Clock: fake})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	backoff := 20 * time.Millisecond
	steps := quickCompactionQueue(service, backoff)
	artifactID := storeAgedRows(t, database, 4, 20*time.Minute)
	unlock := holdDocumentLock(t, database, artifactID)

	loadStored(t, service, artifactID)
	if next := steps.stepWhenDue(t, fake, service, artifactID); next.wait != backoff || next.last.next.kind != compactionRetry {
		t.Fatalf("the busy document's first retry comes %s after a step that decided %v, want %s after a retry", next.wait, next.last, backoff)
	}
	steps.await(t, artifactID, 0, "a retry of the busy document", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionRetry
	})
	// The rows are made young only between two steps of the queue: a step checks the room
	// (tryCompaction) and then reads its fold point (readCompaction) in a snapshot of its own, so
	// rows made young between those two reads leave the read no fold point, and the step ends the
	// room as done and drops it, which no later note undoes. Once the queue waits on its clock for
	// the second retry it runs no step until the test moves that clock.
	next := steps.scheduled(t, fake, service, artifactID)
	if next.wait != 2*backoff || next.last.retry != backoff || next.last.next.kind != compactionRetry {
		t.Fatalf("the busy document's second retry comes %s after a step that decided %v, want %s after the first retry", next.wait, next.last, 2*backoff)
	}
	aged := databaseClock(t, database)
	ageUpdatesThrough(t, database, artifactID, everyVersion, 0)
	young := storedRows(t, database, artifactID)
	fake.Set(next.at)
	step := steps.await(t, artifactID, 0, "the retry that finds no old row to check the document again later", func(step compactionStepRecord) bool {
		return step.retry > 0 && step.next.kind == compactionLater
	})
	requireDueIn(t, database, "the young rows", step.next.after, compactMaxTailAge, aged)
	requireRowsAsStored(t, database, artifactID, young)

	// The retry that found no old row left the document scheduled for when it said they come due.
	next = steps.scheduled(t, fake, service, artifactID)
	if next.wait != step.next.after || next.last != step {
		t.Fatalf("the queue checks the young rows again %s after a step that decided %v, want %s after the retry that found them young (%v)", next.wait, next.last, step.next.after, step)
	}
	unlock()
	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	from := steps.count()
	fake.Set(next.at)
	steps.await(t, artifactID, from, "the check once the rows are due to compact them", func(step compactionStepRecord) bool {
		return step.retry == 0 && step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != young[len(young)-1].version {
		t.Fatalf("the document holds rows %v, want the head %d alone", rowVersions(after), young[len(young)-1].version)
	}
}

// A note that comes while its document's step runs is kept even when that step drops the document:
// an append that commits as the check after a compaction finds no row after the first has the
// queue check the document again, and once the appended row is due that check compacts it.
func TestTheCompactionQueueKeepsANoteThatComesWhileItsDocumentsStepRuns(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour, Clock: fake})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	artifactID := createDocument(t, database, "renoted")
	writer := newProofHistory(t, 101)
	appendUpdates(t, NewPgVersioned(database), artifactID, writer.write("Row 0.\n"), writer.write("Row 1.\n"), writer.write("Row 2.\n"))
	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	late := writer.write("Row 3.\n")
	// The append runs on the worker after the step that drops the document has decided, before the
	// queue settles that step: the room is still in flight when the append notes it.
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

	// The appended row is created on the database's clock after this read of it.
	noted := databaseClock(t, database)
	loadStored(t, service, artifactID)
	steps.await(t, artifactID, 0, "the queue to compact the document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	steps.await(t, artifactID, 0, "the check after the compaction to find no row after the first", func(step compactionStepRecord) bool {
		return step.next.kind == compactionDone
	})
	if err := testwait.Receive(t, "the append made while the step was in flight", appended); err != nil {
		t.Fatalf("append while the step was in flight: %v", err)
	}
	step := steps.await(t, artifactID, 0, "the check the note in flight queued", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	requireDueIn(t, database, "the appended row", step.next.after, compactMaxTailAge, noted)
	next := steps.scheduled(t, fake, service, artifactID)
	if next.wait != step.next.after || next.last != step {
		t.Fatalf("the queue checks the appended row again %s after a step that decided %v, want %s after the check the note in flight queued (%v)", next.wait, next.last, step.next.after, step)
	}
	before := storedRows(t, database, artifactID)
	if len(before) != 2 {
		t.Fatalf("the document holds rows %v, want the compacted row and the appended one", rowVersions(before))
	}

	ageUpdatesThrough(t, database, artifactID, everyVersion, 20*time.Minute)
	from := steps.count()
	fake.Set(next.at)
	steps.await(t, artifactID, from, "the check once the appended row is due to compact it", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 1 || after[0].version != before[1].version {
		t.Fatalf("the document holds rows %v, want the appended head %d alone", rowVersions(after), before[1].version)
	}
}

// A burst of appends that starts after a quiet check brings the document's check forward: the
// document waits out its oldest row's compactMaxTailAge after a check that found it not due, and
// every append of the burst notes it, so once compactMinRows of the burst's rows are older than the
// tail the next note's check folds them, rather than leaving them all for the 15-minute check. The
// document then holds its fold point, the rows younger than the tail and no older row.
func TestABurstAfterAQuietCheckBringsTheDocumentsCheckForward(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: stagedAhead, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	artifactID := createDocument(t, database, "burst")
	writer := newProofHistory(t, 101)
	quiet := NewPgVersioned(database)
	for index := range 4 {
		appendUpdates(t, quiet, artifactID, writer.write(fmt.Sprintf("Quiet %d.\n", index)))
	}
	// The quiet rows are made five minutes old after this read of the database's clock: the oldest
	// row's age rule makes the document due compactMaxTailAge after its oldest row.
	const quietAge = 5 * time.Minute
	aged := databaseClock(t, database)
	ageUpdatesThrough(t, database, artifactID, everyVersion, quietAge)

	loadStored(t, service, artifactID)
	step := steps.await(t, artifactID, 0, "the quiet check", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	requireDueIn(t, database, "the quiet document", step.next.after, compactMaxTailAge-quietAge, aged)
	testwait.Until(t, "the queue to schedule the quiet document's check", func() (string, bool) {
		waits := queueWaitsOn(service, artifactID)
		return fmt.Sprintf("the queue waits on the document: %t", waits), waits
	})

	// Every note of the burst brings the check forward, so the compaction may come from the check of
	// any of them once the burst is of age, or from the young row's; either leaves the same two rows.
	from := steps.count()
	for index := range 20 {
		appendUpdates(t, persist, artifactID, writer.write(fmt.Sprintf("Burst %d.\n", index)))
	}
	// The burst comes of age, as it does compactTail after it was written.
	ageUpdatesThrough(t, database, artifactID, everyVersion, 5*time.Minute)
	appendUpdates(t, persist, artifactID, writer.write("Young.\n"))
	steps.await(t, artifactID, from, "a check the burst's notes brought forward to compact it", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	if after := storedRows(t, database, artifactID); len(after) != 2 {
		t.Fatalf("the document holds rows %v, want the fold point and the young row alone", rowVersions(after))
	}
}

// The queue's compaction never runs on a request: a joined write and a browser's edit of the
// document each return while the queue's compaction of it is held inside its fold, and the
// compaction then folds the rows it read beneath theirs. The compaction is the check the queue
// scheduled for the young rows, which runs on the service's clock once the test moves it there.
func TestWritesReturnWhileTheCompactionQueueIsInsideTheirDocumentsFold(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(queueClockStart)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newQueueTestService(t, database, fake)
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	persist := service.persistence.(*PgVersioned)
	held, _, release := holdCompactionFold(t, persist, artifactID)
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	waitForLandedAppends(t, service, artifactID)
	steps.await(t, artifactID, 0, "the queue's check of the young rows", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	// Each write noted the document, and each check of it scheduled the next: once the queue waits on
	// its clock for the last of them, no check reads the rows while they are aged.
	next := steps.scheduled(t, fake, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, 20*time.Minute)
	rows := storedRows(t, service.store, artifactID)
	foldPoint := rows[len(rows)-1].version

	fake.Set(next.at)
	testwait.Receive(t, "the queue's compaction to reach its fold", held)
	wrote := make(chan error, 1)
	go func() {
		_, err := joinedReplaceText(service, artifactID, "Replaced.\n", model.Actor{Kind: "session", ID: "agent"})
		wrote <- err
	}()
	if err := testwait.Receive(t, "the joined write to return while the queue's compaction is inside its fold", wrote); err != nil {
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

// Shutdown lets the queue's compaction in flight finish and commit before it returns, takes no note
// once it has begun, and returns only once the queue's worker has. That Shutdown waits is read
// inside Shutdown, as it returns, by the leak check's return hook (observeShutdownReturns): whether
// the test had let the compaction go of its fold by then, the compaction's step had ended and the
// worker had returned (readQueueAt). The goroutine Shutdown runs on reports the return whenever it
// next runs, so a reading it took after the call would let a Shutdown that returned early pass,
// once the fold, the step and the worker had ended before it read.
func TestShutdownFinishesTheCompactionQueuesCompactionAndStopsItsWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: stagedAhead, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	later := storeAgedRows(t, database, 4, 20*time.Minute)
	untouched := storedRows(t, database, later)
	held, released, release := holdCompactionFold(t, persist, compacting)
	// The channel keeps the first Shutdown's reading; the test's end clears the observer before the
	// cleanup's Shutdown runs.
	atReturn := make(chan queueAt, 1)
	observeShutdownReturns(t, service, func(returning *Service) {
		select {
		case atReturn <- readQueueAt(returning, steps, compacting, released):
		default:
		}
	})

	if _, err := persist.Load(context.Background(), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	testwait.Receive(t, "the queue's compaction to reach its fold", held)
	ctx := testwait.Context(t)
	shutdown := returnWhileHeld(func() error { return service.Shutdown(ctx) })
	testwait.Until(t, "Shutdown to stop the queue's intake", func() (string, bool) {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return fmt.Sprintf("the queue's intake shut: %t", service.compactions.shut), service.compactions.shut
	})
	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document: %v", err)
	}
	if queueHolds(service, later) {
		t.Fatal("the queue took a note after Shutdown began")
	}
	select {
	case err := <-shutdown:
		t.Fatalf("Shutdown returned (%v) while the queue's compaction was inside its fold", err)
	default:
	}

	release()
	if err := testwait.Receive(t, "Shutdown to return once the queue's compaction was released", shutdown); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	// The hook read the queue before Shutdown returned, so before its goroutine sent the return.
	var returned queueAt
	select {
	case returned = <-atReturn:
	default:
		t.Fatal("Shutdown returned without the leak check's return hook reading the queue")
	}
	if !returned.afterRelease {
		t.Fatal("Shutdown returned while the queue's compaction was inside its fold")
	}
	if got := returned.compacted; len(got) != 1 || got[0].next.kind != compactionAgain {
		t.Fatalf("the queue's steps of the compacted document as Shutdown returned = %v, want its one compaction ended", got)
	}
	if !returned.stopped {
		t.Fatal("the queue's worker was still running as Shutdown returned")
	}
	if rows := storedUpdateCount(t, database, compacting); rows != 1 {
		t.Fatalf("the document held %d rows when Shutdown returned, want the compaction in flight committed", rows)
	}
	if got := steps.of(compacting); len(got) != 1 || got[0].next.kind != compactionAgain {
		t.Fatalf("the queue's steps of the compacted document = %v, want its one compaction and no check after Shutdown", got)
	}
	requireRowsAsStored(t, database, later, untouched)
}

// Quiesce waits for the queue's compaction in flight, takes no note while it runs and drops what the
// queue held, and the queue takes notes again once it returns. That Quiesce waits is read on the
// queue's worker as the compaction's step ends (pausedAtFirstStep): a Quiesce that waits for the
// step still holds the queue paused there, and only its return clears the pause, however late the
// goroutine it runs on reports that return.
func TestQuiesceWaitsForTheCompactionQueueAndReopensIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: stagedAhead, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	steps := quickCompactionQueue(service, 50*time.Millisecond)
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	young := storeAgedRows(t, database, 4, 0)
	later := storeAgedRows(t, database, 4, 20*time.Minute)
	held, released, release := holdCompactionFold(t, persist, compacting)
	pausedAtStep := pausedAtFirstStep(service, compacting)

	if _, err := persist.Load(context.Background(), young); err != nil {
		t.Fatalf("load the young document: %v", err)
	}
	steps.await(t, young, 0, "the queue's check of the young document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionLater
	})
	if _, err := persist.Load(context.Background(), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	testwait.Receive(t, "the queue's compaction to reach its fold", held)
	ctx := testwait.Context(t)
	quiesced := returnWhileHeld(func() heldReturn {
		err := service.Quiesce(ctx)
		return heldReturn{err: err, queueAt: readQueueAt(service, steps, compacting, released)}
	})
	// Quiesce clears the flag this reads as it returns, so a Quiesce that returned would leave the
	// wait asking for a flag it had cleared: a return seen here ends the test at once.
	testwait.Until(t, "Quiesce to pause the queue", func() (string, bool) {
		select {
		case returned := <-quiesced:
			t.Fatalf("Quiesce returned (%v) while the queue's compaction was inside its fold", returned.err)
		default:
		}
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return fmt.Sprintf("the queue paused: %t", service.compactions.paused), service.compactions.paused
	})
	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document: %v", err)
	}
	if queueHolds(service, later) {
		t.Fatal("the queue took a note while Quiesce ran")
	}
	select {
	case returned := <-quiesced:
		t.Fatalf("Quiesce returned (%v) while the queue's compaction was inside its fold", returned.err)
	default:
	}

	release()
	returned := testwait.Receive(t, "Quiesce to return once the queue's compaction was released", quiesced)
	if returned.err != nil {
		t.Fatalf("quiesce: %v", returned.err)
	}
	if !testwait.Receive(t, "the queue's worker to end the compaction's step", pausedAtStep) {
		t.Fatal("Quiesce returned before the queue's compaction step ended: the queue was no longer paused as the step ended")
	}
	if !returned.afterRelease {
		t.Fatal("Quiesce returned while the queue's compaction was inside its fold")
	}
	if got := returned.compacted; len(got) != 1 || got[0].next.kind != compactionAgain {
		t.Fatalf("the queue's steps of the compacted document as Quiesce returned = %v, want its one compaction ended", got)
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
	testwait.Until(t, "the queue to compact a document noted after Quiesce", func() (string, bool) {
		rows := storedUpdateCount(t, database, later)
		return fmt.Sprintf("%d rows", rows), rows == 1
	})
}

// The rooms Shutdown closes compact as they close, and leave every row younger than the tail as
// written, byte for byte and under the transaction that wrote it. No room idles out during the
// run, so the rooms' one close is Shutdown's.
func TestShutdownsCompactionLeavesTheYoungRowsAsWritten(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead, RoomIdleTimeout: stagedAhead, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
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

	if err := service.Shutdown(testwait.Context(t)); err != nil {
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

// queueClockStart is where the fake clock of a test that runs the compaction queue on one starts:
// a fixed moment, since nothing the queue does compares its clock's moments with another clock's.
var queueClockStart = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// newQueueTestService is a document service on database as newTestServiceOn builds one, on c (the
// real clock when c is nil), with settlement left to the test (stagedAhead) and no room idling
// out during a run, so neither a settlement nor a room's close folds rows the queue is to. On the
// real clock stagedAhead outlasts any `go test -timeout` a CI job gives this package; on a fake
// (c set), the settle timer fires only where the test moves the fake past it. It is shut down
// when the test ends, with its drain and the whole shutdown join ending at the shared give-up.
func newQueueTestService(t *testing.T, database *store.Store, c clock.Clock) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.RoomIdleTimeout, deps.Clock = stagedAhead, stagedAhead, c
	deps.ShutdownDrainDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
	service := New(deps)
	service.SetFormGate(formKept)
	shutDownAtTheEnd(t, service)
	return service
}

// compactionStepRecord is one step the compaction queue ran: its room, the backoff it retried
// under (zero for a check), and what it decided.
type compactionStepRecord struct {
	room  string
	retry time.Duration
	next  compactionNext
}

// compactionNextNames names each compactionNextKind as a step's String reads it.
var compactionNextNames = map[compactionNextKind]string{
	compactionDone:  "done",
	compactionAgain: "compacted",
	compactionLater: "later",
	compactionRetry: "retry",
}

// String is the step as a failure reads it: the backoff it retried under and what it decided, with
// how long until the room is due for a later check. Its room is left out: every list of steps a
// failure prints is one room's.
func (s compactionStepRecord) String() string {
	decided := compactionNextNames[s.next.kind]
	if s.next.kind == compactionLater {
		decided += " in " + s.next.after.String()
	}
	return fmt.Sprintf("{retry %s: %s}", s.retry, decided)
}

// compactionSteps is every step a service's compaction queue has run, in order.
type compactionSteps struct {
	mu    sync.Mutex
	steps []compactionStepRecord
}

// record appends a queue step without changing the queue's timing.
func (s *compactionSteps) record(room string, retry time.Duration, next compactionNext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, compactionStepRecord{room: room, retry: retry, next: next})
}

// quickCompactionQueue makes the service's compaction queue check a noted room at once and retry
// after backoff on the service's clock, doubling to four times it, and returns the record of its
// steps (recordCompactionSteps). It runs before anything notes a room, so the worker reads none of
// it before it is set.
func quickCompactionQueue(service *Service, backoff time.Duration) *compactionSteps {
	steps := recordCompactionSteps(service)
	q := service.compactions
	q.mu.Lock()
	q.timing = compactionTiming{backoff: backoff, backoffCap: 4 * backoff}
	q.mu.Unlock()
	return steps
}

// recordCompactionSteps sets the service's compaction queue's afterStep to record each step its
// worker runs, and returns the record. Like quickCompactionQueue, it runs before anything notes a
// room, so the worker reads none of it before it is set.
func recordCompactionSteps(service *Service) *compactionSteps {
	steps := &compactionSteps{}
	service.compactions.afterStep = steps.record
	return steps
}

func (s *compactionSteps) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steps)
}

// of is the steps the queue has run for room, in order.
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

// await waits for a step of room at or after index from that want accepts, and returns it. A wait
// that gives up reads every step the queue ran for room, so its failure says what the queue
// decided instead of only that nothing it decided was wanted.
func (s *compactionSteps) await(t *testing.T, room string, from int, description string, want func(compactionStepRecord) bool) compactionStepRecord {
	t.Helper()
	var found compactionStepRecord
	testwait.Until(t, description, func() ([]compactionStepRecord, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var ran []compactionStepRecord
		for index, step := range s.steps {
			if step.room != room {
				continue
			}
			if index >= from && want(step) {
				found = step
				return nil, true
			}
			ran = append(ran, step)
		}
		return ran, false
	})
	return found
}

// queueStep is a step the service's compaction queue has scheduled for a room, as scheduled reads
// it: the moment it is due on the service's clock, the wait the queue armed for it from the clock's
// moment, and the room's last step, whose end scheduled it.
type queueStep struct {
	at   time.Time
	wait time.Duration
	last compactionStepRecord
}

// scheduled waits until the service's compaction queue, on fake, has room's next step scheduled,
// no step in flight, and its worker waiting on its timer for the earliest step, and returns that
// step. From then until the test moves fake or notes a room the queue runs no step, so the test
// may change the room's rows between two of its steps. Moving fake to the step's moment then runs
// it, and any step due before it, as that moment's coming runs it; a move made before the worker
// armed its timer would leave the timer pending past the moment. A wait that gives up reads the
// room in flight, the rooms due and when, and the deadlines pending on fake.
func (s *compactionSteps) scheduled(t *testing.T, fake *clocktest.Fake, service *Service, room string) queueStep {
	t.Helper()
	q := service.compactions
	var next queueStep
	testwait.Until(t, "the compaction queue to schedule a step of "+room+" and its worker to wait on its timer for the earliest step", func() (string, bool) {
		q.mu.Lock()
		defer q.mu.Unlock()
		armed := fake.Armed()
		inFlight := "no room"
		if q.current != nil {
			inFlight = q.current.room
		}
		due := make([]string, 0, len(q.due))
		scheduled := false
		for _, entry := range q.due {
			due = append(due, entry.room+" at "+entry.at.Format(time.RFC3339Nano))
			if entry.room == room {
				next.at, scheduled = entry.at, true
			}
		}
		reading := fmt.Sprintf("%s in flight; due: %v; the fake at %s holds %v pending", inFlight, due, fake.Now().Format(time.RFC3339Nano), armed)
		return reading, q.current == nil && scheduled && slices.ContainsFunc(armed, q.due[0].at.Equal)
	})
	if ran := s.of(room); len(ran) > 0 {
		next.last = ran[len(ran)-1]
	}
	next.wait = next.at.Sub(fake.Now())
	return next
}

// stepWhenDue moves fake to the moment of room's next step once the queue waits on fake for it
// (scheduled), and returns that step.
func (s *compactionSteps) stepWhenDue(t *testing.T, fake *clocktest.Fake, service *Service, room string) queueStep {
	t.Helper()
	next := s.scheduled(t, fake, service, room)
	fake.Set(next.at)
	return next
}

// requireDueIn requires after, the wait a step of the compaction queue read until its room is due,
// to be due less at most the time the database's clock moved from from, read before the write that
// set the rows' age, to now, after the step was recorded. The check reads that age against the
// database's now() (checkCompaction), so a stall anywhere in that span shortens the wait and widens
// what this accepts by as long as it lasted, rather than failing a correct run.
func requireDueIn(t *testing.T, database *store.Store, what string, after, due time.Duration, from time.Time) {
	t.Helper()
	passed := databaseClock(t, database).Sub(from)
	if after > due || after < due-passed {
		t.Fatalf("the queue checks %s again in %s, want %s less at most the %s the database's clock moved between the write of the rows' age and the check", what, after, due, passed)
	}
}

// queueHolds reports whether the service's compaction queue holds room.
func queueHolds(service *Service, room string) bool {
	service.compactions.mu.Lock()
	defer service.compactions.mu.Unlock()
	return service.compactions.rooms[room] != nil
}

// queuedRooms is every document the service's compaction queue holds, the one in flight included,
// sorted by id.
func queuedRooms(service *Service) []string {
	q := service.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Sorted(maps.Keys(q.rooms))
}

// queueWaitsOn reports whether the service's compaction queue has room scheduled for a step, its
// step in flight settled.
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

// holdCompactionFold holds the first compaction of artifactID on versioned inside its fold: held is
// closed once it is there, and release closes released and lets it go on, which the test's cleanup
// does too.
func holdCompactionFold(t *testing.T, versioned *PgVersioned, artifactID string) (<-chan struct{}, <-chan struct{}, func()) {
	t.Helper()
	held, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	testcleanup.Add(t, release)
	duringCompactionFold(versioned, artifactID, func() {
		close(held)
		<-released
	})
	return held, released, release
}

// queueAt is what the queue had come to at one reading, in a test that holds the queue's compaction
// of a document inside its fold: whether the test had let the compaction go by then
// (afterRelease), the steps the queue had run for the document by then (compacted), and whether
// the queue's worker had returned by then (stopped).
type queueAt struct {
	afterRelease bool
	compacted    []compactionStepRecord
	stopped      bool
}

// readQueueAt reads what service's compaction queue has come to for room's compaction (queueAt);
// released is closed as the test lets the compaction go (holdCompactionFold). Each reading only
// moves one way: released is closed once, the steps only grow, and the worker's done is closed
// once. A late reading can turn false into true and never back, so it proves that a call waited
// only where it is taken before the call has returned; taken after, it can only show that the call
// did not wait.
func readQueueAt(service *Service, steps *compactionSteps, room string, released <-chan struct{}) queueAt {
	var at queueAt
	select {
	case <-released:
		at.afterRelease = true
	default:
	}
	at.compacted = steps.of(room)
	select {
	case <-service.compactions.done:
		at.stopped = true
	default:
	}
	return at
}

// heldReturn is a call's error and what the queue had come to when the goroutine the call ran on
// read it, after the call returned (readQueueAt).
type heldReturn struct {
	err error
	queueAt
}

// returnWhileHeld runs call on a goroutine of its own while the test holds the queue's compaction
// of a document inside its fold, and answers with what call answers once it returns. Nothing orders
// that goroutine's answer against the queue: it can come any time after the call returned. So the
// test reads whether the call waited where the call cannot yet have returned: inside Shutdown
// (observeShutdownReturns), or on the queue's worker as the compaction's step ends
// (pausedAtFirstStep).
func returnWhileHeld[T any](call func() T) <-chan T {
	returned := make(chan T, 1)
	go func() { returned <- call() }()
	return returned
}

// pausedAtFirstStep answers whether service's compaction queue was paused as room's first step
// ended, read under the queue's lock on the worker, in afterStep, after the recorder
// quickCompactionQueue installed has recorded the step. The worker closes idle only after
// afterStep returns, and a correct pause waits on idle (compactionQueue.pause), so a Quiesce that
// waits for the step reads true in every schedule. Only the resume that Quiesce runs as it returns
// clears paused, so a Quiesce that returned before the step ended reads false, however late its
// goroutine reports the return. It is set before anything notes a room, as quickCompactionQueue's
// recorder is.
func pausedAtFirstStep(service *Service, room string) <-chan bool {
	q := service.compactions
	paused := make(chan bool, 1)
	var once sync.Once
	record := q.afterStep
	q.afterStep = func(stepped string, retry time.Duration, next compactionNext) {
		record(stepped, retry, next)
		if stepped != room {
			return
		}
		once.Do(func() {
			q.mu.Lock()
			held := q.paused
			q.mu.Unlock()
			paused <- held
		})
	}
	return paused
}

// storeAgedRows stores rows rows of a new document through a store no service notes, each created
// age before the database's clock, and returns the document.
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

// loadStored loads the document as a room's load does (PgVersioned.Load), without a room.
func loadStored(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if _, err := service.persistence.Load(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document: %v", err)
	}
}
