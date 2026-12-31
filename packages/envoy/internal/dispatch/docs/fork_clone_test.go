package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const forkWriteClient crdt.ClientID = 991

type forkWriteEdit func(doc *crdt.Doc) func(*crdt.Transaction) error

var forkWriteKinds = []struct {
	what    string
	prepare func(t *testing.T, from *crdt.Doc) forkWriteEdit
}{
	{"a word typed into its last paragraph", prepareTypedWord},
	{"a paragraph appended", prepareAppendedParagraph},
}

func prepareTypedWord(t *testing.T, from *crdt.Doc) forkWriteEdit {
	t.Helper()
	if len(paragraphTexts(from)) == 0 {
		return nil
	}
	return func(doc *crdt.Doc) func(*crdt.Transaction) error {
		texts := paragraphTexts(doc)
		target := texts[len(texts)-1]
		return func(txn *crdt.Transaction) error {
			target.Insert(txn, 0, "typed ", nil)
			return nil
		}
	}
}

func prepareAppendedParagraph(t *testing.T, from *crdt.Doc) forkWriteEdit {
	t.Helper()
	tree, err := pmdoc.Read(from.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the decoded state's tree to append to it: %v", err)
	}
	appended := appendBlocks(t, "A paragraph the fork write appended.\n")(tree)
	return func(doc *crdt.Doc) func(*crdt.Transaction) error {
		fragment := doc.GetXmlFragment(fragmentName)
		return func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, appended) }
	}
}

func writeUpdate(t *testing.T, doc *crdt.Doc, edit func(*crdt.Transaction) error) []byte {
	t.Helper()
	var update []byte
	unsubscribe := doc.OnUpdate(func(made []byte, _ any) { update = append(update, made...) })
	defer unsubscribe()
	var editErr error
	doc.Transact(func(txn *crdt.Transaction) { editErr = edit(txn) })
	if editErr != nil {
		t.Fatalf("write on the decoded state: %v", editErr)
	}
	if len(update) == 0 {
		t.Fatal("the write on the decoded state committed no update")
	}
	return update
}

func openReadPoint(t *testing.T, service *Service, room string, live *crdt.Doc, client crdt.ClientID) *liveWrite {
	t.Helper()
	write := &liveWrite{artifactID: room, clientID: client, state: newRoomState(), registration: &liveWriteRegistration{touched: map[string]blockTouch{}}}
	if err := service.warmPoint(write, live); err != nil {
		t.Fatalf("take a write's read point on room %s: %v", room, err)
	}
	testcleanup.Add(t, func() { service.renderingOf(live).endLiveWrite(write.registration) })
	write.opened = true
	return write
}

type speculativeRead struct {
	vector crdt.StateVector
	tree   pmdoc.ValidDocument
	err    error
}

func readInSpeculation(t *testing.T, service *Service, write *liveWrite, live *crdt.Doc) speculativeRead {
	t.Helper()
	var read speculativeRead
	if _, _, err := service.speculateOperation(write, live, func(txn *crdt.Transaction) error {
		read.vector = txn.StateVector()
		read.tree, read.err = treeInTransaction(txn)
		return nil
	}); err != nil {
		t.Fatalf("read the room in the write's speculation: %v", err)
	}
	return read
}

func pendingOf(t *testing.T, doc *crdt.Doc) []byte {
	t.Helper()
	var pending []byte
	if _, err := doc.Speculate(forkWriteClient, nil, func(txn *crdt.Transaction) error {
		pending = txn.EncodePendingAsUpdateV1()
		return nil
	}); err != nil {
		t.Fatalf("read what the decoded state holds parked: %v", err)
	}
	return pending
}

