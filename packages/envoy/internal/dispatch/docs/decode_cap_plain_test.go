//go:build !race

// This file holds the decode-cap tests whose fixtures stand at the cap, which the race build does
// not compile. Each fixture is built by about a million ygo writes, each of which the race detector
// instruments and whose items it shadows: measured on two processors, such tests took 50 of the
// 121 minutes a -race run of every test in the package took, and the decode-cap ones among them
// carried its resident memory from 0.8 GB to 9.5 GB. Each drives one goroutine over its fixture
// and then checks a figure or a refusal; what the detector could catch in the writes they drive -
// the room's settlement, its sweep, its stamp - the tests of decode_cap_test.go drive over a small
// document. docs_norace_decode_cap_test, a plain build (BUILD.bazel), runs them.

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// typeAndDelete has browser type n characters one at a time at the front of text, in one edit,
// and delete them all in another, and delivers both to room. Each character is a struct of its
// own, in the browser and in the room, since ygo merges a struct only into the one on its left
// with the clock before it (tryMergeWithLeft, crdt/transaction.go:793 in cybermonklabs/ygo
// v1.55.1-legion.18), and the deletion leaves each where it is, so the room's struct total grows
// by n and its rendering is as it was. Each insert at the front walks past the deleted characters
// already there, so a second call on one text walks the first call's n characters for each of its
// own.
func typeAndDelete(t *testing.T, room, browser *crdt.Doc, text *crdt.YXmlText, n int) {
	t.Helper()
	synced := browser.StateVector()
	browser.Transact(func(txn *crdt.Transaction) {
		for range n {
			text.Insert(txn, 0, "x", nil)
		}
	})
	browser.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, n) })
	deliver(t, room, browser, synced)
}

// pushUndecodable carries artifactID's live document past the decode cap in fact: its whole state
// holds more structs than ygo decodes in one update. A browser types maxUpdateItems/2+1 characters
// one at a time at the front of the first text, in each of two edits, and deletes them all in a
// third, each delivered as its own update, short of the cap, so the room takes every one, as it
// takes a long history arriving edit by edit (typeAndDelete gives why each character stays a
// struct). The document renders as it did. It returns the room's document.
func pushUndecodable(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	room := roomDocument(t, service, artifactID)
	browser, text := peerDocument(t, room)
	typed := 0
	for range 2 {
		synced := browser.StateVector()
		browser.Transact(func(txn *crdt.Transaction) {
			for range maxUpdateItems/2 + 1 {
				text.Insert(txn, 0, "x", nil)
				typed++
			}
		})
		deliver(t, room, browser, synced)
	}
	synced := browser.StateVector()
	browser.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, typed) })
	deliver(t, room, browser, synced)
	if clocks, structs := clockSum(room), structCount(t, room); clocks <= maxUpdateItems || structs <= maxUpdateItems {
		t.Fatalf("the room's document sums to %d clocks and holds %d structs, want both past the %d cap", clocks, structs, maxUpdateItems)
	}
	return room
}

// pushToTheCap carries artifactID's live document to the decode cap exactly: a browser types and
// deletes characters at the front of the first text (typeAndDelete) until the room's struct total
// (countRoomStructs) is maxUpdateItems, the most a document can hold and still decode. Every write
// that adds a struct to it would carry it past. It returns the room's document.
func pushToTheCap(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	room := roomDocument(t, service, artifactID)
	browser, text := peerDocument(t, room)
	for structs := countRoomStructs(room); structs < maxUpdateItems; structs = countRoomStructs(room) {
		typeAndDelete(t, room, browser, text, int(maxUpdateItems-structs))
	}
	if structs, decoded := countRoomStructs(room), structCount(t, room); structs != maxUpdateItems || decoded != maxUpdateItems {
		t.Fatalf("the room's struct total is %d and its state %d structs, want both at the %d cap", structs, decoded, maxUpdateItems)
	}
	return room
}

// pushToTheCapWithAnEdit is pushToTheCap with a change to the document's text: the browser's last
// write before the cap types one character, "x", at the front of the first text and leaves it, an
// edit the room takes within the cap and its settlement versions. It returns the room's document.
func pushToTheCapWithAnEdit(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	room := roomDocument(t, service, artifactID)
	browser, text := peerDocument(t, room)
	for structs := countRoomStructs(room); structs < maxUpdateItems-1; structs = countRoomStructs(room) {
		typeAndDelete(t, room, browser, text, int(maxUpdateItems-1-structs))
	}
	synced := browser.StateVector()
	browser.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
	deliver(t, room, browser, synced)
	if structs, decoded := countRoomStructs(room), structCount(t, room); structs != maxUpdateItems || decoded != maxUpdateItems {
		t.Fatalf("the room's struct total is %d and its state %d structs, want both at the %d cap", structs, decoded, maxUpdateItems)
	}
	return room
}

// askBlockJSON is the ask block carrying blockID in tree, as Node.JSON encodes it, or the error
// that kept it from being encoded.
func askBlockJSON(tree *pmdoc.Node, blockID string) ([]byte, error) {
	var block *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == blockID {
			block = node
		}
		return block == nil
	})
	if block == nil {
		return nil, fmt.Errorf("the tree holds no ask block %s", blockID)
	}
	return block.JSON()
}

