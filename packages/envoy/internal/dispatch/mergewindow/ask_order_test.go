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
	for _, cut := range []int{0, 1, 10, readyQuestions, 64, readyQuestions + 7, 300, len(needed) - 1, len(needed)} {
		cutEval := requireCutAgrees(t, fmt.Sprintf("cut at %d of %d questions", cut, len(needed)), s, whole, func(k int) bool { return k < cut })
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
		requireCutAgrees(t, fmt.Sprintf("every %dth question unanswered", every), s, whole, func(k int) bool { return k%every != 0 })
	}
}

// A subject a question of which is unanswered is not judged, never held by the holders its answered
// questions name: with #3 held by #1 and #2 in a whole pass, a pass without #3's answer about #2
// holds #3 by #1 alone in no verdict, since a consumer reads a hold's holders as the whole list.
func TestASubjectWithAnUnansweredQuestionIsNotHeldByFewer(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)), pull(2, issueAt("ACME", 2)), pull(3, issueAt("ACME", 3)))
	whole := answer(s, edge{headOf(3), headOf(1)}, edge{headOf(3), headOf(2)})
	if _, v := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 3); v.Kind != mergewindow.Held || !slices.Equal(holders(v), []int{1, 2}) {
		t.Fatalf("#3 in the whole pass: %+v, want held by #1 and #2", v)
	}
	needed := mergewindow.Needed(s)
	cutEval := requireCutAgrees(t, "#3's answer about #2 unanswered", s, whole, func(k int) bool {
		return needed[k].Head != headOf(3) || needed[k].Protected != headOf(2)
	})
	if _, v := verdictOf(t, cutEval.Heads, 3); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#3 without its answer about #2: %+v, want not judged", v)
	}
}

// A subject whose own comparison is unanswered takes no verdict from another subject at its head
// (an alias): #31, the upper layer of stack 7, conflicts with the base through its stack, while #33,
// at #31's head on main, is free, so a whole pass judges #31 a base conflict and #33 free. Where
// only #31's own comparisons have the deadline's error, #31 is not judged, not freed by #33.
func TestAnAliasSuppliesNoVerdictForASubjectWhoseComparisonIsUnanswered(t *testing.T) {
	t.Parallel()
	s := window(pull(20, issueAt("ACME", 5)),
		pull(30, issueAt("ACME", 10), layerOf(7, "main")),
		pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
		pull(33, issueAt("ACME", 10), atHead(headOf(31))))
	whole := answer(s)
	own := func(q conflicts.Question) bool { return q.Head == headOf(31) && q.Below == headOf(30) }
	var stacked []conflicts.Question
	for _, q := range mergewindow.QuestionsOf(s, 31) {
		if own(q) {
			stacked = append(stacked, q)
			key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			whole[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictChangeConflictsBase, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
		}
	}
	if len(stacked) == 0 {
		t.Fatalf("#31 asks no question on its stack's lower head: %+v", mergewindow.QuestionsOf(s, 31))
	}
	wholeEval := mergewindow.Evaluate(s, whole)
	if _, v := verdictOf(t, wholeEval.Heads, 31); v.Kind != mergewindow.ConflictsWithBase {
		t.Fatalf("#31 in the whole pass: %+v, want a base conflict", v)
	}
	if _, v := verdictOf(t, wholeEval.Heads, 33); v.Kind != mergewindow.Free {
		t.Fatalf("#33 in the whole pass: %+v, want free", v)
	}
	needed := mergewindow.Needed(s)
	cutEval := requireCutAgrees(t, "#31's own comparisons unanswered", s, whole, func(k int) bool { return !own(needed[k]) })
	if _, v := verdictOf(t, cutEval.Heads, 31); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#31 without its own comparisons: %+v, want not judged", v)
	}
}

