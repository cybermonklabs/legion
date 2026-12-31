//go:build testhooks

package docs

import (
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	limitedText   = "Kept paragraph.\n"
	typedThree    = "Typed one.\n\nTyped two.\n\nTyped three.\n"
	testItemLimit = 1024
)

func TestASettlementKeepsADocumentWithinItsItemLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		stored       string
		typed        string
		room         int
		lateEdits    int
		settlesAfter int
		roomAfter    int
		withoutIDs   int
	}{
		{name: "the block ids do not fit", stored: limitedText, typed: typedThree, room: 1, roomAfter: 1, withoutIDs: 3},
		{name: "an edit takes the room the block ids were counted into", stored: limitedText, typed: typedThree, room: 3, lateEdits: 1, roomAfter: 2, withoutIDs: 3},
		{name: "an edit lands after each count of one settlement", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 64, lateEdits: itemCountAttempts, settlesAfter: 2, roomAfter: 62 - itemCountAttempts},
		{name: "the block id fits and the repair does not", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 1, roomAfter: 0},
		{name: "an edit not yet stored takes the room the repair needs", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 2, lateEdits: 1, roomAfter: 0},
		{name: "the block id and the repair fit", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 64, settlesAfter: 1, roomAfter: 62},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, test.room)
			edits := 0
			full.service.afterSettleItemsCounted = func() {
				if edits < test.lateEdits {
					edits++
					full.service.srv.GetDoc(full.id).Transact(func(transaction *crdt.Transaction) { FillItemsForTest(transaction, "late"+strconv.Itoa(edits), 1) })
				}
			}

			for settlement := 1; settlement <= max(2, test.settlesAfter); settlement++ {
				settleNow(full.service, full.id)
				full.requireOwed(test.settlesAfter == 0 || settlement < test.settlesAfter, "after settlement "+strconv.Itoa(settlement))
				state := full.service.room(full.id)
				state.mu.Lock()
				failures, armed := state.settleFailures, full.service.isSettleTimerArmed(state.settle)
				state.mu.Unlock()
				if failures != 0 {
					t.Errorf("settlement %d counted %d failures, which arm a retry, want none", settlement, failures)
				}
				if settlement == 1 && test.lateEdits > 0 && !armed {
					t.Error("the edits that outran settlement 1 armed no later one")
				}
			}
			assertStoredOrder(t, full.service, full.id)
			full.requireLoads(test.roomAfter, test.withoutIDs)
		})
	}
}

// A settlement whose repairs pass the item limit stores its block ids alone and still holds the room
// open for them. A delete that waited for it takes the owner's lock next, and the room's close waits
// for the settlement, so the settlement asks for no owner lock after its commit.
func TestASettlementThatStoresItsBlockIDsAloneLetsTheCloseOfItsDeletedDocumentGoOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	id := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, id, "Kept.\n")
	settleNow(service, id)
	editAsBrowserPeer(t, service, id, 1, reuseAlice, askBesideMalformedOne(t, "Who signs off on the launch?"))
	waitForLandedAppends(t, service, id)
	if owed := storedBlockIDRepairs(t, service, id); owed == 0 {
		t.Fatal("the typed question is stored with an id before the settlement, want it to owe one")
	}
	var issueKey string
	if err := database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, id).Scan(&issueKey); err != nil {
		t.Fatalf("read the document's issue: %v", err)
	}
	waitForOwnerLockWaiters := func(want int) {
		testwait.Until(t, strconv.Itoa(want)+" transactions to wait for the owner lock the settlement holds", func() (int, bool) {
			waiting, _ := storetest.OwnerLockWaiters(t, database)
			return waiting, waiting == want
		})
	}
	counts := 0
	service.afterSettleItemsCounted = func() {
		counts++
		service.roomItemLimit = 1
	}
	deleted, closed := make(chan error, 1), make(chan error, 1)
	service.afterSettleReconcile = func(string) {
		go func() { deleted <- deleteDocument(ctx, database, issueKey, id) }()
		waitForOwnerLockWaiters(1)
		go func() { closed <- service.CloseDeletedRoom(ctx, id) }()
		waitForOwnerLockWaiters(2)
	}

	settleNow(service, id)

	if err := testwait.Receive(t, "the delete to commit once the settlement has", deleted); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the deleted document's close to return", closed); err != nil {
		t.Fatalf("close the room of the document deleted during its settlement: %v", err)
	}
	if counts != 1 {
		t.Errorf("the settlement counted its items %d times and passed, want once, for the block ids", counts)
	}
	if service.srv.GetDoc(id) != nil {
		t.Error("the deleted document's room is still resident after its close")
	}
	if owed := storedBlockIDRepairs(t, service, id); owed != 0 {
		t.Errorf("after the settlement the stored document owes %d block ids, want them stored without the repairs", owed)
	}
}

