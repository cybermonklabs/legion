package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// partOf is a guarded part of a page's update and the edit it waits for: on a copy of base, a
// writer (client 854) puts a requirement with a paragraph at the document's start, which the room
// lacks (predecessor), and a second client (855), holding that, makes the part with change.
func partOf(t *testing.T, base *crdt.Doc, change func(*testing.T, *crdt.Doc) []byte) (predecessor, part []byte, writer *crdt.Doc) {
	t.Helper()
	writer = copyPageDocument(t, crdt.EncodeStateAsUpdateV1(base, nil), 854)
	fragment := writer.GetXmlFragment(fragmentName)
	requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	predecessor = docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, 0, requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Parked.", nil)
	})
	maker := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 855)
	part = change(t, maker)
	if err := crdt.ApplyUpdateV1(writer, part, nil); err != nil {
		t.Fatal(err)
	}
	return predecessor, part, writer
}

// listPart puts a list into the parked requirement: a block whose place is unknown to the room.
func listPart(text string) func(*testing.T, *crdt.Doc) []byte {
	return listInto("requirement", text)
}

// topLevelPart inserts, right after the parked requirement, a top-level block of typ holding a
// paragraph or, for a paragraph, text: a place the room cannot read, since the part names no
// parent for an item placed after another.
func topLevelPart(typ, text string) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) {
			block, run := crdt.NewYXmlElement(typ), crdt.NewYXmlText()
			fragment.InsertElement(tx, 1, block)
			if typ == "heading" {
				block.SetAttribute(tx, "level", "2")
			}
			block.InsertText(tx, 0, run)
			run.Insert(tx, 0, text, nil)
		})
	}
}

// sendPart sends update, which parks, and reads the room's answer: true where the room answered it,
// false where it ended the socket.
func sendPart(t *testing.T, p *statusFramePage, update []byte) bool {
	t.Helper()
	p.sendSync(ygsync.EncodeUpdate(update))
	return p.barrier("the room's answer to the part")
}

// requireBusy fails t unless p was closed with the transient DOC_BUSY.
func requireBusy(t *testing.T, p *statusFramePage, what string) {
	t.Helper()
	if !closedWith(p, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason) {
		t.Fatalf("%s: the page ended with %v, want the close %d %s", what, p.ended, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason)
	}
}

// markerReads is how many of room's stored guarded markers there are, and how many carry a read.
func markerReads(t *testing.T, s *Service, room string) (markers, read int) {
	t.Helper()
	if err := s.store.Pool.QueryRow(context.Background(),
		`select count(*), count(read_at) from doc_guarded_ranges where artifact_id = $1`, room).Scan(&markers, &read); err != nil {
		t.Fatal(err)
	}
	return markers, read
}

// requireStoredHolds fails t unless room's stored history holds update, where holds, and does not
// otherwise.
func requireStoredHolds(t *testing.T, s *Service, room string, update []byte, holds bool, what string) {
	t.Helper()
	waitForLandedAppends(t, s, room)
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	if got := pageHolds(t, copyPageDocument(t, loaded.Update, 874), update); got != holds {
		t.Fatalf("%s: the stored history holds it %t, want %t", what, got, holds)
	}
}

// reloadRoom evicts room's resident document on s and loads it again from the store.
func reloadRoom(t *testing.T, s *Service, room string) {
	t.Helper()
	ctx := context.Background()
	if err := s.Evict(ctx, room); err != nil {
		t.Fatal(err)
	}
	waitForNoLiveDocument(t, s, room)
	if err := s.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room again: %v", err)
	}
}

