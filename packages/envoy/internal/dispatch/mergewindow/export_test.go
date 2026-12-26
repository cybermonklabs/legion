package mergewindow

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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

func AskSequence(e *Evaluator, repo string, s Snapshot, known Answers) []conflicts.Question {
	return e.askSequence(repo, newWindow(s).subjectSets(), func(q conflicts.Question) bool {
		_, ok := known[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	})
}

func FirstTier(s Snapshot) []int {
	var out []int
	for _, g := range newWindow(s).subjectSets() {
		if g.first {
			out = append(out, g.number)
		}
	}
	return out
}

func Served(e *Evaluator, repo string, s Snapshot, answers Answers, sent []conflicts.Question, planned int) {
	e.served(repo, s.BaseSHA, newWindow(s).subjectSets(), answers, sent, len(sent) < planned)
}

func Ask(parent context.Context, e *Evaluator, s Snapshot, token string, by time.Time) Answers {
	ctx, cancel := e.clock().WithDeadlineCause(parent, by, errPassDeadline)
	defer cancel()
	answers, _ := e.ask(ctx, s.Repo, token, by, newWindow(s), &passCost{})
	return answers
}

func Budget(e *Evaluator, repo string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.asks[repo]
	if st == nil {
		return 0, false
	}
	return st.budget, st.paced
}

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
