package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The decode-cap tests whose fixtures stand at the cap, a million ygo writes each, are in
// decode_cap_plain_test.go, which the race build does not compile; the helpers both files share
// and the tests whose documents stand far short of the cap are here.

// roomDocument is artifactID's room document, which the test must already have loaded.
func roomDocument(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	return room
}

// peerDocument is a copy of the room as a browser holds it, and the first text in it, the one a
// browser's keystroke lands in.
func peerDocument(t *testing.T, room *crdt.Doc) (*crdt.Doc, *crdt.YXmlText) {
	t.Helper()
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatal(err)
	}
	text := firstText(browser.GetXmlFragment(fragmentName))
	if text == nil {
		t.Fatal("the document holds no text to type into")
	}
	return browser, text
}

// firstText is the first text in node's document order, however deep it is nested. ygo's own node
// interface is unexported, so the walk takes each child as it comes.
func firstText(node any) *crdt.YXmlText {
	var children []any
	switch node := node.(type) {
	case *crdt.YXmlText:
		return node
	case *crdt.YXmlFragment:
		for _, child := range node.Children() {
			children = append(children, child)
		}
	case *crdt.YXmlElement:
		for _, child := range node.Children() {
			children = append(children, child)
		}
	}
	for _, child := range children {
		if text := firstText(child); text != nil {
			return text
		}
	}
	return nil
}

// deliver applies what browser has written since synced to room, as a browser's edit reaches it.
func deliver(t *testing.T, room, browser *crdt.Doc, synced crdt.StateVector) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(browser, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's edit to the room: %v", err)
	}
}

// quarterMebibyte is seed followed by paragraphs of ordinary words until it is 256 KiB of
// markdown, about two thousand elements, well within what one upload may hold.
func quarterMebibyte(seed string) string {
	padding := strings.Repeat("word ", 199) + "word"
	var markdown strings.Builder
	markdown.WriteString(seed)
	for paragraph := 0; markdown.Len() < 256<<10; paragraph++ {
		fmt.Fprintf(&markdown, "\n\nParagraph %d runs on in ordinary words: %s.", paragraph, padding)
	}
	markdown.WriteString("\n")
	return markdown.String()
}

// pushPastClockSum carries artifactID's live document, a quarter of a mebibyte
// (quarterMebibyte), past the decode cap by its clock sum alone, the way a busy document gets
// there: a browser types a mebibyte across its paragraphs, a kibibyte at a time, deleting each run
// once it has typed it, and the room takes the session in one update. Its clocks then sum past
// maxUpdateItems, since the sum counts characters, while its struct total stays far short of it,
// since each run is one struct. It returns the room's document.
func pushPastClockSum(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	room := roomDocument(t, service, artifactID)
	browser, _ := peerDocument(t, room)
	texts := paragraphTexts(browser)
	if len(texts) == 0 {
		t.Fatal("the document holds no paragraph to type into")
	}
	run := strings.Repeat("typed ", 1<<10)[:1<<10]
	synced := browser.StateVector()
	for kibibyte := range 1 << 10 {
		text := texts[kibibyte*7%len(texts)]
		browser.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, run, nil) })
		browser.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, len(run)) })
	}
	deliver(t, room, browser, synced)
	clocks, structs := clockSum(room), countRoomStructs(room)
	if clocks <= maxUpdateItems || structs > maxUpdateItems/8 {
		t.Fatalf("the room's document sums to %d clocks and holds %d structs, want past the cap and far short of it", clocks, structs)
	}
	t.Logf("the room's document sums to %d clocks, past the %d cap, and holds %d structs", clocks, maxUpdateItems, structs)
	return room
}

// requireLeftAsItWas requires the room to hold before, the document as the test held it before the
// write it drove, byte for byte, in the same room.
func requireLeftAsItWas(t *testing.T, service *Service, artifactID string, room *crdt.Doc, before []byte) {
	t.Helper()
	if now := service.srv.GetDoc(artifactID); now != room {
		t.Fatal("the room's document was replaced, so the write's effect on it cannot be read")
	}
	if after := crdt.EncodeStateAsUpdateV1(room, nil); !bytes.Equal(after, before) {
		t.Fatalf("the document encodes to %d bytes after the write, %d before: the write changed it", len(after), len(before))
	}
}

