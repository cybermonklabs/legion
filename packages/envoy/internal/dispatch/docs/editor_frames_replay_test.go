package docs

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
