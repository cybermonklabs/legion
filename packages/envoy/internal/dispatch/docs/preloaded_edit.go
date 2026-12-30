package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	schema pmdoc.SchemaMark
}

type preloadedEditKey struct{}

// LoadBeforeLock takes artifactID's edit turn, asks other servers to store what their rooms hold,
// and prepares the document before the request opens its transaction: it loads and renders the
// stored document, or copies the open one, and reads its tree. Conditional edits count toward the
// shared queue; unconditional edits wait without a queue place. A document that cannot be prepared
// falls back to the locked load or copy. Where the stored history leaves no document an edit can own,
// the locked load folds that history without trying the edit's load again. On success the caller owns
// the turn: it calls the returned release immediately after CommitReading succeeds, which has already
// published the edit and judged its loss, and on each path that ends without that commit. Release is
// idempotent. A question or load that fails or panics releases the turn before returning.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, conditional bool) (context.Context, func(), error) {
	release, err := s.acquireEditTurn(ctx, artifactID, conditional)
	if err != nil {
		return nil, nil, err
	}
	callerOwns := false
	defer func() {
		if !callerOwns {
			release()
		}
	}()
	if err := s.askBeforeLock(ctx, artifactID); err != nil {
		return nil, nil, s.failedBeforeLock(ctx, "dispatch: the question to the other servers before a document edit's lock failed", artifactID, err)
	}
	defer s.hooks.parkBeforeLock(s.logger, artifactID)
	edit, err := s.preload(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	if edit != nil {
		ctx = context.WithValue(ctx, preloadedEditKey{}, edit)
	}
	callerOwns = true
	return ctx, release, nil
}

func (s *Service) failedBeforeLock(ctx context.Context, message, artifactID string, err error) error {
	err = clientEndedLoad(ctx, err)
	if blamesDocument(err) {
		s.log().Warn(message, "room", artifactID, "error", roomFailureClass(err), roomFailureSQLState(err))
	}
	return editLoadError(err)
}

func (s *Service) preload(ctx context.Context, artifactID string) (*preloadedEdit, error) {
	if live := s.srv.GetDoc(artifactID); live != nil {
		return s.copyOpen(artifactID, live), nil
	}
	loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
	if err != nil {
		return nil, s.failedBeforeLock(ctx, "dispatch: the load before a document edit's lock failed", artifactID, err)
	}
	if loaded.Doc == nil {
		return &preloadedEdit{artifactID: artifactID, foldFirst: true}, nil
	}
	edit := &preloadedEdit{artifactID: artifactID, loaded: loaded}
	s.readPreloaded(edit)
	return edit, nil
}

func (s *Service) copyOpen(artifactID string, live *crdt.Doc) *preloadedEdit {
	cursor, rendering := s.cursorOf(live), s.renderingOf(live)
	if cursor == nil || rendering == nil {
		return nil
	}
	edit := &preloadedEdit{artifactID: artifactID, open: roomPoint{cursor: cursor}}
	live.View(func(view *crdt.ApplyView) {
		edit.open.seq = rendering.seq
		edit.loaded.Doc = view.Clone(forkOptions(crdt.NewClientID())...)
	})
	if parks(edit.loaded.Doc) {
		return nil
	}
	if read, err := s.readMarkedTree(edit.loaded.Doc); err == nil {
		edit.read = read
	}
	return edit
}

func (s *Service) readMarkedTree(doc *crdt.Doc) (markedTree, error) {
	schema := pmdoc.MarkSchema()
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
		spliced, ok := splicedRendering(func() (*pmdoc.RenderedDocument, error) { return last, nil }, read.tree.Node())
		if ok {
			edit.rendered = &pmdoc.RenderedDocument{
				Tree: spliced.tree, Markdown: spliced.markdown, Offsets: spliced.offsets, Layout: spliced.layout, Schema: read.schema,
			}
			return
		}
	}
	if rendered, err := renderedDocumentOf(read.tree, read.schema); err == nil {
		edit.rendered = rendered
	}
}

func (e *preloadedEdit) prepared() (markedTree, *pmdoc.RenderedDocument) {
	if !e.read.schema.Served() {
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
