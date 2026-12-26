package store

import "context"

// FillCommentScopeFacts completes the source-maintained facts for comments predating their triggers.
func (s *Store) FillCommentScopeFacts(ctx context.Context) (int64, error) {
	return s.fillCommentFacts(ctx, "comment_scope_facts_fill_batch", 500, "comment_scope_facts")
}
