package mergewindow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The causes a pull request's git answer names where the git worker gave no verdict
// (GitConflict.Cause). The pass logs each error itself.
const (
	gitCauseNoWorker = "no conflict worker was reachable"
	gitCauseNoAnswer = "the conflict worker did not answer"
	// GitCauseStaleStack is the cause of a pull request whose stack is not up to date at its head:
	// the worker found the head of the layer below outside the pull request's history.
	GitCauseStaleStack  = "the stack is not up to date at its head"
	gitCauseNoVerdict   = "the conflict worker gave no verdict"
	gitCauseOtherMethod = "the conflict worker answered by another method"
)

// askBase asks Dispatch's git worker whether each pull request's head merges with the head of the
// default branch (spec "Readiness facts"), and answers the snapshot with each pull request's answer
// set (PullRequest.GitConflict), the worker's answers as the window reads them, and whether the
// worker gave a verdict for each question. The question is the one the window asks of every
// landing: land Head on Below, the head of the layer under it ("" for none), at the snapshot's
// base, and add no conflict to Protected, here that base itself. The worker lands the head first
// and answers conflicts.VerdictChangeConflictsBase where that landing conflicts; a landing that
// does not, it then merges with Protected, of which it descends, so that merge is clean. So every
// worker of MethodVersion answers it with no change of protocol, and the window reads those answers
// as any other: a conflict with the base (baseConflicts) and a stack not up to date (staleAnswers).
//
// It asks only of a pull request whose GitHub facts would otherwise have it wait for this answer
// (UnreadMergeability): a draft, a review refused or a fact not read waits for no conflict result.
// A pull request into another trunk gets an answer with only a cause, since the worker merges into
// the default branch alone. The verdicts are kept for the base (workerMemo.baseAnswers), so a pass asks
// only of a head it has no verdict for at that base.
func (e *Evaluator) askBase(ctx context.Context, repo, token string, by time.Time, w *window, cost *passCost) (Snapshot, Answers, bool) {
	s := w.s
	answers := Answers{}
	if s.Unread != "" || s.BaseSHA == "" || s.DefaultBranch == "" {
		return s, answers, true
	}
	questions, at, got := w.baseAsks()
	key := func(q conflicts.Question) ConflictKey {
		return ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
	}
	memo := e.memo(repo, s.BaseSHA)
	var needed []conflicts.Question
	for _, q := range questions {
		if a, ok := memo.baseAnswers[key(q)]; ok {
			answers[key(q)] = a
		} else {
			needed = append(needed, q)
		}
	}
	cost.baseQuestions = len(needed)
	var mu sync.Mutex
	var wg sync.WaitGroup
	causes := map[conflicts.Question]string{}
	unanswered := func(qs []conflicts.Question, why string) {
		mu.Lock()
		defer mu.Unlock()
		for _, q := range qs {
			causes[q] = cmp.Or(causes[q], why)
		}
	}
	slots := make(chan struct{}, requestsAtOnce)
	for start := 0; start < len(needed); start += questionsPerRequest {
		batch := needed[start:min(start+questionsPerRequest, len(needed))]
		if e.Worker == nil || token == "" {
			unanswered(needed[start:], gitCauseNoWorker)
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil || !e.clock().Now().Before(by.Add(-conflicts.DeadlineMargin)) {
			unanswered(needed[start:], gitCauseNoAnswer)
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: s.BaseSHA, Questions: batch, Deadline: by})
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker of the base", "repository", repo, "questions", len(batch), "error", err)
				unanswered(batch, gitCauseNoAnswer)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for k, a := range response.Answers {
				if k >= len(batch) || a.Question != batch[k] {
					continue
				}
				if a.Method != conflicts.MethodVersion {
					causes[a.Question] = cmp.Or(causes[a.Question], gitCauseOtherMethod)
					continue
				}
				answers[key(a.Question)] = a
			}
		})
	}
	wg.Wait()
	if memo.baseAnswers == nil {
		memo.baseAnswers = Answers{}
	}
	failed := 0
	for _, q := range questions {
		a, ok := answers[key(q)]
		g := GitConflict{Head: q.Head, Below: q.Below, Base: s.BaseSHA, Branch: s.DefaultBranch}
		switch {
		case ok && (a.Verdict == conflicts.VerdictClean || a.Verdict == conflicts.VerdictChangeConflictsBase):
			g.Verdict = a.Verdict
			if a.Verdict == conflicts.VerdictChangeConflictsBase {
				g.Files = slices.Clone(a.Files)
			}
			memo.baseAnswers[key(q)] = a
		case ok && staleStack(a):
			g.Cause = GitCauseStaleStack
			memo.baseAnswers[key(q)] = a
		case ok:
			failed++
			g.Cause = gitCauseNoVerdict
			e.log().Warn("dispatch: merge window: the conflict worker gave no verdict for a head at the base", "repository", repo,
				"base", s.BaseSHA, "below", q.Below, "head", q.Head, "verdict", a.Verdict, "error", a.Error)
		default:
			failed++
			g.Cause = cmp.Or(causes[q], gitCauseNoAnswer)
		}
		for _, i := range at[q] {
			got[w.prs[i].Number] = g
		}
	}
	cost.baseAnswered, cost.baseFailed = len(questions)-failed, failed
	return withGitAnswers(s, got), answers, failed == 0
}

