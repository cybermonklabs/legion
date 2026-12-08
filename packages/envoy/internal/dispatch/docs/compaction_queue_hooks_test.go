//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
