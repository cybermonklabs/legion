//go:build testhooks

package docs

import (
	"context"
	"time"
)

// AfterSettleLockForTest sets the hook every settlement runs once it holds its document's owner
// lock - its issue's, for an issue's document - and before it reads the room. Tests in package
// api hold a settlement there to race an issue's close against it. It is set before the service
// settles anything, since a settlement reads it unlocked.
func (s *Service) AfterSettleLockForTest(hook func(room string)) {
	s.settleSeams.afterSettleLock = hook
}

// BeforeSettleStartForTest sets the hook every settlement runs as it starts, before it compares
// the room's generation and before it takes any lock (beforeSettleStart). It is set before the
// service settles anything, since a settlement reads it unlocked.
func (s *Service) BeforeSettleStartForTest(hook func(room string)) {
	s.settleSeams.beforeSettleStart = hook
}

// ResumeOwedSettlementsForTest runs one pass of the settlement resumption
// (resumeOwedSettlements): it arms the settlement of at most settlementResumeBatch documents whose
// pending-settlement row is at least age old, those no pass has tried first, as
// RunSettlementResumption's pass does once a minute under its lease. Tests in package api run it
// with age 0 to settle a document that nothing else settles, whether or not its issue is closed.
func (s *Service) ResumeOwedSettlementsForTest(ctx context.Context, age time.Duration) error {
	return s.resumeOwedSettlements(ctx, age)
}

// OnReadPointDrainForTest sets the hook drainReadPoint runs once a read of the room at an exact
// commit position (atPoint, a settlement's stamp read) has returned and before its drain under
// deliver. nil clears it.
func (s *Service) OnReadPointDrainForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.beforeReadPointDrain.Store(nil)
		return
	}
	s.commitHooks.beforeReadPointDrain.Store(&hook)
}

// NoteReusedForTest is the service-wide count of commits whose note took its write's published
// rendering (renderPathCounts.noteReused).
func (s *Service) NoteReusedForTest() int64 {
	return int64(s.renderPaths.noteReused.Load())
}

// ResidentReadJoinsForTest counts resident reads that waited for a build of their generation.
func (s *Service) ResidentReadJoinsForTest() int64 {
	return int64(s.renderPaths.residentReadJoins.Load())
}

// OnResidentBuildForTest sets the hook residentRead runs on the build's leader after it has taken
// its snapshot inside the live-document read and before it installs its entry. nil clears it.
func (s *Service) OnResidentBuildForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.beforeResidentBuildPublish.Store(nil)
		return
	}
	s.commitHooks.beforeResidentBuildPublish.Store(&hook)
}
