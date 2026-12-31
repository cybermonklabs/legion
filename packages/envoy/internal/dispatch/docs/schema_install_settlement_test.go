//go:build testhooks

package docs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// A version that was stored under an earlier schema, or by a release that named none, holds a
// document that says the same words: its text differs only in what the served schema writes out.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditTakenBackUnderALaterSchemaIsHeldByTheVersionBeforeTheInstall(t *testing.T) {
	for _, row := range []struct {
		name  string
		store string
	}{
		{name: "a version that names the earlier schema"},
		{name: "a version of the release before, which names none", store: `
			update artifact_version_forms form set schema_digest = '' from artifact_versions version
			where form.version_id = version.id and version.artifact_id = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			settleCurrentGeneration(t, service, id)
			number, earlier := newestVersion(t, service, id)
			if row.store != "" {
				if tag, err := service.store.Pool.Exec(t.Context(), row.store, id); err != nil || tag.RowsAffected() == 0 {
					t.Fatalf("store the version as the release before does: %v, %v", tag, err)
				}
			}
			installRespellingSchema(t)
			write := func(find, with string) {
				t.Helper()
				if _, err := joinedApplyOps(service, id, []model.EditOp{{Op: "replace", Find: find, With: with}}, reuseAgent, nil); err != nil {
					t.Fatalf("replace %q by %q: %v", find, with, err)
				}
			}
			requireChanged := func(what string, want bool) {
				t.Helper()
				text := roomMarkdown(t, service, id)
				if text == earlier {
					t.Fatalf("%s: the document reads as version %d stores it, so the install spelled nothing in another way", what, number)
				}
				if changed, err := service.ChangedSinceVersion(t.Context(), id, text); err != nil || changed != want {
					t.Errorf("%s: the document is changed since its version: %t (%v), want %t", what, changed, err, want)
				}
				settleCurrentGeneration(t, service, id)
				if stored, _ := newestVersion(t, service, id); (stored != number) != want {
					t.Errorf("%s: the settlement left version %d as the newest, and it was %d before, want a new one %t", what, stored, number, want)
				}
			}
			write("Outside paragraph.", "Another paragraph.")
			write("Another paragraph.", "Outside paragraph.")
			requireChanged("an edit and its undoing", false)
			write("Outside paragraph.", "Another paragraph.")
			requireChanged("an edit", true)
		})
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

func installAtSettlementVersionChecks(t *testing.T, service *Service, installs map[int32]func(*testing.T)) *atomic.Int32 {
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
		if install, listed := installs[checks.Add(1)]; listed {
			install(t)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return checks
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTwoInstallsDuringASettlementsVersionRenderWithAPageOpenStoreTheVersionInThatPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	typeUnstampedBlock(t, peer, typedOnAPage)
	waitForLandedAppends(t, service, id)
	versions, _ := documentRowCounts(t, service, id)
	checks := installAtSettlementVersionChecks(t, service, map[int32]func(*testing.T){2: installThirdSpellingSchema})
	settleCurrentGeneration(t, service, id)
	if got := checks.Load(); got != 3 {
		t.Fatalf("the settlement ran its version step %d times, want once and once more after each of two installs", got)
	}
	requireRoomOpen(t, service, id, "after two installs during the settlement's version render")
	if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
		t.Errorf("after the settlement the stored document owes %d block ids, want the stamped ids stored", repairs)
	}
	if got, _ := documentRowCounts(t, service, id); got != versions+1 {
		t.Errorf("the settlement left %d versions, want %d", got, versions+1)
	}
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, typedOnAPage) != 1 || strings.Count(stored, calloutKindThird) != 2 {
		t.Errorf("the settlement stored %q, want the typed text once in the served schema's spelling", stored)
	}
}

// A settlement that wrote repairs and that installs overtake during its version render runs that
// render until none does: its document stays open, and it stores the version, the updates and the
// events that the same settlement run after the last install stores.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARepairedSettlementInstallsOvertakeStoresWhatOneRunAfterThemStores(t *testing.T) {
	useCalloutKindUncreatable(t)
	two := map[int32]func(*testing.T){2: installThirdSpellingSchema}
	four := map[int32]func(*testing.T){2: installEarlierSchemaAgain, 3: installRespellingSchema, 4: installThirdSpellingSchema}
	for _, row := range []struct {
		name     string
		stamp    bool
		installs map[int32]func(*testing.T)
	}{
		{name: "two installs, repair alone", installs: two},
		{name: "two installs, stamp and repair", stamp: true, installs: two},
		{name: "four installs, repair alone", installs: four},
		{name: "four installs, stamp and repair", stamp: true, installs: four},
	} {
		t.Run(row.name, func(t *testing.T) {
			type stored struct {
				versions, updates int
				version           string
				events            []string
			}
			settled := func(installs map[int32]func(*testing.T)) (stored, int32) {
				t.Helper()
				installEarlierSchemaAgain(t)
				service, id := newUnreadableAskService(t)
				if row.stamp {
					typeUnstampedBlock(t, newRoomPeer(t, service, id, 1, reuseAlice, nil), typedOnAPage)
				}
				waitForLandedAppends(t, service, id)
				if row.stamp && storedBlockIDRepairs(t, service, id) == 0 {
					t.Fatal("before its settlement the document owes no stamp")
				}
				versions, updates := documentRowCounts(t, service, id)
				var latest int64
				if err := service.store.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&latest); err != nil {
					t.Fatal(err)
				}
				var checks int32
				if installs != nil {
					counted := installAtSettlementVersionChecks(t, service, installs)
					settleCurrentGeneration(t, service, id)
					checks = counted.Load()
				} else {
					installThirdSpellingSchema(t)
					settleCurrentGeneration(t, service, id)
				}
				requireRoomOpen(t, service, id, "after a settlement that wrote repairs")
				if owed := storedBlockIDRepairs(t, service, id); owed != 0 {
					t.Errorf("after its settlement the stored document owes %d block ids, want none", owed)
				}
				var events []string
				if err := service.store.Pool.QueryRow(t.Context(), `select coalesce(array_agg(type order by id), '{}') from events where id > $1`, latest).Scan(&events); err != nil {
					t.Fatal(err)
				}
				afterVersions, afterUpdates := documentRowCounts(t, service, id)
				return stored{
					versions: afterVersions - versions, updates: afterUpdates - updates,
					version: latestVersionMarkdown(t, service, id), events: events,
				}, checks
			}
			got, checks := settled(row.installs)
			if want := int32(len(row.installs) + 2); checks != want {
				t.Errorf("the settlement ran its version step %d times, want %d: once and once more after each install", checks, want)
			}
			want, _ := settled(nil)
			if want.versions != 1 || strings.Count(want.version, calloutKindThird) != 2 || !slices.Contains(want.events, "block.invalid") {
				t.Fatalf("the settlement after the installs stored %+v, want one version and a repair", want)
			}
			if got.versions != want.versions || got.updates != want.updates || got.version != want.version || !slices.Equal(got.events, want.events) {
				t.Errorf("the overtaken settlement stored\n  %+v\nwant what the settlement after the installs stores\n  %+v", got, want)
			}
		})
	}
}
