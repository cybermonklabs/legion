package mergewindow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (e *Evaluator) PassSnapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	return e.snapshot(ctx, repo, now)
}

func (e *Evaluator) Pass(ctx context.Context) time.Time {
	return e.PassUnder(ctx, e.Pool, 2*time.Second)
}

var (
	FingerprintOf = fingerprintOf
	AdmissionLog  = admissionLog
)

// BotTakesOf is the merge bot's answers a pass asks of e.Bot for s (botTakes), by number.
func (e *Evaluator) BotTakesOf(ctx context.Context, s Snapshot) map[int]BotTake {
	return e.botTakes(ctx, s, newWindow(s))
}

func StackLendingOf(s Snapshot) []deliveryrank.StackLending {
	return newWindow(s).stackLending()
}

// AddBotRefusal adds refusal, which holds for each pull request holds answers true, after the
// merge bot's refusals (BotRefuses) until the test ends, for the tests that show that each caller
// of BotRefuses asks it. A test that calls it must not run in parallel with others.
func AddBotRefusal(t testing.TB, refusal BotRefusal, holds func(PullRequest) bool) {
	kept := botRefusals
	botRefusals = append(slices.Clone(kept), struct {
		refusal BotRefusal
		holds   func(PullRequest) bool
	}{refusal, holds})
	t.Cleanup(func() { botRefusals = kept })
}

// ReplayedPullRequests is how many pull requests the replays of unread facts judged in one pass
// (window.replayed): each outcome a replay tries judges every pull request of the window, and a
// replay that reuses the outcomes of another head judges none.
func ReplayedPullRequests(s Snapshot, a Answers) int {
	w := newWindow(s)
	w.evaluate(a)
	return w.replayed
}

// FactReads is how many times one pass read the replay facts of a pull request
// (window.factReads), in the fact lists of the replays and in the probe that finds the heads whose
// facts can change nothing (barrenHeads).
func FactReads(s Snapshot, a Answers) int {
	w := newWindow(s)
	w.evaluate(a)
	return w.factReads
}

// ConfirmedHoldersForTest returns the holders proved beside unread facts in the judgment.
func ConfirmedHoldersForTest(v PullRequestVerdict) []Holder {
	return slices.Clone(v.confirmed)
}

// PassWindow is one snapshot's window, built once, which a test asks (Needed) and then evaluates
// (Evaluate) as an evaluator pass asks and evaluates one window (Evaluator.ask, window.evaluate),
// so a table that asks and evaluates each of its inputs builds one window for each, not two.
type PassWindow struct{ w *window }

func NewPassWindow(s Snapshot) PassWindow { return PassWindow{newWindow(s)} }

// Needed is Needed of the window's snapshot.
func (p PassWindow) Needed() []conflicts.Question { return p.w.needed() }

// Evaluate is Evaluate of the window's snapshot with a.
func (p PassWindow) Evaluate(a Answers) Evaluation { return p.w.evaluate(a) }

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

// AskedBySubject is every question a pass asks for each subject of s, those that a reading of its
// unread facts would bring among them (window.completionIndex), by pull request number.
func AskedBySubject(s Snapshot) map[int][]conflicts.Question {
	asked := map[int][]conflicts.Question{}
	for _, g := range newWindow(s).subjectSets() {
		asked[g.number] = g.questions
	}
	return asked
}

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

// Inform is the information phase of a pass of e over s (inform), with token and the pass's
// deadline by, under a pass context made from parent as judge makes it, and answers what the
// window then knows and when the phase asks for the next pass, for those tests.
func Inform(parent context.Context, e *Evaluator, s Snapshot, token string, by time.Time) (Answers, time.Time) {
	ctx, cancel := e.clock().WithDeadlineCause(parent, by, errPassDeadline)
	defer cancel()
	return e.inform(ctx, s.Repo, token, by, newWindow(s), &passCost{}, false)
}

