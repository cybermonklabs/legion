package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
	start := newBatchTree(tree).answeredBy(s.codec)
	if err := askEditor(ctx, start, agentChanges(ops)); err != nil {
		return "", "", "", err
	}
	batch, _, err := applyGuardedBatch(start, ops, base, nil, s.stillWorkingIn(ctx))
	if err != nil {
		return "", "", "", err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return "", "", "", err
	}
	before, after, err = previewed(ctx, batch.editor, tree, batch.tree)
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
	decided, err := acceptedSuggestion(ctx, validatedBatchTree(valid).answeredBy(s.codec), match, "", pmdoc.LineFeeds(replacement))
	if err != nil {
		return "", "", "", err
	}
	token, err = validToken(valid)
	if err != nil {
		return "", "", "", err
	}
	before, after, err = previewed(ctx, decided.editor, tree, decided.tree)
	return before, after, token, err
}

func previewed(ctx context.Context, edit *editorEdit, was, now *pmdoc.Node) (before, after string, err error) {
	if edit != nil {
		written, err := edit.rendered(ctx)
		if err != nil {
			return "", "", err
		}
		return edit.before.Markdown, written.Markdown, nil
	}
	if before, err = renderTree(was); err != nil {
		return "", "", err
	}
	after, err = renderTree(now)
	return before, after, err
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
