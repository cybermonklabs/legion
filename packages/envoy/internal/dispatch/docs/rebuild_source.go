package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// RebuildSource is what a document's stored updates still give a rebuild: Doc, with every update
// applied in order, or else Refused, which says why there is none. Clients names the clients of
// every stored update that could be read.
type RebuildSource struct {
	Doc     *crdt.Doc
	Refused error
	Clients crdt.StateVector
}

var errNoStoredText = errors.New("the stored updates hold no document text")

// RebuildSource answers an error only where the rebuild must be refused: the updates could not be
// read, or they hold content that this build does not know.
func (p *PgVersioned) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	source := RebuildSource{Refused: errNoStoredText}
	_, _, err := p.loadStored(ctx, room, func(_ persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		source, err = readRebuildSource(updates, p.maxPendingItems)
		if err != nil || source.Doc == nil {
			return err
		}
		guarded, err := cuts.guarded()
		if err == nil {
			err = restoreGuardedScratch(source.Doc, guarded)
		}
		if err != nil {
			logTo(p.logger).Warn("dispatch: a rebuild leaves out the guarded part of a document's stored updates", "room", room, "error", LoggedError(err))
		}
		return nil
	})
	if errors.Is(err, ErrDocumentUnloadable) {
		return RebuildSource{Refused: err}, nil
	}
	if err != nil {
		return RebuildSource{}, err
	}
	return source, nil
}

func readRebuildSource(updates updateSource, maxPending int) (RebuildSource, error) {
	source := RebuildSource{Doc: newCappedDocumentCopy(maxPending), Clients: make(crdt.StateVector)}
	place := 0
	refuse := func(cause error) error {
		if source.Doc == nil {
			return nil
		}
		if _, err := treeOf(source.Doc); errors.Is(err, ErrDocNewerContent) {
			return err
		}
		source.Doc, source.Refused = nil, cause
		return nil
	}
	err := updates(func(update []byte) error {
		place++
		if _, to, err := crdt.ParseUpdateMeta(update); err == nil {
			for client, clock := range to {
				source.Clients[client] = max(source.Clients[client], clock)
			}
		}
		if source.Doc == nil {
			return nil
		}
		if err := decodeStoredState(source.Doc, update); err != nil {
			return refuse(fmt.Errorf("apply stored update %d: %w", place, err))
		}
		return nil
	})
	if errors.Is(err, ErrDocumentUnloadable) {
		err = refuse(err)
	}
	if err != nil {
		return RebuildSource{}, err
	}
	if place == 0 {
		return RebuildSource{Refused: errNoStoredText}, nil
	}
	return source, nil
}

type storedDocument struct {
	tree  *pmdoc.Node
	marks map[string]any
	seed  []byte
}

func storedText(source RebuildSource, maxItems int) (held storedDocument, refused, err error) {
	if source.Doc == nil {
		return storedDocument{}, source.Refused, nil
	}
	if source.Doc.GetXmlFragment(fragmentName).Len() == 0 {
		return storedDocument{}, errNoStoredText, nil
	}
	tree, err := treeOf(source.Doc)
	switch {
	case errors.Is(err, ErrDocNewerContent):
		return storedDocument{}, nil, err
	case err != nil:
		return storedDocument{}, err, nil
	}
	if _, _, err := renderTreeWithOffsets(tree); err != nil {
		return storedDocument{}, err, nil
	}
	marks := source.Doc.GetMap(marksMapName).Entries()
	seed, err := encodeDocumentTreeHolding(tree, tree, marks)
	if err != nil {
		return storedDocument{}, fmt.Errorf("encode the stored text: %w", err), nil
	}
	if items, named := updateItems(seed); named && items > uint64(maxItems) {
		return storedDocument{}, itemCapRefusal(items, maxItems), nil
	}
	return storedDocument{tree: tree, marks: marks, seed: seed}, nil, nil
}