// Refresh is the information refresh that a pass of e over s runs after it posts (inform), with
// token, and answers what the window then knows and when the refresh asks for the next pass, for
// those tests.
func Refresh(ctx context.Context, e *Evaluator, s Snapshot, token string) (Answers, time.Time) {
	return e.inform(ctx, s.Repo, token, e.clock().Now().Add(informTimeout), newWindow(s), &passCost{}, true)
}

// EvaluateInformed is Evaluate with informed as the answers of the pass's information phase
// (inform), for the tests of what the window shows as information only.
func EvaluateInformed(s Snapshot, a, informed Answers) Evaluation {
	w := newWindow(s)
	w.informed = informed
	return w.evaluate(a)
}

// InformationQuestions is each question of the information phase of s, once, subject by subject
// in the order of their numbers (eachInformation), for those tests.
func InformationQuestions(s Snapshot) []conflicts.Question {
	w := newWindow(s)
	order := make([]int, len(w.prs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return w.prs[a].Number - w.prs[b].Number })
	var out []conflicts.Question
	seen := map[conflicts.Question]bool{}
	for _, i := range order {
		for q := range w.eachInformation(i) {
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func SeedConflictAnswers(e *Evaluator, repo, base string, answers Answers) {
	e.memo(repo, base).answers = answers
}

// PeerReadDeferred is, by pull request number, whether the window gives the pull request a wait
// for a peer's read (judgement.peerReadOnly), which sets its PeerReadUntil, for those tests.
func PeerReadDeferred(s Snapshot, a Answers) map[int]bool {
	deferred := map[int]bool{}
	for _, h := range Evaluate(s, a).Heads {
		for _, v := range h.PullRequests {
			deferred[v.Number] = v.peerReadOnly
		}
	}
	return deferred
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
		if p.Number != number || !w.subject(i) {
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

// ReplayedFacts is the name of each fact the replay of the unread facts tries for pull request
// number of s, alone at its head, read with answers a in a pass that holds every answer
// (relevantFacts), for those tests: a question answered clean leaves the replay, as in
// evaluateCompletions.
func ReplayedFacts(s Snapshot, a Answers, number int) []string {
	_, inputs, _ := replayInputs(s, a, number)
	var names []string
	for _, f := range inputs {
		names = append(names, f.key.name)
	}
	return names
}

// ReplayedStacks is, for each unread stack that the replay of ReplayedFacts tries, each stack in
// which it tries that stack (stackCompletions), by the fact's name: the number of a stack that is
// read, or a negative number for a stack in which no pull request is read.
func ReplayedStacks(s Snapshot, a Answers, number int) map[string][]int {
	w, inputs, relevant := replayInputs(s, a, number)
	stacks := w.stackCompletions(inputs, relevant)
	tried := map[string][]int{}
	for k, f := range inputs {
		for _, stack := range stacks[k] {
			tried[f.key.name] = append(tried[f.key.name], stack.Number)
		}
	}
	return tried
}

func replayInputs(s Snapshot, a Answers, number int) (*window, []replayFact, []bool) {
	w := newWindow(s)
	x, _, _ := w.replayIndex(a)
	inputs, relevant := w.relevantFacts(x, []int{w.byNumber(number)}, a, false, true)
	return w, inputs, relevant
}

// ReplayWalk is the name of each fact the replay of unread facts tries for the pull requests at
// the head of pull request number of s, read with answers a as evaluateCompletions reads them, and
// the number of each pull request whose facts the replay reads (relevantFacts), for those tests.
func ReplayWalk(s Snapshot, a Answers, number int) (facts []string, read []int) {
	w := newWindow(s)
	x, _, _ := w.replayIndex(a)
	inputs, relevant := w.relevantFacts(x, w.atHead[w.prs[w.byNumber(number)].Head], a, false, true)
	for _, f := range inputs {
		facts = append(facts, f.key.name)
	}
	for i, r := range relevant {
		if r {
			read = append(read, w.prs[i].Number)
		}
	}
	return facts, read
}
