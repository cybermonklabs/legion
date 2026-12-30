//go:build testhooks

package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

type YjsState struct {
	Live   *[]byte `json:"live"`
	Stored *[]byte `json:"stored"`
}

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
