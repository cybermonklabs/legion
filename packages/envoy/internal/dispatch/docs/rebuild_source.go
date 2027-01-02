package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// RebuildSource is what a document's stored updates still give a rebuild: Doc, with every update
// applied in order, or else Refused, which says why there is none. Clients names the clients of
// every stored update that could be read.
type RebuildSource struct {
	Doc     *crdt.Doc
	Refused error
	Clients crdt.StateVector
	waiting rebuildWaiting
}

var errNoStoredText = errors.New("the stored updates hold no document text")

// RebuildSource answers an error only where the rebuild must be refused: the updates could not be
// read, or they hold content that this build does not know. It does not find such content in an edit
// that still waits for an earlier one: the rebuild leaves that edit out, and its log counts it.
func (p *PgVersioned) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	source := RebuildSource{Refused: errNoStoredText}
	_, err := p.loadStored(ctx, room, nil, false, passUncutRows, func(ctx context.Context, _ persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		source, err = p.rebuildSourceFrom(ctx, room, updates, cuts)
		return err
	})
	if err != nil {
		return RebuildSource{}, err
	}
	return source, nil
}

func (p *PgVersioned) rebuildSourceFrom(ctx context.Context, room string, updates updateSource, cuts *guardedCuts) (RebuildSource, error) {
	source, err := readRebuildSource(ctx, updates, p.maxPendingItems)
	if err != nil || source.Doc == nil {
		return source, err
	}
	guarded, unreadable := cuts.guarded(ctx)
	if errors.Is(unreadable, context.Canceled) || errors.Is(unreadable, context.DeadlineExceeded) {
		return RebuildSource{}, unreadable
	}
	if err := ctx.Err(); err != nil {
		return RebuildSource{}, err
	}
	refused := make(map[crdt.ClientID]uint64)
	var unknown error
	source.Doc.OnGuardedRefused(func(items []crdt.ID, cause error) {
		lowerRefusedClocks(refused, items)
		unknown = cmp.Or(unknown, unknownElementIn(cause))
	})
	defer source.Doc.OnGuardedRefused(nil)
	if unreadable == nil {
		unreadable = restoreGuardedScratch(source.Doc, guarded)
	}
	if unreadable != nil {
		logTo(p.logger).Warn("dispatch: a rebuild leaves out the guarded part of a document's stored updates", "room", room, "error", LoggedError(unreadable))
	}
	if unknown != nil {
		return RebuildSource{}, newerContent(unknown)
	}
	if err := ctx.Err(); err != nil {
		return RebuildSource{}, err
	}
	if unreadable == nil {
		source.waiting = waitingContentIn(source.Doc, guarded, refused)
	}
	if source.Refused == nil {
		return source, nil
	}
	if err := ctx.Err(); err != nil {
		return RebuildSource{}, err
	}
	_, unread := treeOf(source.Doc)
	if errors.Is(unread, ErrDocNewerContent) {
		return RebuildSource{}, unread
	}
	source.Doc = nil
	return source, nil
}

func readRebuildSource(ctx context.Context, updates updateSource, maxPending int) (RebuildSource, error) {
	source := RebuildSource{Doc: newCappedDocumentCopy(maxPending), Clients: make(crdt.StateVector)}
	place := 0
	err := updates(ctx, func(update []byte) error {
		place++
		if _, to, err := crdt.ParseUpdateMeta(update); err == nil {
			for client, clock := range to {
				source.Clients[client] = max(source.Clients[client], clock)
			}
		}
		if err := decodeStoredState(source.Doc, update); err != nil && source.Refused == nil {
			source.Refused = fmt.Errorf("apply stored update %d: %w", place, err)
		}
		return nil
	})
	if err != nil {
		return RebuildSource{}, err
	}
	if place == 0 {
		return RebuildSource{Refused: errNoStoredText}, nil
	}
	return source, nil
}

type rebuildText struct {
	rebuildReading
	held storedDocument
}

type rebuildReading struct {
	refused error
	clients crdt.StateVector
	waiting rebuildWaiting
}

func (s *Service) readRebuildText(ctx context.Context, tx pgx.Tx, artifactID string, head int64) (rebuildText, error) {
	var text rebuildText
	var source RebuildSource
	err := whileLoading(ctx, func() (err error) {
		source, err = s.persistence.RebuildSource(ctx, artifactID)
		return err
	})
	if err == nil {
		err = whileLoading(ctx, func() (err error) {
			text.held, text.refused, err = storedText(source, maxUpdateItems, func(tree *pmdoc.Node) error {
				_, err := s.textOfTree(ctx, artifactID, tree)
				return err
			})
			return err
		})
	}
	if errors.Is(err, ErrDocNewerContent) {
		return rebuildText{}, rebuildOfNewerContent(err)
	}
	if err != nil {
		return rebuildText{}, fmt.Errorf("%w: read the document's stored updates before rebuild: %v", ErrServiceUnavailable, err)
	}
	text.clients = source.Clients
	text.waiting = readRebuildWaiting(ctx, tx, artifactID, head, source.waiting)
	return text, nil
}

type storedDocument struct {
	tree *pmdoc.Node
	seed []byte
}

func (d storedDocument) seedWith(tree *pmdoc.Node) ([]byte, error) {
	seeded := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(seeded, d.seed, nil); err != nil {
		return nil, fmt.Errorf("read the comments of the stored text: %w", err)
	}
	return encodeDocumentTreeHolding(tree, tree, seeded.GetMap(marksMapName))
}

func storedText(source RebuildSource, maxItems int, write func(tree *pmdoc.Node) error) (held storedDocument, refused, err error) {
	if source.Refused != nil {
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
	switch err := write(tree); {
	case errors.Is(err, ErrServiceUnavailable) || errors.Is(err, doctext.ErrNoAnswer):
		return storedDocument{}, nil, err
	case err != nil:
		return storedDocument{}, err, nil
	}
	seed, err := encodeDocumentTreeHolding(tree, tree, source.Doc.GetMap(marksMapName))
	if err != nil {
		return storedDocument{}, fmt.Errorf("encode the stored text: %w", err), nil
	}
	if items, named := updateItems(seed); named && items > uint64(maxItems) {
		return storedDocument{}, itemCapRefusal(items, maxItems), nil
	}
	return storedDocument{tree: tree, seed: seed}, nil, nil
}