func TestASettlementWithoutItsRepairsAnnouncesItsHead(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, limitedText+limitedAsk, "Typed one.\n", 1)
	other := newTestServiceOn(t, storetest.SecondProcess(t, full.database))
	other.settle = time.Hour
	holdRoomsResident(t, other)
	setRoomFaults(t, other, roombus.FaultSettings{RereadOff: true})
	runCatchUps(t, other)
	if err := other.warmLiveDocument(t.Context(), full.id); err != nil {
		t.Fatal(err)
	}
	before := storedHead(t, full.database, full.id)

	settleNow(full.service, full.id)

	full.requireOwed(true, "after its repair was refused")
	if head := storedHead(t, full.database, full.id); head == before {
		t.Fatal("the settlement stored no block id, so it has no head to announce")
	}
	waitFor(t, 30*time.Second, "the other process's room to hold the block id", func() bool { return !roomBehind(t, other, full.id) })
}

func TestSettlingAnIssueTriesItsFullDocumentOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		stored     string
		typed      string
		withoutIDs int
	}{
		{name: "its block ids do not fit", stored: limitedText, typed: typedThree, withoutIDs: 3},
		{name: "its repair does not fit", stored: limitedText + limitedAsk, typed: "Typed one.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, 1)
			settleNow(full.service, full.id)

			tries := 0
			full.service.afterSettleWarm = func(string) { tries++ }
			logged := strings.Count(full.logs.String(), full.id)
			if err := full.service.SettleIssueDocuments(t.Context(), "DOC-1"); err != nil {
				t.Errorf("settle the issue's documents: %v, want the full document left owed", err)
			}
			full.service.afterSettleWarm = nil
			if said := strings.Count(full.logs.String(), full.id) - logged; tries != 1 || said != 1 {
				t.Errorf("settling the issue's documents tried the full document %d times and warned %d times, want 1 and 1", tries, said)
			}
			full.requireOwed(true, "after its issue's documents settled")
			if report := full.service.backfillBlockIDs(t.Context(), full.id); report.Stamped != 0 || errors.Is(report.Err, ErrDocumentTooLarge) != (test.withoutIDs > 0) {
				t.Errorf("the backfill reports %d ids and %v, want none, and the document too large while %d blocks have no id", report.Stamped, report.Err, test.withoutIDs)
			}
		})
	}
}

