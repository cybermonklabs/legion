package mergewindow_test

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// deadlineError is the answer the conflict worker gives a question it had not answered by its
// request's deadline (conflicts.Request).
func deadlineError(q conflicts.Question) conflicts.Answer {
	return conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion,
		Error: "the worker had not answered this question by 2026-12-22T23:18:37Z, 5s before the request's deadline 2026-12-22T23:18:42Z"}
}

// A pass asks its questions subject by subject in the order the window may admit them: the ready
// pull requests first, by delivery rank, then the rest. Of a pass the worker answers only part of,
// past a cut or scattered, every other question having the deadline's error, each subject the pass
// judges has the verdict a pass with every answer gives it, a hold naming no holder the whole pass
// does not, and each subject with an unanswered question is neither free nor admitted: an
// unanswered question never reads as no conflict. A cut past the ready subjects' questions judges
// every ready subject.
func TestAPassCutAtItsDeadlineJudgesItsFirstSubjectsAsAWholePassDoes(t *testing.T) {
	t.Parallel()
	const ready, notReady = 20, 20
	var prs []mergewindow.PullRequest
	// The higher a pull request's number, the higher its rank, so number order is not ask order.
	for n := 1; n <= ready+notReady; n++ {
		place := ready + notReady + 1 - n
		if n <= notReady {
			prs = append(prs, pull(n, issueAt("ACME", place), changesRequested))
			continue
		}
		prs = append(prs, pull(n, issueAt("ACME", place)))
	}
	s := window(prs...)
	edges := []edge{
		{headOf(35), headOf(38)}, {headOf(26), headOf(40)}, {headOf(22), headOf(39)},
		{headOf(3), headOf(36)}, {headOf(10), headOf(21)}, {headOf(17), headOf(40)},
	}
	whole := answer(s, edges...)
	needed := mergewindow.Needed(s)

	// Ask order: every ready subject's questions before any other's, each subject's together, and
	// subjects by rank, the highest first.
	var subjects []string
	for _, q := range needed {
		if len(subjects) == 0 || subjects[len(subjects)-1] != q.Head {
			if slices.Contains(subjects, q.Head) {
				t.Fatalf("the questions of %s are not together in the order a pass asks them", q.Head)
			}
			subjects = append(subjects, q.Head)
		}
	}
	var want []string
	for n := ready + notReady - 1; n > notReady; n-- {
		want = append(want, headOf(n))
	}
	for n := notReady; n >= 1; n-- {
		want = append(want, headOf(n))
	}
	if !slices.Equal(subjects, want) {
		t.Fatalf("subjects in the order a pass asks them:\n  got:  %v\n  want: %v", subjects, want)
	}

	readyQuestions := slices.IndexFunc(needed, func(q conflicts.Question) bool { return q.Head == headOf(notReady) })
	partialHolds := 0
	for _, cut := range []int{0, 1, 10, readyQuestions, 64, readyQuestions + 7, 300, len(needed) - 1, len(needed)} {
		cutEval := requireCutAgrees(t, fmt.Sprintf("cut at %d of %d questions", cut, len(needed)), s, whole, func(k int) bool { return k < cut }, &partialHolds)
		if cut >= readyQuestions {
			for n := notReady + 1; n <= ready+notReady; n++ {
				if _, got := verdictOf(t, cutEval.Heads, n); got.Kind == mergewindow.NotJudged {
					t.Fatalf("cut at %d of %d questions, past every ready subject's: ready #%d is Not judged", cut, len(needed), n)
				}
			}
		}
	}
	// The worker's errors fall anywhere, not only past a cut: a stalled fetch or a failed request
	// leaves questions of a higher-ranked subject unanswered beside answered ones below it.
	for _, every := range []int{2, 3, 7, 31} {
		requireCutAgrees(t, fmt.Sprintf("every %dth question unanswered", every), s, whole, func(k int) bool { return k%every != 0 }, &partialHolds)
	}
	if partialHolds == 0 {
		t.Fatal("no cut held a subject while a question of it was unanswered: the edges cover no partial hold")
	}
}

