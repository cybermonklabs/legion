package mergewindow_test

import (
	"fmt"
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

// requireCutAgrees evaluates s with whole's answer to each question of Needed(s) whose place k
// answered reports, and the deadline's error for each other one, and fails t unless the two passes
// agree as a pass cut short must: each subject the cut pass judges has the whole pass's verdict,
// except a hold, which may name fewer holders where a question of the subject is unanswered; a
// subject with an unanswered question is neither free nor a base conflict nor admitted; and each
// admission is the whole pass's. It counts in partialHolds each held subject with an unanswered
// question, and answers the cut pass's evaluation.
func requireCutAgrees(t *testing.T, name string, s mergewindow.Snapshot, whole mergewindow.Answers, answered func(k int) bool, partialHolds *int) mergewindow.Evaluation {
	t.Helper()
	wholeEval := mergewindow.Evaluate(s, whole)
	cutAnswers := mergewindow.Answers{}
	unanswered := map[string]bool{}
	for k, q := range mergewindow.Needed(s) {
		key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
		a := whole[key]
		if !answered(k) {
			a = deadlineError(q)
			unanswered[q.Head] = true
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
		case unanswered[p.Head] && got.Kind == mergewindow.Held && full.Kind == mergewindow.Held &&
			!slices.ContainsFunc(holders(got), func(h int) bool { return !slices.Contains(holders(full), h) }):
			*partialHolds++
		default:
			t.Fatalf("%s: #%d is %+v, want not judged or the whole pass's %+v", name, n, got, full)
		}
		if unanswered[p.Head] && (got.Kind == mergewindow.Free || got.Kind == mergewindow.ConflictsWithBase) {
			t.Fatalf("%s: #%d, a question of which has the deadline's error, is %v", name, n, got.Kind)
		}
	}
	for _, a := range cutEval.Admissions {
		if unanswered[a.Head] && a.Kind == mergewindow.Free {
			t.Fatalf("%s: #%d is admitted while a question of its head has the deadline's error", name, a.Number)
		}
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
// passes. A pass that sent the admission order alone (mergewindow.Needed) never judges the last.
func TestEverySubjectIsJudgedWithinBoundedPassesWhileTheBaseMoves(t *testing.T) {
	t.Parallel()
	const subjects, capacity, bound = 30, 128, 10
	var prs []mergewindow.PullRequest
	for n := 1; n <= subjects; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n)))
	}
	judgedWithin := func(order func(e *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question) map[int]bool {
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
				if k >= capacity {
					answers[key] = deadlineError(q)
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
	rotating := judgedWithin(func(e *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question {
		return mergewindow.AskSequence(e, s.Repo, s)
	})
	for n := 1; n <= subjects; n++ {
		if !rotating[n] {
			t.Fatalf("#%d was not judged within %d passes at moving bases", n, bound)
		}
	}
	fixed := judgedWithin(func(_ *mergewindow.Evaluator, s mergewindow.Snapshot) []conflicts.Question {
		return mergewindow.Needed(s)
	})
	if fixed[subjects] {
		t.Fatalf("with the admission order alone, #%d was judged within %d passes: the test shows no starvation to bound", subjects, bound)
	}
}
