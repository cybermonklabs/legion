//go:build testhooks

package docs

import (
	"bufio"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readEditorFrameTrace reads the trace at path, failing on a line its grammar does not hold, a
// commit that is not a whole commit id, a sequence with no state, and one that is not the page's
// opening of the document and holds no Update the page sent.
func readEditorFrameTrace(t *testing.T, path string) editorFrameTrace {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	var trace editorFrameTrace
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 64<<20)
	for line := 1; scanner.Scan(); line++ {
		text := scanner.Text()
		fields := strings.Fields(text)
		decode := func(value string) []byte {
			decoded, err := hex.DecodeString(value)
			if err != nil {
				t.Fatalf("%s:%d: %v", path, line, err)
			}
			return decoded
		}
		current := len(trace.sequences) - 1
		switch {
		case strings.HasPrefix(text, "# editor-frames trace "):
			trace.kind = strings.TrimPrefix(text, "# editor-frames trace ")
		case strings.HasPrefix(text, "# captured from a server built at "):
			trace.commit = strings.Fields(strings.TrimPrefix(text, "# captured from a server built at "))[0]
		case len(fields) == 2 && fields[0] == "document":
		case len(fields) == 2 && fields[0] == "sequence":
			trace.sequences = append(trace.sequences, editorFrameSequence{name: fields[1]})
		case len(fields) == 2 && fields[0] == "state" && current >= 0:
			trace.sequences[current].state = decode(fields[1])
		case len(fields) == 3 && (fields[0] == "sent" || fields[0] == "received") && current >= 0:
			trace.sequences[current].frames = append(trace.sequences[current].frames,
				editorFrame{sent: fields[0] == "sent", message: decode(fields[2])})
		case text == "end" && current >= 0:
		default:
			t.Fatalf("%s:%d: %q is no line of an editor-frames trace", path, line, text)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !fullCommitID.MatchString(trace.commit) {
		t.Fatalf("%s names the commit %q, want the whole commit of the server it was captured from", path, trace.commit)
	}
	for _, sequence := range trace.sequences {
		if len(sequence.state) == 0 {
			t.Fatalf("%s: the sequence %s holds no state", path, sequence.name)
		}
		sentUpdate := slices.ContainsFunc(sequence.frames, func(frame editorFrame) bool {
			kind, _ := frame.syncKind(t)
			return frame.sent && kind == ygsync.MsgUpdate
		})
		if sequence.name != "open" && !sentUpdate {
			t.Fatalf("%s: the sequence %s holds no Update the page sent", path, sequence.name)
		}
	}
	if len(trace.sequences) < 2 {
		t.Fatalf("%s holds %d sequences, want the page's opening and its edits", path, len(trace.sequences))
	}
	return trace
}

// syncKind is the frame's y-protocols message kind and the Yjs update it carries.
func (frame editorFrame) syncKind(t *testing.T) (int, []byte) {
	t.Helper()
	_, kind, read, named := documentMessageKind(frame.message)
	if !named || kind != hocuspocusSyncType {
		t.Fatalf("the trace holds %x, which is no sync message", frame.message)
	}
	syncKind, payload, err := ygsync.ReadSyncMessage(frame.message[read:])
	if err != nil {
		t.Fatalf("read the sync message %x: %v", frame.message, err)
	}
	return syncKind, payload
}

// replayEditorFrames replays sequence into a room of its own, which holds the sequence's state.
func replayEditorFrames(t *testing.T, sequence editorFrameSequence) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Replay.\n")
	service, server := newHeldAppendsService(t, database)
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		_, err := service.persistence.AppendUpdateTx(ctx, tx, artifactID, sequence.state, true)
		return err
	}); err != nil {
		t.Fatalf("store the sequence's state: %v", err)
	}
	socket := dialWritableStatusFramePage(t, server.URL, artifactID)
	socket.handshake()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the room of the replayed document is not resident after the page's handshake")
	}
	tree, err := treeOf(live)
	if err != nil || tree == nil || len(tree.Children) == 0 {
		t.Fatalf("the replay's before-state is not a nonempty readable document: tree=%v error=%v", tree, err)
	}
	for index, frame := range sequence.frames {
		kind, payload := frame.syncKind(t)
		if !frame.sent {
			if kind == ygsync.MsgSyncStep1 {
				continue
			}
			if _, err := service.applyCaptured(context.Background(), artifactID, replayedServerWrite, func(doc *crdt.Doc) error {
				return crdt.ApplyUpdateV1(doc, payload, replayedServerWrite)
			}); err != nil {
				t.Fatalf("apply frame %d, which the server sent the page: %v", index, err)
			}
			continue
		}
		if kind != ygsync.MsgSyncStep2 && kind != ygsync.MsgUpdate {
			t.Fatalf("frame %d the page sent is a sync message of kind %d, which no room answers", index, kind)
		}
		answered := len(socket.statuses)
		_, _, read, _ := documentMessageKind(frame.message)
		socket.sendSync(frame.message[read:])
		socket.readUntil("the room's SyncStatus of frame "+strconv.Itoa(index), func() bool { return len(socket.statuses) > answered })
		if status := socket.statuses[answered]; status != 1 {
			t.Fatalf("the room answered frame %d the page sent with a SyncStatus of %d", index, status)
		}
		requireIntegrated(t, live, payload, index)
	}
	// A final sync round-trip proves the socket remains usable after the last status; a close
	// queued just behind it must not escape because the replay stopped reading at that status.
	step2s := socket.step2s
	socket.sendSync(ygsync.EncodeSyncStep1(socket.doc))
	socket.readUntil("the room's sync reply after every captured frame", func() bool { return socket.step2s > step2s })
	if socket.ended != nil {
		t.Fatalf("the room closed the page's socket (%v)", socket.ended)
	}
}

