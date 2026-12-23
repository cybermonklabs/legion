package mergewindow

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

func (e *Evaluator) PassSnapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	return e.snapshot(ctx, repo, now)
}

var (
	FingerprintOf = fingerprintOf
	AdmissionLog  = admissionLog
)

func StackLendingOf(s Snapshot) []deliveryrank.StackLending {
	return newWindow(s).stackLending()
}

var StoreStackLending = storeStackLending

const (
	PostSendBy  = postSendBy
	CreateLands = createLands
	CreateHeld  = createHeld
)
