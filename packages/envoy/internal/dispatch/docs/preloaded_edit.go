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

// LoadBeforeLock takes artifactID's edit turn, asks other servers to store what their rooms hold,
// and loads the stored document before the request opens its transaction. Conditional edits count
// toward the shared queue; unconditional edits wait without a queue place. A resident room needs
// no preload, and a nil document falls back to the locked load. On success the caller owns the
// turn: it calls the returned release immediately after CommitReading succeeds, which has already
// published the edit and judged its loss, and on each path that ends without that commit. Release
// is idempotent. A question or load that fails or panics releases the turn before returning.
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
	ctx, err = s.askBeforeLock(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	defer s.hooks.parkLiveWrite(s.logger, artifactID, PauseBeforeLock)
	if s.srv.GetDoc(artifactID) == nil {
		loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
		if err != nil {
			return nil, nil, editLoadError(err)
		}
		if loaded.Doc != nil {
			ctx = context.WithValue(ctx, preloadedEditKey{}, &preloadedEdit{artifactID: artifactID, loaded: loaded})
		}
	}
	callerOwns = true
	return ctx, release, nil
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
