package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	open       roomPoint
	room       *roomInstance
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
// ApplyOps writes into that document, so a second run of the edit itself loads its own. The copy of
// an open document serves after its room has closed too, if the store took all that the room held at
// the copy.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	edit := &preloadedEdit{artifactID: artifactID}
	return context.WithValue(ctx, preloadedEditKey{}, edit), store.TurnLoad{
		Owner: owner,
		Key:   artifactID,
		Needed: func() bool {
			live := s.noteDocumentOpen(ctx, artifactID)
			return live == nil || s.cursorOf(live) != nil && s.renderingOf(live) != nil
		},
		Load: func(ctx context.Context) error {
			defer s.hooks.parkBeforeLock(s.logger, artifactID)
			if live := s.srv.GetDoc(artifactID); live != nil {
				s.copyOpen(edit, live)
				return nil
			}
			loaded, err := func() (LoadedDocument, error) {
				defer accesslog.EditOf(ctx).Load()()
				return s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
			}()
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
				edit.takeStoredReading()
			}
			return nil
		},
	}
}

func (s *Service) copyOpen(edit *preloadedEdit, live *crdt.Doc) {
	room, rendering := s.instanceOf(live), s.renderingOf(live)
	if room == nil || rendering == nil {
		return
	}
	point := roomPoint{cursor: &room.cursor}
	loaded := LoadedDocument{Stamp: DocumentStamp{Version: room.cursor.heldInDocument()}, Generation: room.cursor.historyGeneration()}
	var laid *layoutRendering
	live.View(func(view *crdt.ApplyView) {
		point.seq, laid = rendering.seq, rendering.rendering
		loaded.Doc = view.Clone(forkOptions(crdt.NewClientID())...)
	})
	if parks(loaded.Doc) {
		return
	}
	edit.loaded, edit.open, edit.room = loaded, point, room
	read, err := s.readMarkedTree(loaded.Doc)
	if err != nil {
		return
	}
	edit.read = read
	if laid.madeUnder(read.schema) {
		edit.rendered = laid.of(read.tree.Node())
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

func (e *preloadedEdit) takeStoredReading() {
	if e.rendered != nil {
		e.rendered.Layout = e.rendered.Layout.WithReading(e.loaded.reading.Of(e.rendered.Markdown))
	}
}

func (e *preloadedEdit) prepared() (markedTree, *pmdoc.RenderedDocument) {
	if e.read.schema != pmdoc.ServedSchema() {
		return markedTree{}, nil
	}
	return e.read, e.rendered
}

const (
	historySizeLimit   = 250 * time.Millisecond
	storedHistoryBytes = `select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`
)

// StoredHistoryBytes answers the size of artifactID's stored history, for the request line of an
// edit. It reads on pool in a transaction of its own, and PostgreSQL ends the read after 250 ms, so
// a slow read holds up no edit for longer. The wait for a connection of pool, and the preparation of
// the statement on a connection that has not run it yet, come before that limit.
func (s *Service) StoredHistoryBytes(ctx context.Context, pool *store.Pool, artifactID string) (int64, error) {
	var bytes int64
	batch := &pgx.Batch{}
	store.QueueBoundedRead(batch, s.historySizeLimit)
	batch.Queue(storedHistoryBytes, artifactID).QueryRow(func(row pgx.Row) error { return row.Scan(&bytes) })
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return 0, fmt.Errorf("read the size of a stored history: %w", err)
	}
	return bytes, nil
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
		edit.open, edit.read, edit.rendered = point, markedTree{}, nil
	}
	*edit = preloadedEdit{}
	return roomPoint{}, pointRead{}, nil
}

func (s *Service) preloaded(ctx context.Context, write *liveWrite) (*preloadedEdit, error) {
	edit := preloadedFor(ctx, write)
	if edit == nil {
		return nil, nil
	}
	if edit.room != nil {
		if !edit.room.storedThrough(edit.open.seq) {
			*edit = preloadedEdit{}
			return nil, nil
		}
		edit.open, edit.room = roomPoint{}, nil
	}
	tx, _ := txFromContext(ctx)
	stand := roomStand{through: edit.loaded.Stamp.Version, generation: edit.loaded.Generation}
	bounds, kept, err := func() (storedBounds, bool, error) {
		defer accesslog.EditOf(ctx).Load()()
		return caughtUp(ctx, tx, write.artifactID, stand, edit.loaded.Doc, min(s.maxPendingItems, maxUpdateItems))
	}()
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