// A guarded part that may hold a block other than a paragraph is stored only after the
// document's read floor: a list's part and a top-level heading's, each of a place the room cannot
// read, store the floor and a marker that carries the read that allowed them; a paragraph's part,
// and a list's part placed by an item the room holds inside a decision, whose own rule holds a
// list, store their markers with no read and no floor.
func TestTheFloorIsStoredBeforeAGuardedPartThatMayHoldABlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		part  func(*testing.T, *statusFramePage) []byte
		floor int
		read  bool
	}{
		{"a list's part", func(t *testing.T, p *statusFramePage) []byte {
			_, part, _ := partOf(t, p.doc, listPart("Listed in the parked requirement."))
			return part
		}, pmdoc.SchemaVersion(), true},
		{"a heading's part of unknown place", func(t *testing.T, p *statusFramePage) []byte {
			_, part, _ := partOf(t, p.doc, topLevelPart("heading", "Latency"))
			return part
		}, pmdoc.SchemaVersion(), true},
		{"a paragraph's part", func(t *testing.T, p *statusFramePage) []byte {
			_, part, _ := partOf(t, p.doc, topLevelPart("paragraph", "After the parked requirement."))
			return part
		}, 0, false},
		{"a list's part whose place is a decision", func(t *testing.T, p *statusFramePage) []byte {
			// The page's own earlier edit, which it does not send, is what the part waits for.
			docspeer.Transact(p.doc, typeParagraph(p.doc, "Typed and not sent."))
			return listInto("decision", "Listed in the decision.")(t, p.doc)
		}, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
			p := dialPageAt(t, serverURL, room, listVersion, true)
			requireAdmitted(t, p, true)
			if !sendPart(t, p, row.part(t, p)) {
				t.Fatalf("the part ended the page with %v", p.ended)
			}
			waitForLandedAppends(t, s, room)
			markers, read := markerReads(t, s, room)
			if markers == 0 || (read == markers) != row.read || (read == 0) == row.read {
				t.Fatalf("the part stored %d markers, %d with a read; want markers, each with a read %t", markers, read, row.read)
			}
			requireReadFloor(t, s.persistence, room, row.floor, "after the part was stored")
		})
	}
}

// A part that would park is judged by the creation hold as it is stored, never by what its socket
// was told at its admission: a page admitted while creation was allowed, after a live process of
// the release before registers, sends a list's part of a place the room cannot read; the page is
// closed with the transient DOC_BUSY, and nothing of the part is stored and no floor is left.
func TestAPartThatWouldParkReadsTheHoldNotItsSocket(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	registerTheRoll(t, s.store)
	_, part, _ := partOf(t, p.doc, listPart("Parked once the roll began."))
	if sendPart(t, p, part) {
		t.Fatal("the room answered the part the hold refuses")
	}
	requireBusy(t, p, "the part sent while held")
	if markers, _ := markerReads(t, s, room); markers != 0 {
		t.Fatalf("the refused part stored %d markers", markers)
	}
	requireStoredHolds(t, s, room, part, false, "the refused part")
	requireReadFloor(t, s.persistence, room, 0, "after the refused part")
}

// While creation is held, a frame whose part would park and may hold a block gets the transient
// DOC_BUSY, with nothing of it stored, whether or not its document holds widened content: on a
// document that holds none, and on one whose requirement holds a list.
func TestAFrameThatWouldParkWhileCreationIsHeldClosesBusy(t *testing.T) {
	t.Parallel()
	for _, seed := range []string{holdSeed, listSeed} {
		t.Run(fmt.Sprintf("holding widened content %t", seed == listSeed), func(t *testing.T) {
			t.Parallel()
			s, room, serverURL, _ := holdRoom(t, seed, nil)
			registerTheRoll(t, s.store)
			p := dialPageAt(t, serverURL, room, listVersion, true)
			requireAdmitted(t, p, true)
			floor, err := s.persistence.ReadFloor(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			_, part, _ := partOf(t, p.doc, listPart("Parked while held."))
			if sendPart(t, p, part) {
				t.Fatal("the room answered the part the hold refuses")
			}
			requireBusy(t, p, "the part sent while held")
			if markers, _ := markerReads(t, s, room); markers != 0 {
				t.Fatalf("the refused part stored %d markers", markers)
			}
			requireStoredHolds(t, s, room, part, false, "the refused part")
			requireReadFloor(t, s.persistence, room, floor, "after the refused part")
		})
	}
}

// A part refused as it parked never lands later: its page is closed busy while creation is held,
// the room fails and loads again from the store, which lacks it; once the hold is gone, the
// predecessor it waited for, sent alone by a second page, lands nothing of the part, and no floor
// is stored.
func TestAPartRefusedAtParkingNeverLandsLater(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
	registerTheRoll(t, s.store)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	predecessor, part, _ := partOf(t, p.doc, listPart("Parked while held."))
	if sendPart(t, p, part) {
		t.Fatal("the room answered the part the hold refuses")
	}
	requireBusy(t, p, "the part sent while held")
	if _, err := s.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	other := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, other, true)
	other.sendSync(ygsync.EncodeUpdate(predecessor))
	if !other.barrier("the second page's barrier after the predecessor") {
		t.Fatalf("the predecessor ended the second page with %v", other.ended)
	}
	if live := s.srv.GetDoc(room); live == nil || pageHolds(t, live, part) {
		t.Fatal("the room holds the part refused as it parked")
	}
	requireStoredHolds(t, s, room, part, false, "the part refused as it parked")
	requireStoredHolds(t, s, room, predecessor, true, "the predecessor")
	requireReadFloor(t, s.persistence, room, 0, "after the predecessor")
}

