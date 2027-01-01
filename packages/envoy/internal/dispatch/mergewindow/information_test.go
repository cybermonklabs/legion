package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func informedOf(s mergewindow.Snapshot, conflicting ...edge) mergewindow.Answers {
	return answerOf(s.BaseSHA, mergewindow.InformationQuestions(s), conflicting...)
}

func informationNumbers(v mergewindow.PullRequestVerdict) []int {
	var numbers []int
	for _, c := range v.Information {
		numbers = append(numbers, c.Number)
	}
	return numbers
}

func unreadyLadder(n int) mergewindow.Snapshot {
	var prs []mergewindow.PullRequest
	for k := 1; k <= n; k++ {
		prs = append(prs, pull(k, issueAt("ACME", k), failedChecks))
	}
	return window(prs...)
}

type informationWorker struct {
	mu      sync.Mutex
	sent    [][]conflicts.Question
	refused func(conflicts.Question) bool
	stale   bool
}

func (w *informationWorker) serve(t *testing.T) *conflicts.Client {
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Questions) == 0 {
			http.Error(rw, "bad request", http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.sent[len(w.sent)-1] = append(w.sent[len(w.sent)-1], req.Questions...)
		refused := w.refused
		w.mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
			if refused != nil && refused(q) {
				a = deadlineError(q)
			}
			if w.stale {
				a = conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion,
					Error: conflicts.StackNotUpToDatePrefix + " below is not an ancestor of head"}
			}
			res.Answers = append(res.Answers, a)
		}
		_ = json.NewEncoder(rw).Encode(res)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

func (w *informationWorker) pass(t *testing.T, e *mergewindow.Evaluator, s mergewindow.Snapshot) ([]conflicts.Question, mergewindow.Answers, time.Time) {
	t.Helper()
	w.mu.Lock()
	w.sent = append(w.sent, nil)
	w.mu.Unlock()
	answers, wake := mergewindow.Inform(t.Context(), e, s, "token", time.Now().Add(time.Minute))
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sent[len(w.sent)-1], answers, wake
}

func (w *informationWorker) refresh(t *testing.T, e *mergewindow.Evaluator, s mergewindow.Snapshot) ([]conflicts.Question, time.Time) {
	t.Helper()
	w.mu.Lock()
	w.sent = append(w.sent, nil)
	w.mu.Unlock()
	_, wake := mergewindow.Refresh(t.Context(), e, s, "token")
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sent[len(w.sent)-1], wake
}

func questionSetOf(questions []conflicts.Question) map[conflicts.Question]bool {
	set := map[conflicts.Question]bool{}
	for _, q := range questions {
		set[q] = true
	}
	return set
}