func compareSpeculativeReads(t *testing.T, at corpusRoom) int {
	t.Helper()
	if at.service.instanceOf(at.live) == nil {
		listResident(&at.service.instances, at.live, &roomInstance{})
	}
	state, point, read, err := at.service.readPoint(at.room, at.live)
	if err != nil {
		t.Fatalf("%s: read the room's point: %v", at.stage, err)
	}
	want, err := buildFork(forkWriteClient, state)
	if err != nil {
		t.Fatalf("%s: decode the read point's state: %v", at.stage, err)
	}
	if roomState := crdt.EncodeStateAsUpdateV1(at.live, nil); !bytes.Equal(roomState, state) {
		t.Fatalf("%s: the room the write speculates on encodes to %d bytes, want the read point's %d", at.stage, len(roomState), len(state))
	}
	write := openReadPoint(t, at.service, at.room, at.live, forkWriteClient)
	if write.point != point {
		t.Fatalf("%s: the write's read point stands at %+v, want the read point's %+v", at.stage, write.point, point)
	}
	var held *string
	if rendering := write.pointRendering; rendering != nil && rendering.madeUnder(pmdoc.ServedSchema()) {
		held = &rendering.markdown
	}
	if describeMarkdown(held) != describeMarkdown(markdownOf(read)) {
		t.Fatalf("%s: the write's read point keeps %s, want the read point's %s",
			at.stage, describeMarkdown(held), describeMarkdown(markdownOf(read)))
	}
	first := readInSpeculation(t, at.service, write, at.live)
	wantMark := read.mark
	wantMark.noPendingDeletes = want.PendingStats().DeleteRanges == 0
	if write.forkRead != wantMark {
		t.Fatalf("%s: the write's first read found the room at %+v, want %+v", at.stage, write.forkRead, wantMark)
	}
	if wantParked := pendingOf(t, want); !bytes.Equal(write.parked, wantParked) {
		t.Fatalf("%s: the write's read point holds %d bytes of parked work, want the decoded state's %d", at.stage, len(write.parked), len(wantParked))
	}
	if !maps.Equal(first.vector, want.StateVector()) {
		t.Fatalf("%s: the write's first read stands at %v, want the decoded state's %v", at.stage, first.vector, want.StateVector())
	}
	wantTree, wantErr := treeOfUnshared(want)
	if (first.err == nil) != (wantErr == nil) || first.err == nil && !first.tree.Node().EqualWithBlockIDs(wantTree.Node()) {
		t.Fatalf("%s: the write's first read answered a tree with error %v, want the decoded state's, with error %v", at.stage, first.err, wantErr)
	}
	writes := 0
	for _, kind := range forkWriteKinds {
		edit := kind.prepare(t, want)
		if edit == nil {
			continue
		}
		wantUpdate := writeUpdate(t, want, edit(want))
		gotUpdate, spec, err := at.service.speculateOperation(write, at.live, edit(at.live))
		if err != nil {
			t.Fatalf("%s: %s in the write's speculation: %v", at.stage, kind.what, err)
		}
		if !bytes.Equal(gotUpdate, wantUpdate) {
			t.Fatalf("%s: %s in the write's speculation made a %d-byte update, want the decoded state's %d bytes",
				at.stage, kind.what, len(gotUpdate), len(wantUpdate))
		}
		write.updates = append(write.updates, gotUpdate)
		if write.clientID != forkWriteClient || want.ClientID() != forkWriteClient {
			t.Fatalf("%s: the write authors as %d and the decoded state as %d, want both to keep client %d, which the room's state holds nothing of",
				at.stage, write.clientID, want.ClientID(), forkWriteClient)
		}
		if !maps.Equal(spec.forkVector, want.StateVector()) {
			t.Fatalf("%s: the speculation after %s stands at %v, want the decoded state's %v", at.stage, kind.what, spec.forkVector, want.StateVector())
		}
		compareWriteState(t, state, write.updates, want, at.stage+": the write's state after "+kind.what)
		writes++
	}
	if after := crdt.EncodeStateAsUpdateV1(at.live, nil); !bytes.Equal(after, state) {
		t.Fatalf("%s: the write's speculations left the room encoding to %d bytes, want the %d it held", at.stage, len(after), len(state))
	}
	return writes
}

func compareWriteState(t *testing.T, read []byte, updates [][]byte, want *crdt.Doc, stage string) {
	t.Helper()
	got := newDocumentCopy()
	for _, update := range append([][]byte{read}, updates...) {
		if err := crdt.ApplyUpdateV1(got, update, nil); err != nil {
			t.Fatalf("%s: apply the read point's state and the write's updates: %v", stage, err)
		}
	}
	gotState, wantState := crdt.EncodeStateAsUpdateV1(got, nil), crdt.EncodeStateAsUpdateV1(want, nil)
	if !bytes.Equal(gotState, wantState) {
		t.Fatalf("%s: the read point's state with the write's updates encodes to %d bytes, want the decoded state's %d", stage, len(gotState), len(wantState))
	}
	if !maps.Equal(got.StateVector(), want.StateVector()) {
		t.Fatalf("%s: the read point's state with the write's updates stands at %v, want the decoded state's %v", stage, got.StateVector(), want.StateVector())
	}
}

func markdownOf(read pointRead) *string {
	if read.rendering == nil {
		return nil
	}
	return &read.rendering.markdown
}

func describeMarkdown(markdown *string) string {
	if markdown == nil {
		return "no rendering"
	}
	return fmt.Sprintf("a %d-byte rendering: %q", len(*markdown), *markdown)
}

func TestTheClonedForkMatchesTheReadPointsForkAcrossTheCorpus(t *testing.T) {
	t.Parallel()
	writes := 0
	forks, documents := driveCorpusRooms(t, func(t *testing.T, at corpusRoom) {
		writes += compareSpeculativeReads(t, at)
	})
	t.Logf("%d read points compared, with %d writes speculated at each, over %d corpus documents", forks, writes, documents)
}