// structCount is how many structs doc's whole state holds, as ygo's decoder counts them against
// maxUpdateItems: each client's structs encoded alone, whose update declares their count in its
// header (updateItems).
func structCount(tb testing.TB, doc *crdt.Doc) uint64 {
	tb.Helper()
	full := doc.StateVector()
	var structs uint64
	for client := range full {
		others := maps.Clone(full)
		delete(others, client)
		items, ok := updateItems(crdt.EncodeStateAsUpdateV1(doc, others))
		if !ok {
			tb.Fatalf("client %d's structs encode to an update of more than one client", client)
		}
		structs += items
	}
	return structs
}

// splitRuns is seed with the mark's text "brown" split into two runs, "br" and a bold "own", so
// the mark covers two runs and taking it off writes new format items: one to restore it after the
// first run and one to end it again where the second begins. A mark that is all its runs'
// formatting comes off by deleting the format items around it, which adds no struct.
func splitRuns(seed string) string {
	return strings.Replace(seed, "brown", "br**own**", 1)
}

// The sweep of unrecorded marks unmarks every expired mark in one transaction on the room, which
// cannot be rolled back once begun, and a mark covering more than one run writes new format items
// into the document as it comes off. On a document at the decode cap, or past it, it writes
// nothing: the mark stays, the document is left byte for byte as it was, the settlement it ends
// counts no failure, and every later settlement's pass finds the mark expired again without
// logging it again. A document past the cap is refused on its own count, which no
// copy of it could be made from; one at it, on what the sweep added to a copy.
func TestTheMarkSweepLeavesADocumentAtOrPastTheDecodeCapAsItWas(t *testing.T) {
	// Not parallel: each row holds a document of a million structs in its room and a browser's
	// copy of it.
	for _, test := range []struct {
		name string
		push func(t *testing.T, service *Service, artifactID string) *crdt.Doc
	}{
		{"at the cap", pushToTheCap},
		{"past the cap", pushUndecodable},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs, logger := testLogger(slog.LevelInfo)
			service, artifactID := sweepableDocument(t, logger, splitRuns)
			room := test.push(t, service, artifactID)
			before := crdt.EncodeStateAsUpdateV1(room, nil)

			for range 2 {
				settleCurrentGeneration(t, service, artifactID)
			}
			requireLeftAsItWas(t, service, artifactID, room, before)
			requireMarked(t, service, artifactID, true)
			requireRoomNotFailed(t, service, artifactID)
			requireLoggedOnce(t, service, artifactID, "unrecorded-mark sweep", logs)
		})
	}
}

// A mark that is all its run's formatting comes off by deleting the format items around it, which
// adds no struct, so the sweep takes it off a document at the decode cap: the copy it counted shows
// the sweep adding nothing, and the document it leaves is still within the cap.
func TestTheMarkSweepStillSweepsADocumentAtTheDecodeCapWhereItAddsNoStruct(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := sweepableDocument(t, logger, func(seed string) string { return seed })
	room := pushToTheCap(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)

	settleCurrentGeneration(t, service, artifactID)
	requireWrittenTo(t, service, artifactID, room, before)
	requireMarked(t, service, artifactID, false)
	if structs := countRoomStructs(room); structs > maxUpdateItems {
		t.Fatalf("the sweep left the document's struct total at %d, past the %d cap", structs, maxUpdateItems)
	}
	requireRoomNotFailed(t, service, artifactID)
	requireNeverLogged(t, service, artifactID, "unrecorded-mark sweep", logs)
}

// The block-id stamp mints an id, a new attribute item, for every block a browser edit left without
// one or with another's. On a document at the decode cap, or past it, it writes nothing, whether
// settlement or the backfill runs it, and the document is left byte for byte as it was: settlement
// carries on with the ids unrepaired and counts no failure, and the backfill reports the document
// skipped.
func TestTheBlockIDStampLeavesADocumentAtOrPastTheDecodeCapAsItWas(t *testing.T) {
	// Not parallel: each row holds a million-struct document in its room and a browser's copy.
	for _, document := range []struct {
		name string
		push func(t *testing.T, service *Service, artifactID string) *crdt.Doc
	}{
		{"at the cap", pushToTheCap},
		{"past the cap", pushUndecodable},
	} {
		for _, test := range stampWrites {
			t.Run(document.name+", "+test.name, func(t *testing.T) {
				logs, logger := testLogger(slog.LevelInfo)
				service, artifactID := unstampedDocument(t, logger, func(seed string) string { return seed })
				room := document.push(t, service, artifactID)
				before := crdt.EncodeStateAsUpdateV1(room, nil)

				if report := test.stamp(t, service, artifactID); report != nil &&
					(report.Err != nil || report.Stamped != 0 || report.Skipped != "the stamp would carry the document past the decode cap") {
					t.Fatalf("the backfill reports %+v, want the document skipped at the decode cap", *report)
				}
				requireLeftAsItWas(t, service, artifactID, room, before)
				if pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)) == 0 {
					t.Fatal("a block of a document at the decode cap was stamped")
				}
				requireLoggedOnce(t, service, artifactID, test.write, logs)
			})
		}
	}
}

