package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
}

type preloadedEditKey struct{}

// LoadBeforeLock takes artifactID's edit turn and loads the stored document before the request
// opens its transaction. Conditional edits count toward the shared queue; unconditional edits
// wait without a queue place. The caller releases the turn once its edit commits, before
// post-commit checks or a response write. A resident room that takes the rows stored after its own
// needs no preload. A failed load releases the turn and returns the error; a nil document falls
// back to the locked load.
//
// It waits for the close of a room that failed, because an operation inside a transaction is
// refused until that close has ended: the close takes the lock that the transaction holds.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, conditional bool) (context.Context, func(), error) {
	release, err := s.acquireEditTurn(ctx, artifactID, conditional)
	if err != nil {
		return nil, nil, err
	}
	defer s.hooks.parkLiveWrite(s.logger, artifactID, PauseBeforeLock)
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		release()
		return nil, nil, err
	}
	if s.openRoomReady(ctx, artifactID) {
		return ctx, release, nil
	}
	loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
	if err != nil {
		release()
		return nil, nil, editLoadError(err)
	}
	if loaded.Doc == nil {
		return ctx, release, nil
	}
	return context.WithValue(ctx, preloadedEditKey{}, &preloadedEdit{artifactID: artifactID, loaded: loaded}), release, nil
}

func (s *Service) openRoomReady(ctx context.Context, room string) bool {
	live := s.srv.GetDoc(room)
	if live == nil {
		return false
	}
	rooms, err := s.store.Pool.Rooms()
	ready := false
	if err == nil {
		ready, err = s.readyOpenRoom(ctx, rooms, room, live)
	}
	if err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: load a document again for an edit, because its open room did not reach the stored head", "room", room, "error", err)
	}
	return ready
}

func carriesLoadedDocument(ctx context.Context, artifactID string) bool {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	return ok && edit.artifactID == artifactID && edit.loaded.Doc != nil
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
		return nil, editLoadError(err)
	}
	if !kept {
		edit.loaded = LoadedDocument{}
		return nil, nil
	}
	edit.loaded.Stamp, edit.loaded.Generation = DocumentStamp{Version: bounds.high}, bounds.generation
	return &edit.loaded, nil
}

func editLoadError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}
