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
// (askSequence), known being the answers the pass already holds at s.BaseSHA, for those tests.
func AskSequence(e *Evaluator, repo string, s Snapshot, known Answers) []conflicts.Question {
	return e.askSequence(repo, newWindow(s).subjectSets(), func(q conflicts.Question) bool {
		_, ok := known[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	})
}

// FirstTier is the numbers of the subjects of s in a pass's first tier (askSequence), in the order
// the window may admit them, for those tests.
func FirstTier(s Snapshot) []int {
	var out []int
	for _, g := range newWindow(s).subjectSets() {
		if g.first {
			out = append(out, g.number)
		}
	}
	return out
}

// Served records a pass of repo by e for s, with answers, every answer it holds at s.BaseSHA; sent,
// the questions it sent in the order it sent them; and planned, the length of the order it had
// (served), as the pass that sent AskSequence's questions does, for those tests. A pass that sent
// fewer than it planned is one its send-stop cut, as the deadline cuts a pass (ask).
func Served(e *Evaluator, repo string, s Snapshot, answers Answers, sent []conflicts.Question, planned int) {
	e.served(repo, s.BaseSHA, newWindow(s).subjectSets(), answers, sent, len(sent) < planned)
}

// Ask is a pass of e asking the conflict worker (ask) every question s needs, with token and the
// deadline by, under a pass context made from parent as judge makes it (errPassDeadline), and
// answers the answers it got, for those tests.
func Ask(parent context.Context, e *Evaluator, s Snapshot, token string, by time.Time) Answers {
	ctx, cancel := e.clock().WithDeadlineCause(parent, by, errPassDeadline)
	defer cancel()
	answers, _ := e.ask(ctx, s.Repo, token, by, newWindow(s), &passCost{})
	return answers
}

// Budget is repo's pass budget at e and whether a pace has set it (askState), for those tests.
func Budget(e *Evaluator, repo string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.asks[repo]
	if st == nil {
		return 0, false
	}
	return st.budget, st.paced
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