// An answer is stored on its ask, and while another build serves, whose pages read it from the
// block, settlement writes it back into a block that holds the rest of its ask's state without it
// - a returning block, or one whose answer a full document left out - which adds the answer to the
// document as a new item. On a document at the decode cap, or past it, settlement withholds it, as
// it withholds an answer a full document has no room for: the ask keeps the answer, the document is
// left byte for byte as it was, settlement logs that it withheld the answer and why, and the
// settlement counts no failure, so the room it runs on does not fail.
func TestSettlementWithholdsAnAnswerFromADocumentAtOrPastTheDecodeCapAndCountsNoFailure(t *testing.T) {
	// Not parallel: each row holds a million-struct document in its room and a browser's copy.
	for _, document := range []struct {
		name string
		push func(t *testing.T, service *Service, artifactID string) *crdt.Doc
	}{
		{"at the cap", pushToTheCap},
		{"past the cap", pushUndecodable},
	} {
		t.Run(document.name, func(t *testing.T) {
			logs, logger := testLogger(slog.LevelInfo)
			text := "Ship it on Friday."
			service, artifactID := answeredDocument(t, logger, func(seed string) string { return seed + "\n" }, text)
			room := document.push(t, service, artifactID)
			before := crdt.EncodeStateAsUpdateV1(room, nil)

			settleAnswered(t, service, artifactID)
			requireLeftAsItWas(t, service, artifactID, room, before)
			requireWithheldRepairs(t, logs, artifactID, 1)
			var stored []byte
			if err := service.store.Pool.QueryRow(context.Background(), `
				select answer from asks where block_artifact_id = $1
			`, artifactID).Scan(&stored); err != nil {
				t.Fatalf("read the ask's answer: %v", err)
			}
			if !strings.Contains(string(stored), text) {
				t.Fatalf("the ask whose answer settlement withheld holds %s, want its answer", stored)
			}
		})
	}
}

// settleWithheldAtTheDecodeCap carries artifactID's room to the decode cap exactly (pushToTheCap)
// and settles it, and requires the settlement to leave the room byte for byte as it was, within the
// cap and with its stored history still decoding, to count no failure, and to log that it withheld
// withheld repairs (withholdRepairsPastDecodeCap).
func settleWithheldAtTheDecodeCap(t *testing.T, service *Service, artifactID string, logs *storetest.LockedLog, withheld int) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	room := pushToTheCap(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)

	settleAnswered(t, service, artifactID)
	if structs := countRoomStructs(room); structs > maxUpdateItems {
		t.Errorf("settlement carried the room to %d structs, past the %d cap", structs, maxUpdateItems)
	}
	requireStoredHistoryDecodes(t, service, artifactID)
	requireLeftAsItWas(t, service, artifactID, room, before)
	requireWithheldRepairs(t, logs, artifactID, withheld)
}

// While one build serves, settlement writes into an ask's block the state its ask holds -
// answered, resolved or declined, who decided it and when - where the block lacks it, as it does
// once a route left it out of a document at the decode cap (KeepAskBlockInStep). Each adds items to
// the document, so on a document at the cap settlement withholds it: the ask keeps its decision,
// the room is left byte for byte as it was, its stored history still decodes, and the settlement
// counts no failure.
func TestOneBuildsSettlementLeavesADecidedAsksBlockAtTheDecodeCapAsItWas(t *testing.T) {
	// Not parallel: each row holds a document of a million structs in its room and a browser's
	// copy of it.
	text := "Ship it on Friday."
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name   string
		decide func(t *testing.T, service *Service, askID string)
		state  string
	}{
		{"answered", func(t *testing.T, service *Service, askID string) {
			answerAskOnItsNode(t, service, askID, model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: time.Now().UTC()})
		}, "answered"},
		{"resolved", func(t *testing.T, service *Service, askID string) {
			resolveAskOnItsNode(t, service, askID, model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: alice, At: time.Now().UTC()})
		}, "resolved"},
		{"declined", func(t *testing.T, service *Service, askID string) {
			resolveAskOnItsNode(t, service, askID, model.AskResolution{Kind: model.AskResolutionDeclined, Reason: "Not mine to decide.", Actor: alice, At: time.Now().UTC()})
		}, "resolved"},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs, logger := testLogger(slog.LevelInfo)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Before.\n\n:::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n")
			service.settleRoom(artifactID, 0)
			test.decide(t, service, blockAskOn(t, service, artifactID, "ask-block").ID)

			settleWithheldAtTheDecodeCap(t, service, artifactID, logs, 1)
			if ask := blockAskOn(t, service, artifactID, "ask-block"); ask.State != test.state {
				t.Fatalf("the ask whose block settlement left as it was reads %q, want %q", ask.State, test.state)
			}
		})
	}
}

