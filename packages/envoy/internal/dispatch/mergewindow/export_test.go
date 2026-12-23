package mergewindow

import (
	"context"
	"slices"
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

// ResumeAfter records answers, a pass's answers for s, and sent, the questions it sent, for repo's
// next pass by e (resumeAfter), as the pass that sent AskSequence's questions does, for those tests.
func ResumeAfter(e *Evaluator, repo string, s Snapshot, answers Answers, sent []conflicts.Question) {
	_, rotated := e.askSequence(repo, newWindow(s).neededBySubject())
	asked := map[conflicts.Question]bool{}
	for _, q := range sent {
		asked[q] = true
	}
	e.resumeAfter(repo, s.BaseSHA, rotated, answers, asked)
}

// QuestionsOf is every conflict question the verdict of pull request number reads in s
// (window.questions), each once, for those tests.
func QuestionsOf(s Snapshot, number int) []conflicts.Question {
	w := newWindow(s)
	var out []conflicts.Question
	for i, p := range w.prs {
		if p.Number != number {
			continue
		}
		for _, q := range w.questions(i) {
			if c := (conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}); !q.noHead && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}