// The quality review's witness: an alias's hold supplies no verdict either. #33, at #31's head on
// main and ranked above #31, so the head's only top, conflicts with #20, which is queued, so #33 is
// held at any rank. Where only #31's own comparisons, through #30, are unanswered, #31 is not judged,
// not held by #20 through #33.
func TestAnAliasHoldSuppliesNoVerdictForASubjectWhoseComparisonIsUnanswered(t *testing.T) {
	t.Parallel()
	s := window(pull(20, issueAt("ACME", 5), queued),
		pull(30, issueAt("ACME", 10), layerOf(7, "main")),
		pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
		pull(33, issueAt("ACME", 3), atHead(headOf(31))))
	s.Queue = inQueue(20)
	whole := answer(s, edge{headOf(31), headOf(20)})
	if _, v := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 33); v.Kind != mergewindow.Held {
		t.Fatalf("#33 in the whole pass: %+v, want held by #20", v)
	}
	own := func(q conflicts.Question) bool { return q.Head == headOf(31) && q.Below == headOf(30) }
	if !slices.ContainsFunc(mergewindow.QuestionsOf(s, 31), own) {
		t.Fatalf("#31 asks no question on its stack's lower head: %+v", mergewindow.QuestionsOf(s, 31))
	}
	needed := mergewindow.Needed(s)
	cutEval := requireCutAgrees(t, "#31's own comparisons unanswered", s, whole, func(k int) bool { return !own(needed[k]) })
	if _, v := verdictOf(t, cutEval.Heads, 31); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#31 without its own comparisons: %+v, want not judged", v)
	}
}

// The quality review's witness for the cap: each member of a head waiting on answers is uncertain
// on its own. With one place free and #1 queued, a whole pass judges #31 a base conflict through its
// stack, so #33, at #31's head on main, takes the place alone and #40 waits. Where only #31's own
// comparisons are unanswered, the head may take one place (#33 alone) or two (#31 and #33), so #40
// is not judged rather than freed.
func TestEachUncertainMemberOfAHeadIsAllocatedOnItsOwn(t *testing.T) {
	t.Parallel()
	s := capped(2, inQueue(1), append(queuedPulls(1),
		pull(30, issueAt("ACME", 10), layerOf(7, "main"), changesRequested),
		pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
		pull(33, issueAt("ACME", 10), atHead(headOf(31))),
		pull(40, issueAt("ACME", 40)))...)
	whole := answer(s)
	own := func(q conflicts.Question) bool { return q.Head == headOf(31) && q.Below == headOf(30) }
	for _, q := range mergewindow.QuestionsOf(s, 31) {
		if own(q) {
			key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			whole[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictChangeConflictsBase, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
		}
	}
	wholeEval := mergewindow.Evaluate(s, whole)
	for n, want := range map[int]mergewindow.VerdictKind{31: mergewindow.ConflictsWithBase, 33: mergewindow.Free, 40: mergewindow.WaitsForCap} {
		if _, v := verdictOf(t, wholeEval.Heads, n); v.Kind != want {
			t.Fatalf("#%d in the whole pass: %+v, want %v", n, v, want)
		}
	}
	needed := mergewindow.Needed(s)
	cutEval := requireCutAgrees(t, "#31's own comparisons unanswered", s, whole, func(k int) bool { return !own(needed[k]) })
	if _, v := verdictOf(t, cutEval.Heads, 40); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#40 while #31's own comparisons are unanswered: %+v, want not judged", v)
	}
}

