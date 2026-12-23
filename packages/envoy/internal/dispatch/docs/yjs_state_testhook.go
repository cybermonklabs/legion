//go:build testhooks

package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

// YjsState is what GET /api/v1/artifacts/{id}/_test/yjs-state answers of one document: Live, the
// state of this process's resident room, encoded as a Yjs update, and Stored, the state a fresh
// load of the stored history decodes to through the load path, encoded the same way. Live is nil
// where this process holds no room of the document, and Stored where the store holds no history.
// Each is a pointer so the API document says it may be null, as the marshaller writes a nil one:
// the reflector reads a []byte as a string that is never null.
// A browser test reads the whole document a page edits before each edit it records, which the
// frames on the page's socket do not carry: a page admitted over HTTP holds the document before
// its socket syncs, and both sides of the handshake then send only what the other lacks.
type YjsState struct {
	Live   *[]byte `json:"live"`
	Stored *[]byte `json:"stored"`
}

// YjsState reads artifactID's live and stored states (YjsState). The live state is read as every
// read of a resident room is (readPoint); the stored one is loaded and decoded as a room's load
// and loadTree do, into a copy of its own, and fails as they do on a history that cannot load.
func (s *Service) YjsState(ctx context.Context, artifactID string) (YjsState, error) {
	if s.hooks == nil {
		return YjsState{}, ErrTestHooksOff
	}
	var state YjsState
	if live := s.srv.GetDoc(artifactID); live != nil {
		encoded, _, _, err := s.readPoint(artifactID, live)
		if err != nil {
			return YjsState{}, fmt.Errorf("read the live room: %w", err)
		}
		state.Live = &encoded
	}
	loaded, err := s.persistence.Load(ctx, artifactID)
	if err != nil {
		return YjsState{}, fmt.Errorf("load the stored history: %w", err)
	}
	if len(loaded.Update) > 0 {
		doc := newDocumentCopy()
		if err := decodeStoredState(doc, loaded.Update); err != nil {
			return YjsState{}, fmt.Errorf("%w: decode the stored history: %w", ErrDocumentUnloadable, err)
		}
		stored := crdt.EncodeStateAsUpdateV1(doc, nil)
		state.Stored = &stored
	}
	return state, nil
}
