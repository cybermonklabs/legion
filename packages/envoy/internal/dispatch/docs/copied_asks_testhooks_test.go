//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copyLockWait is the LIKE pattern of a statement waiting on a project's copy lock.
const copyLockWait = "%" + projectCopiesLock + "%"

// settlementBarrier is a settlement hook (afterSettleLock, afterSettleReconcile) that holds each
// settlement calling it until all n have called it or wait on their project's copy lock
// (lockProjectCopies). It runs on settlement's goroutine, so a failed read is reported with
// t.Errorf and lets the settlement go on.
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

// Three copies of one open ask on a project's documents, settling at once after settlement retracts
// the ask, open one ask between them. A project document's owner row is the document itself, so no
// row orders its siblings' settlements; the project's copy lock does. Each settlement is held past
// its room lock until all three hold theirs, and past its reconciliation until the others have
// reconciled too or wait on the copy lock: without the lock all three would read their copy sources
// before any committed, and each would open an ask.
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
	service.settleSeams.afterSettleLock = settlementBarrier(t, service, len(copies))
	service.afterSettleReconcile = settlementBarrier(t, service, len(copies))
	var settling sync.WaitGroup
	for index, copy := range copies {
		settling.Go(func() { service.settleRoom(copy, generations[index]) })
	}
	settling.Wait()
	service.settleSeams.afterSettleLock, service.afterSettleReconcile = nil, nil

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

// A copy settling while its source is answered, with the copy's block still in it, so both take the
// project's copy lock (the copy's settlement to read its source, the answer to mark the copy owed),
// in either order. Whichever takes it first finishes holding nothing the other holds while it waits
// there: the answer holds the source's owner and ask rows, which settlement only reads, and the
// settlement holds the copy's owner row, which the answer's mark of the copy's pending row reaches
// only through a foreign key's `for key share`. Both finish, nothing is owed once the settlement
// after the answer has run, and the copy shows its source's answer as an agent reads it, rendered
// from the source's ask, while the copy's latest version holds only what a version keeps of it, on
// a fleet of one build: the source's state, who answered and when, and the copy's provenance, from
// the source's node (keptAskState), never the answer's words.
func TestACopyAndItsSourcesAnswerTakingTheCopyLockInEitherOrderBothFinish(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"answer first", "settlement first"} {
		t.Run(order, func(t *testing.T) {
			service, _ := newTestService(t)
			service.settle = time.Hour
			ctx := testwait.Context(t)
			shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			original := createProjectDocument(t, service.store, "# Original")
			seedServiceText(t, service, original, "Context\n\n"+shared)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "shared")
			copied := createProjectDocument(t, service.store, "# Copy")
			seedServiceText(t, service, copied, "Kept\n\n"+shared)
			settleCurrentGeneration(t, service, copied)
			requireCopiedStates(t, service, copied, `state="open" `+copiedFrom(t, service, source.ID, original))
			answeredCopy := `state="answered" answered_by="alice" answered_at="2026-10-09T09:00:00Z" selected=[] answer="eu-west-1" ` +
				copiedFrom(t, service, source.ID, original)
			keptCopy := ":::ask{#shared urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-10-09T09:00:00Z\" " +
				copiedFrom(t, service, source.ID, original) + "}\nWhich region?\n:::\n"
			// The copy owes a settlement and still holds the block, so that settlement reads its source
			// under the copy lock.
			editLiveTree(t, service, copied, replaceRun("Kept", "Kept again"))
			generation := roomGeneration(t, service, copied)

			settled := make(chan error, 1)
			settle := func() {
				service.settleRoom(copied, generation)
				settled <- nil
			}
			switch order {
			case "answer first":
				// The answer holds the copy lock and the copy's pending row while the copy's settlement
				// waits on the lock, then appends its event and commits.
				if err := answerSource(ctx, service, original, source, func() {
					go settle()
					waitForLockWait(t, ctx, service.store, copyLockWait, settled)
				}); err != nil {
					t.Fatal(err)
				}
				awaitDone(t, ctx, "the copy's settlement", settled)
				// The answer's commit armed the copy's settlement again (scheduleSettle), which moves
				// the room's generation, so the settlement it held off, which read the source as the
				// answer left it, stops at its supersession check or versions the copy first, and
				// leaves the rest to the settlement the answer armed, which runs here.
				settleCurrentGeneration(t, service, copied)
			case "settlement first":
				// The copy's settlement holds the copy lock, reconciled, while the answer waits on it.
				reconciled, proceed := make(chan struct{}), make(chan struct{})
				notifyReconciled := sync.OnceFunc(func() { close(reconciled) })
				release := sync.OnceFunc(func() { close(proceed) })
				testcleanup.Add(t, release)
				service.afterSettleReconcile = func(room string) {
					if room == copied {
						notifyReconciled()
						<-proceed
					}
				}
				go settle()
				select {
				case <-reconciled:
				case <-ctx.Done():
					t.Fatal("the copy's settlement never reconciled")
				}
				answered := make(chan error, 1)
				go func() { answered <- answerSource(ctx, service, original, source, nil) }()
				waitForLockWait(t, ctx, service.store, copyLockWait, answered)
				release()
				awaitDone(t, ctx, "the copy's settlement", settled)
				awaitDone(t, ctx, "the answer", answered)
				// The settlement read the source before the answer, and the copy owes the settlement
				// the answer marked. The copy shows the answer to an agent at once, read from the
				// source's node, before that settlement writes the kept state into the copy's bytes.
				requireCopiedStates(t, service, copied, answeredCopy)
				if owed := copyOwed(t, service, copied); owed != 1 {
					t.Fatalf("the copy owes %d settlements after the answer, want the one it marked", owed)
				}
				settleCurrentGeneration(t, service, copied)
			}
			state := service.room(copied)
			state.mu.Lock()
			failures := state.settleFailures
			state.mu.Unlock()
			if failures != 0 {
				t.Fatalf("the copy's settlement failed %d time(s) beside the answer, want none", failures)
			}
			var markdown string
			if err := service.store.Pool.QueryRow(ctx, `
				select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, copied).Scan(&markdown); err != nil {
				t.Fatalf("read the copy's latest version: %v", err)
			}
			if !strings.Contains(markdown, "\n"+keptCopy) {
				t.Fatalf("the copy's latest version reads:\n%s\nwant its block whole, holding its source's kept state from the source's node and none of the answer's words:\n%s", markdown, keptCopy)
			}
			requireCopiedStates(t, service, copied, answeredCopy)
			if count, owed := asksOn(t, service, copied), copyOwed(t, service, copied); count != 0 || owed != 0 {
				t.Fatalf("the copy holds %d asks and owes %d settlements, want none of either", count, owed)
			}
		})
	}
}

// awaitDone waits for what, which sends its result on done, failing the test on an error or when
// ctx ends first.
func awaitDone(t *testing.T, ctx context.Context, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-ctx.Done():
		t.Fatalf("%s never finished", what)
	}
}

// Under a manifest where ask and poll both wait on a person, ask first, the copies of an ask are
// found by its block's opener whichever of the two types the block is: copyOpenerArgs takes the
// openers of each waiting type (pmdoc.WaitingOpeners), not only the first's or the last's.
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
