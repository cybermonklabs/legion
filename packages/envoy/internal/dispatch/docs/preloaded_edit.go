package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	foldFirst  bool
}

type preloadedEditKey struct{}

// LoadBeforeLock is the load that an edit of artifactID makes in its turn, before its transaction
// (store.Pool.BeginInTurnLoading), and the context in which the edit's ApplyOps finds the loaded
// document. The edit locks owner. A document that is open in this process has nothing to load. Where
// the stored history leaves no document that an edit can own, the locked load folds that history
// without trying the edit's load again.
//
// An opening that runs again keeps the loaded document, and ApplyOps applies the rows that came
// since. ApplyOps writes into that document, so a second run of the edit itself loads its own.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	edit := &preloadedEdit{artifactID: artifactID}
	return context.WithValue(ctx, preloadedEditKey{}, edit), store.TurnLoad{
		Owner: owner,
		Key:   artifactID,
		Needed: func() bool {
			return s.noteDocumentOpen(ctx, artifactID) == nil
		},
		Load: func(ctx context.Context) error {
			defer s.hooks.parkBeforeLock(s.logger, artifactID)
			if s.srv.GetDoc(artifactID) != nil {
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
			return nil
		},
	}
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

func (s *Service) preloaded(ctx context.Context, write *liveWrite) (*LoadedDocument, error) {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	if !ok || edit.artifactID != write.artifactID || edit.loaded.Doc == nil {
		return nil, nil
	}
	tx, _ := txFromContext(ctx)
	stand := roomStand{through: edit.loaded.Stamp.Version, generation: edit.loaded.Generation}
	bounds, kept, err := caughtUp(ctx, tx, write.artifactID, stand, edit.loaded.Doc, min(s.maxPendingItems, maxUpdateItems))
	if err != nil {
		return nil, err
	}
	if !kept {
		edit.loaded = LoadedDocument{}
		return nil, nil
	}
	edit.loaded.Stamp, edit.loaded.Generation = DocumentStamp{Version: bounds.high}, bounds.generation
	return &edit.loaded, nil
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
