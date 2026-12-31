//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
			storetest.RequireDocumentStorageAsStored(t, issue.database, before, "the dry runs, the fake clock's move past their documents' compaction and their service's Shutdown")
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
		trace, _ := goroutinetest.Trace(quiesceID)
		header, frames, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(header, " [select") && strings.HasPrefix(frames, "github.com/sjawhar/envoy/internal/dispatch/docs.(*compactionQueue).pause(")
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

func queuedRooms(service *Service) []string {
	q := service.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Sorted(maps.Keys(q.rooms))
}