// An unanswered question of a higher-ranked subject keeps the queue cap's place for it: with a cap of
// three and two pull requests queued, #11, which ranks above #10, takes the one free place in a whole
// pass, and #10 waits for the cap. Where #11's questions have the deadline's error, #10, every
// question of which is answered, is not judged rather than freed into the place #11 may take.
func TestAnUnansweredHigherSubjectKeepsTheQueueCapsPlace(t *testing.T) {
	t.Parallel()
	s := capped(3, inQueue(1, 2),
		pull(1, issueAt("ACME", 1), queued), pull(2, issueAt("ACME", 2), queued),
		pull(10, issueAt("ACME", 20)), pull(11, issueAt("ACME", 5)))
	whole := answer(s)
	wholeEval := mergewindow.Evaluate(s, whole)
	if _, v := verdictOf(t, wholeEval.Heads, 11); v.Kind != mergewindow.Free {
		t.Fatalf("#11 in the whole pass: %v, want free", v.Kind)
	}
	if _, v := verdictOf(t, wholeEval.Heads, 10); v.Kind != mergewindow.WaitsForCap {
		t.Fatalf("#10 in the whole pass: %v, want waiting for the cap", v.Kind)
	}
	needed := mergewindow.Needed(s)
	var partialHolds int
	cutEval := requireCutAgrees(t, "#11's questions unanswered", s, whole, func(k int) bool { return needed[k].Head != headOf(11) }, &partialHolds)
	if _, v := verdictOf(t, cutEval.Heads, 10); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#10 while #11's questions are unanswered: %v, want not judged", v.Kind)
	}
}

// An unanswered lower layer keeps the queue cap's places for the layers it would free, the deep
// review's probe of #12464: with a cap of four and #20 queued, a whole pass frees #30 and #32, which
// share the lower head of stack 7, and #31, its upper layer, so #40 waits for the cap. Where only
// #32's comparison against #20 has the deadline's error, #31 cannot be freed above it, and #40,
// every question of which is answered, is not judged rather than freed into the places the stack
// may take.
func TestAnUnansweredLowerLayerKeepsItsStacksQueueCapPlaces(t *testing.T) {
	t.Parallel()
	s := capped(4, inQueue(20), append(queuedPulls(20),
		pull(30, issueAt("ACME", 35), layerOf(7, "main")),
		pull(32, issueAt("ACME", 35), atHead(headOf(30))),
		pull(31, issueAt("ACME", 35), layerOf(7, "b30")),
		pull(40, issueAt("ACME", 40)))...)
	whole := answer(s)
	wholeEval := mergewindow.Evaluate(s, whole)
	for _, n := range []int{30, 31, 32} {
		if _, v := verdictOf(t, wholeEval.Heads, n); v.Kind != mergewindow.Free {
			t.Fatalf("#%d in the whole pass: %v, want free", n, v.Kind)
		}
	}
	if _, v := verdictOf(t, wholeEval.Heads, 40); v.Kind != mergewindow.WaitsForCap {
		t.Fatalf("#40 in the whole pass: %v, want waiting for the cap", v.Kind)
	}
	needed := mergewindow.Needed(s)
	alias := conflicts.Question{Head: headOf(30), Protected: headOf(20)}
	if !slices.Contains(needed, alias) {
		t.Fatalf("no pass asks %+v", alias)
	}
	var partialHolds int
	cutEval := requireCutAgrees(t, "#32's comparison against #20 unanswered", s, whole, func(k int) bool { return needed[k] != alias }, &partialHolds)
	if _, v := verdictOf(t, cutEval.Heads, 40); v.Kind == mergewindow.Free {
		t.Fatalf("#40 while #32's comparison against #20 is unanswered: %v, want not judged", v.Kind)
	}
}

