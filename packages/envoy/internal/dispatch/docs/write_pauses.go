//go:build testhooks

package docs

import (
	"context"
	"errors"
)

var (
	// ErrWritePausePoint refuses a pause at a point a write of caller content has no seam for.
	ErrWritePausePoint = errors.New("unknown write pause point")
	// ErrWritePauseArmed refuses a pause armed for a document and point already armed.
	ErrWritePauseArmed = errors.New("a write pause is already armed for this document and point")
	// ErrWritePauseNotArmed refuses a wait for, or a release of, a pause nobody armed.
	ErrWritePauseNotArmed = errors.New("no write pause is armed for this document and point")
)

// WritePausePoint names where a write of content its caller sent (an upload, an edit batch, a
// rebuild from markdown, a decision block's reword) parks for a test, so the test can commit a
// delete and a restore between the write's read of its request and its storing transaction.
type WritePausePoint string

// WritePauseAfterRead parks the write once its request is read and before its transaction takes
// its first lock: the write still names the count of deletes it was made at, and the transaction
// that then stores it must read the document's count afresh under its lock.
const WritePauseAfterRead WritePausePoint = "after-read"

type writePauseKey struct {
	artifactID string
	point      WritePausePoint
}

// ArmWritePause makes the next write of caller content to artifactID to reach point park there
// until ReleaseWritePause. AwaitWriteParked says when it has.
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

// AwaitWriteParked waits until a write has parked at the pause armed for artifactID and point, or
// ctx ends.
func (s *Service) AwaitWriteParked(ctx context.Context, artifactID string, point WritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.writePauses, writePauseKey{artifactID: artifactID, point: point}, ErrWritePauseNotArmed)
}

// ReleaseWritePause disarms the pause armed for artifactID and point and lets the write parked
// there, if one is, go on. It reports whether a write had parked.
func (s *Service) ReleaseWritePause(artifactID string, point WritePausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.writePauses, writePauseKey{artifactID: artifactID, point: point}, ErrWritePauseNotArmed)
}

// PauseWrite parks a write of caller content to artifactID at point when a pause is armed there
// and no write has taken it yet, until the test releases it or ctx, the write's request context,
// ends. Its caller holds no lock while it waits. Without the test hooks it returns at once.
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
