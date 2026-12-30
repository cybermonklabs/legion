package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	foldFirst  bool
}

type preloadedEditKey struct{}

type citedIssuesKey struct{}

// citedIssues is the issues that a document cited before the edit took the lock.
type citedIssues struct {
	artifactID string
	keys       []string
}

// LoadBeforeLock takes artifactID's edit turn and loads the stored document before the request
// opens its transaction. Conditional edits count toward the shared queue; unconditional edits
// wait without a queue place. A resident room needs no preload. Where the stored history leaves no
// document an edit can own, the locked load folds that history without trying the edit's load again.
// On success the caller owns the turn: it calls the returned release immediately
// after CommitReading succeeds, which has already published the edit and judged its loss, and on
// each path that ends without that commit. Release is idempotent. A load that fails or panics
// releases the turn before its error returns or its panic goes on.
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
	defer s.hooks.parkBeforeLock(s.logger, artifactID)
	if s.srv.GetDoc(artifactID) == nil {
		loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
		if err != nil {
			err = clientEndedLoad(ctx, err)
			if blamesDocument(err) {
				s.log().Warn("dispatch: the load before a document edit's lock failed", "room", artifactID, "error", roomFailureClass(err), roomFailureSQLState(err))
			}
			return nil, nil, editLoadError(err)
		}
		ctx = context.WithValue(ctx, preloadedEditKey{}, &preloadedEdit{artifactID: artifactID, loaded: loaded, foldFirst: loaded.Doc == nil})
	}
	cited, err := refs.CitedIssues(ctx, s.store.Pool, "artifact", artifactID)
	if err != nil {
		return nil, nil, editLoadError(clientEndedLoad(ctx, err))
	}
	ctx = context.WithValue(ctx, citedIssuesKey{}, citedIssues{artifactID: artifactID, keys: cited})
	callerOwns = true
	return ctx, release, nil
}

// mentionReader reads the mentions of a version of the document that tx writes.
func (s *Service) mentionReader(ctx context.Context, tx pgx.Tx, writer model.Actor, artifactID string) *refs.Reader {
	reader := refs.NewReader(ctx, tx, writer, "artifact", artifactID, s.origins)
	if cited, ok := ctx.Value(citedIssuesKey{}).(citedIssues); ok && cited.artifactID == artifactID {
		reader.Exist(cited.keys)
	}
	return reader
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
