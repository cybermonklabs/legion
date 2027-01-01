//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func TestQuiesceWaitsForTheCompactionQueueAndReopensIt(t *testing.T) {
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
	ids := make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		quiesced <- service.Quiesce(context.Background())
	}()
	quiesceID := testwait.Receive(t, "Quiesce's goroutine to start", ids)
	testwait.UntilBeforeAnswer(t, "Quiesce to pause the queue", "Quiesce", quiesced, func() (string, bool) {
		service.compactions.mu.Lock()
		defer service.compactions.mu.Unlock()
		return fmt.Sprintf("paused: %t", service.compactions.paused), service.compactions.paused
	})
	if _, err := persist.Load(context.Background(), later); err != nil {
		t.Fatalf("load the other document: %v", err)
	}
	if queueHolds(service, later) {
		t.Fatal("the queue took a note while Quiesce ran")
	}
	testwait.UntilBeforeAnswer(t, "Quiesce to wait for the queue's compaction, which was inside its fold", "Quiesce", quiesced, func() (string, bool) {
		return goroutinetest.WaitsIn(quiesceID, "select", "docs.(*compactionQueue).pause")
	})

	release()
	if err := testwait.Receive(t, "Quiesce to return once the queue's compaction was released", quiesced); err != nil {
		t.Fatalf("quiesce: %v", err)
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