// TestInformationRequestsTakeTurnsAndAreTriedAgain: thirty pull requests, each of higher rank than
// the next and none ready, give 435 information questions, more than the 256 that one pass sends.
// The worker gives no usable answer to the first 256. The first pass sends those 256 and asks for
// a later pass 5 seconds on. The next pass sends the other 179, not the same 256 again, and asks
// for a later pass again, since answers are still missing. Once the worker answers, a later pass
// sends the missing questions again, and then the window knows every answer, the next pass sends
// nothing, and it asks for no later pass.
func TestInformationRequestsTakeTurnsAndAreTriedAgain(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(30)
	all := mergewindow.InformationQuestions(s)
	if len(all) != 435 {
		t.Fatalf("the ladder gives %d information questions; want 435, more than the 256 of one pass", len(all))
	}
	first := questionSetOf(all[:256])
	var failing atomic.Bool
	failing.Store(true)
	worker := &informationWorker{refused: func(q conflicts.Question) bool { return failing.Load() && first[q] }}
	e := &mergewindow.Evaluator{Worker: worker.serve(t)}
	requireWake := func(step string, wake time.Time) {
		t.Helper()
		if now := time.Now(); !wake.After(now.Add(-time.Second)) || wake.After(now.Add(time.Minute+time.Second)) {
			t.Fatalf("%s: the phase asks for its next pass at %v; want a stored time within a minute, since answers are missing", step, wake)
		}
	}
	sent, _, wake := worker.pass(t, e, s)
	if got := questionSetOf(sent); len(sent) != 256 || len(got) != 256 || slices.ContainsFunc(all[:256], func(q conflicts.Question) bool { return !got[q] }) {
		t.Fatalf("the first pass sent %d questions; want the first 256", len(sent))
	}
	requireWake("the first pass, whose 256 answers were unusable", wake)
	if wake.After(time.Now().Add(6 * time.Second)) {
		t.Fatalf("the first pass with answers missing asks for its next pass at %v; want 5 seconds on, the first step of the backoff", wake)
	}
	sent, _, wake = worker.pass(t, e, s)
	got := questionSetOf(sent)
	if len(sent) > 256 || slices.ContainsFunc(all[256:], func(q conflicts.Question) bool { return !got[q] }) {
		t.Fatalf("the second pass sent %d questions, %d of them among the first 256; want the other 179 among them, at most 256 in all",
			len(sent), len(slices.DeleteFunc(slices.Clone(sent), func(q conflicts.Question) bool { return !first[q] })))
	}
	requireWake("the second pass, with the first answers still missing", wake)
	failing.Store(false)
	worker.pass(t, e, s)
	sent, answers, wake := worker.pass(t, e, s)
	if missing := slices.DeleteFunc(slices.Clone(all), func(q conflicts.Question) bool {
		_, ok := answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	}); len(missing) > 0 || len(sent) > 0 || !wake.IsZero() {
		t.Fatalf("after the worker answered, %d of 435 questions have no answer, the last pass sent %d, and it asks for a pass at %v; want none missing, none sent and no wake",
			len(missing), len(sent), wake)
	}
}

// TestInformationKeepsItsTurnAndItsAnswersWhenMainMoves: thirty pull requests give 435
// information questions, more than the 256 that one pass sends, and main moves after the first
// pass. The pass after the move goes on with the other 179 rather than start again at the first
// 256, so every pull request gets its turn while main moves. The answers from before the move stay
// known, so the window still shows them. After the pass posts, its refresh asks the first 256
// again at the moved main, and with each answer at the moved main, the next refresh asks nothing
// and asks for no pass, as their answers did not change.
func TestInformationKeepsItsTurnAndItsAnswersWhenMainMoves(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(30)
	all := mergewindow.InformationQuestions(s)
	moved := windowAt("moved", s.PullRequests...)
	if got := mergewindow.InformationQuestions(moved); !slices.Equal(got, all) {
		t.Fatalf("control: the move of main changes the information questions from %d to %d", len(all), len(got))
	}
	first := questionSetOf(all[:256])
	worker := &informationWorker{}
	e := &mergewindow.Evaluator{Worker: worker.serve(t)}
	if sent, _, _ := worker.pass(t, e, s); len(sent) != 256 {
		t.Fatalf("the first pass sent %d questions; want 256", len(sent))
	}
	sent, answers, _ := worker.pass(t, e, moved)
	if got := questionSetOf(sent); slices.ContainsFunc(all[256:], func(q conflicts.Question) bool { return !got[q] }) ||
		slices.ContainsFunc(sent, func(q conflicts.Question) bool { return first[q] }) {
		t.Fatalf("the first pass after main moved sent %d questions, %d of them among the first 256; want the other 179, and none of the first 256",
			len(sent), len(slices.DeleteFunc(slices.Clone(sent), func(q conflicts.Question) bool { return !first[q] })))
	}
	if missing := slices.DeleteFunc(slices.Clone(all), func(q conflicts.Question) bool {
		_, ok := answers[mergewindow.ConflictKey{Base: moved.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	}); len(missing) > 0 {
		t.Fatalf("after main moved, the window shows no answer to %d of 435 questions; want an answer to each, those from before the move too", len(missing))
	}
	if refreshed, _ := worker.refresh(t, e, moved); len(refreshed) != 256 || slices.ContainsFunc(refreshed, func(q conflicts.Question) bool { return !first[q] }) {
		t.Fatalf("the refresh after the move sent %d questions; want the first 256 alone", len(refreshed))
	}
	if refreshed, wake := worker.refresh(t, e, moved); len(refreshed) > 0 || !wake.IsZero() {
		t.Fatalf("the second refresh sent %d questions and asks for a pass at %v; want none and no pass", len(refreshed), wake)
	}
}

// TestNoInformationQuestionHasALandingWithNoCommit: the conflict worker refuses a whole request for
// one question whose landing has no commit, so the window asks no information question of a pull
// request with no recorded head. The control is #3, with its head, whose question about #2 is asked.
func TestNoInformationQuestionHasALandingWithNoCommit(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 20), func(p *mergewindow.PullRequest) { p.Head = "" }), pull(2, issueAt("ACME", 10), failedChecks), pull(3, issueAt("ACME", 30)))
	questions := mergewindow.InformationQuestions(s)
	if !slices.ContainsFunc(questions, func(q conflicts.Question) bool { return q.Head == headOf(3) && q.Protected == headOf(2) }) {
		t.Fatalf("control: the information questions %+v do not ask about #3's landing against #2", questions)
	}
	if slices.ContainsFunc(questions, func(q conflicts.Question) bool { return q.Head == "" }) {
		t.Fatalf("the information questions %+v ask about a landing with no commit", questions)
	}
}