// A refused parking frame costs the room's other pages no edit: a second page types before and
// after each of two refusals, is closed by each room failure with a close on which a page
// reconnects, and reconnects with its document; every paragraph it typed is stored.
func TestARefusedParkingFrameCostsOtherPeersNoEdit(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
	registerTheRoll(t, s.store)
	typist := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, typist, true)
	var typed [][]byte
	for failure := range 2 {
		typed = append(typed, docspeer.Transact(typist.doc, typeParagraph(typist.doc, fmt.Sprintf("Typed before refusal %d.", failure+1))))
		typist.sendSync(ygsync.EncodeUpdate(typed[len(typed)-1]))
		sender := dialPageAt(t, serverURL, room, listVersion, true)
		_, part, _ := partOf(t, sender.doc, listPart(fmt.Sprintf("Parked while held, %d.", failure+1)))
		if sendPart(t, sender, part) {
			t.Fatal("the room answered the part the hold refuses")
		}
		requireBusy(t, sender, fmt.Sprintf("refusal %d", failure+1))
		readToTheEndWithin(t, typist, fmt.Sprintf("the room's failure %d", failure+1))
		if closed, framed := typist.closeFrame(); framed && (closed.Code == contracts.DocumentTooLargeCloseCode || closed.Code == 4401 || closed.Code == 4403) {
			t.Fatalf("the room's failure closed the other page with %d %s, on which a page does not send its edits again", closed.Code, closed.Text)
		}
		again := dialStatusFramePage(t, serverURL, room, page(listVersion, pageCreatable))
		again.doc = typist.doc
		again.answerToken()
		again.handshake()
		typist = again
		typed = append(typed, docspeer.Transact(typist.doc, typeParagraph(typist.doc, fmt.Sprintf("Typed after refusal %d.", failure+1))))
		typist.sendSync(ygsync.EncodeUpdate(typed[len(typed)-1]))
		if !typist.barrier("the page's barrier after its edit") {
			t.Fatalf("the page's edit after refusal %d ended it with %v", failure+1, typist.ended)
		}
	}
	for index, update := range typed {
		requireStoredHolds(t, s, room, update, true, fmt.Sprintf("the page's edit %d", index+1))
	}
}

// A part stored while creation was allowed lands when its predecessor arrives, whatever the hold
// is then: stored with its floor and a marker carrying the read that allowed it, it lands while a
// live process of the release before holds creation, its document stores it, and its store writes
// one landing line, of the guarded part, with that read's rows.
func TestAPartStoredWhileCreationWasAllowedLandsWhileHeld(t *testing.T) {
	t.Parallel()
	s, room, serverURL, logs := holdRoom(t, holdSeed, nil)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	predecessor, part, _ := partOf(t, p.doc, listPart("Parked while allowed."))
	if !sendPart(t, p, part) {
		t.Fatalf("the part ended the page with %v", p.ended)
	}
	waitForLandedAppends(t, s, room)
	if markers, read := markerReads(t, s, room); markers == 0 || read != markers {
		t.Fatalf("the part stored %d markers, %d with a read; want each with one", markers, read)
	}
	registerTheRoll(t, s.store)
	p.sendSync(ygsync.EncodeUpdate(predecessor))
	if !p.barrier("the page's barrier after the predecessor") {
		t.Fatalf("the predecessor ended the page with %v", p.ended)
	}
	if !pageHolds(t, s.srv.GetDoc(room), part) {
		t.Fatal("the part stored while allowed did not land while held")
	}
	requireStoredHolds(t, s, room, part, true, "the landed part")
	if landed := logs.read(t); len(landed) != 1 || landed[0]["writer"] != guardedPartWriter {
		t.Fatalf("the landed part wrote the landing lines %v, want one of the guarded part", landed)
	}
}