// A head the queue cap may give a place once its answers come keeps every subject at it from a place
// outside the cap's count: with one place free and #1 queued, #3, stacked on #2, shares its head with
// #4, which outranks both, and a whole pass makes #4 wait for the cap. Where only #2's answer about
// #1 is missing, #2 and #3 are not judged, and #4, at #3's head, is not judged rather than freed.
func TestAMemberOfAHeadTheCapMayPlaceIsNotFreedOutsideTheCap(t *testing.T) {
	t.Parallel()
	s := capped(2, inQueue(1), append(queuedPulls(1),
		pull(2, issueAt("ACME", 2), layerOf(5, "main")),
		pull(3, issueAt("ACME", 3), layerOf(5, "b2")),
		pull(4, issueAt("ACME", 1), atHead(headOf(3))))...)
	whole := answer(s)
	if _, v := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 4); v.Kind != mergewindow.WaitsForCap {
		t.Fatalf("#4 in the whole pass: %+v, want waiting for the cap", v)
	}
	needed := mergewindow.Needed(s)
	cutEval := requireCutAgrees(t, "#2's answer about #1 missing", s, whole, func(k int) bool {
		return needed[k].Head != headOf(2) || needed[k].Protected != headOf(1)
	})
	if _, v := verdictOf(t, cutEval.Heads, 4); v.Kind != mergewindow.NotJudged {
		t.Fatalf("#4 while #2's answer about #1 is missing: %+v, want not judged", v)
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
	cutEval := requireCutAgrees(t, "#11's questions unanswered", s, whole, func(k int) bool { return needed[k].Head != headOf(11) })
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
	cutEval := requireCutAgrees(t, "#32's comparison against #20 unanswered", s, whole, func(k int) bool { return needed[k] != alias })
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
	cutEval := requireCutAgrees(t, "#11's questions unanswered", s, whole, func(k int) bool { return needed[k].Head != headOf(11) })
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
		for d := range 4 {
			missing := map[int]bool{}
			for k := range mergewindow.Needed(s) {
				missing[k] = rng.IntN(3+d) == 0
			}
			requireCutAgrees(t, fmt.Sprintf("window %d, cut %d", c, d), s, whole, func(k int) bool { return !missing[k] })
		}
	}
}

