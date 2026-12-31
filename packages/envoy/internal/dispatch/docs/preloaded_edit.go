package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	open       roomPoint
	read       markedTree
	rendered   *pmdoc.RenderedDocument
	foldFirst  bool
}

type markedTree struct {
	tree   pmdoc.ValidDocument
	schema pmdoc.Schema
}

type preloadedEditKey struct{}

// LoadBeforeLock is what an edit of artifactID prepares in its turn, before its transaction
// (store.Pool.BeginInTurnLoading), and the context in which the edit's ApplyOps finds it. The edit
// locks owner. It loads and renders the stored document, or copies the one that is open in this
// process, and reads its tree. An open document that cannot be copied yet has nothing to load, and
// the edit copies it under the lock. Where the stored history leaves no document that an edit can
// own, the locked load folds that history without trying the edit's load again.
//
// An opening that runs again keeps what the edit prepared, and ApplyOps takes in what came since.
// ApplyOps writes into that document, so a second run of the edit itself loads its own.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	edit := &preloadedEdit{artifactID: artifactID}
	return context.WithValue(ctx, preloadedEditKey{}, edit), store.TurnLoad{
		Owner: owner,
		Key:   artifactID,
		Needed: func() bool {
			live := s.srv.GetDoc(artifactID)
			return live == nil || s.cursorOf(live) != nil && s.renderingOf(live) != nil
		},
		Load: func(ctx context.Context) error {
			defer s.hooks.parkBeforeLock(s.logger, artifactID)
			if live := s.srv.GetDoc(artifactID); live != nil {
				s.copyOpen(edit, live)
				return nil
			}
			loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
			if err != nil {
				err = clientEndedLoad(ctx, err)
				if blamesDocument(err) {
					s.log().Warn("dispatch: the load before a document edit's lock failed", "room", artifactID, "error", roomFailureClass(err), roomFailureSQLState(err))
				}
				return editLoadError(err)
			}
			edit.loaded, edit.foldFirst = loaded, loaded.Doc == nil
			if !edit.foldFirst {
				s.readPreloaded(edit)
			}
			return nil
		},
	}
}

func (s *Service) copyOpen(edit *preloadedEdit, live *crdt.Doc) {
	cursor, rendering := s.cursorOf(live), s.renderingOf(live)
	if cursor == nil || rendering == nil {
		return
	}
	point := roomPoint{cursor: cursor}
	var copied *crdt.Doc
	live.View(func(view *crdt.ApplyView) {
		point.seq = rendering.seq
		copied = view.Clone(forkOptions(crdt.NewClientID())...)
	})
	if parks(copied) {
		return
	}
	edit.loaded.Doc, edit.open = copied, point
	if read, err := s.readMarkedTree(copied); err == nil {
		edit.read = read
	}
}

func (s *Service) readMarkedTree(doc *crdt.Doc) (markedTree, error) {
	schema := pmdoc.ServedSchema()
	tree, err := s.readForkTree(doc)
	return markedTree{tree: tree, schema: schema}, err
}

func (s *Service) readPreloaded(edit *preloadedEdit) {
	last := edit.rendered
	edit.read, edit.rendered = markedTree{}, nil
	read, err := s.readMarkedTree(edit.loaded.Doc)
	if err != nil {
		return
	}
	edit.read = read
	if last != nil {
		tree := read.tree.Node()
		if edit.rendered = splicedRendering(last, last.RunsTo(tree), tree); edit.rendered != nil {
			return
		}
	}
	if rendered, err := renderedDocumentOf(read.schema, read.tree); err == nil {
		edit.rendered = rendered
	}
}

func (e *preloadedEdit) prepared() (markedTree, *pmdoc.RenderedDocument) {
	if e.read.schema != pmdoc.ServedSchema() {
		return markedTree{}, nil
	}
	return e.read, e.rendered
}

func preloadedFor(ctx context.Context, write *liveWrite) *preloadedEdit {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	if !ok || edit.artifactID != write.artifactID || edit.loaded.Doc == nil {
		return nil
	}
	return edit
}

const openCatchUps = 3

func (s *Service) catchUpOpen(edit *preloadedEdit, live *crdt.Doc) (roomPoint, pointRead, error) {
	if edit.open.cursor == nil || edit.open.cursor != s.cursorOf(live) {
		*edit = preloadedEdit{}
		return roomPoint{}, pointRead{}, nil
	}
	for range openCatchUps {
		point, read, settles, err := s.atPoint(edit.artifactID, live, func(roomPoint, *crdt.ApplyView) {})
		if settles {
			s.scheduleSettle(edit.artifactID)
		}
		if err != nil {
			return roomPoint{}, pointRead{}, err
		}
		if point == edit.open {
			read.mark.noPendingDeletes = true
			return point, read, nil
		}
		later := crdt.EncodeStateAsUpdateV1(live, edit.loaded.Doc.StateVector())
		if crdt.ApplyUpdateV1(edit.loaded.Doc, later, nil) != nil || parks(edit.loaded.Doc) {
			break
		}
		edit.open, edit.read = point, markedTree{}
	}
	*edit = preloadedEdit{}
	return roomPoint{}, pointRead{}, nil
}

func (s *Service) preloaded(ctx context.Context, write *liveWrite) (*preloadedEdit, error) {
	edit := preloadedFor(ctx, write)
	if edit == nil {
		return nil, nil
	}
	if edit.open.cursor != nil {
		*edit = preloadedEdit{}
		return nil, nil
	}
	tx, _ := txFromContext(ctx)
	stand := roomStand{through: edit.loaded.Stamp.Version, generation: edit.loaded.Generation}
	bounds, kept, err := caughtUp(ctx, tx, write.artifactID, stand, edit.loaded.Doc, min(s.maxPendingItems, maxUpdateItems))
	if err != nil {
		return nil, err
	}
	if !kept {
		*edit = preloadedEdit{}
		return nil, nil
	}
	edit.loaded.Stamp, edit.loaded.Generation = DocumentStamp{Version: bounds.high}, bounds.generation
	if bounds.high != stand.through {
		s.readPreloaded(edit)
	}
	return edit, nil
}

func foldsFirst(ctx context.Context, artifactID string) bool {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	return ok && edit.artifactID == artifactID && edit.foldFirst
}

func editLoadError(err error) error {
	if !blamesDocument(err) || errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}
