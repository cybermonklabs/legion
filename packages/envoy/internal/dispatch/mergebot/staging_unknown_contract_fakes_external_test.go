package mergebot_test

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (s *failGroupOnce) EndUnknownStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failGroupOnce) StagingHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) EndUnknownStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) StagingHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s failGroupRecords) EndUnknownStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s failGroupRecords) StagingHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s *failCauseOnce) EndUnknownStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failCauseOnce) StagingHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}

func (s *failGroupOnce) StagingUnitHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) StagingUnitHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s failGroupRecords) StagingUnitHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}
func (s *failCauseOnce) StagingUnitHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, errors.ErrUnsupported
}

func (s *failGroupOnce) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s failGroupRecords) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failCauseOnce) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) LastAuthoritativeStaging(context.Context, string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) LastAuthoritativeStaging(context.Context, string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}
func (s failGroupRecords) LastAuthoritativeStaging(context.Context, string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}
func (s *failCauseOnce) LastAuthoritativeStaging(context.Context, string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}

func (s *failGroupOnce) EndStalledStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) EndStalledStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s failGroupRecords) EndStalledStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failCauseOnce) EndStalledStaging(context.Context, string, uuid.UUID, int, int64, string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) ConsumeStagingHalf(context.Context, string, uuid.UUID, []int) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) ConsumeStagingHalf(context.Context, string, uuid.UUID, []int) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s failGroupRecords) ConsumeStagingHalf(context.Context, string, uuid.UUID, []int) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failCauseOnce) ConsumeStagingHalf(context.Context, string, uuid.UUID, []int) (bool, error) {
	return false, errors.ErrUnsupported
}