// requireCutAgrees evaluates s with whole's answer to each question of Needed(s) whose place k
// answered reports, and the deadline's error for each other one, and fails t unless the cut pass
// judges fewer subjects and never gives another verdict: each subject is not judged or has exactly
// the whole pass's verdict, a hold with every holder the whole pass names included; a subject one
// of whose own questions is unanswered (mergewindow.QuestionsOf) is neither free nor a base
// conflict, a verdict only its own answers can give; and each admission is not judged or the whole
// pass's. It answers the cut pass's evaluation.
func requireCutAgrees(t *testing.T, name string, s mergewindow.Snapshot, whole mergewindow.Answers, answered func(k int) bool) mergewindow.Evaluation {
	t.Helper()
	wholeEval := mergewindow.Evaluate(s, whole)
	cutAnswers := mergewindow.Answers{}
	unanswered := map[conflicts.Question]bool{}
	for k, q := range mergewindow.Needed(s) {
		key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
		a := whole[key]
		if !answered(k) {
			a = deadlineError(q)
			unanswered[q] = true
		}
		cutAnswers[key] = a
	}
	cutEval := mergewindow.Evaluate(s, cutAnswers)
	for _, p := range s.PullRequests {
		n := p.Number
		_, got := verdictOf(t, cutEval.Heads, n)
		_, full := verdictOf(t, wholeEval.Heads, n)
		ownUnanswered := slices.ContainsFunc(mergewindow.QuestionsOf(s, n), func(q conflicts.Question) bool { return unanswered[q] })
		switch {
		case got.Kind == mergewindow.NotJudged:
		case ownUnanswered && (got.Kind == mergewindow.Free || got.Kind == mergewindow.ConflictsWithBase):
			t.Fatalf("%s: #%d, a question of which has the deadline's error, is %v, a verdict only its own answers give", name, n, got.Kind)
		case !reflect.DeepEqual(got, full):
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
// bounded number of passes. Each pass is at a new base, so no answer outlives it, and it sends only
// the first 128 questions of its order, 2 of its 7 requests' worth, which the worker answers. A pass
// sends half its requests in the order the window may admit, and half rotated to start at the first
// subject with a question the last pass did not send (mergewindow.AskSequence), so every one of the
// 30 subjects is judged within 10 passes. A question the pass sent holds no cursor, whatever its
// answer: with #2's question about #1 answered, every pass, with the deadline's error, as the worker
// answers work still in progress at the deadline, or with another error, every other subject is
// still judged within the bound. A pass that sent the admission order alone (mergewindow.Needed)
// never judges the last.
func TestEverySubjectIsJudgedWithinBoundedPassesWhileTheBaseMoves(t *testing.T) {
	t.Parallel()
	const subjects, capacity, bound = 30, 128, 10
	var prs []mergewindow.PullRequest
	for n := 1; n <= subjects; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n)))
	}
	broken := conflicts.Question{Head: headOf(2), Protected: headOf(1)}
	type failure struct {
		name string
		fail func(q conflicts.Question) conflicts.Answer
	}
	failures := []failure{
		{"none", nil},
		{"the deadline's error", deadlineError},
		{"a git error", func(q conflicts.Question) conflicts.Answer {
			return conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion, Error: "git: fatal: could not read the merge"}
		}},
	}
	judgedWithin := func(f failure, order func(e *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question) map[int]bool {
		e := &mergewindow.Evaluator{}
		judged := map[int]bool{}
		for pass := 1; pass <= bound; pass++ {
			s := window(prs...)
			s.BaseSHA = fmt.Sprintf("base %d", pass)
			whole := answer(s)
			answers := mergewindow.Answers{}
			sent := order(e, s)
			sent = sent[:min(capacity, len(sent))]
			for _, q := range sent {
				key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
				answers[key] = whole[key]
				if f.fail != nil && q == broken {
					answers[key] = f.fail(q)
				}
			}
			mergewindow.ResumeAfter(e, s.Repo, s, answers, sent)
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
	for _, f := range failures {
		judged := judgedWithin(f, rotate)
		for n := 1; n <= subjects; n++ {
			if !judged[n] && !(f.fail != nil && n == 2) {
				t.Fatalf("#%d was not judged within %d passes at moving bases (#2's question about #1 answered every pass with %s)", n, bound, f.name)
			}
		}
	}
	fixed := judgedWithin(failures[0], func(_ *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question {
		return mergewindow.Needed(s)
	})
	if fixed[subjects] {
		t.Fatalf("with the admission order alone, #%d was judged within %d passes: the test shows no starvation to bound", subjects, bound)
	}
}

// The rotation moves on inside a subject with more questions than a pass sends, the deep review's
// probe of #12464: #110, the top layer of a ten-layer stack ranked first, asks each of its ten
// layers about each of 32 queued pull requests, 320 questions, and each pass at a new base sends
// its first four requests, 256 questions, every one answered. The cursor resumes at the first
// question the last pass did not send, not at its subject's first, so #200, ready and ranked below
// #110, is judged within 12 passes, as a whole pass judges it.
func TestTheRotationMovesOnInsideASubjectLargerThanAPass(t *testing.T) {
	t.Parallel()
	const sent, bound = 4 * 64, 12
	prs := queuedPulls(func() []int {
		var n []int
		for i := 1; i <= 32; i++ {
			n = append(n, i)
		}
		return n
	}()...)
	for layer := 101; layer <= 110; layer++ {
		base, place := "main", 60+layer
		if layer > 101 {
			base = fmt.Sprintf("b%d", layer-1)
		}
		if layer == 110 {
			place = 1
		}
		prs = append(prs, pull(layer, issueAt("ACME", place), layerOf(9, base)))
	}
	prs = append(prs, pull(200, issueAt("ACME", 20)))
	if q := len(mergewindow.QuestionsOf(window(prs...), 110)); q < sent+64 {
		t.Fatalf("#110 asks %d questions, want more than a pass sends", q)
	}
	e := &mergewindow.Evaluator{}
	asked := 0
	for pass := 1; pass <= bound; pass++ {
		s := window(prs...)
		s.BaseSHA = fmt.Sprintf("base %d", pass)
		whole := answer(s)
		order := mergewindow.AskSequence(e, s.Repo, s)
		order = order[:min(sent, len(order))]
		answers := mergewindow.Answers{}
		for _, q := range order {
			key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			answers[key] = whole[key]
			if q.Head == headOf(200) {
				asked++
			}
		}
		mergewindow.ResumeAfter(e, s.Repo, s, answers, order)
		if _, v := verdictOf(t, mergewindow.Evaluate(s, answers).Heads, 200); v.Kind != mergewindow.NotJudged {
			if _, full := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 200); v.Kind != full.Kind {
				t.Fatalf("#200 at pass %d: %v, want the whole pass's %v", pass, v.Kind, full.Kind)
			}
			return
		}
	}
	t.Fatalf("#200 was not judged within %d passes; %d of its questions were sent", bound, asked)
}