// A part's landing line carries the read that stored it, with that read's time, when the part
// arrived: D1 declared N+1 when the part was stored and a number below N when it lands; the line
// names D1 at N+1, and its at falls between the part's send and D1's lowered declaration.
func TestAPartsLandingLineCarriesTheReadThatStoredIt(t *testing.T) {
	t.Parallel()
	s, room, serverURL, logs := holdRoom(t, holdSeed, nil)
	nameDaemons(t, s.store, "D1")
	recordDaemon(t, s, "D1", new(contractN+1), time.Now())
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	predecessor, part, _ := partOf(t, p.doc, listPart("Parked while D1 reads lists."))
	beforePart := time.Now()
	if !sendPart(t, p, part) {
		t.Fatalf("the part ended the page with %v", p.ended)
	}
	waitForLandedAppends(t, s, room)
	lowered := time.Now()
	recordDaemon(t, s, "D1", new(contractN-1), lowered)
	p.sendSync(ygsync.EncodeUpdate(predecessor))
	if !p.barrier("the page's barrier after the predecessor") {
		t.Fatalf("the predecessor ended the page with %v", p.ended)
	}
	requireStoredHolds(t, s, room, part, true, "the landed part")
	landed := logs.read(t)
	if len(landed) != 1 {
		t.Fatalf("the landed part wrote %d landing lines, want one: %v", len(landed), landed)
	}
	rows, _ := json.Marshal(landed[0]["rows"])
	if want := fmt.Sprintf(`[{"contract":%d,"lapsed":false,"project":"D1"}]`, contractN+1); string(rows) != want {
		t.Fatalf("the landing line's rows are %s, want %s, the read that stored the part", rows, want)
	}
	at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(landed[0]["at"]))
	if err != nil || at.Before(beforePart) || !at.Before(lowered) {
		t.Fatalf("the landing line's at is %v (%v), want the read that stored the part, between its send (%v) and D1's lowered declaration (%v)", landed[0]["at"], err, beforePart, lowered)
	}
}