// baseAsks is each question askBase asks, in the window's order, the places in w.prs of the pull
// requests each asks of, and, by number, the answer of each pull request it cannot ask, with only
// its cause: it asks only of a pull request whose GitHub facts would otherwise have it wait for
// this answer (UnreadMergeability), and it cannot ask of one into another trunk.
func (w *window) baseAsks() ([]conflicts.Question, map[conflicts.Question][]int, map[int]GitConflict) {
	s := w.s
	got := map[int]GitConflict{}
	at := map[conflicts.Question][]int{}
	var questions []conflicts.Question
	for i, p := range w.prs {
		p.GitConflict = nil
		if p.Head == "" || !w.trunkKnown[i] || w.chain[i] == nil ||
			GitHubAdmission(p, w.bases[p.BaseRef], s.Producer, s.Admission).Fact != UnreadMergeability {
			continue
		}
		if w.trunk[i] != s.DefaultBranch {
			got[p.Number] = GitConflict{Head: p.Head, Cause: fmt.Sprintf("the git worker merges only into %s", s.DefaultBranch)}
			continue
		}
		below := ""
		if chain := w.chain[i]; len(chain) > 1 {
			below = w.prs[chain[len(chain)-2]].Head
		}
		q := conflicts.Question{Below: below, Head: p.Head, Protected: s.BaseSHA}
		if at[q] == nil {
			questions = append(questions, q)
		}
		at[q] = append(at[q], i)
	}
	return questions, at, got
}

// staleStackFact is whether r waits for the git worker's answer only because the stack is not up to
// date at the pull request's head. GitHubAdmission gives that cause only from the worker's answer at
// the pull request's head on the current head of the layer below (gitConflictAt), and no read at
// that head and that stack gives another answer: the pull request cannot land until one of them
// moves. So, unlike a fact a read may yet give, it makes the pull request no possible holder of
// another (unread), no source of questions or facts that a completion tries (unstable,
// indexCompletions), and no question for the merge bot in a completion (addPR).
func staleStackFact(r Readiness) bool {
	return r.Fact == UnreadMergeability && r.Cause == GitCauseStaleStack
}

// staleStackAnswer is whether r, a readiness of pull request i, is a stale-stack fact
// (staleStackFact) whose landing the worker's answers of this pass name (staleLandings): that
// landing is then a fact of i's run, which judgeRun adds as the stack not up to date, and not a fact
// of the pull request itself. So it moves no other member's admission at the head: judgeRun does
// not add it to i's own unread facts, and completion replay does not offer it as a fact that a read
// could make ready.
func (w *window) staleStackAnswer(i int, r Readiness) bool {
	if !staleStackFact(r) {
		return false
	}
	below := ""
	if chain := w.chain[i]; len(chain) > 1 {
		below = w.prs[chain[len(chain)-2]].Head
	}
	return w.staleLandings[landingChange{below, w.prs[i].Head}]
}

// withGitAnswers is s with each pull request's answer in got, by number, set where it was given at
// the pull request's head.
func withGitAnswers(s Snapshot, got map[int]GitConflict) Snapshot {
	if len(got) == 0 {
		return s
	}
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		if g, ok := got[p.Number]; ok && p.Head == g.Head {
			p.GitConflict = &g
		}
	}
	return s
}
