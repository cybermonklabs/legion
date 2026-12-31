package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// expectedText is the text that an edit is expected to store, with its search vector. An empty vector
// is none.
type expectedText struct{ artifactID, markdown, vector string }

type expectedTextKey struct{}

// vectorBeforeLockFrom is the size, in positions of the document and in bytes of its text, from
// which an edit asks for its search vector before the lock. PostgreSQL takes about 14 ms to make the
// vector of a text of this size, and over 200 ms for one of 1 MiB.
const vectorBeforeLockFrom = 64 << 10

// VectorBeforeLock is ctx and load, with the search vector of the text that the edit is expected to
// store made after load, so that a large document's new version does not make it under the owner's
// lock. ctx and load are LoadBeforeLock's.
//
// The edit is applied here once more than its text needs, and only the vector is kept. Under the lock
// the edit is applied and judged as without this call, and its version takes the vector only where it
// stores the very text that the vector was made of. So a write that lands in between costs the edit a
// second vector, and nothing else. An edit that fails here fails under the lock too, which is where
// its caller gets the refusal.
func (s *Service) VectorBeforeLock(ctx context.Context, load store.TurnLoad, ops []model.EditOp, precondition *model.EditPrecondition) (context.Context, store.TurnLoad) {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	if !ok || len(ops) == 0 {
		return ctx, load
	}
	expected, prepare := &expectedText{artifactID: edit.artifactID}, load.Load
	load.Load = func(ctx context.Context) error {
		if err := prepare(ctx); err != nil {
			return err
		}
		s.expectText(ctx, edit, expected, ops, precondition)
		return nil
	}
	return context.WithValue(ctx, expectedTextKey{}, expected), load
}

func (s *Service) expectText(ctx context.Context, edit *preloadedEdit, expected *expectedText, ops []model.EditOp, precondition *model.EditPrecondition) {
	markdown, err := s.textBeforeLock(edit, ops, precondition)
	if err != nil || len(markdown) < vectorBeforeLockFrom {
		return
	}
	var vector string
	if err := s.store.Pool.QueryRow(ctx, `select search_vector('', search_document_text($1))::text`, markdown).Scan(&vector); err != nil {
		if !store.ClientLeft(ctx, err) {
			s.log().Warn("dispatch: a document edit makes its search vector under the lock, because the one before the lock failed", "room", edit.artifactID, "error", err)
		}
		return
	}
	expected.markdown, expected.vector = markdown, vector
}

func (s *Service) textBeforeLock(edit *preloadedEdit, ops []model.EditOp, precondition *model.EditPrecondition) (markdown string, err error) {
	var panicked bool
	defer recoverMutation(s.logger, edit.artifactID, &err, &panicked)
	read, rendered := edit.prepared()
	tree := read.tree.Node()
	if tree == nil || pmdoc.Size(tree) < vectorBeforeLockFrom {
		return "", nil
	}
	start := newBatchTree(tree)
	var batch editBatch
	if precondition.ChecksContent() {
		var before string
		if before, err = checkEditPrecondition(tree, *precondition); err != nil {
			return "", err
		}
		batch, _, err = applyGuardedBatch(start, ops, *precondition, before, notInTransaction)
	} else {
		batch, err = applyBatch(start, ops, nil, "", notInTransaction)
	}
	if err != nil {
		return "", err
	}
	if batch, err = settleBatchTree(batch); err != nil {
		return "", err
	}
	if rendered != nil {
		if after := splicedRendering(rendered, rendered.RunsTo(batch.tree), batch.tree); after != nil {
			return after.Markdown, nil
		}
	}
	return renderTree(batch.tree)
}

// takeSearchVector is the vector that ctx's edit of artifactID made of markdown before the lock, or
// nil. The context keeps neither text nor vector after it, because an idle database connection keeps
// the context of its last query until the next one.
func takeSearchVector(ctx context.Context, artifactID, markdown string) *string {
	expected, ok := ctx.Value(expectedTextKey{}).(*expectedText)
	if !ok || expected.artifactID != artifactID || expected.vector == "" {
		return nil
	}
	made := *expected
	expected.markdown, expected.vector = "", ""
	if made.markdown != markdown {
		return nil
	}
	return &made.vector
}