// A part that lands in pieces keeps its read on its remainder: stored while allowed, one piece of
// it - text into a paragraph whose own predecessor arrives first - lands, which leaves the rest of
// its marker stored with the read; after the room loads again and the roll holds creation, the
// rest - a list into the parked requirement - lands with that read, and its line carries its rows.
func TestAPartlyLandedPartKeepsItsReadOnItsRemainder(t *testing.T) {
	t.Parallel()
	s, room, serverURL, logs := holdRoom(t, holdSeed, nil)
	nameDaemons(t, s.store, "D1")
	recordDaemon(t, s, "D1", new(contractN), time.Now())
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p.doc, nil), 856)
	fragment := writer.GetXmlFragment(fragmentName)
	first := crdt.NewYXmlElement("paragraph")
	firstText := crdt.NewYXmlText()
	firstPredecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, 0, first)
		first.InsertText(tx, 0, firstText)
	})
	requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	secondPredecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, 1, requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Parked.", nil)
	})
	maker := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 857)
	madeText := firstPageText(t, maker.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement))
	madeRequirement := elementOfType(t, maker.GetXmlFragment(fragmentName), "requirement")
	part := docspeer.Transact(maker, func(tx *crdt.Transaction) {
		madeText.Insert(tx, 0, "Landed first.", nil)
		insertList(tx, madeRequirement, madeRequirement.Len(), "Landed with the remainder's read.")
	})
	if !sendPart(t, p, part) {
		t.Fatalf("the part ended the page with %v", p.ended)
	}
	p.sendSync(ygsync.EncodeUpdate(firstPredecessor))
	if !p.barrier("the page's barrier after the first predecessor") {
		t.Fatalf("the first predecessor ended the page with %v", p.ended)
	}
	waitForLandedAppends(t, s, room)
	if markers, read := markerReads(t, s, room); markers == 0 || read != markers {
		t.Fatalf("after the first piece landed the part keeps %d markers, %d with a read; want its remainder's, each with the read", markers, read)
	}
	_ = p.connection.Close()
	reloadRoom(t, s, room)
	recordDaemon(t, s, "D1", new(contractN-1), time.Now())
	again := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, again, true)
	again.sendSync(ygsync.EncodeUpdate(secondPredecessor))
	if !again.barrier("the page's barrier after the second predecessor") {
		t.Fatalf("the second predecessor ended the page with %v", again.ended)
	}
	if !pageHolds(t, s.srv.GetDoc(room), part) {
		t.Fatal("the part's remainder did not land while D1 declared below the contract")
	}
	landed := logs.read(t)
	if len(landed) != 1 {
		t.Fatalf("the remainder wrote %d landing lines, want one: %v", len(landed), landed)
	}
	if rows, _ := json.Marshal(landed[0]["rows"]); string(rows) != fmt.Sprintf(`[{"contract":%d,"lapsed":false,"project":"D1"}]`, contractN) {
		t.Fatalf("the remainder's landing line has the rows %s, want D1 at %d, the read that stored the part", rows, contractN)
	}
}

// A part whose marker carries no read - one the release before stored - is judged by the hold as
// it lands: while the roll holds creation its predecessor's arrival lands none of it, which stays
// guarded for a later try with its marker stored, and no floor is stored; once the roll is gone,
// the room's next load lands it, with its floor.
func TestAPartWithNoRecordedReadIsJudgedAtItsLanding(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
	probe := dialPageAt(t, serverURL, room, listVersion, true)
	predecessor, part, _ := partOf(t, probe.doc, listPart("Parked by the release before."))
	_ = probe.connection.Close()
	if _, err := NewPgVersioned(s.store).AppendGuardedUpdate(context.Background(), room, part); err != nil {
		t.Fatal(err)
	}
	reloadRoom(t, s, room)
	registerTheRoll(t, s.store)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	p.sendSync(ygsync.EncodeUpdate(predecessor))
	if !p.barrier("the page's barrier after the predecessor") {
		t.Fatalf("the predecessor ended the page with %v", p.ended)
	}
	live := s.srv.GetDoc(room)
	if pageHolds(t, live, part) || live.PendingStats().Guarded == 0 {
		t.Fatalf("while held the part with no read landed %t, or is no longer kept guarded (%d)", pageHolds(t, live, part), live.PendingStats().Guarded)
	}
	waitForLandedAppends(t, s, room)
	if markers, read := markerReads(t, s, room); markers == 0 || read != 0 {
		t.Fatalf("while held the part keeps %d markers, %d with a read; want its markers, with none", markers, read)
	}
	requireReadFloor(t, s.persistence, room, 0, "while held")
	if _, err := s.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	_ = p.connection.Close()
	reloadRoom(t, s, room)
	if !pageHolds(t, s.srv.GetDoc(room), part) {
		t.Fatal("once the roll was gone the room's load did not land the part")
	}
	requireReadFloor(t, s.persistence, room, listVersion, "once the part landed")
}

