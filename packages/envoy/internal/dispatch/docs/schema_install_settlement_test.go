//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const typedOnAPage = "A paragraph typed on a page, with no block id yet."

func typeUnstampedBlock(t *testing.T, peer *roomPeer, markdown string) {
	t.Helper()
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	typed, err := pmdoc.Parse(markdown + "\n")
	if err != nil {
		t.Fatal(err)
	}
	typed.Children[0].SetID("")
	tree.Children = append(tree.Children, typed.Children...)
	var updateErr error
	peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
	if updateErr != nil {
		t.Fatalf("type the block on the page: %v", updateErr)
	}
}

func storedBlockIDRepairs(t *testing.T, service *Service, id string) int {
	t.Helper()
	stored, err := service.storedTree(context.Background(), id)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	return pmdoc.BlockIDRepairCount(stored)
}

func waitForOwnerLockWaiters(t *testing.T, service *Service, want int) (holdersThatWrote int) {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d transactions to wait for the owner lock the settlement holds", want), func() (int, bool) {
		var waiters, wrote int
		if err := service.store.Pool.QueryRow(context.Background(), `
			with waiting as (
				select pid from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
			)
			select (select count(*) from waiting), count(distinct held.pid) filter (where held.backend_xid is not null)
			from waiting
			cross join lateral unnest(pg_blocking_pids(waiting.pid)) as blocking(pid)
			join pg_stat_activity held on held.pid = blocking.pid
			where held.pid not in (select pid from waiting)
		`).Scan(&waiters, &wrote); err != nil {
			t.Errorf("read who waits for the owner lock: %v", err)
			return 0, true
		}
		return wrote, waiters == want
	})
}

type settlePassStart struct {
	repairs, versions, failures int
	owed                        bool
	err                         error
}

type laterSettlePasses struct {
	starts atomic.Int32
	mu     sync.Mutex
	second *settlePassStart
}

func watchLaterSettlePasses(t *testing.T, service *Service, id string) *laterSettlePasses {
	t.Helper()
	passes := &laterSettlePasses{}
	service.beforeSettleStart = func(room string) {
		if room != id || passes.starts.Add(1) != 2 {
			return
		}
		start := &settlePassStart{}
		stored, err := service.storedTree(context.Background(), id)
		if err == nil {
			start.repairs = pmdoc.BlockIDRepairCount(stored)
			err = service.store.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, id).Scan(&start.versions)
		}
		if err == nil {
			start.owed, err = settlementPending(context.Background(), service.store.Pool, id)
		}
		state := service.room(id)
		state.mu.Lock()
		start.failures = state.settleFailures
		state.mu.Unlock()
		start.err = err
		passes.mu.Lock()
		passes.second = start
		passes.mu.Unlock()
	}
	return passes
}

func (passes *laterSettlePasses) secondStart(t *testing.T) settlePassStart {
	t.Helper()
	if starts := passes.starts.Load(); starts < 2 {
		t.Fatalf("the settlement started %d times, want a second pass it scheduled itself", starts)
	}
	passes.mu.Lock()
	defer passes.mu.Unlock()
	if passes.second == nil || passes.second.err != nil {
		t.Fatalf("read the document as the second pass started: %+v", passes.second)
	}
	return *passes.second
}