// requireWrittenTo requires the room to hold something other than before, the document as the test
// held it before the write it drove, in the same room.
func requireWrittenTo(t *testing.T, service *Service, artifactID string, room *crdt.Doc, before []byte) {
	t.Helper()
	if now := service.srv.GetDoc(artifactID); now != room {
		t.Fatal("the room's document was replaced, so the write's effect on it cannot be read")
	}
	if after := crdt.EncodeStateAsUpdateV1(room, nil); bytes.Equal(after, before) {
		t.Fatalf("the document encodes to the same %d bytes after the write as before: the write left it alone", len(after))
	}
}

// requireRoomNotFailed requires the room to have counted no settle failure and not to have failed:
// three failures in a row fail the room (maxSettleFailures).
func requireRoomNotFailed(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.settleFailures != 0 || state.failed != nil {
		t.Fatalf("the room counted %d settle failures and failed with %v, want none", state.settleFailures, state.failed)
	}
}

// pastDecodeCapLines is what the service logged of leaving a document alone at the decode cap
// (logPastDecodeCap).
func pastDecodeCapLines(logs *storetest.LockedLog) string {
	return logs.Lines("leave a document the write would carry past the decode cap")
}

// requireLoggedOnce requires write to have recorded on the room's state that it left the document
// alone at the decode cap (logPastDecodeCap), which is what keeps every later pass from logging it
// again, and so also that the write reached its refusal rather than stopping short of it, and to
// have logged it once.
func requireLoggedOnce(t *testing.T, service *Service, artifactID, write string, logs *storetest.LockedLog) {
	t.Helper()
	state := service.room(artifactID)
	state.mu.Lock()
	_, recorded := state.pastDecodeCap[write]
	recordedWrites := maps.Clone(state.pastDecodeCap)
	state.mu.Unlock()
	if !recorded {
		t.Fatalf("the %s never recorded leaving the document alone at the decode cap; it recorded %v", write, recordedWrites)
	}
	if lines := strings.Count(pastDecodeCapLines(logs), fmt.Sprintf("write=%q", write)); lines != 1 {
		t.Fatalf("the %s logged leaving the document alone at the decode cap %d times, want once:\n%s", write, lines, logs)
	}
}

// requireNeverLogged requires write never to have recorded or logged leaving the document alone
// at the decode cap (logPastDecodeCap).
func requireNeverLogged(t *testing.T, service *Service, artifactID, write string, logs *storetest.LockedLog) {
	t.Helper()
	state := service.room(artifactID)
	state.mu.Lock()
	_, recorded := state.pastDecodeCap[write]
	state.mu.Unlock()
	if lines := pastDecodeCapLines(logs); recorded || lines != "" {
		t.Fatalf("the %s recorded leaving the document alone at the decode cap (%v) and logged:\n%s", write, recorded, lines)
	}
}

// sweepableDocument is a document whose text "brown" carries a comment mark no comment row records,
// one the next settlement's sweep finds expired, with markdown seed as its text, on a service
// writing its lines to logger.
func sweepableDocument(t *testing.T, logger *slog.Logger, seed func(string) string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	service.unrecordedMarkTTL = 0
	seedServiceText(t, service, artifactID, seed("The quick brown fox"))
	browserMark(t, service, artifactID, "proofComment", "dangling", "brown")
	return service, artifactID
}

// requireMarked requires the live document to carry the expired mark still, or no longer, as
// marked says.
func requireMarked(t *testing.T, service *Service, artifactID string, marked bool) {
	t.Helper()
	if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "dangling"); found != marked {
		t.Fatalf("the document carries the expired mark: %t, want %t", found, marked)
	}
}

// unstampedDocument is a settled document with markdown seed as its text, to which a browser edit
// has then added blocks without block ids, which the next stamp mints ids for, on a service
// writing its lines to logger.
func unstampedDocument(t *testing.T, logger *slog.Logger, seed func(string) string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, seed("before"))
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	return service, artifactID
}

