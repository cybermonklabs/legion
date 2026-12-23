package mergewindow

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// PassSnapshot is the snapshot the evaluator's pass judges for repo at now (snapshot), for the
// tests of package mergewindow_test.
func (e *Evaluator) PassSnapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	return e.snapshot(ctx, repo, now)
}

// FingerprintOf is fingerprintOf and AdmissionLog admissionLog, for those tests.
var (
	FingerprintOf = fingerprintOf
	AdmissionLog  = admissionLog
)

// StackLendingOf is the lending a pass of s computes (window.stackLending), before completion
// supplies its pass time, for those tests.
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

// AskSequence is the questions a pass of repo by e sends for s, in the order it sends them
// (askSequence), for those tests.
func AskSequence(e *Evaluator, repo string, s Snapshot) []conflicts.Question {
	order, _ := e.askSequence(repo, newWindow(s).neededBySubject())
	return order
}

// ResumeAfter records answers, a pass's answers for s, for repo's next pass by e (resumeAfter), as
// the pass that sent AskSequence's questions does, for those tests.
func ResumeAfter(e *Evaluator, repo string, s Snapshot, answers Answers) {
	_, rotated := e.askSequence(repo, newWindow(s).neededBySubject())
	e.resumeAfter(repo, s.BaseSHA, rotated, answers)
}