// A settlement at the decode cap that withholds its repairs still versions a browser's edit the
// document took within the cap. Each repair it withholds was made on the tree it reconciled, and
// the room never takes it, so the settlement versions the document as the room holds it, read
// again (pastDecodeCap): the tree its version is written from holds the ask block as the room holds
// it, without the state the withheld repair wrote, and the version renders that tree rather than
// taking the rendering of the read (requireReadUnchangedWhenReused).
func TestSettlementVersionsADocumentAtTheDecodeCapAsTheRoomHoldsIt(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n\n:::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	resolveAskOnItsNode(t, service, blockAskOn(t, service, artifactID, "ask-block").ID,
		model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	room := pushToTheCapWithAnEdit(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	versions := latestVersionNumber(t, service, artifactID)

	invariant := requireReadUnchangedWhenReused(t, service)
	check := service.beforeSettleVersionRender
	var mu sync.Mutex
	var versioned []byte
	service.beforeSettleVersionRender = func(settled string, read, tree *pmdoc.Node, reused bool) {
		check(settled, read, tree, reused)
		if settled != artifactID {
			return
		}
		encoded, err := askBlockJSON(tree, "ask-block")
		if err != nil {
			t.Errorf("read the ask block of the tree the version is written from: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		versioned = encoded
	}
	settleAnswered(t, service, artifactID)

	requireWithheldRepairs(t, logs, artifactID, 1)
	requireLeftAsItWas(t, service, artifactID, room, before)
	requireStoredHistoryDecodes(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versions+1 {
		t.Fatalf("latest version = %d, want %d: the settlement wrote no version of the edit", latest, versions+1)
	}
	invariant.requireCounts(t, artifactID, 0, 1)
	held, err := askBlockJSON(liveTree(t, service, artifactID), "ask-block")
	if err != nil {
		t.Fatalf("read the room's ask block: %v", err)
	}
	mu.Lock()
	got := versioned
	mu.Unlock()
	if !bytes.Equal(got, held) {
		t.Fatalf("the tree the version is written from holds the ask block\n%s\nwant it as the room holds it\n%s", got, held)
	}
	markdown, err := renderTree(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render the room: %v", err)
	}
	if latest := latestVersionMarkdown(t, service, artifactID); latest != markdown {
		t.Fatalf("the version reads\n%s\nwant the room's rendering\n%s", latest, markdown)
	}
}

// settleFailures is how many settle failures in a row artifactID's room has counted, and why it
// failed, nil while it stands.
func settleFailures(service *Service, artifactID string) (int, error) {
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.settleFailures, state.failed
}

// A browser pastes a copy of an ask block, its id with it. Below the decode cap the block-id stamp
// gives the copy an id of its own before settlement reads the document. At the cap the stamp is
// refused, and settlement reads the copy under its first holder's id: it leaves the copy out of
// what it reconciles (collectAskBlocksForSettlement), since a repair keyed by that id would land on
// the first holder, and goes on. Either way three settlements count no settle failure, the room
// does not fail, and the paste is versioned; at the cap the room is left byte for byte as it was,
// the first holder with it.
func TestSettlementCountsNoFailureForARepeatedAskBlockIDAtTheDecodeCap(t *testing.T) {
	// Not parallel: the row at the cap holds a million-struct document in its room and a
	// browser's copy of it.
	for _, row := range []struct {
		name  string
		atCap bool
	}{{"below the cap", false}, {"at the cap", true}} {
		t.Run(row.name, func(t *testing.T) {
			_, logger := testLogger(slog.LevelInfo)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Before.\n\n:::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n")
			service.settleRoom(artifactID, 0)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			pasted, err := pmdoc.Parse(":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it again?\n:::\n")
			if err != nil {
				t.Fatalf("parse the pasted block: %v", err)
			}
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = append(tree.Children, pasted.Children...)
				return tree
			})
			holders := 0
			pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
				if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == "ask-block" {
					holders++
				}
				return true
			})
			if holders != 2 {
				t.Fatalf("the room holds %d ask blocks with the id ask-block, want 2", holders)
			}
			var room *crdt.Doc
			var before []byte
			if row.atCap {
				room = pushToTheCap(t, service, artifactID)
				before = crdt.EncodeStateAsUpdateV1(room, nil)
			}
			versions := latestVersionNumber(t, service, artifactID)

			for range maxSettleFailures {
				settleCurrentGeneration(t, service, artifactID)
			}
			if failures, failed := settleFailures(service, artifactID); failures != 0 || failed != nil {
				t.Fatalf("three settlements counted %d settle failures and failed the room with %v, want none", failures, failed)
			}
			if latest := latestVersionNumber(t, service, artifactID); latest <= versions {
				t.Fatalf("latest version = %d, want past %d: no settlement versioned the paste", latest, versions)
			}
			if !strings.Contains(latestVersionMarkdown(t, service, artifactID), "Ship it again?") {
				t.Fatal("the latest version holds no pasted block")
			}
			if row.atCap {
				requireLeftAsItWas(t, service, artifactID, room, before)
				requireStoredHistoryDecodes(t, service, artifactID)
			}
		})
	}
}

// An ask block settlement cannot read, with no ask row and no copy of an ask, keeps none of the
// attributes a version can store, and settlement takes them off (withoutStoredAskAttributes). That
// write only deletes, which adds no struct, so settlement makes it at the decode cap
// (repairDeleting) while it withholds the block's invalid flag, a new attribute: the stored state
// comes off, and the room's struct total does not grow.
func TestSettlementTakesAnUnreadableAskBlocksStoredStateOffAtTheDecodeCap(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n\n:::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n\nContext.\n")
	// A browser takes the first option's label off before any settlement reads the block, as
	// TestEditingBesideAnUnreadableAskBlockAddsNoAsk does, so no ask row is ever opened for it and
	// the parse refuses it, and puts a state on it, an attribute a version can store.
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == "ttl" {
				node.Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
				node.Attrs.Block["state"] = "resolved"
				return false
			}
			return true
		})
		return tree
	})
	stateOf := func() (any, bool) {
		var state any
		held := false
		pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
			if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == "ttl" {
				state, held = node.Attrs.Block["state"]
			}
			return true
		})
		return state, held
	}
	if state, held := stateOf(); !held {
		t.Fatalf("the unreadable block holds no stored state (%v), want the browser's", state)
	}
	if _, err := readAskBlockStrictlyOn(t, service, artifactID, "ttl"); err == nil {
		t.Fatal("the edited block reads, want it unreadable")
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	room := pushToTheCap(t, service, artifactID)

	settleAnswered(t, service, artifactID)
	if count := asksOn(t, service, artifactID); count != 0 {
		t.Fatalf("the document holds %d asks, want none: the block must have no ask row", count)
	}
	if state, held := stateOf(); held {
		t.Fatalf("the unreadable block still holds state %v at the decode cap, want it taken off", state)
	}
	if structs := countRoomStructs(room); structs > maxUpdateItems {
		t.Fatalf("settlement carried the room to %d structs, past the %d cap", structs, maxUpdateItems)
	}
	requireStoredHistoryDecodes(t, service, artifactID)
	if lines := withheldRepairLines(logs); !strings.Contains(lines, "room="+artifactID+" ") {
		t.Fatalf("settlement logged, of withholding repairs:\n%s\nwant the block's invalid flag withheld", lines)
	}
}

