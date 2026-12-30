//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema.
func TestTheCopiesOfABlockOfEachWaitingTypeAreFound(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
	if types := pmdoc.WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask then poll", types)
	}
	service, _ := newTestService(t)
	for _, typ := range []string{"ask", "poll"} {
		t.Run(typ, func(t *testing.T) {
			id := typ + "-block"
			block := ":::" + typ + "{#" + id + " urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			source := createIssueDocument(t, service.store, 1, "Context\n\n"+block)
			copied := createIssueDocument(t, service.store, 1, "Copy\n\n"+block)
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			issue := "DOC-1"
			found, err := copiesOf(ctx, tx, documentAsks{artifactID: source, owner: artifactOwner{IssueKey: &issue}, asks: []model.Ask{{BlockID: &id}}})
			if err != nil {
				t.Fatalf("copiesOf: %v", err)
			}
			if !slices.Equal(found, []string{copied}) {
				t.Fatalf("copies of the %s block %s = %v, want only %s", typ, id, found, copied)
			}
		})
	}
}

func openAsksUnder(t *testing.T, service *Service, blockID string) []string {
	t.Helper()
	documents, err := readOpenAsksUnder(context.Background(), service, blockID)
	if err != nil {
		t.Fatal(err)
	}
	return documents
}

func pendingSettlements(t *testing.T, service *Service) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&count); err != nil {
		t.Fatalf("count pending settlements: %v", err)
	}
	return count
}

func TestThreeCopiesOfARetractedAskShareTheOneAskTheFirstOpens(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	var source string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&source); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copies := make([]string, 3)
	for index := range copies {
		copies[index] = createIssueDocument(t, service.store, 1, "# Copy")
		seedServiceText(t, service, copies[index], shared)
		settleCurrentGeneration(t, service, copies[index])
		requireCopiedStates(t, service, copies[index], `copied_from="`+source+`"`)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)

	var open []string
	var shown map[string]string
	pending := -1
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		open = openAsksUnder(t, service, "shared")
		shown = map[string]string{}
		for _, copy := range copies {
			shown[copy] = asAgentReadsIt(t, service, copy)
		}
		pending = pendingSettlements(t, service)
		if len(open) == 1 && pending == 0 && sharesOneAsk(t, service, copies, open[0], shown) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("open asks under shared = %v, pending settlements = %d, want one open ask on a copy that the other two name, none pending; copies:\n%v", open, pending, shown)
}

func sharesOneAsk(t *testing.T, service *Service, copies []string, opener string, shown map[string]string) bool {
	t.Helper()
	if !slices.Contains(copies, opener) {
		return false
	}
	var ask string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1 and block_id = 'shared'`, opener).Scan(&ask); err != nil {
		t.Fatalf("read the copy's own ask: %v", err)
	}
	for _, copy := range copies {
		if copy == opener {
			if strings.Contains(shown[copy], "copied_from") {
				return false
			}
			continue
		}
		if !strings.Contains(shown[copy], `copied_from="`+ask+`"`) || asksOn(t, service, copy) != 0 {
			return false
		}
	}
	return true
}

func settlementBarrier(t *testing.T, service *Service, n int) func(string) {
	t.Helper()
	var mu sync.Mutex
	arrived := 0
	return func(string) {
		mu.Lock()
		arrived++
		mu.Unlock()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			waiting, err := storetest.CountLockWaits(context.Background(), service.store, copyLockWait)
			if err != nil {
				t.Errorf("count the settlements waiting on the copy lock: %v", err)
				return
			}
			mu.Lock()
			reached := arrived
			mu.Unlock()
			if reached+waiting >= n {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Errorf("settlements never all reached the barrier or the copy lock")
	}
}

func TestThreeProjectCopiesOfARetractedAskSettlingAtOnceShareOneAsk(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	original := createProjectDocument(t, service.store, "# Original")
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	var source string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&source); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copies := make([]string, 3)
	for index := range copies {
		copies[index] = createProjectDocument(t, service.store, "# Copy")
		seedServiceText(t, service, copies[index], shared)
		settleCurrentGeneration(t, service, copies[index])
		requireCopiedStates(t, service, copies[index], `copied_from="`+source+`"`)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	if pending := pendingSettlements(t, service); pending != 3 {
		t.Fatalf("pending settlements after the retraction = %d, want the three copies'", pending)
	}

	generations := make([]uint64, len(copies))
	for index, copy := range copies {
		generations[index] = roomGeneration(t, service, copy)
	}
	service.afterSettleLock = settlementBarrier(t, service, len(copies))
	service.afterSettleReconcile = settlementBarrier(t, service, len(copies))
	var settling sync.WaitGroup
	for index, copy := range copies {
		settling.Go(func() { service.settleRoom(copy, generations[index]) })
	}
	settling.Wait()
	service.afterSettleLock, service.afterSettleReconcile = nil, nil

	open := openAsksUnder(t, service, "shared")
	shown := map[string]string{}
	for _, copy := range copies {
		shown[copy] = asAgentReadsIt(t, service, copy)
	}
	pending := pendingSettlements(t, service)
	if len(open) != 1 || pending != 0 || !sharesOneAsk(t, service, copies, open[0], shown) {
		t.Fatalf("open asks under shared = %v, pending settlements = %d, want one open ask on a copy that the other two name, none pending; copies:\n%v", open, pending, shown)
	}
}

func TestAReadOfAnAsksPastNamesTheEventThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var event int64
	if err := tx.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'ask.opened', '{"kind":"user","id":"alice"}', '{"id":"a-1","options":7}', false) returning id
	`).Scan(&event); err != nil {
		t.Fatalf("insert an ask event that does not decode: %v", err)
	}
	_, history := askHistories(t.Context(), tx, []string{"a-1"})
	_, prior := asks.BeforeRemovalUnchecked(t.Context(), tx, "a-1")
	for read, err := range map[string]error{"the histories of copied asks": history, "the ask before its block's removal": prior} {
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("event %d (ask.opened)", event)) {
			t.Errorf("%s: %v, want an error that names event %d and its type", read, err, event)
		}
	}
}
