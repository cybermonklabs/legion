package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoredHead names one stored state of a document. Each edit moves it, one in the open document too, which no version holds yet.
type StoredHead historyHead

// StoredHeadOn reads the head of a document on q, so a caller can tell whether a preview still shows the document as it is.
func StoredHeadOn(ctx context.Context, q store.Queryer, artifactID string) (StoredHead, error) {
	head, _, err := currentHistoryHead(ctx, q, artifactID)
	return StoredHead(head), err
}

// PreviewEdit runs the same structural operations and guard checks as ApplyOps
// on a read-only tree. It returns the canonical before and proposed renderings.
func (s *Service) PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
	return previewUnderOneSchema(ctx, func() (string, string, string, error) {
		return s.previewEdit(ctx, artifactID, ops, base)
	})
}

func (s *Service) previewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "ops", Reason: "the document has no live content"}
	}
	token, err = checkedToken(tree, base)
	if err != nil {
		return "", "", "", err
	}
	batch, _, err := applyGuardedBatch(newBatchTree(tree), ops, base, nil, s.stillWorkingIn(ctx))
	if err != nil {
		return "", "", "", err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return "", "", "", err
	}
	before, err = renderTree(tree)
	if err != nil {
		return "", "", "", err
	}
	after, err = renderTree(batch.tree)
	return before, after, token, err
}

// PreviewSuggestion resolves the quote and uses Accept's splice on a read-only
// tree. The mark and replacement are not written. It refuses a quote around
// something that no quote shows, as the accept does.
func (s *Service) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	return previewUnderOneSchema(ctx, func() (string, string, string, error) {
		return s.previewSuggestion(ctx, artifactID, quote, replacement, occurrence)
	})
}

func (s *Service) previewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "quote", Reason: "the document has no live content"}
	}
	valid, err := pmdoc.ValidateDocument(tree, "the preview of a suggestion")
	if err != nil {
		return "", "", "", err
	}
	match, err := pmdoc.FindQuote(tree, quote, occurrence)
	if err != nil {
		return "", "", "", err
	}
	if pmdoc.NewPlaceFinder(valid.QuoteFinder(), nil).HoldsUnread(match) {
		return "", "", "", &ErrInvalidOp{Field: "quote", Reason: refusedUnshown + "; quote text without it"}
	}
	next, err := acceptedSuggestionTree(valid, match, "", pmdoc.LineFeeds(replacement))
	if err != nil {
		return "", "", "", err
	}
	token, err = validToken(valid)
	if err != nil {
		return "", "", "", err
	}
	before, err = renderTree(tree)
	if err != nil {
		return "", "", "", err
	}
	after, err = renderTree(next)
	return before, after, token, err
}

type preview struct{ before, after, token string }

func previewUnderOneSchema(ctx context.Context, render func() (string, string, string, error)) (before, after, token string, err error) {
	shown, err := underOneSchema(ctx, func(context.Context, pmdoc.Schema) (preview, error) {
		var shown preview
		var err error
		shown.before, shown.after, shown.token, err = render()
		return shown, err
	})
	return shown.before, shown.after, shown.token, err
}