// TestEveryCapturedEditorFramePassesTheCheck replays each frame the browser editor sent in
// capture-editor-frames.e2e.ts through a page's socket to a room that holds the whole document
// the sequence started from, with the frames the server sent the page applied as the server's own
// in their place. The room applies each of the page's frames at once: every struct it inserts is
// integrated, not parked, and every deletion it carries holds, before the next frame goes, and
// the room answers it with a SyncStatus of 1 and keeps the socket open. Its inventory fails for a
// kind the manifest reads that has no trace, and for a trace of no such kind.
func TestEveryCapturedEditorFramePassesTheCheck(t *testing.T) {
	t.Parallel()
	schema := installedSchema(t)
	kinds := editorFrameKinds(schema)
	paths, err := filepath.Glob(filepath.Join(editorFramesDirectory, "*.trace"))
	if err != nil {
		t.Fatal(err)
	}
	var traced []string
	for _, path := range paths {
		traced = append(traced, strings.TrimSuffix(filepath.Base(path), ".trace"))
	}
	for _, kind := range kinds {
		if !slices.Contains(traced, kind) {
			t.Errorf("%s holds no trace of %s: capture it with packages/dispatch/e2e/capture-editor-frames.e2e.ts", editorFramesDirectory, kind)
		}
	}
	for _, kind := range traced {
		if !slices.Contains(kinds, kind) {
			t.Errorf("%s.trace is of no kind the manifest reads", kind)
		}
	}
	for _, kind := range traced {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			trace := readEditorFrameTrace(t, filepath.Join(editorFramesDirectory, kind+".trace"))
			if trace.kind != kind {
				t.Fatalf("%s.trace says it is of %q", kind, trace.kind)
			}
			want := []string{"open", "type", "paste", "mark", "unmark", "insert-paragraph", "delete-paragraph", "undo-paragraph"}
			for _, typ := range schema.Types {
				if typ.Name == kind && typ.CreatableSince <= schema.Version {
					want = append(want, "insert-block", "delete-block", "undo-block")
				}
			}
			var got []string
			for _, sequence := range trace.sequences {
				got = append(got, sequence.name)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("trace sequences = %v, want every sequence in order: %v", got, want)
			}
			t.Logf("captured from serving commit %s", trace.commit)
			for _, sequence := range trace.sequences {
				t.Run(sequence.name, func(t *testing.T) {
					t.Parallel()
					replayEditorFrames(t, sequence)
				})
			}
		})
	}
}

// editorFramesDirectory holds the traces packages/dispatch/e2e/capture-editor-frames.e2e.ts
// captured from the browser editor, one for plain blocks and one for each typed kind the
// manifest reads. packages/dispatch/e2e/editor-frame-trace.ts says what a trace holds.
const editorFramesDirectory = "testdata/editor-frames"

// replayedServerWrite is the origin the replay applies a frame the server sent the page with:
// an update of the server's own, a relay of another page's, or the server's half of a sync,
// none of which the page-update check judges.
const replayedServerWrite = "editor-frames replay of a server frame"

type editorFrameTrace struct {
	kind      string
	commit    string
	sequences []editorFrameSequence
}

// editorFrameSequence is the whole document before the sequence, as the server held it, and the
// frames of the sequence in the order the browser suite's transport saw them.
type editorFrameSequence struct {
	name   string
	state  []byte
	frames []editorFrame
}

// editorFrame is one whole Hocuspocus sync message: one the page sent, or one the server sent it.
type editorFrame struct {
	sent    bool
	message []byte
}

// editorFrameKinds is plain blocks and every typed kind the manifest schema reads.
func editorFrameKinds(schema pmdoc.BlockSchema) []string {
	kinds := []string{"plain"}
	for _, typ := range schema.Types {
		if typ.Since <= schema.Version {
			kinds = append(kinds, typ.Name)
		}
	}
	return kinds
}

// requireIntegrated fails unless live holds every struct update inserts integrated, not parked,
// and every deletion it carries.
func requireIntegrated(t *testing.T, live *crdt.Doc, update []byte, index int) {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatalf("read the content of frame %d: %v", index, err)
	}
	clocks := live.StateVector()
	for _, client := range ids.Inserts.Clients() {
		for _, inserted := range ids.Inserts.Ranges(client) {
			if clocks.Clock(client) < inserted.Clock+inserted.Len {
				t.Fatalf("frame %d inserts client %d's clocks %d to %d, and the room has integrated them only to %d: it parked them",
					index, client, inserted.Clock, inserted.Clock+inserted.Len, clocks.Clock(client))
			}
		}
	}
	clients := ids.Deletes.Clients()
	if len(clients) == 0 {
		return
	}
	held := crdt.DeleteSetFromDoc(live)
	for _, client := range clients {
		ranges := held.Ranges(client)
		for _, deleted := range ids.Deletes.Ranges(client) {
			if !slices.ContainsFunc(ranges, func(actual crdt.IDRange) bool {
				return actual.Clock <= deleted.Clock && deleted.Clock+deleted.Len <= actual.Clock+actual.Len
			}) {
				t.Fatalf("frame %d deletes client %d's clocks [%d,%d), which the room has not all deleted",
					index, client, deleted.Clock, deleted.Clock+deleted.Len)
			}
		}
	}
}