// The queue cap judges a candidate both with and without each subject unanswered above it: with a
// cap of five and two pull requests queued, a whole pass frees #11, #10 and #12, and #13 waits.
// Where #11's questions have the deadline's error, #10 and #12, which get a place either way, stay
// free, and only #13, which gets one without #11 and waits with it, is not judged.
func TestTheQueueCapFreesWhatEveryAnswerWouldFree(t *testing.T) {
	t.Parallel()
	s := capped(5, inQueue(1, 2), append(queuedPulls(1, 2),
		pull(10, issueAt("ACME", 20)), pull(11, issueAt("ACME", 5)),
		pull(12, issueAt("ACME", 30)), pull(13, issueAt("ACME", 40)))...)
	whole := answer(s)
	wholeEval := mergewindow.Evaluate(s, whole)
	for n, want := range map[int]mergewindow.VerdictKind{10: mergewindow.Free, 11: mergewindow.Free, 12: mergewindow.Free, 13: mergewindow.WaitsForCap} {
		if _, v := verdictOf(t, wholeEval.Heads, n); v.Kind != want {
			t.Fatalf("#%d in the whole pass: %v, want %v", n, v.Kind, want)
		}
	}
	needed := mergewindow.Needed(s)
	var partialHolds int
	cutEval := requireCutAgrees(t, "#11's questions unanswered", s, whole, func(k int) bool { return needed[k].Head != headOf(11) }, &partialHolds)
	for n, want := range map[int]mergewindow.VerdictKind{10: mergewindow.Free, 12: mergewindow.Free, 13: mergewindow.NotJudged} {
		if _, v := verdictOf(t, cutEval.Heads, n); v.Kind != want {
			t.Fatalf("#%d while #11's questions are unanswered: %v, want %v", n, v.Kind, want)
		}
	}
}

// Over random windows, with stacks, shared heads, queued pull requests, queue caps and conflicts,
// and random sets of unanswered questions, a pass missing answers never gives a subject another
// verdict than the whole pass gives it: it may only leave more subjects not judged
// (requireCutAgrees).
func TestAPassMissingAnswersNeverChangesAVerdictOverRandomWindows(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7964, 12464))
	for c := range 400 {
		n := 4 + rng.IntN(7)
		var prs []mergewindow.PullRequest
		var queuedNumbers []int
		stack := 0
		for i := 1; i <= n; i++ {
			var change []func(*mergewindow.PullRequest)
			switch r := rng.IntN(10); {
			case r == 0:
				change = append(change, queued)
				queuedNumbers = append(queuedNumbers, i)
			case r < 3:
				change = append(change, changesRequested)
			}
			switch r := rng.IntN(10); {
			case r < 2 && i > 1:
				// An upper layer on the pull request below it.
				stack++
				change = append(change, layerOf(stack, fmt.Sprintf("b%d", i-1)))
			case r < 3 && i > 1:
				// Another pull request at the head of the one below it.
				change = append(change, atHead(headOf(i-1)))
			}
			prs = append(prs, pull(i, issueAt("ACME", 1+rng.IntN(n)), change...))
		}
		s := capped(rng.IntN(n+1), inQueue(queuedNumbers...), prs...)
		var edges []edge
		for _, q := range mergewindow.Needed(s) {
			if rng.IntN(4) == 0 {
				edges = append(edges, edge{q.Head, q.Protected})
			}
		}
		whole := answer(s, edges...)
		var partialHolds int
		for d := range 4 {
			missing := map[int]bool{}
			for k := range mergewindow.Needed(s) {
				missing[k] = rng.IntN(3+d) == 0
			}
			requireCutAgrees(t, fmt.Sprintf("window %d, cut %d", c, d), s, whole, func(k int) bool { return !missing[k] }, &partialHolds)
		}
	}
}