func awaitSettledVersion(t *testing.T, service *Service, id, what string, holds func(markdown string) bool) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		var markdown string
		if err := service.store.Pool.QueryRow(context.Background(), `
			select coalesce((select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1), '')
		`, id).Scan(&markdown); err != nil {
			t.Errorf("read the document's latest version: %v", err)
			return "", true
		}
		return markdown, holds(markdown)
	})
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASecondInstallDuringASettlementsVersionRenderWithAPageOpenStoresTheStampAndSettlesOnTheNextPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, typedOnAPage)
	waitForLandedAppends(t, service, id)
	versions, _ := documentRowCounts(t, service, id)
	var first, second atomic.Bool
	var checksAfterFirst atomic.Int32
	service.beforeSettleVersionRender = func(string, *pmdoc.Node, bool) {
		if first.CompareAndSwap(false, true) {
			installRespellingSchema(t)
		}
	}
	service.OnWriteSchemaCheckForTest(func() {
		if first.Load() && checksAfterFirst.Add(1) == 2 && second.CompareAndSwap(false, true) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Errorf("install the first schema again: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	passes := watchLaterSettlePasses(t, service, id)
	service.settle = 20 * time.Millisecond
	settleCurrentGeneration(t, service, id)
	if !second.Load() {
		t.Fatal("no second install landed while the settlement rendered its version whole again")
	}
	requireRoomOpen(t, service, id, "after a second install during the settlement's version render")
	if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
		t.Errorf("after the overtaken settlement the stored document owes %d block ids, want the stamped ids stored", repairs)
	}
	stored := awaitSettledVersion(t, service, id, "the next pass to store the version", func(markdown string) bool {
		return strings.Contains(markdown, typedOnAPage)
	})
	if strings.Count(stored, typedOnAPage) != 1 {
		t.Errorf("the next pass stored %q, want the typed text once", stored)
	}
	start := passes.secondStart(t)
	if start.versions != versions || !start.owed || start.failures != 0 || start.repairs != 0 {
		t.Errorf("as the next pass started the document held %d versions and owed a settlement %t with %d failures counted and %d block ids owed; want the %d versions before, still owed, none counted, and the stamp stored",
			start.versions, start.owed, start.failures, start.repairs, versions)
	}
	requireRoomOpen(t, service, id, "after the next pass")
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASettlementThatStoresItsStampAloneNeverWaitsForTheCloseOfItsRemovedDocument(t *testing.T) {
	useCalloutKindUncreatable(t)
	ctx := context.Background()
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, typedOnAPage)
	waitForLandedAppends(t, service, id)
	var first atomic.Bool
	var checksAfterFirst atomic.Int32
	service.beforeSettleVersionRender = func(string, *pmdoc.Node, bool) {
		if first.CompareAndSwap(false, true) {
			installRespellingSchema(t)
		}
	}
	var issueKey string
	if err := service.store.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, id).Scan(&issueKey); err != nil {
		t.Fatalf("read the document's issue: %v", err)
	}
	deleted, closed := make(chan error, 1), make(chan error, 1)
	service.OnWriteSchemaCheckForTest(func() {
		if !first.Load() || checksAfterFirst.Add(1) != 2 {
			return
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
			t.Errorf("install the first schema again: %v", err)
		}
		go func() { deleted <- deleteDocument(ctx, service.store, issueKey, id) }()
		waitForOwnerLockWaiters(t, service, 1)
		go func() { closed <- service.CloseDeletedRoom(ctx, id) }()
		wrote := waitForOwnerLockWaiters(t, service, 2)
		if wrote != 0 {
			t.Error("the settlement had written to the database before its version was judged, so dropping its queue does not undo its version")
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	settleCurrentGeneration(t, service, id)
	if checksAfterFirst.Load() < 2 {
		t.Fatal("no second install landed while the settlement rendered its version whole again")
	}
	if err := testwait.Receive(t, "the delete to commit once the settlement has", deleted); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the removed document's close to return", closed); err != nil {
		t.Fatalf("close the room of the document removed during its settlement: %v", err)
	}
	if err := service.CloseDeletedRoom(ctx, id); err != nil {
		t.Fatalf("close the removed document's room after its delete: %v", err)
	}
	if service.srv.GetDoc(id) != nil {
		t.Error("the removed document's room is still resident after its close")
	}
	if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
		t.Errorf("after the overtaken settlement the stored document owes %d block ids, want the stamped ids stored", repairs)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnOvertakenSettlementThatAlreadySentItsWritesStoresNone(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, typedOnAPage)
	waitForLandedAppends(t, service, id)
	versions, updates := documentRowCounts(t, service, id)
	var sent atomic.Bool
	installAtSettlementVersionChecks(t, service, map[int32]int{2: pmdoc.BuiltSchemaVersion() + 1})
	installBeforeRender := service.beforeSettleVersionRender
	service.beforeSettleVersionRender = func(room string, read *pmdoc.Node, reused bool) {
		installBeforeRender(room, read, reused)
		service.OnWriteStepForTest(func(ledger *Ledger) {
			if !sent.CompareAndSwap(false, true) {
				return
			}
			if err := ledger.writes.Send(poolguard.WithTransactionTracking(context.Background())); err != nil {
				t.Errorf("send the settlement's writes before its version is judged: %v", err)
			}
		})
	}
	testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
	settleCurrentGeneration(t, service, id)
	if !sent.Load() {
		t.Fatal("the settlement judged no version, so nothing was sent before it")
	}
	if gotVersions, gotUpdates := documentRowCounts(t, service, id); gotVersions != versions || gotUpdates != updates {
		t.Errorf("the overtaken settlement left %d versions and %d updates, want the %d and %d before it", gotVersions, gotUpdates, versions, updates)
	}
	if repairs := storedBlockIDRepairs(t, service, id); repairs == 0 {
		t.Error("the stored document owes no block id, so the overtaken settlement stored its stamp")
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallBeforeASettlementsStampStoresNothingAndItsNextPassSettles(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, typedOnAPage)
	waitForLandedAppends(t, service, id)
	versions, _ := documentRowCounts(t, service, id)
	var checks atomic.Int32
	service.OnWriteSchemaCheckForTest(func() {
		if checks.Add(1) == 1 {
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	passes := watchLaterSettlePasses(t, service, id)
	service.settle = 20 * time.Millisecond
	settleCurrentGeneration(t, service, id)
	requireRoomOpen(t, service, id, "after an install before the settlement's stamp")
	stored := awaitSettledVersion(t, service, id, "the next pass to store the version", func(markdown string) bool {
		return strings.Contains(markdown, typedOnAPage)
	})
	start := passes.secondStart(t)
	if start.versions != versions || !start.owed || start.failures != 0 || start.repairs == 0 {
		t.Errorf("as the next pass started the document held %d versions and owed a settlement %t with %d failures counted and %d block ids owed; want the %d versions before, still owed, none counted, and no stamp stored",
			start.versions, start.owed, start.failures, start.repairs, versions)
	}
	if strings.Count(stored, typedOnAPage) != 1 || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the next pass stored %q, want the typed text once and both callouts in the installed schema's spelling", stored)
	}
	if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
		t.Errorf("after the next pass the stored document owes %d block ids, want none", repairs)
	}
	requireRoomOpen(t, service, id, "after the next pass")
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWaitingTypesInstallBetweenAStampsTwoWalksKeepsTheIdsAndDropsTheMapping(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	schema := installedSchema(t)
	if !t.Run("synchronous stamp boundary", func(t *testing.T) {
		const markdown = ":::ask{urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n"
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		tree.Children[0].SetID("")
		doc := crdt.New()
		fragment := doc.GetXmlFragment(fragmentName)
		if err := doc.TransactE(func(tx *crdt.Transaction) error {
			return pmdoc.Update(tx, fragment, tree)
		}); err != nil {
			t.Fatalf("seed the synchronous stamp document: %v", err)
		}
		var stamped *pmdoc.Node
		var minted int
		var mapping []stampedAsk
		var moved bool
		var indexPanic runtime.Error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					if bounds, ok := recovered.(runtime.Error); ok && strings.Contains(bounds.Error(), "index out of range") {
						indexPanic = bounds
						return
					}
					panic(recovered)
				}
			}()
			stamped, minted, mapping, moved, err = stampBlockIDs(doc, nil, nil, func() {
				if installErr := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); installErr != nil {
					t.Errorf("install between the synchronous stamp's walks: %v", installErr)
				}
			}, nil)
		}()
		if indexPanic != nil {
			t.Fatalf("the synchronous stamp indexed mismatched waiting-type walks: %v; want minted ids and no mapping", indexPanic)
		}
		if err != nil || !moved || minted == 0 || len(mapping) != 0 || stamped == nil {
			t.Fatalf("the synchronous stamp returned tree %v, minted %d, mapping %+v, moved %t (%v); want minted ids and no mapping", stamped != nil, minted, mapping, moved, err)
		}
		if repairs := pmdoc.BlockIDRepairCount(stamped); repairs != 0 {
			t.Errorf("the synchronous stamp left %d block ids owed, want none", repairs)
		}
	}) {
		return
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	service, id := newResidentReadService(t, "Outside paragraph.\n")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, ":::ask{urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::")
	waitForLandedAppends(t, service, id)
	var installed atomic.Bool
	service.betweenStampWalks = func(string) {
		if installed.CompareAndSwap(false, true) {
			if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
				t.Errorf("install the schema in which poll and not ask waits: %v", err)
			}
		}
	}
	passes := watchLaterSettlePasses(t, service, id)
	service.settle = 20 * time.Millisecond
	settleCurrentGeneration(t, service, id)
	if !installed.Load() {
		t.Fatal("the stamp did not walk the ask blocks twice, so no install landed between its walks")
	}
	requireRoomOpen(t, service, id, "after an install between the stamp's walks")
	if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
		t.Errorf("after the stamp the stored document owes %d block ids, want the minted ids stored", repairs)
	}
	awaitSettledVersion(t, service, id, "the next pass to store the version", func(markdown string) bool {
		return strings.Contains(markdown, "Which cache TTL?")
	})
	if start := passes.secondStart(t); !start.owed || start.failures != 0 {
		t.Errorf("as the next pass started the document owed a settlement %t with %d failures counted, want it owed with none", start.owed, start.failures)
	}
	requireRoomOpen(t, service, id, "after the next pass")
}

