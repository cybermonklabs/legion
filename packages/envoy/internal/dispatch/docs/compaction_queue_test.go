package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheCompactionQueueCompactsALoadedDocumentOnlyWhenItIsDue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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

// If this test fails because it is brittle, delete it.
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	drainToGiveUp(t, service)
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

func TestShutdownGivesUpOwnershipWhileACompactionOutlivesItsTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persist := NewPgVersioned(database)
	fake := clocktest.New(time.Now())
	service := New(Deps{Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour, Clock: fake})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	compacting := storeAgedRows(t, database, 4, 20*time.Minute)
	untouched := storedRows(t, database, compacting)
	owned := createDocument(t, database, "owned")
	takeQueryOwner(t, service, owned)
	held, release := holdCompactionFold(t, persist, compacting)

	if _, err := persist.Load(context.Background(), compacting); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	fake.AwaitArmedAt(t, "the queue's first check of the document", fake.Now().Add(defaultCompactionTiming.firstCheck))
	fake.Advance(defaultCompactionTiming.firstCheck)
	testwait.Receive(t, "the queue's compaction to reach its hold", held)
	if !service.roomOwners.Owns(compacting) {
		t.Fatal("the held compaction does not own its document, so nothing here tests its give-up")
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
	testcleanup.Add(t, cancel)
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(ctx) }()
	waitFor(t, 10*time.Second, "Shutdown to stop the queue's intake", func() bool {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return service.compactions.shut
	})
	fake.Advance(time.Hour)
	if err := testwait.Receive(t, "Shutdown to return while the queue's compaction is still held", shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown with a compaction past its time: %v", err)
	}
	given := make(map[string]roomowner.Standing)
	for _, room := range []string{owned, compacting} {
		standing, err := roomowner.Read(testwait.Context(t), database.Pool, room)
		if err != nil || standing.Owner != "" {
			t.Fatalf("ownership of document %s after shutdown = %+v (%v), want no owner", room, standing, err)
		}
		given[room] = standing
	}

	release()
	testwait.Receive(t, "the queue's worker to stop once its compaction was released", service.compactions.done)
	requireRowsAsStored(t, database, compacting, untouched)
	after, err := roomowner.Read(testwait.Context(t), database.Pool, compacting)
	if err != nil || after != given[compacting] {
		t.Fatalf("ownership after the cancelled compaction ended = %+v (%v), want it as shutdown left it, %+v", after, err, given[compacting])
	}
}

// If this test fails because it is brittle, delete it.
func TestShutdownsCompactionLeavesTheYoungRowsAsWritten(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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

	drainToGiveUp(t, service)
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

func TestCompactionStopsAtTheEndOfTheNewestVersionInTheQueue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		upTo, typed   int
		foldsToTheEnd bool
	}{
		{name: "sixteen edits after the end", upTo: 1, typed: compactMinRows},
		{name: "sixteen edits up to the end", upTo: compactMinRows, typed: 3, foldsToTheEnd: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			history := newCraftedHistory(t, "First.\n")
			typeEdits := func(edits int) (last int64) {
				for range edits {
					last = history.store(history.edit(appendBlocks(t, fmt.Sprintf("Edit %d.\n", history.next))), true)
				}
				return last
			}
			end := typeEdits(test.upTo)
			history.version(history.markdown(), end)
			typeEdits(test.typed)
			ageUpdatesThrough(t, history.database, history.artifactID, everyVersion, typedAgo)
			before := storedRows(t, history.database, history.artifactID)
			service := newTestServiceOn(t, history.database)
			steps := quickCompactionQueue(service, 50*time.Millisecond)

			loadStored(t, service, history.artifactID)
			const dueIn = compactMaxTailAge - typedAgo
			step := steps.await(t, history.artifactID, 0, "the queue to leave the edits after the end for later", func(step compactionStepRecord) bool {
				return step.next.kind == compactionLater
			})
			if wait := step.next.after; wait > dueIn || wait < dueIn-time.Minute {
				t.Fatalf("the queue checks the document again in %s, want about %s, when the first edit after the end is %s old", wait, dueIn, compactMaxTailAge)
			}
			if test.foldsToTheEnd {
				requireCompactedFrom(t, history.database, history.artifactID, before, end, end)
			} else {
				requireRowsAsStored(t, history.database, history.artifactID, before)
			}
			waitFor(t, 10*time.Second, "the queue to schedule the document's next check", func() bool {
				return queueWaitsOn(service, history.artifactID)
			})
			if wait := queuedFor(service, history.artifactID); wait < dueIn-time.Minute {
				t.Fatalf("the queue holds the document for %s, want the %s that the check gave", wait, step.next.after)
			}

			ageUpdatesThrough(t, history.database, history.artifactID, everyVersion, compactMaxTailAge+time.Minute)
			from := steps.count()
			recheckNow(service)
			steps.await(t, history.artifactID, from, "the queue to fold the edits after the end", func(step compactionStepRecord) bool {
				return step.next.kind == compactionAgain
			})
			if after := storedRows(t, history.database, history.artifactID); len(after) != 1 || after[0].version != before[len(before)-1].version {
				t.Fatalf("the compacted document holds rows %v, want the head %d alone", rowVersions(after), before[len(before)-1].version)
			}
		})
	}
}

func queuedFor(service *Service, room string) time.Duration {
	q := service.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.rooms[room].at.Sub(q.clock.Now())
}