// requireCutAgrees evaluates s with whole's answer to each question of Needed(s) whose place k
// answered reports, and the deadline's error for each other one, and fails t unless the cut pass
// judges fewer subjects and never gives another verdict: each subject is not judged or has the whole
// pass's verdict, a hold excepted, which may name fewer holders, each a holder the whole pass names,
// since each hold it names was read from an answer at this base; and each admission is not judged
// or the whole pass's. It counts each such partial hold in partialHolds, and answers the cut pass's
// evaluation.
func requireCutAgrees(t *testing.T, name string, s mergewindow.Snapshot, whole mergewindow.Answers, answered func(k int) bool, partialHolds *int) mergewindow.Evaluation {
	t.Helper()
	wholeEval := mergewindow.Evaluate(s, whole)
	cutAnswers := mergewindow.Answers{}
	for k, q := range mergewindow.Needed(s) {
		key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
		a := whole[key]
		if !answered(k) {
			a = deadlineError(q)
		}
		cutAnswers[key] = a
	}
	cutEval := mergewindow.Evaluate(s, cutAnswers)
	for _, p := range s.PullRequests {
		n := p.Number
		_, got := verdictOf(t, cutEval.Heads, n)
		_, full := verdictOf(t, wholeEval.Heads, n)
		switch {
		case got.Kind == mergewindow.NotJudged || reflect.DeepEqual(got, full):
		case got.Kind == mergewindow.Held && full.Kind == mergewindow.Held &&
			!slices.ContainsFunc(holders(got), func(h int) bool { return !slices.Contains(holders(full), h) }):
			*partialHolds++
		default:
			t.Fatalf("%s: #%d is %+v, want not judged or the whole pass's %+v", name, n, got, full)
		}
	}
	for _, a := range cutEval.Admissions {
		if a.Kind != mergewindow.NotJudged && !slices.ContainsFunc(wholeEval.Admissions, func(w mergewindow.Admission) bool { return w.Number == a.Number && w.Kind == a.Kind }) {
			t.Fatalf("%s: lists #%d as %v, which the whole pass does not", name, a.Number, a.Kind)
		}
	}
	return cutEval
}

// Bases that move faster than a pass can answer every question still judge every subject within a
// bounded number of passes. Each pass is at a new base, so no answer outlives it, and its worker
// answers only the first 128 questions the pass sends, 2 of its 7 requests' worth. A pass sends
// half its requests in the order the window may admit, and half rotated to start where the last
// pass stopped (mergewindow.AskSequence), so every one of the 30 subjects is judged within 10
// passes. A question the worker answers with an error at every base holds no cursor: with #2's
// question about #1 so answered, every other subject is still judged within the bound. A pass that
// sent the admission order alone (mergewindow.Needed) never judges the last.
func TestEverySubjectIsJudgedWithinBoundedPassesWhileTheBaseMoves(t *testing.T) {
	t.Parallel()
	const subjects, capacity, bound = 30, 128, 10
	var prs []mergewindow.PullRequest
	for n := 1; n <= subjects; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n)))
	}
	broken := conflicts.Question{Head: headOf(2), Protected: headOf(1)}
	judgedWithin := func(fails bool, order func(e *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question) map[int]bool {
		e := &mergewindow.Evaluator{}
		judged := map[int]bool{}
		for pass := 1; pass <= bound; pass++ {
			s := window(prs...)
			s.BaseSHA = fmt.Sprintf("base %d", pass)
			whole := answer(s)
			answers := mergewindow.Answers{}
			for k, q := range order(e, s) {
				key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
				answers[key] = whole[key]
				switch {
				case k >= capacity:
					answers[key] = deadlineError(q)
				case fails && q == broken:
					answers[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion, Error: "git: fatal: could not read the merge"}
				}
			}
			mergewindow.ResumeAfter(e, s.Repo, s, answers)
			for _, h := range mergewindow.Evaluate(s, answers).Heads {
				for _, p := range h.PullRequests {
					if p.Kind != mergewindow.NotJudged {
						judged[p.Number] = true
					}
				}
			}
		}
		return judged
	}
	if n := len(mergewindow.Needed(window(prs...))); n <= 3*capacity {
		t.Fatalf("a pass asks %d questions, want more than three passes' worth", n)
	}
	rotate := func(e *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question {
		return mergewindow.AskSequence(e, s.Repo, s)
	}
	for _, fails := range []bool{false, true} {
		judged := judgedWithin(fails, rotate)
		for n := 1; n <= subjects; n++ {
			if !judged[n] && !(fails && n == 2) {
				t.Fatalf("#%d was not judged within %d passes at moving bases (a question answered with an error at every base: %t)", n, bound, fails)
			}
		}
	}
	fixed := judgedWithin(false, func(_ *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question {
		return mergewindow.Needed(s)
	})
	if fixed[subjects] {
		t.Fatalf("with the admission order alone, #%d was judged within %d passes: the test shows no starvation to bound", subjects, bound)
	}
}