// TestTheInformationWalkKeepsToItsDeadline: the information phase reads its clock while it walks
// the window's subjects, and stops the walk half way to the end of its 30 seconds, less the
// worker's margin, so that the questions it found have time to be sent. Here each read of the
// clock takes one second, so no pass walks all sixty subjects. Each pass sends what its walk found,
// and the next one walks on from where the last one stopped, so every question is asked in the end.
func TestTheInformationWalkKeepsToItsDeadline(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(60)
	all := mergewindow.InformationQuestions(s)
	start := time.Now()
	var reads atomic.Int64
	worker := &informationWorker{}
	e := &mergewindow.Evaluator{Worker: worker.serve(t), Clock: clocktest.WithNow(clock.Real(), func() time.Time {
		return start.Add(time.Duration(reads.Add(1)) * time.Second)
	})}
	asked := map[conflicts.Question]bool{}
	for pass := range 40 {
		worker.mu.Lock()
		worker.sent = append(worker.sent, nil)
		worker.mu.Unlock()
		_, wake := mergewindow.Inform(t.Context(), e, s, "token", start.Add(time.Duration(reads.Load())*time.Second+time.Hour))
		worker.mu.Lock()
		sent := worker.sent[len(worker.sent)-1]
		worker.mu.Unlock()
		if pass == 0 && (len(sent) == 0 || len(sent) == len(all)) {
			t.Fatalf("the first pass sent %d of %d questions; want some and not all, since its walk stops half way to its end", len(sent), len(all))
		}
		for _, q := range sent {
			asked[q] = true
		}
		if len(asked) == len(all) {
			return
		}
		if wake.IsZero() {
			t.Fatalf("pass %d, with %d of %d questions asked, asks for no later pass", pass, len(asked), len(all))
		}
	}
	t.Fatalf("after 40 passes, %d of %d questions were asked; want each", len(asked), len(all))
}

