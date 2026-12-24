package docs

import (
	"context"
	"errors"
)

var (
	ErrWritePausePoint    = errors.New("unknown write pause point")
	ErrWritePauseArmed    = errors.New("a write pause is already armed for this document and point")
	ErrWritePauseNotArmed = errors.New("no write pause is armed for this document and point")
)

type WritePausePoint string

const WritePauseAfterRead WritePausePoint = "after-read"

type writePauseKey struct {
	artifactID string
	point      WritePausePoint
}

func (s *Service) ArmWritePause(artifactID string, point WritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if point != WritePauseAfterRead {
		return ErrWritePausePoint
	}
	return armPause(h, h.writePauses, writePauseKey{artifactID: artifactID, point: point}, ErrWritePauseArmed)
}

func (s *Service) AwaitWriteParked(ctx context.Context, artifactID string, point WritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.writePauses, writePauseKey{artifactID: artifactID, point: point}, ErrWritePauseNotArmed)
}

func (s *Service) ReleaseWritePause(artifactID string, point WritePausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.writePauses, writePauseKey{artifactID: artifactID, point: point}, ErrWritePauseNotArmed)
}

func (s *Service) PauseWrite(ctx context.Context, artifactID string, point WritePausePoint) {
	h := s.hooks
	if h == nil {
		return
	}
	pause := takePause(h, h.writePauses, writePauseKey{artifactID: artifactID, point: point})
	if pause == nil {
		return
	}
	s.log().Info("dispatch: test hook parked a write of caller content", "room", artifactID, "point", string(point))
	pause.hold(ctx)
	s.log().Info("dispatch: test hook let a write of caller content go on", "room", artifactID, "point", string(point),
		"request_ended", ctx.Err() != nil)
}