// readAskBlockStrictlyOn is why the ask block carrying blockID in artifactID's room is unreadable
// as settlement reads it (readAskBlockStrictly), nil when it reads.
func readAskBlockStrictlyOn(t *testing.T, service *Service, artifactID, blockID string) (*pmdoc.Node, error) {
	t.Helper()
	var block *pmdoc.Node
	pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == blockID {
			block = node
		}
		return block == nil
	})
	if block == nil {
		t.Fatalf("the room holds no ask block %s", blockID)
	}
	return block, readAskBlockStrictly(block)
}

// A browser rewords a decided ask. At the decode cap settlement withholds the repair that writes
// the decided wording back, and the version it writes of the browser's edit is the room's
// document: its stored token is the token of the room's tree (renderStampOf), not of the tree
// the withheld repair changed (pastDecodeCap, commitRepairs).
func TestSettlementVersionsTheRoomsTokenWhenItWithholdsADecidedWordingAtTheDecodeCap(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n\n:::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	resolveAskOnItsNode(t, service, blockAskOn(t, service, artifactID, "ask-block").ID,
		model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	reworded := 0
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && node.Text == "Ship it?" {
				node.Text = "Ship it now?"
				reworded++
			}
			return true
		})
		return tree
	})
	if reworded != 1 {
		t.Fatalf("the browser reworded %d texts, want the decided ask's question", reworded)
	}
	pushToTheCap(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)

	settleAnswered(t, service, artifactID)
	if lines := withheldRepairLines(logs); !strings.Contains(lines, "room="+artifactID+" ") {
		t.Fatalf("settlement logged, of withholding repairs:\n%s\nwant the decided wording withheld", lines)
	}
	if !strings.Contains(fmt.Sprint(logs), "wrote a decided ask's wording back") {
		t.Fatalf("settlement planned no repair of the decided wording:\n%s", logs)
	}
	latest := latestVersionNumber(t, service, artifactID)
	if latest != versions+1 {
		t.Fatalf("latest version = %d, want %d: the settlement wrote no version of the edit", latest, versions+1)
	}
	live := liveTree(t, service, artifactID)
	want, err := nodeToken(live)
	if err != nil {
		t.Fatalf("token of the room's tree: %v", err)
	}
	var stored *string
	if err := service.store.Pool.QueryRow(context.Background(),
		`select document_token from artifact_versions where artifact_id = $1 and number = $2`, artifactID, latest).Scan(&stored); err != nil {
		t.Fatalf("read the version's token: %v", err)
	}
	if stored == nil {
		t.Fatalf("the version stores no token, want the room's %s", want)
	}
	if *stored != want {
		t.Fatalf("the version stores the token %s, want the room's %s", *stored, want)
	}
	markdown, err := renderTree(live)
	if err != nil {
		t.Fatalf("render the room: %v", err)
	}
	if version := latestVersionMarkdown(t, service, artifactID); version != markdown || !strings.Contains(version, "Ship it now?") {
		t.Fatalf("the version reads\n%s\nwant the room's rendering, the browser's wording in it\n%s", version, markdown)
	}
}