// TestInformationKeepsToItsCallersDeadline: where the pass's context ends sooner than the phase's
// own 30 seconds, the phase takes that end as its own, so with less than the worker's margin left
// it sends nothing and asks for a later pass.
func TestInformationKeepsToItsCallersDeadline(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(3)
	worker := &informationWorker{sent: [][]conflicts.Question{nil}}
	e := &mergewindow.Evaluator{Worker: worker.serve(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, wake := mergewindow.Inform(ctx, e, s, "token", time.Now().Add(time.Minute))
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if sent := len(worker.sent[0]); sent > 0 || wake.IsZero() {
		t.Fatalf("a phase whose context ends in 2 seconds sent %d questions and asks for a pass at %v; want none sent, and a stored time", sent, wake)
	}
}

// TestInformationWithNoTokenIsAskedLater: where the pass has no token to give the conflict worker,
// the phase sends nothing, asks for a later pass while questions are open, and keeps its place,
// so a later pass with a token asks each question.
func TestInformationWithNoTokenIsAskedLater(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(3)
	worker := &informationWorker{}
	e := &mergewindow.Evaluator{Worker: worker.serve(t)}
	sent, _, _ := worker.pass(t, e, s)
	if len(sent) != 3 {
		t.Fatalf("control: a pass with a token sent %d questions; want 3", len(sent))
	}
	e = &mergewindow.Evaluator{Worker: worker.serve(t)}
	worker.mu.Lock()
	worker.sent = append(worker.sent, nil)
	worker.mu.Unlock()
	if _, wake := mergewindow.Inform(t.Context(), e, s, "", time.Now().Add(time.Minute)); wake.IsZero() {
		t.Fatal("a pass with no token and 3 open questions asks for no later pass")
	}
	if sent, _, _ := worker.pass(t, e, s); len(sent) != 3 {
		t.Fatalf("the pass after one with no token sent %d questions; want 3", len(sent))
	}
}

// TestAStaleStackAnswerIsKept: the worker's answer that a landing is not up to date holds while
// the commits stay the same, and a verdict keeps it, so the information phase keeps it too: the
// next pass sends nothing and asks for no later pass.
func TestAStaleStackAnswerIsKept(t *testing.T) {
	t.Parallel()
	s := unreadyLadder(3)
	worker := &informationWorker{stale: true}
	e := &mergewindow.Evaluator{Worker: worker.serve(t)}
	if sent, _, _ := worker.pass(t, e, s); len(sent) != 3 {
		t.Fatalf("the first pass sent %d questions; want 3", len(sent))
	}
	if sent, _, wake := worker.pass(t, e, s); len(sent) > 0 || !wake.IsZero() {
		t.Fatalf("the pass after stale-stack answers sent %d questions and asks for a pass at %v; want none sent and no wake", len(sent), wake)
	}
}

// TestAHeldLineCountsTheFilesItDoesNotName: where the conflict worker names fewer files than
// conflict, the held line counts the others.
func TestAHeldLineCountsTheFilesItDoesNotName(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10)))
	a := answer(s, conflictEdges(headOf(1), headOf(2))...)
	key := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(2)}
	given := a[key]
	given.Files, given.FileCount = []string{"a.txt", "b.txt"}, 5
	a[key] = given
	h, _ := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	if !strings.Contains(h.Summary, "`b.txt` and 3 more files") {
		t.Fatalf("the held check does not count the 3 files git does not name:\n%s", h.Summary)
	}
}

// TestAGroupMembersCheckGivesNoInformation: a pull request in a group that the merge bot tests
// lands with its group, as a queued one lands, so its check names no conflict as information. The
// control is the same pull request outside the group.
func TestAGroupMembersCheckGivesNoInformation(t *testing.T) {
	t.Parallel()
	for _, inGroup := range []bool{false, true} {
		s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), failedChecks))
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
		if inGroup {
			s.Bot.InFlight = []mergewindow.HeadRef{{Number: 1, Head: headOf(1)}}
		}
		h, v := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informedOf(s, edge{headOf(1), headOf(2)})).Heads, 1)
		if shown := slices.Contains(informationNumbers(v), 2); shown == inGroup || strings.Contains(h.Summary, informationWords) == inGroup {
			t.Fatalf("#1 in a group %t gives the information conflicts %+v and the summary:\n%s\nwant #2 named as information only when #1 is in no group", inGroup, v.Information, h.Summary)
		}
	}
}