func TestARefusedSettlementOfAFullDocumentKeepsItsAnchorsOnTheirBlocks(t *testing.T) {
	t.Parallel()
	split := splitKeepingTheBlockID(t, "beta")
	unrepaired := func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			if block.ID() == "malformed" && !clearAskInvalidAttribute(block) {
				t.Error("the settled ask is not marked invalid, so no repair is left to refuse")
			}
		}
		return split(tree)
	}
	for _, test := range []struct {
		name       string
		edit       func(*pmdoc.Node) *pmdoc.Node
		room       int
		refusedIDs int
	}{
		{name: "the new ids of the later half and of an ask do not fit", refusedIDs: 2, edit: func(tree *pmdoc.Node) *pmdoc.Node {
			return prependParagraphWithID(t, "Preface.", "malformed")(split(tree))
		}},
		{name: "the later half has an id of its own and the ask's repair does not fit", edit: func(tree *pmdoc.Node) *pmdoc.Node {
			tree = unrepaired(tree)
			pmdoc.EnsureBlockIDsWith(tree, nil)
			return tree
		}},
		{name: "the later half's new id fits and the ask's repair does not", room: 1, edit: unrepaired},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, "Alpha beta.\n"+limitedAsk, "Outro.\n", 512)
			settleNow(full.service, full.id)
			full.requireOwed(false, "with room for its repairs")
			held := anchorCommentOn(t, full.service, full.id, "beta")
			authors := recordedAskAuthors(t, full.database, full.id)
			if _, recorded := authors["malformed"]; !recorded {
				t.Fatalf("the settled document records the ask authors %+v, want malformed among them", authors)
			}
			if err := full.service.Evict(t.Context(), full.id); err != nil {
				t.Fatal(err)
			}
			full.updateStored(test.edit)
			full.fillStored(test.room)
			wasCleared := ""
			if test.refusedIDs > 0 {
				wasCleared = held
			}
			requireAnchor := func(when string, repeated bool) {
				t.Helper()
				stored := persistedProofTree(t, full.database, full.id)
				at := slices.IndexFunc(stored.Children, func(block *pmdoc.Node) bool {
					return len(block.Children) > 0 && block.Children[0].Text == "beta"
				})
				if at < 1 || stored.Children[at-1].ID() != held || (stored.Children[at].ID() == held) != repeated {
					t.Fatalf("%s the document holds %+v, want the half before beta to keep %q, and the one from beta on to repeat it: %t", when, stored.Children, held, repeated)
				}
				block, cleared := anchorBlockAndClear(t, full.service, "comments", anchoredStageComment)
				want := stored.Children[at].ID()
				if repeated {
					want = ""
				}
				if block != want || cleared != wasCleared {
					t.Errorf("%s the comment names the block %q and records the cleared id %q, want %q and %q", when, block, cleared, want, wasCleared)
				}
				if block == "" {
					return
				}
				path, err := full.service.BlockPath(t.Context(), full.id, block)
				if err != nil {
					t.Fatal(err)
				}
				if path.Path[0].Index != at {
					t.Errorf("%s a read shows the comment on block %d, want %d, where its mark lies", when, path.Path[0].Index, at)
				}
			}
			written := func() (rows string) {
				t.Helper()
				if err := full.database.Pool.QueryRow(t.Context(), `
					select format('%s updates, %s events, comment %s', (select count(*) from doc_updates where artifact_id = $1),
						(select count(*) from events), (select xmin from comments where id = $2))
				`, full.id, anchoredStageComment).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}

			settleNow(full.service, full.id)
			full.requireOwed(true, "after the refused settlement")
			requireAnchor("after the refused settlement", test.refusedIDs > 0)
			if recorded := recordedAskAuthors(t, full.database, full.id); !maps.Equal(recorded, authors) {
				t.Errorf("after the refused settlement the recorded ask authors are %+v, want %+v", recorded, authors)
			}
			before := written()
			settleNow(full.service, full.id)
			full.requireOwed(true, "after a second refused settlement")
			if after := written(); after != before {
				t.Errorf("a second refused settlement left %s, want %s", after, before)
			}
			full.requireLoads(0, test.refusedIDs)

			full.service.roomItemLimit += 64
			settleNow(full.service, full.id)
			full.requireOwed(false, "once its repairs fit")
			requireAnchor("once its repairs fit", false)
		})
	}
}

