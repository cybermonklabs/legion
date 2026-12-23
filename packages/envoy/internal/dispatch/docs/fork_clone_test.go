package docs

import (
	"bytes"
	"context"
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

var forkWriteKinds = []struct {
	what    string
	prepare func(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte
}{
	{"a word typed into its last paragraph", prepareTypedWord},
	{"a paragraph appended", prepareAppendedParagraph},
}

func prepareTypedWord(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte {
	t.Helper()
	if len(paragraphTexts(from)) == 0 {
		return nil
	}
	return func(t *testing.T, fork *crdt.Doc) []byte {
		t.Helper()
		texts := paragraphTexts(fork)
		target := texts[len(texts)-1]
		return writeUpdate(t, fork, func(txn *crdt.Transaction) { target.Insert(txn, 0, "typed ", nil) })
	}
}

func prepareAppendedParagraph(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte {
	t.Helper()
	tree, err := pmdoc.Read(from.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the fork's tree to append to it: %v", err)
	}
	appended := appendBlocks(t, "A paragraph the fork write appended.\n")(tree)
	return func(t *testing.T, fork *crdt.Doc) []byte {
		t.Helper()
		fragment := fork.GetXmlFragment(fragmentName)
		var writeErr error
		update := writeUpdate(t, fork, func(txn *crdt.Transaction) {
			writeErr = pmdoc.Update(txn, fragment, appended)
		})
		if writeErr != nil {
			t.Fatalf("append a paragraph to the fork: %v", writeErr)
		}
		return update
	}
}

func writeUpdate(t *testing.T, fork *crdt.Doc, write func(*crdt.Transaction)) []byte {
	t.Helper()
	var update []byte
	unsubscribe := fork.OnUpdate(func(made []byte, _ any) { update = append(update, made...) })
	defer unsubscribe()
	fork.Transact(write)
	if len(update) == 0 {
		t.Fatal("the write on the fork committed no update")
	}
	return update
}

func compareForkReads(t *testing.T, at corpusRoom) int {
	t.Helper()
	state, point, read, err := at.service.readPoint(at.room, at.live)
	if err != nil {
		t.Fatalf("%s: read the room's point: %v", at.stage, err)
	}
	want, err := buildFork(forkWriteClient, state)
	if err != nil {
		t.Fatalf("%s: decode the read point's state: %v", at.stage, err)
	}
	got, gotPoint, gotRead, err := at.service.forkPoint(at.room, at.live, forkWriteClient, nil)
	if err != nil {
		t.Fatalf("%s: fork the room: %v", at.stage, err)
	}
	if gotPoint != point {
		t.Fatalf("%s: the fork read stands at %+v, want the read point's %+v", at.stage, gotPoint, point)
	}
	wantMark := read.mark
	wantMark.noPendingDeletes = want.PendingStats().DeleteRanges == 0
	if gotRead.mark != wantMark {
		t.Fatalf("%s: the fork read found the room at %+v, want %+v", at.stage, gotRead.mark, wantMark)
	}
	if describeMarkdown(gotRead.markdown) != describeMarkdown(read.markdown) {
		t.Fatalf("%s: the fork read's rendering is %s, want the read point's %s",
			at.stage, describeMarkdown(gotRead.markdown), describeMarkdown(read.markdown))
	}
	compareForks(t, got, want, at.stage+": the fork as it was read")
	writes := 0
	for _, kind := range forkWriteKinds {
		write := kind.prepare(t, want)
		if write == nil {
			continue
		}
		wantUpdate, gotUpdate := write(t, want), write(t, got)
		if !bytes.Equal(gotUpdate, wantUpdate) {
			t.Fatalf("%s: %s on the forked document made a %d-byte update, want the decoded fork's %d bytes",
				at.stage, kind.what, len(gotUpdate), len(wantUpdate))
		}
		compareForks(t, got, want, at.stage+": the fork after "+kind.what)
		writes++
	}
	return writes
}

func compareForks(t *testing.T, got, want *crdt.Doc, stage string) {
	t.Helper()
	gotDrew, wantDrew := got.ClientID() != forkWriteClient, want.ClientID() != forkWriteClient
	switch {
	case gotDrew != wantDrew:
		t.Fatalf("%s: the cloned fork authors as %d and the decoded fork as %d, want both to keep client %d or both to draw a new one",
			stage, got.ClientID(), want.ClientID(), forkWriteClient)
	case gotDrew:
		t.Fatalf("%s: both forks drew a client id of their own (%d and %d), so each write below is made by a different author; the comparison needs a client the room's state holds nothing of",
			stage, got.ClientID(), want.ClientID())
	}
	gotState, wantState := crdt.EncodeStateAsUpdateV1(got, nil), crdt.EncodeStateAsUpdateV1(want, nil)
	if !bytes.Equal(gotState, wantState) {
		t.Fatalf("%s: the cloned fork encodes to %d bytes, want the decoded fork's %d", stage, len(gotState), len(wantState))
	}
	if !maps.Equal(got.StateVector(), want.StateVector()) {
		t.Fatalf("%s: the cloned fork stands at %v, want the decoded fork's %v", stage, got.StateVector(), want.StateVector())
	}
}

func describeMarkdown(markdown *string) string {
	if markdown == nil {
		return "no rendering"
	}
	return fmt.Sprintf("a %d-byte rendering: %q", len(*markdown), *markdown)
}

// A room is driven through the corpus (driveCorpusRooms), forked at each point the driver
// compares at: before the room's first transaction and after each of its browser edits.
// If this test fails because it is brittle, delete it.
func TestTheClonedForkMatchesTheReadPointsForkAcrossTheCorpus(t *testing.T) {
	t.Parallel()
	writes := 0
	forks, documents := driveCorpusRooms(t, func(t *testing.T, at corpusRoom) {
		writes += compareForkReads(t, at)
	})
	t.Logf("%d fork pairs compared, with %d writes made on each fork, over %d corpus documents", forks, writes, documents)
}

// The clone is a document of its own: the write that runs on it changes nothing the room holds,
// and the room's own commits change nothing the fork holds.
func TestAClonedForkAndItsRoomAreIndependent(t *testing.T) {
	t.Parallel()
	service := &Service{}
	live := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(live, newProofHistory(t, 1).write("## Heading\n\nThe paragraph a fork writes into.\n"), nil); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	rendering := benchmarkRendering(t, service, "room", live)
	typeIntoLastParagraph(t, live, "first ")
	rendering.observe()

	fork, _, _, err := service.forkPoint("room", live, forkWriteClient, nil)
	if err != nil {
		t.Fatalf("fork the room: %v", err)
	}
	roomState := crdt.EncodeStateAsUpdateV1(live, nil)
	forkState := crdt.EncodeStateAsUpdateV1(fork, nil)
	if !bytes.Equal(forkState, roomState) {
		t.Fatalf("the fork encodes to %d bytes, want the room's %d", len(forkState), len(roomState))
	}

	typed := prepareTypedWord(t, fork)
	if typed == nil {
		t.Fatal("the fork holds no paragraph to write into")
	}
	typed(t, fork)
	forkWritten := crdt.EncodeStateAsUpdateV1(fork, nil)
	if bytes.Equal(forkWritten, forkState) {
		t.Fatal("the write on the fork left it encoding as it did before")
	}
	if after := crdt.EncodeStateAsUpdateV1(live, nil); !bytes.Equal(after, roomState) {
		t.Fatalf("the write on the fork left the room encoding to %d bytes, want the %d it held", len(after), len(roomState))
	}

	typeIntoLastParagraph(t, live, "second ")
	rendering.observe()
	if after := crdt.EncodeStateAsUpdateV1(live, nil); bytes.Equal(after, roomState) {
		t.Fatal("the room's commit left the room encoding as it did before")
	}
	if after := crdt.EncodeStateAsUpdateV1(fork, nil); !bytes.Equal(after, forkWritten) {
		t.Fatalf("the room's commit left the fork encoding to %d bytes, want the %d it held", len(after), len(forkWritten))
	}
}

// A write authors every item under the client id of the fork it was handed, which is not always
// the one the fork was asked for: a fork draws an id of its own where the state it takes already
// holds structs of that client - the clone outright (crdt.Doc.Clone), and a replay of the
// write's own updates at the commit that advances the client's clock from outside a local
// transaction (reearth/ygo#340). Both paths leave write.clientID the id its fork holds, so the
// lost-write check finds the write's own text by it (recordInsertedText).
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
	fork, err := service.warmFork(write, live)
	if err != nil {
		t.Fatalf("fork the room: %v", err)
	}
	if fork.ClientID() == live.ClientID() {
		t.Fatalf("the cloned fork kept client %d, which the state it copied already holds structs of", live.ClientID())
	}
	if write.clientID != fork.ClientID() {
		t.Fatalf("after warmFork the write authors as %d, want its fork's %d", write.clientID, fork.ClientID())
	}

	cloned := write.clientID
	typed := prepareTypedWord(t, fork)
	if typed == nil {
		t.Fatal("the fork holds no paragraph to write into")
	}
	write.updates = append(write.updates, typed(t, fork))
	rebuilt, err := service.rebuildFork(context.Background(), write)
	if err != nil {
		t.Fatalf("rebuild the write's fork: %v", err)
	}
	if rebuilt.ClientID() == cloned {
		t.Fatalf("the rebuilt fork kept client %d, whose clock its replay of the write's own update advanced", cloned)
	}
	if write.clientID != rebuilt.ClientID() {
		t.Fatalf("after rebuildFork the write authors as %d, want its fork's %d", write.clientID, rebuilt.ClientID())
	}
}