// An issue's close writes each withdrawn ask's state into its block, and its reopen writes each
// ask's state back (WriteIssueAskStates). On a document at the decode cap either write would carry
// it past, so the close or the reopen goes on without the document: it succeeds, the room is left
// byte for byte as it was, its stored history still decodes, the ask keeps the state its row holds,
// and the refusal is logged once a room. The reopen row runs while another build serves, where the
// open state is written as an attribute (rollWindowAskWrite); with one build the reopen takes the
// closed state off, a deletion that adds no struct and is written at the cap.
func TestAnIssuesCloseOrReopenLeavesADocumentAtTheDecodeCapAsItWas(t *testing.T) {
	// Not parallel: each row holds a million-struct document in its room and a browser's copy.
	closer := model.Actor{Kind: "user", ID: "carol"}
	for _, test := range []struct {
		name string
		// closed is whether the close wrote the withdrawn state into the block before the cap, and
		// twoBuilds whether another build serves.
		closed, twoBuilds bool
		write             func(region model.Ask) (asks []model.Ask, markUnindexed bool)
	}{
		{"close", false, false, func(region model.Ask) ([]model.Ask, bool) { return []model.Ask{withdrawnAsk(region, closer)}, true }},
		{"reopen", true, true, func(region model.Ask) ([]model.Ask, bool) { return []model.Ask{region}, false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs, logger := testLogger(slog.LevelInfo)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			if test.twoBuilds {
				serveTwoBuilds(t, service.store)
			}
			seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
			settleCurrentGeneration(t, service, artifactID)
			region := blockAskOn(t, service, artifactID, "region")
			if test.closed {
				writeIssueAskStates(t, service, []model.Ask{withdrawnAsk(region, closer)}, closer, false)
			}
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			room := pushToTheCap(t, service, artifactID)
			before := crdt.EncodeStateAsUpdateV1(room, nil)

			asks, markUnindexed := test.write(region)
			writeIssueAskStates(t, service, asks, closer, markUnindexed)
			requireLeftAsItWas(t, service, artifactID, room, before)
			requireStoredHistoryDecodes(t, service, artifactID)
			requireLoggedOnce(t, service, artifactID, "an issue's ask-state write", logs)
			if ask := blockAskOn(t, service, artifactID, "region"); ask.State != region.State {
				t.Fatalf("the ask reads %q after the write, want the %q its row held", ask.State, region.State)
			}
		})
	}
}

// A copy of an ask on another document shows its source's state, which settlement writes into the
// copy's block once the source is resolved (SettleCopiesOf marks the copy owed). On a copy at the
// decode cap settlement withholds it: the copy is left byte for byte as it was, its stored history
// still decodes, and the settlement counts no failure.
func TestSettlementLeavesACopyAtTheDecodeCapAsItWasOnceItsSourceIsResolved(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, original := newTestServiceTo(t, logger)
	service.settle = time.Hour
	block := ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nWrite the changelog?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+block)
	settleCurrentGeneration(t, service, original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Before.\n\n"+block)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	resolveAskOnItsNode(t, service, blockAskOn(t, service, original, "ship").ID,
		model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})

	settleWithheldAtTheDecodeCap(t, service, copied, logs, 1)
}

// A browser can put any value on a decision's server attributes, and settlement writes back the one
// the store holds (reconcileDecisionBlocks), a new item in the document. On a document at the
// decode cap settlement withholds it: the forged value stays, the room is left byte for byte as it
// was, its stored history still decodes, and the settlement counts no failure.
func TestSettlementLeavesADecisionsAttributeAtTheDecodeCapAsItWas(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n\n:::decision{#d1}\nThe corpus stays on one machine.\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	forgeDecider(t, service, artifactID, "d1")

	settleWithheldAtTheDecodeCap(t, service, artifactID, logs, 1)
}

// forgeDecider requires the store to hold who decided the decision blockID of artifactID, and has
// a browser put another person, mallory, on the block's decided_by: a value settlement writes back
// to the store's (reconcileDecisionBlocks), which adds an item to the document rather than taking
// one off.
func forgeDecider(t *testing.T, service *Service, artifactID, blockID string) {
	t.Helper()
	ctx := context.Background()
	if !slices.Contains(decisionServerAttributes(), "decided_by") {
		t.Fatalf("the decision type's server attributes are %v, want decided_by among them", decisionServerAttributes())
	}
	var refKey string
	if err := service.store.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the document's reference: %v", err)
	}
	deciders, err := graphstore.CurrentOut(ctx, service.store.Pool, refs.BlockNodeKind, refs.BlockAddress(refKey, blockID), []string{graphstore.TupleDecidedBy})
	if err != nil || len(deciders) != 1 || deciders[0].ToID == "mallory" {
		t.Fatalf("the store holds the decided_by %+v (%v), want one decider other than mallory", deciders, err)
	}
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == decisionType && node.ID() == blockID {
				node.Attrs.Block["decided_by"] = "mallory"
			}
			return true
		})
		return tree
	})
}