// TestAConflictWithAPullRequestThatCannotHoldIsInformation: #2 ranks above #1, and its checks are
// not read at its head, so the window asks about it as a pull request that may hold. Its head
// branch is in a fork, and the merge bot takes no fork, so no read of those checks can make it a
// holder. Its conflict with #1 is information only. The control is #2 in the repository, which
// may hold #1 and is not information.
func TestAConflictWithAPullRequestThatCannotHoldIsInformation(t *testing.T) {
	t.Parallel()
	for _, fork := range []bool{false, true} {
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
			p.CrossRepository = fork
		}))
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
		conflicting := edge{headOf(1), headOf(2)}
		_, v := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s, conflicting), informedOf(s, conflicting)).Heads, 1)
		if slices.Contains(informationNumbers(v), 2) != fork {
			t.Fatalf("#2 in a fork %t: #1's verdict gives the information conflicts %+v; want #2 as information only when it is in a fork", fork, v.Information)
		}
	}
}

// TestStackInformationFollowsTheRunTheWindowJudges: #2 is a layer above #1, and the landing of #1
// conflicts with #3, of higher rank and not ready. Where both layers show one stack, #2's run lands
// #1, and #2's check names that conflict as information. Where the stack of #1 is another, the
// window does not judge that run, so #2's check names no conflict of it. Where #2 shares its
// commit with #1, the sentence says the conflict is of #1's change, which #2's merge lands.
func TestStackInformationFollowsTheRunTheWindowJudges(t *testing.T) {
	t.Parallel()
	higher := pull(3, issueAt("ACME", 10), failedChecks)
	conflicting := edge{headOf(1), headOf(3)}
	for _, row := range []struct {
		name  string
		stack int
		want  bool
	}{{"one stack", 7, true}, {"another stack", 8, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 30), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(row.stack, "b1")), higher)
			_, v := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informedOf(s, conflicting)).Heads, 2)
			if got := slices.ContainsFunc(v.Information, func(c mergewindow.InformationConflict) bool { return c.Number == 3 && c.Layer == 1 }); got != row.want || !row.want && len(v.Information) > 0 {
				t.Fatalf("#2's verdict gives the information conflicts %+v; want the conflict of layer #1 with #3 %t, and no other", v.Information, row.want)
			}
		})
	}
	t.Run("a shared commit", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 30), layerOf(7, "main")), pull(2, issueAt("ACME", 40), layerOf(7, "b1"), atHead(headOf(1))), higher)
		h, _ := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informedOf(s, conflicting)).Heads, 2)
		if !strings.Contains(h.Summary, "its merge lands #1, whose change would add a conflict to #3 (") {
			t.Fatalf("the check of #2, which shares its commit with its lower layer #1, does not say the conflict is of #1's change:\n%s", h.Summary)
		}
	})
}

// TestAnUpperLayersInformationQuestionLandsOnItsLowerLayer: #2 is a layer above #1 in one stack,
// and #3, of higher rank and not ready, is on main. The information questions of #2's run ask about
// #1's change on main and about #2's change on #1's head, so the question of the upper layer names
// #1's head as the commit below it.
func TestAnUpperLayersInformationQuestionLandsOnItsLowerLayer(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 30), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(7, "b1")), pull(3, issueAt("ACME", 10), failedChecks))
	questions := mergewindow.InformationQuestions(s)
	for _, want := range []conflicts.Question{
		{Head: headOf(1), Protected: headOf(3)},
		{Below: headOf(1), Head: headOf(2), Protected: headOf(3)},
	} {
		if !slices.Contains(questions, want) {
			t.Fatalf("the information questions %+v do not ask %+v", questions, want)
		}
	}
}

