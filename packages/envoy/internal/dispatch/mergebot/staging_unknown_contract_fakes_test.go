package mergebot

import (
	"context"
	"errors"
	"github.com/google/uuid"
)

func (s *finalReviewStore) EndUnknownStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *finalReviewStore) StagingHold(context.Context, string, []Member) (StagingHold, error) {
	return StagingHold{}, errors.ErrUnsupported
}

func (s *finalReviewStore) StagingUnitHold(context.Context, string, []Member) (StagingHold, error) {
	return StagingHold{}, errors.ErrUnsupported
}

func (s *finalReviewStore) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) LastAuthoritativeStaging(context.Context, string) (Staging, bool, error) {
	return Staging{}, false, errors.ErrUnsupported
}

func (s *finalReviewStore) EndStalledStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) ConsumeStagingHalf(context.Context, string, uuid.UUID, []int) (bool, error) {
	return false, errors.ErrUnsupported
}