// stampWrite is one of the two writes that run the block-id stamp, and what it reports of it: a
// settlement, which must reach its reconciliation whether it stamped or not, and the backfill,
// whose report on the document is returned for the test to judge.
type stampWrite struct {
	name  string
	write string
	stamp func(t *testing.T, service *Service, artifactID string) *BlockIDBackfill
}

var stampWrites = []stampWrite{
	{
		name:  "settlement",
		write: "settlement's block-id stamp",
		stamp: func(t *testing.T, service *Service, artifactID string) *BlockIDBackfill {
			reconciled := false
			service.afterSettleReconcile = func(room string) { reconciled = reconciled || room == artifactID }
			settleCurrentGeneration(t, service, artifactID)
			if !reconciled {
				t.Fatal("the settlement ended before it reconciled the document")
			}
			requireRoomNotFailed(t, service, artifactID)
			return nil
		},
	},
	{
		name:  "the backfill",
		write: "block-id backfill",
		stamp: func(t *testing.T, service *Service, artifactID string) *BlockIDBackfill {
			reports, err := service.BackfillBlockIDs(context.Background())
			if err != nil {
				t.Fatalf("backfill block ids: %v", err)
			}
			for _, report := range reports {
				if report.ArtifactID == artifactID {
					return &report
				}
			}
			t.Fatalf("the backfill reports %+v, none of them for the document", reports)
			return nil
		},
	},
}

// answeredDocument is a document with markdown seed around an ask block whose ask is answered
// with text, while another build serves (registerBaseProcess), on a service writing its lines to
// logger. The block says who answered and when but holds no answer: what a settlement that
// withheld the answer leaves (askReadableWriteWithheld), and what the next settlement writes the
// answer back into, while another build serves, as its words (rollWindowAskAttributes).
func answeredDocument(t *testing.T, logger *slog.Logger, seed func(string) string, text string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, seed(":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext."))
	service.settleRoom(artifactID, 0)
	registerBaseProcess(t, service.store)

	answer := model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: time.Now().UTC()}
	answerJSON, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode answer: %v", err)
	}
	if tag, err := service.store.Pool.Exec(context.Background(), `
		update asks set state = 'answered', answer = $2 where block_artifact_id = $1
	`, artifactID, answerJSON); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("answer the document's ask: %v, %d rows", err, tag.RowsAffected())
	}
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if pmdoc.TypeWaitsOnPerson(node.Type) {
				askReadableWriteWithheld(model.Ask{State: "answered", Answer: &answer}, "")(node)
			}
			return true
		})
		return tree
	})
	return service, artifactID
}

