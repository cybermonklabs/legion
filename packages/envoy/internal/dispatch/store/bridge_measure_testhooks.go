//go:build testhooks

package store

import "context"

// AttachMeaningVectorPartitionForMeasure runs the step that attaches the partition of a project whose vectors moved into it.
func (s *Store) AttachMeaningVectorPartitionForMeasure(ctx context.Context, key string) error {
	_, err := s.attachMeaningVectorPartition(WithBackgroundPass(ctx), key, meaningVectorMoveBatch)
	return err
}