func TestAClonedForkAndItsRoomAreIndependent(t *testing.T) {
	t.Parallel()
	service := &Service{}
	live := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(live, newProofHistory(t, 1).write("## Heading\n\nThe paragraph a fork writes into.\n"), nil); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	rendering := benchmarkRendering(t, service, "room", live)
	listResident(&service.instances, live, &roomInstance{})
	typeIntoLastParagraph(t, live, "first ")
	rendering.observe()

	state, point, _, err := service.readPoint("room", live)
	if err != nil {
		t.Fatalf("read the room's point: %v", err)
	}
	write := openReadPoint(t, service, "room", live, forkWriteClient)
	if write.point != point {
		t.Fatalf("the write's read point stands at %+v, want the read point's %+v", write.point, point)
	}
	roomState := crdt.EncodeStateAsUpdateV1(live, nil)
	if !bytes.Equal(state, roomState) {
		t.Fatalf("the read point's state encodes to %d bytes, want the room's %d", len(state), len(roomState))
	}

	typed := prepareTypedWord(t, live)
	if typed == nil {
		t.Fatal("the room holds no paragraph to write into")
	}
	update, _, err := service.speculateOperation(write, live, typed(live))
	if err != nil || len(update) == 0 {
		t.Fatalf("the write's speculation answered %d bytes and %v, want its typed word", len(update), err)
	}
	write.updates = append(write.updates, update)
	if after := crdt.EncodeStateAsUpdateV1(live, nil); !bytes.Equal(after, roomState) {
		t.Fatalf("the write's speculation left the room encoding to %d bytes, want the %d it held", len(after), len(roomState))
	}

	typeIntoLastParagraph(t, live, "second ")
	rendering.observe()
	if after := crdt.EncodeStateAsUpdateV1(live, nil); bytes.Equal(after, roomState) {
		t.Fatal("the room's commit left the room encoding as it did before")
	}
	if moved, _, err := service.speculateOperation(write, live, typed(live)); !errors.Is(err, errMovedPastReadPoint) || moved != nil {
		t.Fatalf("a speculation after the room's commit answered %d bytes and %v, want no update and errMovedPastReadPoint: the write read the room before that commit", len(moved), err)
	}
	service.persistence = &forkHistoryStore{update: state}
	held, err := service.writeStoredState(context.Background(), write)
	if err != nil {
		t.Fatalf("rebuild the write's state: %v", err)
	}
	wantWritten := newDocumentCopy()
	for _, applied := range [][]byte{state, update} {
		if err := crdt.ApplyUpdateV1(wantWritten, applied, nil); err != nil {
			t.Fatalf("apply the read point's state and the write's update: %v", err)
		}
	}
	if got, want := crdt.EncodeStateAsUpdateV1(held, nil), crdt.EncodeStateAsUpdateV1(wantWritten, nil); !bytes.Equal(got, want) {
		t.Fatalf("after the room's commit the write's state encodes to %d bytes, want its read point's state with its own update, %d bytes", len(got), len(want))
	}
}

func TestEveryForkLeavesTheWriteAuthoringUnderItsForksClientID(t *testing.T) {
	t.Parallel()
	server := websocket.NewServer()
	service := &Service{srv: newRoomServer(server)}
	holdRoomsResident(t, service)
	shutdownCtx := testwait.Context(t)
	testcleanup.Add(t, func() {
		if err := server.Shutdown(shutdownCtx); err != nil {
			t.Errorf("shut the server down: %v", err)
		}
	})
	if err := server.Apply(context.Background(), "room", func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(typeParagraph(doc, "The paragraph a fork writes into."))
	}); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	live := service.srv.GetDoc("room")
	if live == nil {
		t.Fatal("the server holds no room to fork")
	}
	rendering := benchmarkRendering(t, service, "room", live)
	typeIntoLastParagraph(t, live, "first ")
	rendering.observe()

	write := &liveWrite{artifactID: "room", clientID: live.ClientID(), state: newRoomState()}
	texts := paragraphTexts(live)
	if len(texts) == 0 {
		t.Fatal("the room holds no paragraph to write into")
	}
	target := texts[len(texts)-1]
	update, _, err := service.speculateOperation(write, live, func(txn *crdt.Transaction) error {
		target.Insert(txn, 0, "typed ", nil)
		return nil
	})
	if err != nil || len(update) == 0 {
		t.Fatalf("the write's speculation on the room answered %d bytes and %v, want its typed word", len(update), err)
	}
	if write.clientID == live.ClientID() {
		t.Fatalf("the write kept client %d, which the room it speculates on already holds structs of", live.ClientID())
	}

	cloned := write.clientID
	write.updates, write.replayed = append(write.updates, update), 1
	service.persistence = &forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(live, nil)}
	rebuilt, err := service.writeStoredState(context.Background(), write)
	if err != nil {
		t.Fatalf("rebuild the write's state: %v", err)
	}
	if rebuilt.ClientID() == cloned {
		t.Fatalf("the rebuilt state kept client %d, whose clock its replay of the write's own update advanced", cloned)
	}
	if write.clientID != rebuilt.ClientID() {
		t.Fatalf("after the rebuild the write authors as %d, want its state's %d", write.clientID, rebuilt.ClientID())
	}
}
