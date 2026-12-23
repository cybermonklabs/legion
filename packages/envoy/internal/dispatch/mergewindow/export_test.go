package mergewindow

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

func (e *Evaluator) PassSnapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	return e.snapshot(ctx, repo, now)
}

// FingerprintOf is fingerprintOf and AdmissionLog admissionLog, for those tests.
var (
	FingerprintOf = fingerprintOf
	AdmissionLog  = admissionLog
)

func StackLendingOf(s Snapshot) []deliveryrank.StackLending {
	return newWindow(s).stackLending()
}

// StoreStackLending is storeStackLending, for those tests.
var StoreStackLending = storeStackLending

// PostSendBy is postSendBy, CreateLands createLands and CreateHeld createHeld, for those tests.
const (
	PostSendBy  = postSendBy
	CreateLands = createLands
	CreateHeld  = createHeld
)
