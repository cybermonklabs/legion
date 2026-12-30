package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBlockIndexPassesAgainAfterAPassThatLeftNothingOwed drives the periodic loop itself, at an
// interval of this test's own, and fails when the loop makes no pass after one that left nothing
// to do.
func TestTheBlockIndexPassesAgainAfterAPassThatLeftNothingOwed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	const interval = 20 * time.Millisecond
	if BlockIndexReconcileInterval != 30*time.Second {
		t.Fatalf("the production interval is %v, want 30s", BlockIndexReconcileInterval)
	}
	indexed := func(document string) bool {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from document_block_versions where artifact_id = $1 and version is not null`,
			document).Scan(&count); err != nil {
			t.Fatalf("read the block index of %s: %v", document, err)
		}
		return count == 1
	}

	first := createOwedDocument(t, database, service, "CORE-1", "", "first", "# First\n\nA paragraph.\n", "")
	settle(t, database, first)

	leases := storetest.Leases(t, database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockIndexReconciliation(ctx, leases, nil, interval)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})

	waitFor(t, 10*time.Second, "the loop's first pass to index the document owed before it started", func() bool {
		return indexed(first)
	})

	second := createOwedDocument(t, database, service, "CORE-2", "", "second", "# Second\n\nAnother paragraph.\n", "")
	settle(t, database, second)
	waitFor(t, 10*time.Second, "a later pass, which no wake asks for, to index the document owed after that pass", func() bool {
		return indexed(second)
	})
}

// The interval outlasts the test, so only the wake of a write brings the loop back to a document.
func TestAWriteThatLeavesItsIndexWakesThePassThatCompletesIt(t *testing.T) {
	t.Parallel()
	const interval = 10 * time.Minute
	const markdown = "One.\n\nTwo.\n\nThree.\n"
	for _, test := range []struct {
		name, counted string
		write         func(t *testing.T, service *Service, document string)
	}{
		{"an agent's edit", `{write="edit",reason="many_changes",actor="session"} 1`, func(t *testing.T, service *Service, document string) {
			if _, err := editAsAgent(service, document, model.EditOp{Op: "insert", Markdown: "Four.\n\nFive.\n", After: "end"}, storedByAgent); err != nil {
				t.Fatal(err)
			}
		}},
		{"an agent's edit that moves many blocks", `{write="edit",reason="many_moves",actor="session"} 1`, func(t *testing.T, service *Service, document string) {
			service.mostMovedBlocks = 2
			if _, err := editAsAgent(service, document, model.EditOp{Op: "insert", Markdown: "Zero.", Before: "start"}, storedByAgent); err != nil {
				t.Fatal(err)
			}
		}},
		{"an upload", `{write="upload",reason="large_document",actor="user"} 1`, func(t *testing.T, service *Service, document string) {
			uploadDocumentVersion(t, service.store, service, document, markdown+"\nFour.\n")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service := blockIndexServiceOn(t, database)
			service.blockIndexBound = 2
			document := writeDocumentThroughTheRequestPath(t, service, database, "large", markdown)
			series := metrics.New()
			service.blockIndexMetered.register(series)
			owed := func() bool {
				t.Helper()
				owed, err := service.owesBlockIndex(context.Background(), database.Pool, document)
				if err != nil {
					t.Fatal(err)
				}
				return owed
			}

			left := NewLeftBlockIndexes()
			hub := &pglisten.Hub{Owner: "block index wake test", Dial: database.Pool.Listener}
			hub.Handle(BlockIndexOwedChannel, left.Notify)
			connected := make(chan struct{})
			hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
			leases := storetest.Leases(t, database.Pool)
			ctx, cancel := context.WithCancel(context.Background())
			var running sync.WaitGroup
			testcleanup.Add(t, func() {
				cancel()
				running.Wait()
			})
			running.Go(func() { hub.Run(ctx) })
			testwait.Receive(t, "the hub to connect", connected)
			running.Go(func() { service.RunBlockIndexReconciliation(ctx, leases, left, interval) })
			waitFor(t, 10*time.Second, "the first tick to index the document", func() bool { return !owed() })

			test.write(t, service, document)
			if text := string(series.Text(blockIndexLeftCounter)); !strings.Contains(text, blockIndexLeftCounter+test.counted) {
				t.Fatalf("the write did not leave its index, want %s of\n%s", test.counted, text)
			}
			waitFor(t, 10*time.Second, "the pass that the write woke to index the document", func() bool { return !owed() })
			waitFor(t, 10*time.Second, "the owed time of both versions", func() bool {
				return strings.Contains(string(series.Text(blockIndexOwedSeconds)), blockIndexOwedSeconds+"_count 2")
			})
		})
	}
}
