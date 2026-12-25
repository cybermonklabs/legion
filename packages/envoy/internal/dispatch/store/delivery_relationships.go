package store

import (
	"context"
	"fmt"
)

// FillDeliveryRelationships copies stored deploy attributions to their pull requests in committed
// batches. It runs on the system pool before readers of delivery_pull_requests.deploy_id serve.
func (s *Store) FillDeliveryRelationships(ctx context.Context) (int64, error) {
	var filled int64
	for {
		var written int64
		if err := s.Pool.QueryRow(ctx, `select delivery_fill_deploys(500)`).Scan(&written); err != nil {
			return filled, fmt.Errorf("fill delivery attributions: %w", err)
		}
		filled += written
		if written == 0 {
			return filled, nil
		}
	}
}
