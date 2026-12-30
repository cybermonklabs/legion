//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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

func waitForOwnerLockWaiters(t *testing.T, service *Service, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d transactions to wait for the owner lock the settlement holds", want), func() (int, bool) {
		var waiters int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
		`).Scan(&waiters); err != nil {
			t.Errorf("read who waits for the owner lock: %v", err)
			return 0, true
		}
		return waiters, waiters == want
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
	checks := installAtSettlementVersionChecks(t, service, map[int32]int{2: pmdoc.BuiltSchemaVersion() + 1})
	passes := watchLaterSettlePasses(t, service, id)
	service.settle = 20 * time.Millisecond
	settleCurrentGeneration(t, service, id)
	if checks.Load() < 2 {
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
	var issueKey string
	if err := service.store.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, id).Scan(&issueKey); err != nil {
		t.Fatalf("read the document's issue: %v", err)
	}
	checks := installAtSettlementVersionChecks(t, service, map[int32]int{2: pmdoc.BuiltSchemaVersion() + 1})
	installBeforeRender := service.beforeSettleVersionRender
	deleted, closed := make(chan error, 1), make(chan error, 1)
	var removal sync.Once
	service.beforeSettleVersionRender = func(room string, read *pmdoc.Node, reused bool) {
		installBeforeRender(room, read, reused)
		removal.Do(func() {
			go func() { deleted <- deleteDocument(ctx, service.store, issueKey, id) }()
			waitForOwnerLockWaiters(t, service, 1)
			go func() { closed <- service.CloseDeletedRoom(ctx, id) }()
			waitForOwnerLockWaiters(t, service, 2)
		})
	}
	settleCurrentGeneration(t, service, id)
	if checks.Load() < 2 {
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

// A settlement that starts again once its project's copy lock refused it under its room pins the
// block schema served as the restart starts. Here the schema served as the first attempt starts
// gives a callout the kind "note" by default and no title, and a schema that moves the kind's
// default to "warning" and gives the title "Draft" is installed as the first attempt stores its block
// ids alone: the restart stores one version, whose callouts carry the installed schema's title. A
// restart that kept the first attempt's schema would find that an install moved a default under its
// version, and would store none.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARestartForTheCopyLockSettlesUnderTheSchemaServedAsItStarts(t *testing.T) {
	pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
	service, _ := newTestService(t)
	service.settle = time.Hour
	document := documentWithARemovedOpenAsk(t, service, calloutsDocument, typedOnAPage)
	generation := roomGeneration(t, service, document)
	versions, _ := documentRowCounts(t, service, document)
	installCalloutDefaults(t, "note", nil)
	var commits atomic.Int32
	service.beforeSettleCommit = func(room string) {
		if room == document && commits.Add(1) == 1 {
			installCalloutDefaults(t, "warning", "Draft")
		}
	}

	settled, held := settleBesideACopyLockHolder(t, service, document, generation)

	if err := testwait.Receive(t, "the holder to take the room and commit", held); err != nil {
		t.Errorf("the holder of the copy lock failed: %v", err)
	}
	if outcome := testwait.Receive(t, "the settlement to end", settled); outcome.next != settleEnded || outcome.err != nil {
		t.Errorf("the settlement ended with next %v and error %v, want it settled", outcome.next, outcome.err)
	}
	if got, _ := documentRowCounts(t, service, document); got != versions+1 {
		t.Fatalf("the settlement left %d versions, want %d: its first attempt stores the ids alone and its restart one version", got, versions+1)
	}
	if stored := latestVersionMarkdown(t, service, document); strings.Count(stored, ` title="Draft"`) != 2 || strings.Count(stored, typedOnAPage) != 1 {
		t.Errorf("the restart stored %q, want the typed text and both callouts with the installed schema's title", stored)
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
	_, evict := holdFailedEviction(t, service, id)
	settleCurrentGeneration(t, service, id)
	if !sent.Load() {
		t.Fatal("the settlement judged no version, so nothing was sent before it")
	}
	failed := service.roomFailure(id)
	evict()
	if !errors.Is(failed, ErrRoomBehindHead) {
		t.Errorf("the overtaken settlement failed its room with %v, want the append gate's refusal of a stamp behind the one it had sent", failed)
	}
	if gotVersions, gotUpdates := documentRowCounts(t, service, id); gotVersions != versions || gotUpdates != updates {
		t.Errorf("the overtaken settlement left %d versions and %d updates, want the %d and %d before it", gotVersions, gotUpdates, versions, updates)
	}
	if repairs := storedBlockIDRepairs(t, service, id); repairs == 0 {
		t.Error("the stored document owes no block id, so the overtaken settlement stored its stamp")
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallBeforeASettlementsVersionKeepsWhoTypedTheQuestion(t *testing.T) {
	const question = "Which cache TTL?"
	for _, test := range []struct {
		name     string
		installs int
		at       func(service *Service, install func())
	}{
		{"as the settlement takes its authors", 1, func(service *Service, install func()) {
			service.afterSettleAuthorsTake = func(string) { install() }
		}},
		{"once the settlement has read the room", 1, func(service *Service, install func()) {
			service.afterSettleRead = func(string) { install() }
		}},
		{"after as many counts of its stamp's items as edits may outrun", itemCountAttempts, func(service *Service, install func()) {
			service.afterSettleItemsCounted = install
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			settleNow(service, id)
			editAsBrowserPeer(t, service, id, 1, reuseBob, appendUnidentifiedBlocks(t, askingFor(question)))
			waitForLandedAppends(t, service, id)
			installed := 0
			test.at(service, func() {
				if installed == test.installs {
					return
				}
				installed++
				since := 1
				if installed%2 == 0 {
					since = pmdoc.BuiltSchemaVersion() + 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Errorf("install the schema that makes a callout's kind creatable from %d: %v", since, err)
				}
			})

			settleCurrentGeneration(t, service, id)

			if installed != test.installs {
				t.Fatalf("%d installs landed during the settlement, want %d", installed, test.installs)
			}
			requireRoomOpen(t, service, id, "after the settlement")
			if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, question) != 1 || strings.Count(stored, calloutKindDefault) != 2 {
				t.Errorf("the settlement stored %q, want the question and both callouts in the installed schema's spelling", stored)
			}
			if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
				t.Errorf("after the settlement the stored document owes %d block ids, want none", repairs)
			}
			editAsBrowserPeer(t, service, id, 2, reuseAlice, appendBlocks(t, "Alice's line.\n"))
			waitForLandedAppends(t, service, id)

			settleNow(service, id)

			if author := askAuthorByQuestion(t, service, id, question); author != reuseBob {
				t.Errorf("the question is by %+v, want bob, who typed it", author)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallAfterTheItemCountKeepsADocumentWithinItsItemLimit(t *testing.T) {
	settle := func(full limitedDocument) { settleNow(full.service, full.id) }
	for _, test := range []struct {
		name       string
		stored     string
		room       int
		count      int
		write      func(full limitedDocument)
		roomAfter  int
		withoutIDs int
	}{
		{"a settlement's block ids", calloutsDocument, 1, 1, settle, 1, 1},
		{"a settlement's repairs", calloutsDocument + "\n" + limitedAsk, 2, 2, settle, 1, 0},
		{"the backfill's block ids", calloutsDocument, 1, 1, func(full limitedDocument) { full.service.backfillBlockIDs(t.Context(), full.id) }, 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			full := newLimitedDocument(t, testItemLimit, test.stored, "Typed one.\n", test.room)
			counts := 0
			full.service.afterSettleItemsCounted = func() {
				if counts++; counts == test.count {
					installRespellingSchema(t)
				}
			}

			test.write(full)

			if counts < test.count {
				t.Fatalf("the write counted the document's items %d times, want the install after count %d", counts, test.count)
			}
			full.requireLoads(test.roomAfter, test.withoutIDs)
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringTheItemCountHasTheItemsCountedAgain(t *testing.T) {
	useCalloutKindUncreatable(t)
	const limit = 4
	service := &Service{roomItemLimit: limit}
	doc := newDocumentCopy()
	array := doc.GetArray("items")
	runs := 0
	if err := service.transactWithinItemLimit(t.Context(), doc, func(transaction *crdt.Transaction, _ func() error) error {
		items := 1
		if runs++; runs == 1 {
			items = limit + 1
			installRespellingSchema(t)
		}
		for range items {
			array.Insert(transaction, 0, []any{1})
		}
		return nil
	}, nil); err != nil || runs != 3 || array.Len() != 1 {
		t.Errorf("a write whose first count an install overtook answered %v after %d runs with %d items, want it stored with 1 item after two counts and the write", err, runs, array.Len())
	}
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
			_, evict := holdFailedEviction(t, service, id)
			settleCurrentGeneration(t, service, id)
			if got := checks.Load(); got < 4 {
				t.Fatalf("the settlement ran %d write checks after the first install, want both tries checked twice", got)
			}
			failed := service.roomFailure(id)
			evict()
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringASettlementWhoseRepairsPassTheItemLimitSettlesOnTheNextPass(t *testing.T) {
	const question = "Which region goes first?"
	for _, test := range []struct {
		name    string
		install bool
		at      func(service *Service, install func(string))
	}{
		{"no install lands", false, func(*Service, func(string)) {}},
		{"an install lands before the stamp", true, func(service *Service, install func(string)) { service.afterSettleRead = install }},
		{"an install lands before the repairs are counted", true, func(service *Service, install func(string)) { service.afterSettleReconcile = install }},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, "Kept.\n")
			settleNow(service, id)
			editAsBrowserPeer(t, service, id, 1, reuseBob, askBesideMalformedOne(t, question))
			waitForLandedAppends(t, service, id)
			service.afterSettleItemsCounted = func() { service.roomItemLimit = 1 }
			test.at(service, func(string) { installRespellingSchema(t) })
			reconciled, install := false, service.afterSettleReconcile
			service.afterSettleReconcile = func(room string) {
				reconciled = true
				if install != nil {
					install(room)
				}
			}

			outcome := service.settleRoomWithin(t.Context(), id, roomGeneration(t, service, id), false)

			if overtaken := outcome.next == settleOvertaken; overtaken != test.install {
				t.Errorf("the settlement ended with %d (%v), so an install arms the next pass: %t, want %t", outcome.next, outcome.err, overtaken, test.install)
			}
			if !reconciled {
				t.Fatal("the settlement ended before it planned its repairs, so the item limit refused none")
			}
			service.afterSettleRead, service.afterSettleItemsCounted, service.afterSettleReconcile, service.roomItemLimit = nil, nil, nil, maxUpdateItems
			requireRoomOpen(t, service, id, "after the refused repairs")
			if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
				t.Errorf("after the refused repairs the stored document owes %d block ids, want the minted ids stored", repairs)
			}
			var postponed bool
			if err := service.store.Pool.QueryRow(t.Context(), `
				select coalesce(tried_at > now(), false) from doc_settlements_pending where artifact_id = $1
			`, id).Scan(&postponed); err != nil {
				t.Fatalf("read the settlement the document owes: %v", err)
			}
			if postponed == test.install {
				t.Errorf("the document's next settlement is put off: %t, want %t", postponed, !test.install)
			}
			recorded := authorsBesideMalformedAsk(t, service.store, id)
			if authors := slices.Collect(maps.Values(recorded)); len(authors) != 1 || authors[0] != reuseBob {
				t.Errorf("the settlement recorded the authors %+v for the question it gave an id, want bob", recorded)
			}
			editAsBrowserPeer(t, service, id, 2, reuseAlice, appendBlocks(t, "Alice's line.\n"))
			waitForLandedAppends(t, service, id)

			settleNow(service, id)

			if author := askAuthorByQuestion(t, service, id, question); author != reuseBob {
				t.Errorf("the question is by %+v, want bob, who typed it", author)
			}
			requireRoomOpen(t, service, id, "after the next pass")
		})
	}
}