func TestARefusedSettlementReadsAnAnchorInWordsStoredAheadOfTheirParagraph(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, "Alpha.\n", "Outro.\n", 512)
	settleNow(full.service, full.id)
	if err := full.service.Evict(t.Context(), full.id); err != nil {
		t.Fatal(err)
	}
	full.fillStored(40)
	versioned := NewPgVersioned(full.database)
	state := crdt.EncodeStateAsUpdateV1(loadDocument(t, versioned, full.id).Doc, nil)
	typed := func(client crdt.ClientID, change func(*pmdoc.Node)) (update []byte) {
		t.Helper()
		page := copyPageDocument(t, state, client)
		fragment := page.GetXmlFragment(fragmentName)
		update = docspeer.Transact(page, func(transaction *crdt.Transaction) {
			tree, err := pmdoc.ReadInTransaction(transaction, fragment)
			if err != nil {
				t.Fatal(err)
			}
			change(tree)
			if err := pmdoc.Update(transaction, fragment, tree); err != nil {
				t.Fatal(err)
			}
		})
		state = crdt.EncodeStateAsUpdateV1(page, nil)
		return update
	}
	paragraph := typed(7101, func(tree *pmdoc.Node) {
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "No id."}}}, paragraphNode("typed", "Typed "))
	})
	words := typed(7102, func(tree *pmdoc.Node) {
		block := tree.Children[len(tree.Children)-1]
		block.Children = append(block.Children, &pmdoc.Node{Type: "text", Text: "mine", Marks: []pmdoc.Mark{{
			Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(anchoredStageComment), By: pmdoc.Some("user:alice")}},
		}}})
	})
	if _, _, err := versioned.AppendGuardedUpdate(t.Context(), full.id, words); err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, versioned, full.id, paragraph)
	if guardedMarkerCount(t, full.database, full.id) == 0 {
		t.Fatal("the words stored ahead of their paragraph have no marker, so no reader has a part to put back")
	}
	insertAnchorRow(t, full.service, full.id, "comment", anchoredStageComment, anchoredStageComment, "mine")
	pinAnchorBlock(t, full.service, "comments", anchoredStageComment, "typed")
	full.service.roomItemLimit = loadDocument(t, versioned, full.id).Doc.StructCount()

	settleNow(full.service, full.id)
	full.requireOwed(true, "after the settlement whose block id does not fit")
	block, _ := anchorBlockAndClear(t, full.service, "comments", anchoredStageComment)
	if orphaned := loadCommentAnchor(t, full.service, anchoredStageComment).Orphaned; orphaned || block != "typed" {
		t.Errorf("after the settlement the comment on the shown words names the block %q, and is orphaned: %t; want it on the block typed", block, orphaned)
	}
}

func TestSettlingAnIssueReportsADocumentPastTheItemLimit(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, limitedText, typedThree, 1)
	past := encoding.NewEncoder()
	past.WriteVarUint(1)
	past.WriteVarUint(maxUpdateItems + 1)
	compactAged(t, NewPgVersioned(full.database), full.database, full.id)
	if _, err := full.database.Pool.Exec(t.Context(), `update doc_updates set update = $2 where artifact_id = $1`, full.id, past.Bytes()); err != nil {
		t.Fatal(err)
	}

	err := full.service.SettleIssueDocuments(t.Context(), "DOC-1")

	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("settle the documents of an issue whose document no reader loads: %v, want its load's refusal", err)
	}
	if logs := full.logs.String(); !strings.Contains(logs, "settle a document of an issue") {
		t.Errorf("the logs name no document that did not settle: %s", logs)
	}
}

func TestTheResumptionLetsAFullDocumentRest(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		stored string
		typed  string
	}{
		{name: "its block ids do not fit", stored: limitedText, typed: typedThree},
		{name: "its repair does not fit", stored: limitedText + limitedAsk, typed: "Typed one.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, 1)
			full.requireResumed(true, "before its first settlement")

			settleNow(full.service, full.id)
			full.requireOwed(true, "after the refused settlement")
			full.waitedSinceRefusal(fullDocumentResumeWait - time.Minute)
			full.requireResumed(false, "a minute before its wait ends")
			full.waitedSinceRefusal(time.Minute)
			full.requireResumed(true, "once its wait ended")
		})
	}
}

func TestAFullDocumentSettlesOnceCompactionMadeRoom(t *testing.T) {
	t.Parallel()
	const deleted = 100
	full := newLimitedDocument(t, testItemLimit, limitedText, typedThree, 4*deleted)
	full.updateStored(appendUnidentifiedBlocks(t, strings.Repeat("Deleted.\n\n", deleted)))
	full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:len(tree.Children)-deleted]
		return tree
	})
	full.fillStored(1)
	settleNow(full.service, full.id)
	full.requireLoads(1, 3)
	settleNow(full.service, full.id)
	full.requireOwed(true, "loaded again before compaction")

	if result := compactAged(t, NewPgVersioned(full.database), full.database, full.id); result.outcome != compactCompacted {
		t.Fatalf("the compaction ended as %d, want %d", result.outcome, compactCompacted)
	}
	settleNow(full.service, full.id)
	full.requireOwed(true, "after compaction, in the room that was open before it")
	if err := full.service.Evict(t.Context(), full.id); err != nil {
		t.Fatal(err)
	}
	settleNow(full.service, full.id)
	full.requireOwed(false, "loaded again after compaction")
}