// registerBaseProcess registers on database a live process of the release before answers left the
// markdown, so another build serves (anotherBuildServes) until the test ends.
func registerBaseProcess(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $1, now() + interval '1 hour', $2)`,
		pmdoctest.MarkdownAnswersSchemaVersion, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process of the release before: %v", err)
	}
}

// settleAnswered runs a settlement of the answered document and requires it to reach its
// reconciliation of the answered block and to count no failure.
func settleAnswered(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	reconciled := false
	service.afterSettleReconcile = func(room string) { reconciled = reconciled || room == artifactID }
	settleCurrentGeneration(t, service, artifactID)
	if !reconciled {
		t.Fatal("the settlement ended before it reconciled the answered block")
	}
	requireRoomNotFailed(t, service, artifactID)
}

// withheldAnswerLines is what settlement logged of withholding answers it keeps in step while
// another build serves from blocks the document has no room for (withholdAnswersWithoutRoom).
func withheldAnswerLines(logs *storetest.LockedLog) string {
	return logs.Lines("settlement withholds restored answers from their blocks")
}

// withheldRepairLines is what settlement logged of withholding its repairs from a document at the
// decode cap (withholdRepairsPastDecodeCap).
func withheldRepairLines(logs *storetest.LockedLog) string {
	return logs.Lines("settlement withholds its repairs from a document at the decode cap")
}

// requireWithheldRepairs requires settlement to have logged that it withheld withheld repairs from
// artifactID's document at the decode cap, and why (withholdRepairsPastDecodeCap).
func requireWithheldRepairs(t *testing.T, logs *storetest.LockedLog, artifactID string, withheld int) {
	t.Helper()
	lines := withheldRepairLines(logs)
	if !strings.Contains(lines, "room="+artifactID+" ") || !strings.Contains(lines, fmt.Sprintf(" withheld=%d ", withheld)) ||
		!strings.Contains(lines, fmt.Sprintf("holding more than the %d items", maxUpdateItems)) {
		t.Fatalf("settlement logged, of withholding repairs:\n%s\nwant %d repairs of %s withheld at the decode cap", lines, withheld, artifactID)
	}
}

// requireStoredHistoryDecodes requires artifactID's stored history to decode within the decode
// cap, as the next load of the document decodes it.
func requireStoredHistoryDecodes(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	loaded, err := service.persistence.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	if err := crdt.ApplyUpdateV1(newDocumentCopy(), loaded.Update, nil); err != nil {
		t.Errorf("the stored history no longer decodes: %v", err)
	}
}

// requireRendersAnswer requires the live document to render text, the answer settlement returned.
func requireRendersAnswer(t *testing.T, service *Service, artifactID, text string) {
	t.Helper()
	markdown, err := renderTree(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render the live document: %v", err)
	}
	if !strings.Contains(markdown, text) {
		t.Fatal("the document renders no answer after settlement")
	}
}

// countRoomStructs is how many structs doc holds now: what the decode cap bounds and what a load
// of its state would decode again (crdt.Doc.StructCount). It counts the store alone, so a
// document holding parked structs counts none of them, which structCeiling adds where a write is
// weighed.
func countRoomStructs(doc *crdt.Doc) uint64 { return uint64(doc.StructCount()) }

// clockSum is the sum of doc's state vector, capped at the largest uint64 rather than wrapped
// (plusCapped): the fixtures' measure of a document past the decode cap by its clocks alone
// (pushPastClockSum) or in its structs too (pushUndecodable), and of a fork whose parked structs
// its clocks leave out (TestAWriteLeavingParkedStructsPastTheDecodeCapIsRefusedAsUndecodable).
// Every struct takes at least one clock and a struct of typed text one for each character, so the
// sum bounds a document's structs from above and says nothing past that; no write is weighed on it.
func clockSum(doc *crdt.Doc) uint64 {
	var clocks uint64
	for _, clock := range doc.StateVector() {
		clocks = plusCapped(clocks, clock)
	}
	return clocks
}

// countDecodeCapCopies counts, from here on, each copy of a room's document service makes to count
// a write on it (structsAfter, afterDecodeCapCopy).
func countDecodeCapCopies(service *Service) *atomic.Int64 {
	copies := &atomic.Int64{}
	service.afterDecodeCapCopy = func() { copies.Add(1) }
	return copies
}

// requireNoDecodeCapCopy requires copies, a count from countDecodeCapCopies, to be none: a write
// on a document well short of the decode cap is answered by its struct total with what the write
// adds at most (leavesPastDecodeCap's first step), with no copy of the document.
func requireNoDecodeCapCopy(t *testing.T, copies *atomic.Int64) {
	t.Helper()
	if counted := copies.Load(); counted != 0 {
		t.Errorf("the writes copied the room %d times to count them, want none: a document well short of the cap needs no copy", counted)
	}
}

// A document whose clocks sum past the decode cap only because people typed and deleted a lot in it
// holds far fewer structs than the cap, and the sweep still sweeps it: the mark comes off, which
// changes the document, and the sweep neither records nor logs leaving it alone. Its clocks sum
// past the cap, but its struct total with what the sweep adds at most (structCeiling) answers
// without a copy.
func TestTheMarkSweepStillSweepsADocumentOnlyItsClockSumPutsPastTheDecodeCap(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := sweepableDocument(t, logger, quarterMebibyte)
	room := pushPastClockSum(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	copies := countDecodeCapCopies(service)

	settleCurrentGeneration(t, service, artifactID)
	requireWrittenTo(t, service, artifactID, room, before)
	requireMarked(t, service, artifactID, false)
	requireRoomNotFailed(t, service, artifactID)
	requireNeverLogged(t, service, artifactID, "unrecorded-mark sweep", logs)
	requireNoDecodeCapCopy(t, copies)
}

// A document whose clocks sum past the decode cap only because people typed and deleted a lot in it
// holds far fewer structs than the cap, and the block-id stamp still stamps it, whether settlement
// or the backfill runs it: every block gets its id, which changes the document, the backfill
// reports the ids it stamped, and neither records nor logs leaving the document alone. The count
// with what the stamp adds at most answers without a copy.
func TestTheBlockIDStampStillStampsADocumentOnlyItsClockSumPutsPastTheDecodeCap(t *testing.T) {
	t.Parallel()
	for _, test := range stampWrites {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			service, artifactID := unstampedDocument(t, logger, quarterMebibyte)
			room := pushPastClockSum(t, service, artifactID)
			before := crdt.EncodeStateAsUpdateV1(room, nil)
			copies := countDecodeCapCopies(service)

			if report := test.stamp(t, service, artifactID); report != nil &&
				(report.Err != nil || report.Stamped == 0 || report.Skipped != "") {
				t.Fatalf("the backfill reports %+v, want the document's blocks stamped", *report)
			}
			requireWrittenTo(t, service, artifactID, room, before)
			if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
				t.Fatalf("%d blocks of a document that decodes were left unstamped", repairs)
			}
			requireNeverLogged(t, service, artifactID, test.write, logs)
			requireNoDecodeCapCopy(t, copies)
		})
	}
}

// A document whose clocks sum past the decode cap only because people typed and deleted a lot in it
// holds far fewer structs than the cap, and settlement still writes an answer back into its block
// there while another build serves: the document renders the answer, which changes it, and
// settlement logs no answer withheld. The count with what the repairs add at most answers without a
// copy.
func TestSettlementStillReturnsAnAnswerToADocumentOnlyItsClockSumPutsPastTheDecodeCap(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	text := "Ship it on Friday."
	service, artifactID := answeredDocument(t, logger, quarterMebibyte, text)
	room := pushPastClockSum(t, service, artifactID)
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	copies := countDecodeCapCopies(service)

	settleAnswered(t, service, artifactID)
	requireWrittenTo(t, service, artifactID, room, before)
	requireRendersAnswer(t, service, artifactID, text)
	if lines := withheldRepairLines(logs) + withheldAnswerLines(logs); lines != "" {
		t.Fatalf("settlement withheld an answer from a document that decodes:\n%s", lines)
	}
	requireNoDecodeCapCopy(t, copies)
}

// Each of the three writes on a document well short of the decode cap is answered by its struct
// total, StructCount with what it parks (structCeiling), and what the write adds at most, with no
// copy of the document, and the write writes.
func TestServerWritesWellShortOfTheDecodeCapAreNeverCounted(t *testing.T) {
	t.Parallel()
	t.Run("the sweep", func(t *testing.T) {
		t.Parallel()
		service, artifactID := sweepableDocument(t, nil, func(seed string) string { return seed })
		copies := countDecodeCapCopies(service)
		settleCurrentGeneration(t, service, artifactID)
		requireMarked(t, service, artifactID, false)
		requireNoDecodeCapCopy(t, copies)
	})
	for _, test := range stampWrites {
		t.Run("the stamp, "+test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := unstampedDocument(t, nil, func(seed string) string { return seed })
			copies := countDecodeCapCopies(service)
			if report := test.stamp(t, service, artifactID); report != nil && (report.Err != nil || report.Stamped == 0) {
				t.Fatalf("the backfill reports %+v, want the document's blocks stamped", *report)
			}
			if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
				t.Fatalf("%d blocks were left unstamped", repairs)
			}
			requireNoDecodeCapCopy(t, copies)
		})
	}
	t.Run("settlement's repair of a returning answer", func(t *testing.T) {
		t.Parallel()
		text := "Ship it on Friday."
		service, artifactID := answeredDocument(t, nil, func(seed string) string { return seed + "\n" }, text)
		copies := countDecodeCapCopies(service)
		settleAnswered(t, service, artifactID)
		requireRendersAnswer(t, service, artifactID, text)
		requireNoDecodeCapCopy(t, copies)
	})
}