func newUnreadableAskService(t *testing.T) (*Service, string) {
	t.Helper()
	service, id := newResidentReadService(t, calloutsDocument+"\n:::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
	editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[4].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
		return tree
	})
	return service, id
}

func installAtSettlementVersionChecks(t *testing.T, service *Service, since map[int32]int) *atomic.Int32 {
	t.Helper()
	var first atomic.Bool
	checks := new(atomic.Int32)
	service.beforeSettleVersionRender = func(string, *pmdoc.Node, bool) {
		if first.CompareAndSwap(false, true) {
			installRespellingSchema(t)
		}
	}
	service.OnWriteSchemaCheckForTest(func() {
		if !first.Load() {
			return
		}
		if from, installs := since[checks.Add(1)]; installs {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, from)); err != nil {
				t.Errorf("install the schema that makes callout's kind creatable from %d: %v", from, err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return checks
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASecondInstallDuringASettlementsVersionRenderAfterItsRepairsStoresTheVersion(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newUnreadableAskService(t)
	versions, _ := documentRowCounts(t, service, id)
	checks := installAtSettlementVersionChecks(t, service, map[int32]int{2: pmdoc.BuiltSchemaVersion() + 1})
	settleCurrentGeneration(t, service, id)
	if got := checks.Load(); got < 3 {
		t.Fatalf("the settlement ran %d write checks after the first install, want a second try at its version", got)
	}
	requireRoomOpen(t, service, id, "after a second install during the version render of a settlement that wrote repairs")
	if got, _ := documentRowCounts(t, service, id); got != versions+1 {
		t.Errorf("the settlement left %d versions, want %d", got, versions+1)
	}
	if stored := latestVersionMarkdown(t, service, id); !strings.Contains(stored, "Which cache TTL?") {
		t.Errorf("the settlement stored %q, want the ask", stored)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTwoMovesInEachTryAtASettlementsVersionAfterItsRepairsFailTheRoom(t *testing.T) {
	useCalloutKindUncreatable(t)
	for _, stamp := range []bool{false, true} {
		name := "repair alone"
		if stamp {
			name = "stamp and repair"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			service, id := newUnreadableAskService(t)
			if stamp {
				peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
				typeUnstampedBlock(t, peer, typedOnAPage)
				waitForLandedAppends(t, service, id)
				if repairs := storedBlockIDRepairs(t, service, id); repairs == 0 {
					t.Fatal("the repaired settlement's fixture owes no stamp")
				}
			}
			waitForLandedAppends(t, service, id)
			versions, updates := documentRowCounts(t, service, id)
			var eventsBefore int
			if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from events where payload->>'artifact_id' = $1`, id).Scan(&eventsBefore); err != nil {
				t.Fatal(err)
			}
			checks := installAtSettlementVersionChecks(t, service, map[int32]int{2: pmdoc.BuiltSchemaVersion() + 1, 3: 1, 4: pmdoc.BuiltSchemaVersion() + 1})
			settleCurrentGeneration(t, service, id)
			if got := checks.Load(); got < 4 {
				t.Fatalf("the settlement ran %d write checks after the first install, want both tries checked twice", got)
			}
			state := service.room(id)
			state.mu.Lock()
			failed := state.failed
			state.mu.Unlock()
			if failed == nil {
				t.Error("after two moves in each try at the version of a settlement that wrote repairs the room is open, want it failed")
			}
			if !errors.Is(failed, ErrSchemaChangedDuringWrite) {
				t.Errorf("the repaired settlement failed with %v, want the repeated schema move's refusal", failed)
			}
			if got, storedUpdates := documentRowCounts(t, service, id); got != versions {
				t.Errorf("the settlement left %d versions, want the %d before it", got, versions)
			} else if storedUpdates != updates {
				t.Errorf("the abandoned repaired settlement stored %d updates, want the %d before it", storedUpdates, updates)
			}
			var eventsAfter int
			if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from events where payload->>'artifact_id' = $1`, id).Scan(&eventsAfter); err != nil {
				t.Fatal(err)
			}
			if eventsAfter != eventsBefore {
				t.Errorf("the abandoned repaired settlement left %d events, want the %d before it", eventsAfter, eventsBefore)
			}
		})
	}
}