// A check's broken ci_check comes off in a repair that deletes it (reconcileCICheckBlocks), which
// adds no struct, so settlement still writes it on a document at the decode cap, while it withholds
// the repair beside it that would add one, a decision's server attribute: the check loses its
// ci_check, the decision keeps the forged value, the document stays within the cap and its stored
// history decodes, and settlement logs the one repair it withheld.
func TestSettlementStillDeletesABrokenCICheckAtTheDecodeCap(t *testing.T) {
	// Not parallel: it holds a million-struct document in its room and a browser's copy of it.
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n\n:::decision{#d1}\nThe corpus stays on one machine.\n:::\n\n"+ciCheckOf("c1", ciCheckKept)+"\nContext.\n")
	service.settleRoom(artifactID, 0)
	if checks := liveCIChecks(t, service, artifactID); checks["c1"] == "" {
		t.Fatalf("the seeded check carries the ci_checks %v, want c1's", checks)
	}
	forgeDecider(t, service, artifactID, "d1")
	// A browser takes the negative control off, which breaks the ci_check's rule.
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		for _, node := range checkBlockNodes(tree) {
			delete(node.Attrs.Block, "negative_control")
		}
		return tree
	})
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	room := pushToTheCap(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)

	settleAnswered(t, service, artifactID)
	if structs := countRoomStructs(room); structs > maxUpdateItems {
		t.Errorf("settlement carried the room to %d structs, past the %d cap", structs, maxUpdateItems)
	}
	requireStoredHistoryDecodes(t, service, artifactID)
	requireWrittenTo(t, service, artifactID, room, before)
	if checks := liveCIChecks(t, service, artifactID); checks["c1"] != "" {
		t.Errorf("the live document's ci_checks are %v, want c1's taken off", checks)
	}
	pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
		if node.Type == decisionType && node.Attrs.Block["decided_by"] != "mallory" {
			t.Errorf("the decision's decided_by is %v, want the forged mallory left as it was", node.Attrs.Block["decided_by"])
		}
		return true
	})
	requireWithheldRepairs(t, logs, artifactID, 1)
}

// parkedFork is a stand-in for a write's fork, decoded with no pending cap of a room's
// (newDocumentCopy): parked structs of a browser's keystrokes, every one waiting for a first edit
// that never arrived, and a delete range of another browser's, waiting for the insert it deletes,
// none of which is in its state vector.
func parkedFork(t *testing.T, parked int) *crdt.Doc {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	text := writer.GetText("t")
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	fork := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(fork, crdt.EncodeStateAsUpdateV1(writer, nil), nil); err != nil {
		t.Fatalf("open the fork: %v", err)
	}
	other := crdt.New(crdt.WithClientID(8))
	if err := crdt.ApplyUpdateV1(other, crdt.EncodeStateAsUpdateV1(writer, nil), nil); err != nil {
		t.Fatalf("open the second writer: %v", err)
	}
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "lost", nil) })
	afterLost := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) {
		for range parked {
			text.Insert(txn, 0, "x", nil)
		}
	})
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone ", nil) })
	afterGone := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Delete(txn, 0, 5) })
	for _, update := range [][]byte{crdt.EncodeStateAsUpdateV1(writer, afterLost), crdt.EncodeStateAsUpdateV1(other, afterGone)} {
		if err := crdt.ApplyUpdateV1(fork, update, nil); err != nil {
			t.Fatalf("park an update in the fork: %v", err)
		}
	}
	if stats := fork.PendingStats(); stats.Items != parked || stats.DeleteRanges == 0 {
		t.Fatalf("the fork parks %d structs and %d delete ranges, want %d and some", stats.Items, stats.DeleteRanges, parked)
	}
	return fork
}

// A write's fork whose parked structs take its ceiling past the decode cap is refused, though its
// clocks sum to a handful: the parked structs and the skips before them are in the state a load
// decodes, and each can still split two structs once what it waits for arrives, but the state
// vector counts none of them. The clock sum alone, the filter refuseUndecodable answered on
// before, let such a fork through. The ceiling it answers on now (structCeiling) counts what the
// fork parks beside what it has integrated, and one fork short of the cap is still let through.
// The forks here have no room behind them, as a cold write's has not (coldFork), so the fork's
// own ceiling is what answers for the room its publish will load. The service here is a bare one:
// the decode cap reads nothing of a service but where it logs.
func TestAWriteLeavingParkedStructsPastTheDecodeCapIsRefusedAsUndecodable(t *testing.T) {
	t.Parallel()
	service := &Service{}
	cold := &liveWrite{cold: true}
	past := parkedFork(t, maxUpdateItems/2+1)
	if clocks := clockSum(past); clocks > 16 {
		t.Fatalf("the fork's clocks sum to %d, want the handful its integrated text takes", clocks)
	}
	// The fork has integrated a handful of structs, and what takes it past the cap is what it
	// parks: the ceiling counts those, each twice over for the split its arrival can cause, and
	// crdt.Doc.StructCount (countRoomStructs) counts none of them.
	integrated, ceiling := countRoomStructs(past), structCeiling(past)
	if integrated > 16 || ceiling <= maxUpdateItems {
		t.Fatalf("the fork holds %d integrated structs with a ceiling of %d, want a handful integrated and the ceiling past the %d cap", integrated, ceiling, maxUpdateItems)
	}
	err := service.refuseUndecodable(cold, past, nil)
	if !errors.Is(err, ErrDocumentTooLarge) || !errors.Is(err, errPastDecodeCap) || !strings.Contains(err.Error(), "this change would leave the document's live state past the 1048576 items ygo decodes in one update") {
		t.Fatalf("refuseUndecodable of a fork past the cap with parked structs: %v, want ErrDocumentTooLarge naming the cap", err)
	}

	short := parkedFork(t, 1000)
	if ceiling := structCeiling(short); ceiling > maxUpdateItems {
		t.Fatalf("the short fork's ceiling is %d, want it short of the %d cap", ceiling, maxUpdateItems)
	}
	if err := service.refuseUndecodable(cold, short, nil); err != nil {
		t.Fatalf("refuseUndecodable of a fork far short of the cap: %v, want nil", err)
	}
}

