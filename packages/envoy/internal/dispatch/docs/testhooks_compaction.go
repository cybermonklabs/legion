//go:build testhooks

package docs

import (
	"context"
	"fmt"
)

// CompactDocument forces a fold and reports whether exactly one stored update remains.
func (s *Service) CompactDocument(ctx context.Context, artifactID string) (bool, error) {
	if s.hooks == nil {
		return false, ErrTestHooksOff
	}
	if _, err := s.persistence.Compact(ctx, artifactID, 1); err != nil {
		return false, err
	}
	var one bool
	if err := s.store.Pool.QueryRow(ctx, `
		select count(*) = 1 from (select 1 from doc_updates where artifact_id = $1 limit 2) as remaining
	`, artifactID).Scan(&one); err != nil {
		return false, fmt.Errorf("verify compacted document updates: %w", err)
	}
	return one, nil
}
