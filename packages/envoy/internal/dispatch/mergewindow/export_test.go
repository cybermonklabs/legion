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

// AskSequence is the questions a pass of repo by e sends for s, in the order it sends them
// (askSequence), known being the answers the pass already holds at s.BaseSHA, for those tests.
func AskSequence(e *Evaluator, repo string, s Snapshot, known Answers) []conflicts.Question {
	return PrepareAsk(s).Sequence(e, repo, known)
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
	PrepareAsk(s).Served(e, repo, answers, sent, planned)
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

func SeedConflictAnswers(e *Evaluator, repo, base string, answers Answers) {
	e.memo(repo, base).answers = answers
}

// PeerReadDeferred is, by pull request number, whether the window would keep the run already
// posted at its head while only a peer's facts are unread (judgement.peerReadOnly), for those
// tests.
func PeerReadDeferred(s Snapshot, a Answers) map[int]bool {
	deferred := map[int]bool{}
	for _, h := range Evaluate(s, a).Heads {
		for _, v := range h.PullRequests {
			deferred[v.Number] = v.peerReadOnly
		}
	}
	return deferred
}

// PeerReadKept is, by head, whether the window keeps the run already posted at that head while
// only a peer's facts are unread (keepPeerReadPublications), with the read bound of every deferred
// verdict still open, as a pass that has just set it holds it (boundPeerReads), for those tests.
func PeerReadKept(s Snapshot, a Answers, now time.Time) map[string]bool {
	e := Evaluate(s, a)
	for i := range e.Heads {
		for j := range e.Heads[i].PullRequests {
			if v := &e.Heads[i].PullRequests[j]; v.peerReadOnly {
				v.PeerReadUntil = now.Add(GitHubReadBound)
			}
		}
	}
	keepPeerReadPublications(s, e, now)
	kept := map[string]bool{}
	for _, h := range e.Heads {
		kept[h.Head] = h.keepForPeerRead
	}
	return kept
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