type limitedDocument struct {
	t        *testing.T
	service  *Service
	database *store.Store
	logs     *storetest.LockedLog
	id       string
	typed    string
	limit    int
}

func newLimitedDocument(t *testing.T, limit int, stored, typed string, room int) limitedDocument {
	t.Helper()
	database := storetest.Open(t)
	document := createDocument(t, database, stored)
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	service.settle, service.roomItemLimit = time.Hour, limit
	seedServiceText(t, service, document, stored)
	if err := service.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	full := limitedDocument{t: t, service: service, database: database, logs: logs, id: document, typed: typed, limit: limit}
	full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
		emptyMalformedOption(tree)
		return appendUnidentifiedBlocks(t, typed)(tree)
	})
	full.fillStored(room)
	return full
}

func (full limitedDocument) updateStored(update func(*pmdoc.Node) *pmdoc.Node) {
	full.t.Helper()
	full.changeStored(func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		return pmdoc.Update(transaction, fragment, update(tree))
	})
}

func (full limitedDocument) fillStored(room int) {
	full.t.Helper()
	items := loadDocument(full.t, NewPgVersioned(full.database), full.id).Doc.StructCount()
	full.changeStored(func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		FillItemsForTest(transaction, "filler"+strconv.Itoa(items)+"-", full.limit-room-items)
		return nil
	})
	if _, err := full.database.Pool.Exec(full.t.Context(), `
		update doc_updates set content_changed = false
		where artifact_id = $1 and version = (select max(version) from doc_updates where artifact_id = $1)
	`, full.id); err != nil {
		full.t.Fatalf("store the filler as no change of the text: %v", err)
	}
}

func (full limitedDocument) changeStored(change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	full.t.Helper()
	if err := AppendStoredChangeForTest(full.t.Context(), full.database, full.id, change); err != nil {
		full.t.Fatal(err)
	}
}

func (full limitedDocument) requireOwed(want bool, when string) {
	full.t.Helper()
	if owed, err := settlementPending(full.t.Context(), full.database.Pool, full.id); err != nil || owed != want {
		full.t.Errorf("%s the document owes a settlement: %t (%v), want %t", when, owed, err, want)
	}
}

func (full limitedDocument) requireResumed(want bool, when string) {
	full.t.Helper()
	lastTried := func() (at time.Time) {
		full.t.Helper()
		if err := full.database.Pool.QueryRow(full.t.Context(), `
			select coalesce(tried_at, marked_at) from doc_settlements_pending where artifact_id = $1
		`, full.id).Scan(&at); err != nil {
			full.t.Fatal(err)
		}
		return at
	}
	before := lastTried()
	if err := full.service.resumeOwedSettlements(full.t.Context(), 0); err != nil {
		full.t.Fatal(err)
	}
	if taken := !lastTried().Equal(before); taken != want {
		full.t.Errorf("%s the resumption takes the document: %t, want %t", when, taken, want)
	}
}

func (full limitedDocument) waitedSinceRefusal(wait time.Duration) {
	full.t.Helper()
	if _, err := full.database.Pool.Exec(full.t.Context(), `
		update doc_settlements_pending set tried_at = tried_at - make_interval(secs => $2) where artifact_id = $1
	`, full.id, wait.Seconds()); err != nil {
		full.t.Fatal(err)
	}
}

func (full limitedDocument) requireLoads(room, withoutIDs int) {
	full.t.Helper()
	if err := full.service.Evict(full.t.Context(), full.id); err != nil {
		full.t.Fatal(err)
	}
	loaded := loadDocument(full.t, NewPgVersioned(full.database), full.id)
	if left := full.limit - loaded.Doc.StructCount(); left != room {
		full.t.Errorf("the document loads with room for %d items, want %d", left, room)
	}
	if text := docMarkdown(loaded.Doc); !strings.HasSuffix(text, full.typed) {
		full.t.Errorf("the document reads %q, want the typed %q at its end", text, full.typed)
	}
	if tree, err := treeOf(loaded.Doc); err != nil || pmdoc.BlockIDRepairCount(tree) != withoutIDs {
		full.t.Errorf("the document holds %d blocks without an id (%v), want %d", pmdoc.BlockIDRepairCount(tree), err, withoutIDs)
	}
}
