//go:build testhooks

package docs

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrCompactionPausePoint refuses a pause at a point a compaction has no seam for.
	ErrCompactionPausePoint = errors.New("unknown compaction pause point")
	// ErrCompactionPauseArmed refuses a pause armed for a document and point already armed.
	ErrCompactionPauseArmed = errors.New("a compaction pause is already armed for this document and point")
	// ErrCompactionPauseNotArmed refuses a wait for, or a release of, a pause nobody armed.
	ErrCompactionPauseNotArmed = errors.New("no compaction pause is armed for this document and point")
)

// CompactionPausePoint names where a compaction parks for a test, so the test can move the
// document's ownership or append to it between the compaction's read and its write.
type CompactionPausePoint string

// CompactionPauseAfterFold parks a compaction that has read and folded its rows, before its write
// transaction takes the document's lock. The process owns the document by then. A compaction whose
// rows cannot be folded parks there too: it does not take the document, and it writes nothing.
const CompactionPauseAfterFold CompactionPausePoint = "after-fold"

// CompactionPauseLimit is the longest that a compaction stays parked. A process that is stopping
// takes no request that would release it.
const CompactionPauseLimit = time.Minute

type compactionPauseKey struct {
	artifactID string
	point      CompactionPausePoint
}

// ArmCompactionPause makes the next compaction of artifactID in this process park at point until
// ReleaseCompactionPause or CompactionPauseLimit. AwaitCompactionParked says when it has.
func (s *Service) ArmCompactionPause(artifactID string, point CompactionPausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if point != CompactionPauseAfterFold {
		return ErrCompactionPausePoint
	}
	return armPause(h, h.compactionPauses, compactionPauseKey{artifactID: artifactID, point: point}, ErrCompactionPauseArmed)
}

// AwaitCompactionParked waits until a compaction has parked at the pause armed for artifactID and
// point, or ctx ends.
func (s *Service) AwaitCompactionParked(ctx context.Context, artifactID string, point CompactionPausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.compactionPauses, compactionPauseKey{artifactID: artifactID, point: point}, ErrCompactionPauseNotArmed)
}

// ReleaseCompactionPause disarms the pause armed for artifactID and point and lets the compaction
// parked there, if one is, go on. It reports whether a compaction had parked.
func (s *Service) ReleaseCompactionPause(artifactID string, point CompactionPausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.compactionPauses, compactionPauseKey{artifactID: artifactID, point: point}, ErrCompactionPauseNotArmed)
}

func (s *Service) parkCompaction(room string) {
	pause := takePause(s.hooks, s.hooks.compactionPauses, compactionPauseKey{artifactID: room, point: CompactionPauseAfterFold})
	if pause == nil {
		return
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), CompactionPauseLimit)
	defer cancel()
	s.log().Info("dispatch: test hook parked a compaction", "room", room)
	pause.hold(ctx)
	s.log().Info("dispatch: test hook let a compaction go on", "room", room, "limit_reached", ctx.Err() != nil)
}

// ForcedCompaction is how a compaction that a test asked for ended. Outcome is "compacted",
// "dropped" (the document changed, or this process lost it), "elsewhere" (another process owns it),
// "nothing" (fewer than two rows), "busy" or "unfoldable".
type ForcedCompaction struct {
	Outcome string `json:"outcome"`
	Deleted int    `json:"deleted"`
}

var compactOutcomeNames = map[compactOutcome]string{
	compactNothing:    "nothing",
	compactCompacted:  "compacted",
	compactDropped:    "dropped",
	compactBusy:       "busy",
	compactUnfoldable: "unfoldable",
	compactElsewhere:  "elsewhere",
}

// ForceCompaction folds every stored row of artifactID now, whatever its age and whether or not a
// room of it is open. A positive hold releases the document's armed pause once it has passed, or
// once ctx has ended.
func (s *Service) ForceCompaction(ctx context.Context, artifactID string, hold time.Duration) (ForcedCompaction, error) {
	if s.hooks == nil {
		return ForcedCompaction{}, ErrTestHooksOff
	}
	if hold > 0 {
		holding, cancel := s.clock.WithTimeout(ctx, hold)
		defer cancel()
		defer context.AfterFunc(holding, func() {
			_, _ = s.ReleaseCompactionPause(artifactID, CompactionPauseAfterFold)
		})()
	}
	result, err := s.persistence.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
	if err != nil {
		return ForcedCompaction{}, err
	}
	return ForcedCompaction{Outcome: compactOutcomeNames[result.outcome], Deleted: result.deleted}, nil
}
