package mergewindow

import (
	"context"
	"time"
)

// PassSnapshot is the snapshot the evaluator's pass judges for repo at now (snapshot), for the
// tests of package mergewindow_test.
func (e *Evaluator) PassSnapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	return e.snapshot(ctx, repo, now)
}

// CarrySnapshot applies the evaluator's carry, including its worker and account reads, for the
// tests of package mergewindow_test.
func (e *Evaluator) CarrySnapshot(ctx context.Context, repo, token string, s *Snapshot) bool {
	return e.carry(ctx, e.clock().Now().Add(carryTimeout), repo, token, s, &passCost{})
}

// FingerprintOf is fingerprintOf and AdmissionLog admissionLog, for those tests.
var (
	FingerprintOf = fingerprintOf
	AdmissionLog  = admissionLog
)
