//go:build testhooks

package store

import (
	"context"
	"fmt"
)

// DrainItemClaimMarks settles up to limit committed items, one transaction per item, and reports how many it settled.
// writer restricts the selected items to marks made by that transaction; empty selects all writers.
func (s *Store) DrainItemClaimMarks(ctx context.Context, writer string, limit int) (int, error) {
	if limit < 1 || limit > ItemClaimMarksBatch {
		return 0, fmt.Errorf("settle pull request item marks: batch size must be between 1 and %d", ItemClaimMarksBatch)
	}
	installed, err := s.ItemClaimMarksInstalled(ctx)
	if err != nil || !installed {
		return 0, err
	}
	items, err := s.markedPullRequests(ctx, writer, 0, limit)
	if err != nil {
		return 0, err
	}
	return s.settleItemClaims(ctx, items)
}
