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

// EvaluateJudged is Evaluate without render's publication of a base-settled run as a conflict
// with the default branch (window.judgedOnly): the verdicts and admissions the window judged, for
// the tests that compare them with what it publishes.
func EvaluateJudged(s Snapshot, a Answers) Evaluation {
	w := newWindow(s)
	w.judgedOnly = true
	return w.evaluate(a)
}

// JournalVerdicts is the verdict the decision journal records for each pull request of e
// (decisionsOf), by pull request number, for those tests.
func JournalVerdicts(s Snapshot, e Evaluation) map[int]string {
	verdicts := map[int]string{}
	for _, d := range decisionsOf(s, e) {
		verdicts[d.number] = d.verdict
	}
	return verdicts
}

var StoreStackLending = storeStackLending

const (
	PostSendBy  = postSendBy
	CreateLands = createLands
	CreateHeld  = createHeld
)

type PreparedAsk struct {
	base string
	sets []subjectQuestions
}

func PrepareAsk(s Snapshot) PreparedAsk {
	return PreparedAsk{base: s.BaseSHA, sets: newWindow(s).subjectSets()}
}

func (p PreparedAsk) Sequence(e *Evaluator, repo string, known Answers) []conflicts.Question {
	return e.askSequence(repo, p.sets, func(q conflicts.Question) bool {
		_, ok := known[ConflictKey{Base: p.base, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	})
}

func (p PreparedAsk) Served(e *Evaluator, repo string, answers Answers, sent []conflicts.Question, planned int) {
	e.served(repo, p.base, p.sets, answers, sent, len(sent) < planned)
}

func AskSequence(e *Evaluator, repo string, s Snapshot, known Answers) []conflicts.Question {
	return PrepareAsk(s).Sequence(e, repo, known)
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
	PrepareAsk(s).Served(e, repo, answers, sent, planned)
}

func Ask(parent context.Context, e *Evaluator, s Snapshot, token string, by time.Time) Answers {
	ctx, cancel := e.clock().WithDeadlineCause(parent, by, errPassDeadline)
	defer cancel()
	answers, _ := e.ask(ctx, s.Repo, token, by, newWindow(s), &passCost{})
	return answers
}

func SeedConflictAnswers(e *Evaluator, repo, base string, answers Answers) {
	e.memo(repo, base).answers = answers
}

// PeerReadDeferred is, by pull request number, whether the window keeps the run already posted at
// its head while only a peer's facts are unread (judgement.peerReadOnly), for those tests.
func PeerReadDeferred(s Snapshot, a Answers) map[int]bool {
	deferred := map[int]bool{}
	for _, h := range Evaluate(s, a).Heads {
		for _, v := range h.PullRequests {
			deferred[v.Number] = v.peerReadOnly
		}
	}
	return deferred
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