// A frame that carries a stored part's ids with other content is new content, judged as every
// frame is: a page stores a list's part while creation is allowed, then sends the part's ids, with
// the predecessor they wait for, holding first a block outside the schema - refused by the
// membership check - and then, once a live process of the release before registers, another list -
// refused with the hold; before each send the part is still stored and has not landed, and nothing
// of either is stored.
func TestAResentPartWhoseContentDiffersIsJudgedAsNewContent(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := holdRoom(t, holdSeed, nil)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	// The page's client types a paragraph it holds back, then a list after it: the list waits for
	// the paragraph. A copy of the page as it stood before both, typing the same paragraph, makes
	// the same ids, and its next edit takes the list's ids with other content.
	before := crdt.EncodeStateAsUpdateV1(p.doc, nil)
	writer := copyPageDocument(t, before, 858)
	const typed = "Typed by the page and held back."
	predecessor := docspeer.Transact(writer, typeParagraph(writer, typed))
	part := listInto("requirement", "Parked while allowed.")(t, writer)
	if !sendPart(t, p, part) {
		t.Fatalf("the part ended the page with %v", p.ended)
	}
	waitForLandedAppends(t, s, room)
	for _, resend := range []struct {
		name    string
		hold    bool
		content func(*testing.T, *crdt.Doc) []byte
		held    bool
	}{
		{"a block outside the schema", false, pageChild("requirement", "ask_option"), false},
		{"another list, once the roll began", true, listInto("requirement", "Not the parked list."), true},
	} {
		if resend.hold {
			registerTheRoll(t, s.store)
		}
		if markers, read := markerReads(t, s, room); markers == 0 || read != markers {
			t.Fatalf("before %s the part keeps %d markers, %d with a read", resend.name, markers, read)
		}
		if live := s.srv.GetDoc(room); live == nil || pageHolds(t, live, part) || live.PendingStats().Guarded == 0 {
			t.Fatalf("before %s the part has landed, or the room keeps none of it guarded", resend.name)
		}
		differing := copyPageDocument(t, before, 858)
		docspeer.Transact(differing, typeParagraph(differing, typed))
		frame, err := crdt.MergeUpdatesV1(predecessor, resend.content(t, differing))
		if err != nil {
			t.Fatal(err)
		}
		sender := dialPageAt(t, serverURL, room, listVersion, true)
		sender.sendSync(ygsync.EncodeUpdate(frame))
		readToTheEndWithin(t, sender, resend.name)
		if resend.held {
			heldRefusalOf(t, sender)
		} else if !closedWith(sender, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason) {
			t.Fatalf("%s ended the page with %v, want the refusal", resend.name, sender.ended)
		}
		requireStoredHolds(t, s, room, frame, false, resend.name)
	}
}

// A reconnect's sync that carries a part the room stored while creation was allowed lands it while
// creation is held: the page's part, stored with its read, then an item the page adds inside the
// part's list, unsent; with the roll holding creation, the page reconnects and its sync carries the
// predecessor, the part and the added item: all are stored, with no refusal, a second page
// receives them, and the one landing line is the part's, with the read that stored it.
func TestAReconnectSyncThatCarriesAStoredPartLandsItWhileHeld(t *testing.T) {
	t.Parallel()
	s, room, serverURL, logs := holdRoom(t, holdSeed, nil)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	_, part, writer := partOf(t, p.doc, listPart("Parked while allowed."))
	if !sendPart(t, p, part) {
		t.Fatalf("the part ended the page with %v", p.ended)
	}
	waitForLandedAppends(t, s, room)
	list := findElement(writer.GetXmlFragment(fragmentName), "bullet_list")
	added := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		item, paragraph, run := crdt.NewYXmlElement("list_item"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		list.InsertElement(tx, list.Len(), item)
		item.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Added inside the parked list.", nil)
	})
	_ = p.connection.Close()
	registerTheRoll(t, s.store)
	other := dialPageAt(t, serverURL, room, listVersion, true)
	again := dialStatusFramePage(t, serverURL, room, page(listVersion, pageCreatable))
	again.doc = writer
	again.answerToken()
	again.handshake()
	if again.statuses[0] != 1 {
		t.Fatalf("the reconnect's sync carrying the part was answered %v, and the page ended with %v", again.statuses, again.ended)
	}
	requireStoredHolds(t, s, room, part, true, "the part the reconnect carried")
	requireStoredHolds(t, s, room, added, true, "the item added inside the part's list")
	if !other.barrier("the second page's barrier") || !pageHolds(t, other.doc, part) {
		t.Fatal("the second page did not receive the landed part")
	}
	if landed := logs.read(t); len(landed) != 1 || landed[0]["writer"] != guardedPartWriter {
		t.Fatalf("the reconnect wrote the landing lines %v, want one of the guarded part", landed)
	}
}