// typedRoom is a room's live document whose state holds about structs structs, of which runs come
// to a few hundred structs in a decoded copy of it: a browser's text typed at the front of a text
// one character at a time in one edit, each character a struct of its own in any copy
// (typeAndDelete gives why), and then runs keystrokes typed one after another, each in a
// transaction of its own, as keystrokes reach a room, a hundred into each of a run of texts so no
// keystroke walks far to its place. The room keeps each keystroke a struct; a decode of its state
// merges each text's hundred into one (squashRuns, crdt/transaction.go:424 in cybermonklabs/ygo
// v1.55.1-legion.18).
func typedRoom(t *testing.T, structs, runs int) *crdt.Doc {
	t.Helper()
	const keystrokes = 100
	live := newDocumentCopy()
	text := live.GetText("t")
	live.Transact(func(txn *crdt.Transaction) {
		for range structs - runs {
			text.Insert(txn, 0, "x", nil)
		}
	})
	for i := range runs {
		typed := live.GetText(fmt.Sprintf("typed-%d", i/keystrokes))
		live.Transact(func(txn *crdt.Transaction) { typed.Insert(txn, i%keystrokes, "y", nil) })
	}
	return live
}

// liveWriteOn is a write whose fork was read from live, as warmFork reads one from its room: a
// decode of live's state with the write's own client id. It returns the fork, and the updates an
// operation writing write on the fork records there, as applyLive records them.
func liveWriteOn(t *testing.T, live *crdt.Doc, write func(fork *crdt.Doc)) (*liveWrite, *crdt.Doc, [][]byte) {
	t.Helper()
	lw := &liveWrite{clientID: crdt.NewClientID(), forkedFrom: weak.Make(live)}
	fork := newDocumentCopy(crdt.WithClientID(lw.clientID))
	if err := crdt.ApplyUpdateV1(fork, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
		t.Fatalf("fork the room: %v", err)
	}
	lw.forkStructs = structCeiling(fork)
	var updates [][]byte
	unsubscribe := fork.OnUpdate(func(update []byte, _ any) { updates = append(updates, append([]byte(nil), update...)) })
	write(fork)
	unsubscribe()
	return lw, fork, updates
}

// An operation's write is weighed against the room it will be published into, not the fork it
// ran on: a room whose keystrokes each stay a struct counts far more than its decoded fork, and a
// write the fork's count clears can still carry the room past the decode cap. The room's count
// refuses it, on what the write adds to a copy of the room. A write well short of the cap passes
// on the ceiling alone, with no count of anything.
func TestAWriteIsRefusedAsUndecodableByTheRoomItsForkUndercounts(t *testing.T) {
	// Not parallel: each row holds a room of about a million structs and a decoded copy of it.
	t.Run("past the cap on the room, within it on the fork", func(t *testing.T) {
		const runs, inserted = 30_000, 100_000
		live := typedRoom(t, maxUpdateItems-120_000+runs, runs)
		var forkedBefore uint64
		write, fork, updates := liveWriteOn(t, live, func(fork *crdt.Doc) {
			forkedBefore = countRoomStructs(fork)
			text := fork.GetText("t")
			fork.Transact(func(txn *crdt.Transaction) {
				for range inserted {
					text.Insert(txn, 0, "w", nil)
				}
			})
		})
		// What refuseUndecodable answered on before: the written fork's own total, within the cap.
		// The fork holds one struct for each text's hundred keystrokes, the room one for each.
		roomCount, forked := countRoomStructs(live), countRoomStructs(fork)
		if forked > maxUpdateItems || roomCount < forkedBefore+runs*99/100 {
			t.Fatalf("the room counts %d structs, its fork %d before the write and %d after, want the written fork within the %d cap and the room %d past the fork before it",
				roomCount, forkedBefore, forked, maxUpdateItems, runs*99/100)
		}
		service := &Service{}
		err := service.refuseUndecodable(write, fork, updates)
		if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), "this change would leave the document's live state past the 1048576 items ygo decodes in one update") {
			t.Fatalf("refuseUndecodable of a write the room cannot take: %v, want ErrDocumentTooLarge naming the cap", err)
		}
		// Published, the write would have carried the room past the cap.
		for _, update := range updates {
			if err := crdt.ApplyUpdateV1(live, update, "publish"); err != nil {
				t.Fatal(err)
			}
		}
		if after := countRoomStructs(live); after <= maxUpdateItems {
			t.Fatalf("the room counts %d structs once the write is published, want past the %d cap", after, maxUpdateItems)
		}
	})

	t.Run("well short of the cap", func(t *testing.T) {
		live := typedRoom(t, 2_000, 1_000)
		write, fork, updates := liveWriteOn(t, live, func(fork *crdt.Doc) {
			text := fork.GetText("t")
			fork.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "a short write", nil) })
		})
		service := &Service{}
		if err := service.refuseUndecodable(write, fork, updates); err != nil {
			t.Fatalf("refuseUndecodable of a short write to a short room: %v, want nil", err)
		}
		runtime.KeepAlive(live)
	})
}