// TestInformationLeavesTheLineTheMergeBotRecords: the merge bot records each verdict's line as
// the evidence of its group (mergebot.SameGroup), and names what the line names (Named). A
// conflict that only adds information changes neither, so a group with the same members is not a
// new group. The check's summary gives the information.
func TestInformationLeavesTheLineTheMergeBotRecords(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), failedChecks))
	without, v1 := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), nil).Heads, 1)
	with, v2 := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informedOf(s, edge{headOf(1), headOf(2)})).Heads, 1)
	if !slices.Contains(informationNumbers(v2), 2) || !strings.Contains(with.Summary, informationWords) || strings.Contains(without.Summary, informationWords) {
		t.Fatalf("the fixture shows no information: #1 gives %+v, and the summary:\n%s", v2.Information, with.Summary)
	}
	if v1.Line != v2.Line || !slices.Equal(v1.Named, v2.Named) || (v1.Named == nil) != (v2.Named == nil) {
		t.Fatalf("information changed #1's line %q, names %v, to %q, names %v; want the line and its names as they were", v1.Line, v1.Named, v2.Line, v2.Named)
	}
	group := func(v mergewindow.PullRequestVerdict, head string) mergebot.Group {
		return mergebot.Group{Verdicts: []mergebot.WindowVerdict{{Number: v.Number, Head: head, Line: v.Line, Named: v.Named}}}
	}
	if !mergebot.SameGroup(group(v1, without.Head), group(v2, with.Head)) {
		t.Fatal("the merge bot reads a group whose verdict only gained information as a new group")
	}
}

// TestInformationNamesAFewFilesAndKeepsEveryLine: an information conflict names its first three
// files and counts the others, from the worker's count of them. Where the information of two pull
// requests at one head would not fit in the summary, the summary keeps the line of each, and then
// as much information as fits.
func TestInformationNamesAFewFilesAndKeepsEveryLine(t *testing.T) {
	t.Parallel()
	t.Run("three files and a count", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), failedChecks))
		informed := informedOf(s, edge{headOf(1), headOf(2)})
		key := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(2)}
		a := informed[key]
		a.Files, a.FileCount = nil, 150
		for k := range 100 {
			a.Files = append(a.Files, fmt.Sprintf("dir/file-%03d.txt", k))
		}
		informed[key] = a
		h, _ := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informed).Heads, 1)
		if !strings.Contains(h.Summary, "`dir/file-002.txt`") || strings.Contains(h.Summary, "file-003") || !strings.Contains(h.Summary, "147 more files") {
			t.Fatalf("the summary does not name the first three of 150 files and count 147 more:\n%s", h.Summary)
		}
	})
	t.Run("the line of each pull request at a head", func(t *testing.T) {
		t.Parallel()
		prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 21), atHead(headOf(1)))}
		var conflicting []edge
		for n := 11; n <= 15; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n-10), failedChecks))
			conflicting = append(conflicting, edge{headOf(1), headOf(n)})
		}
		s := window(prs...)
		informed := informedOf(s, conflicting...)
		for key, a := range informed {
			if a.Verdict == conflicts.VerdictConflict {
				a.Files, a.FileCount = nil, 100
				for k := range 100 {
					a.Files = append(a.Files, fmt.Sprintf("%s/%03d.txt", strings.Repeat("d", 4000), k))
				}
				informed[key] = a
			}
		}
		h, _ := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informed).Heads, 1)
		if len(h.Summary) > mergewindow.MaxSummaryBytes {
			t.Fatalf("the summary holds %d bytes; want at most %d", len(h.Summary), mergewindow.MaxSummaryBytes)
		}
		for _, v := range h.PullRequests {
			if !strings.Contains(h.Summary, v.Line) {
				t.Fatalf("the summary leaves out the line of #%d:\n%.2000s", v.Number, h.Summary)
			}
		}
	})
}
