package mergewindow_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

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
	head, v := verdictOf(t, cutEval.Heads, 3)
	if v.Kind != mergewindow.NotJudged {
		t.Fatalf("#3 without its answer about #2: %+v, want not judged", v)
	}
	if head.Conclusion != "failure" || head.Title != "Confirmed hold by #1" {
		t.Fatalf("#3's check after the independent comparison went unread has conclusion %q and title %q, want a completed failure naming its confirmed hold by #1", head.Conclusion, head.Title)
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

// #33 shares #31's head, ranks above it, and conflicts with queued #20. The conflict holds #33
// at any rank but supplies no verdict for #31 when #31's own comparisons through #30 are unanswered.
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

func TestAnUnreadLowerRankedStackCannotFailItsSharedCheck(t *testing.T) {
	t.Parallel()
	s := window(pull(20, issueAt("ACME", 5), queued), pull(21, issueAt("ACME", 6), queued),
		pull(30, issueAt("ACME", 10), layerOf(7, "main")),
		pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
		pull(33, issueAt("ACME", 3), atHead(headOf(31))))
	s.Queue = inQueue(20, 21)
	whole := answer(s)
	known := mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(30), Head: headOf(31), Protected: headOf(20)}
	missing := mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(30), Head: headOf(31), Protected: headOf(21)}
	if _, ok := whole[known]; !ok {
		t.Fatal("fixture did not ask about the stack's conflict with #20")
	}
	if _, ok := whole[missing]; !ok {
		t.Fatal("fixture did not ask about the stack's conflict with #21")
	}
	whole[known] = conflicts.Answer{Question: whole[known].Question, Method: conflicts.MethodVersion, Verdict: conflicts.VerdictConflict, Files: []string{"stack.txt"}}
	for _, verdict := range []conflicts.Verdict{conflicts.VerdictClean, conflicts.VerdictConflict} {
		a := whole[missing]
		a.Verdict = verdict
		whole[missing] = a
		h, higher := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 33)
		if h.Conclusion != "success" || higher.Kind != mergewindow.Free {
			t.Fatalf("with %s answer for #21 the shared check is %q and #33 is %+v, want success and #33 free", verdict, h.Conclusion, higher)
		}
	}

	delete(whole, missing)
	e := mergewindow.Evaluate(s, whole)
	h, lower := verdictOf(t, e.Heads, 31)
	_, higher := verdictOf(t, e.Heads, 33)
	if h.Conclusion != "" || lower.Kind != mergewindow.NotJudged || higher.Kind != mergewindow.Free ||
		!strings.Contains(h.Summary, "#20 merges first") || !strings.Contains(h.Summary, "the conflict of #31 with #21") {
		t.Fatalf("with only the lower stack's comparison missing: check = %q %q, #31 = %+v, #33 = %+v; want pending with both facts and #33 free", h.Conclusion, h.Summary, lower, higher)
	}

	base := whole[known]
	base.Verdict = conflicts.VerdictChangeConflictsBase
	whole[known] = base
	h, lower = verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 31)
	if h.Conclusion != "" || lower.Kind != mergewindow.NotJudged || !strings.Contains(lower.Line, "#31 conflicts with main") {
		t.Fatalf("with a base conflict measured only on the lower-ranked stack: check = %q %q, #31 = %+v; want pending with the conflict in #31's summary", h.Conclusion, h.Title, lower)
	}
}

func TestAnUnreadComparisonKeepsAMeasuredBaseConflictVisible(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)), pull(2, issueAt("ACME", 2)), pull(3, issueAt("ACME", 3)))
	a := answer(s)
	measured := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(3), Protected: headOf(1)}
	missing := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(3), Protected: headOf(2)}
	if _, ok := a[measured]; !ok {
		t.Fatal("fixture did not ask the comparison that measures #3's base conflict")
	}
	if _, ok := a[missing]; !ok {
		t.Fatal("fixture did not ask #3's independent comparison with #2")
	}
	const title = "#3 conflicts with main: GitHub holds it until main is merged in"
	answerToMissing := a[missing]
	delete(a, missing)
	h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 3)
	if h.Conclusion != "" || v.Kind != mergewindow.NotJudged {
		t.Fatalf("without a measured base conflict: check = %q %q, #3 = %+v, want pending", h.Conclusion, h.Title, v)
	}

	a[measured] = conflicts.Answer{Question: a[measured].Question, Method: conflicts.MethodVersion, Verdict: conflicts.VerdictChangeConflictsBase, Files: []string{"base.txt"}}
	for range 3 {
		h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 3)
		if h.Conclusion != "success" || h.Title != title || v.Kind != mergewindow.NotJudged ||
			!strings.Contains(h.Summary, "conflicts with main") || !strings.Contains(h.Summary, "the conflict of #3 with #2") {
			t.Fatalf("with a measured base conflict: check = %q %q, #3 = %+v, want GitHub to hold and the summary to name both facts", h.Conclusion, h.Summary, v)
		}
	}

	a[missing] = answerToMissing
	h, v = verdictOf(t, mergewindow.Evaluate(s, a).Heads, 3)
	if v.Kind != mergewindow.ConflictsWithBase || h.Conclusion != "success" || h.Title != title {
		t.Fatalf("after restoring the comparison: check = %q %q, #3 = %+v, want the same check with a settled base conflict", h.Conclusion, h.Title, v)
	}
}

func sharedStackComparisons(stackRank, directRank int, stackEdit, directEdit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	s := window(pull(20, issueAt("ACME", 5), queued), pull(21, issueAt("ACME", 6), queued),
		pull(30, issueAt("ACME", stackRank), layerOf(7, "main")),
		pull(31, issueAt("ACME", stackRank), layerOf(7, "b30"), stackEdit),
		pull(33, issueAt("ACME", directRank), atHead(headOf(31)), directEdit))
	s.Queue = inQueue(20, 21)
	return s
}

func setSharedStackComparison(t *testing.T, s mergewindow.Snapshot, answers mergewindow.Answers, below string, holder int, verdict conflicts.Verdict) {
	t.Helper()
	key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: below, Head: headOf(31), Protected: headOf(holder)}
	a, ok := answers[key]
	if !ok {
		t.Fatalf("fixture did not ask the comparison %+v", key)
	}
	if verdict == "" {
		delete(answers, key)
		return
	}
	a.Verdict = verdict
	answers[key] = a
}

func TestSharedCheckRequiresMeasuredHoldsForTheSubjectsThatDecideIt(t *testing.T) {
	t.Parallel()
	unchanged := func(*mergewindow.PullRequest) {}
	reviewsUnread := func(p *mergewindow.PullRequest) {
		p.Approvals, p.Unread = nil, []string{mergewindow.UnreadReviews}
	}
	rankUnread := func(p *mergewindow.PullRequest) {
		p.Rank = mergewindow.DeliveryRank{Unread: "the delivery rank of #33"}
	}
	for _, row := range []struct {
		name              string
		directRank        int
		stack, direct     func(*mergewindow.PullRequest)
		stack21, direct20 conflicts.Verdict
		direct21          conflicts.Verdict
		want              string
	}{
		{"only lower stack held", 3, unchanged, unchanged, "", conflicts.VerdictClean, conflicts.VerdictClean, ""},
		{"one tied top free", 10, unchanged, unchanged, "", conflicts.VerdictClean, conflicts.VerdictClean, ""},
		{"one tied top without enough evidence", 10, unchanged, unchanged, "", conflicts.VerdictClean, "", ""},
		{"all tied tops measured despite unread comparisons", 10, unchanged, unchanged, "", conflicts.VerdictConflict, "", "failure"},
		{"one complete hold and one partial hold decide a tie", 10, unchanged, unchanged, "", conflicts.VerdictConflict, conflicts.VerdictClean, "failure"},
		{"all tied tops completely held", 10, unchanged, unchanged, conflicts.VerdictClean, conflicts.VerdictConflict, conflicts.VerdictClean, "failure"},
		{"only lower member unread", 30, unchanged, unchanged, "", conflicts.VerdictClean, "", "failure"},
		{"only ranked ready member held", 3, unchanged, changesRequested, "", conflicts.VerdictClean, conflicts.VerdictClean, "failure"},
		{"no member ready and a measured hold", 3, changesRequested, changesRequested, "", conflicts.VerdictClean, conflicts.VerdictClean, "failure"},
		{"sibling may outrank after its reviews are read", 3, unchanged, reviewsUnread, "", conflicts.VerdictClean, conflicts.VerdictClean, ""},
		{"sibling stays lower after its reviews are read", 30, unchanged, reviewsUnread, "", conflicts.VerdictClean, conflicts.VerdictClean, "failure"},
		{"the unread sibling rank could decide the check", 10, unchanged, rankUnread, "", conflicts.VerdictClean, conflicts.VerdictClean, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := sharedStackComparisons(10, row.directRank, row.stack, row.direct)
			a := answer(s)
			setSharedStackComparison(t, s, a, headOf(30), 20, conflicts.VerdictConflict)
			setSharedStackComparison(t, s, a, headOf(30), 21, row.stack21)
			setSharedStackComparison(t, s, a, "", 20, row.direct20)
			setSharedStackComparison(t, s, a, "", 21, row.direct21)
			h, _ := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 31)
			if h.Conclusion != row.want {
				t.Fatalf("head check = %q %q, want conclusion %q\n%s", h.Conclusion, h.Title, row.want, h.Summary)
			}
			if row.want == "" && !strings.HasPrefix(h.Title, "Not judged: ") {
				t.Errorf("pending title = %q, want the missing input named", h.Title)
			}
			if row.stack21 == "" && row.direct21 == "" && strings.Contains(h.Summary, "#21 merges first") {
				t.Errorf("an unread comparison was published as a hold by #21:\n%s", h.Summary)
			}
		})
	}
}

func TestSharedCheckKeepsEachMembersMeasuredBaseConflict(t *testing.T) {
	t.Parallel()
	unchanged := func(*mergewindow.PullRequest) {}
	for _, row := range []struct {
		name        string
		directRank  int
		stack20     conflicts.Verdict
		direct20    conflicts.Verdict
		unreadBelow string
		want        string
	}{
		{"lower stack measured and top sibling unread", 3, conflicts.VerdictChangeConflictsBase, conflicts.VerdictClean, "", ""},
		{"tied stack measured and sibling unread", 10, conflicts.VerdictChangeConflictsBase, conflicts.VerdictClean, "", ""},
		{"direct sibling measured and stack unread", 3, conflicts.VerdictClean, conflicts.VerdictChangeConflictsBase, headOf(30), ""},
		{"every member independently blocked by its base", 3, conflicts.VerdictChangeConflictsBase, conflicts.VerdictChangeConflictsBase, "", "success"},
		{"no measured base evidence", 3, conflicts.VerdictClean, conflicts.VerdictClean, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := sharedStackComparisons(10, row.directRank, unchanged, unchanged)
			a := answer(s)
			setSharedStackComparison(t, s, a, headOf(30), 20, row.stack20)
			setSharedStackComparison(t, s, a, "", 20, row.direct20)
			setSharedStackComparison(t, s, a, row.unreadBelow, 21, "")
			e := mergewindow.Evaluate(s, a)
			h, stack := verdictOf(t, e.Heads, 31)
			_, direct := verdictOf(t, e.Heads, 33)
			if h.Conclusion != row.want {
				t.Errorf("head check = %q %q, want conclusion %q", h.Conclusion, h.Title, row.want)
			}
			for _, member := range []struct {
				v    mergewindow.PullRequestVerdict
				want bool
			}{{stack, row.stack20 == conflicts.VerdictChangeConflictsBase}, {direct, row.direct20 == conflicts.VerdictChangeConflictsBase}} {
				if strings.Contains(member.v.Line, "conflicts with main") != member.want {
					t.Errorf("#%d summary = %q, want measured base conflict present = %v", member.v.Number, member.v.Line, member.want)
				}
			}
		})
	}
}

// With one place free and #1 queued, a whole pass finds a base conflict for #31 through its stack.
// #33, at #31's head on main, takes the place alone and #40 waits. With #31's comparisons
// unanswered, the head may take one place (#33) or two (#31 and #33). The cap cannot judge #40.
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

// With a cap of four and #20 queued, a whole pass frees #30 and #32 at the lower head of stack 7
// and #31 at the upper one. #40 waits. If #32's comparison against #20 times out, #31 cannot be
// freed above it. The cap does not judge #40, even with all its answers, because the stack may
// take the places it needs.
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
				stack++
				change = append(change, layerOf(stack, fmt.Sprintf("b%d", i-1)))
			case r < 3 && i > 1:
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

type askCase struct {
	name      string
	s         mergewindow.Snapshot
	edges     []edge
	budget    int
	cut       int
	moveEvery int
	failing   conflicts.Question
	fail      func(conflicts.Question) conflicts.Answer
	passes    int
	every     []int
	tail      int
	random    bool
	judgedAt  map[int]int
}

func gitError(q conflicts.Question) conflicts.Answer {
	return conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion, Error: "git: fatal: could not read the merge"}
}

func runAskCase(t *testing.T, c askCase) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: panicked: %v", c.name, r)
		}
	}()
	sets := map[int][]conflicts.Question{}
	for _, p := range c.s.PullRequests {
		if qs := mergewindow.QuestionsOf(c.s, p.Number); len(qs) > 0 {
			sets[p.Number] = qs
		}
	}
	subjects := len(sets)
	if subjects == 0 {
		return
	}
	key := func(base string, q conflicts.Question) mergewindow.ConflictKey {
		return mergewindow.ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}
	}
	failsOn := func(qs []conflicts.Question) bool { return c.fail != nil && slices.Contains(qs, c.failing) }
	capacity := c.budget
	if c.fail != nil {
		capacity--
	}
	first, top := map[int]bool{}, map[int]bool{}
	ahead := 0
	for _, n := range mergewindow.FirstTier(c.s) {
		if len(sets[n]) > capacity {
			continue
		}
		first[n] = true
		ahead += len(sets[n])
		if ahead <= capacity {
			top[n] = true
		}
	}
	room := capacity - ahead
	e := &mergewindow.Evaluator{}
	rng := rand.New(rand.NewPCG(uint64(len(c.name)), 12464))
	memo := mergewindow.Answers{}
	base := 0
	lastJudged, firstJudged := map[int]int{}, map[int]int{}
	sentAt := map[conflicts.Question]int{}
	for pass := 1; pass <= c.passes; pass++ {
		if pass == 1 || c.moveEvery > 0 && (pass-1)%c.moveEvery == 0 {
			base++
			memo = mergewindow.Answers{}
		}
		s := c.s
		s.BaseSHA = fmt.Sprintf("base %d", base)
		whole := answer(s, c.edges...)
		order := mergewindow.AskSequence(e, s.Repo, s, memo)
		sent := order[:min(len(order), c.budget+c.cut)]
		reached := map[int]bool{}
		if c.random {
			for _, k := range rng.Perm(len(sent))[:min(c.budget, len(sent))] {
				reached[k] = true
			}
		}
		held := maps.Clone(memo)
		for k, q := range sent {
			a := whole[key(s.BaseSHA, q)]
			switch {
			case c.random && !reached[k], !c.random && k >= c.budget-c.tail && k < len(sent)-c.tail:
				a = deadlineError(q)
			case c.fail != nil && q == c.failing:
				a = c.fail(q)
			}
			held[key(s.BaseSHA, q)] = a
			if a.Verdict != conflicts.VerdictError {
				memo[key(s.BaseSHA, q)] = a
			}
			if _, ok := sentAt[q]; !ok {
				sentAt[q] = pass
			}
		}
		mergewindow.Served(e, s.Repo, s, held, sent, len(order))
		needed := mergewindow.Needed(s)
		requireCutAgrees(t, fmt.Sprintf("%s, pass %d", c.name, pass), s, whole, func(k int) bool {
			_, ok := memo[key(s.BaseSHA, needed[k])]
			return ok
		})
		for n, qs := range sets {
			if !slices.ContainsFunc(qs, func(q conflicts.Question) bool { _, ok := memo[key(s.BaseSHA, q)]; return !ok }) {
				lastJudged[n] = pass
				if firstJudged[n] == 0 {
					firstJudged[n] = pass
				}
			}
			switch {
			case failsOn(qs), c.random:
			case (top[n] || slices.Contains(c.every, n)) && pass > 1 && lastJudged[n] != pass && (c.fail == nil || pass > 2 && lastJudged[n] < pass-1):
				t.Fatalf("%s: #%d, %d questions in the first tier within the budget of %d, was not judged at pass %d",
					c.name, n, len(qs), c.budget, pass)
			case c.judgedAt[n] == pass && lastJudged[n] != pass:
				t.Fatalf("%s: #%d was not judged at pass %d", c.name, n, pass)
			case !first[n] && len(qs) <= room && pass >= subjects && pass-lastJudged[n] >= subjects:
				t.Fatalf("%s: #%d, whose %d questions fit the room of %d the first tier leaves, was judged in none of passes %d to %d (S = %d)",
					c.name, n, len(qs), room, pass-subjects+1, pass, subjects)
			}
		}
	}
	if c.random {
		total := len(mergewindow.Needed(c.s))
		bound := (total+c.budget-1)/c.budget + 1
		if c.moveEvery != 0 || bound > c.passes {
			return
		}
		for n, qs := range sets {
			if j := firstJudged[n]; !failsOn(qs) && (j == 0 || j > bound) {
				t.Fatalf("%s: #%d was first judged at pass %d, want within %d at one base, %d questions at %d a pass, answered in any order",
					c.name, n, j, bound, total, c.budget)
			}
		}
		return
	}
	for n, qs := range sets {
		if first[n] || room <= 0 || len(qs) <= room || failsOn(qs) {
			continue
		}
		bound := subjects * ((len(qs)+room-1)/room + 1)
		if bound > c.passes {
			continue
		}
		if c.moveEvery == 0 {
			if j := firstJudged[n]; j == 0 || j > bound {
				t.Fatalf("%s: #%d, %d questions over the room of %d, was first judged at pass %d, want within %d", c.name, n, len(qs), room, j, bound)
			}
			continue
		}
		for _, q := range qs {
			if p, ok := sentAt[q]; !ok || p > bound {
				t.Fatalf("%s: #%d, %d questions over the room of %d: its question %+v was first sent at pass %d, want within %d", c.name, n, len(qs), room, q, p, bound)
			}
		}
	}
}

func numbers1To(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// The order a pass asks its questions in serves every subject (runAskCase): least recently served
// first, a subject that fits the budget whole, a larger one split on its turn from where its last
// turn ended. The random windows vary the budget, cuts, failing questions and base moves.
func TestTheAskOrderServesEverySubject(t *testing.T) {
	t.Parallel()
	thirty := func() mergewindow.Snapshot {
		var prs []mergewindow.PullRequest
		for n := 1; n <= 30; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n)))
		}
		return window(prs...)
	}
	stack110 := func() mergewindow.Snapshot {
		prs := queuedPulls(numbers1To(32)...)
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
		return window(append(prs, pull(200, issueAt("ACME", 20)))...)
	}
	holders := func(n int, ready ...int) mergewindow.Snapshot {
		prs := queuedPulls(numbers1To(n)...)
		for k, r := range ready {
			prs = append(prs, pull(r, issueAt("ACME", 1+k)))
		}
		return window(prs...)
	}
	twoBelowBudget := holders(200, 1001, 1002)
	if a, b := len(mergewindow.QuestionsOf(twoBelowBudget, 1001)), len(mergewindow.QuestionsOf(twoBelowBudget, 1002)); a != 200 || b != 201 {
		t.Fatalf("the near-budget seed's subjects ask %d and %d questions, want 200 and 201", a, b)
	}
	tail := holders(134, 1135, 1136)
	if q := len(mergewindow.QuestionsOf(tail, 1135)); q != 134 {
		t.Fatalf("the tail seed's first subject asks %d questions, want 134", q)
	}
	lowCapacity := holders(63, 132, 131)
	if a, b := len(mergewindow.QuestionsOf(lowCapacity, 131)), len(mergewindow.QuestionsOf(lowCapacity, 132)); a != 64 || b != 63 {
		t.Fatalf("the capacity-63 seed's subjects ask %d and %d questions, want 64 and 63", a, b)
	}
	twoOf64 := window(append(queuedPulls(numbers1To(64)...), pull(141, issueAt("ACME", 1), changesRequested), pull(142, issueAt("ACME", 2), changesRequested))...)
	if a, b := len(mergewindow.QuestionsOf(twoOf64, 141)), len(mergewindow.QuestionsOf(twoOf64, 142)); a != 64 || b != 64 {
		t.Fatalf("the two-of-64 seed's subjects ask %d and %d questions, want 64 and 64", a, b)
	}
	sixteen := window(func() []mergewindow.PullRequest {
		var prs []mergewindow.PullRequest
		for n := 1; n <= 200; n++ {
			if n <= 16 {
				prs = append(prs, pull(n, issueAt("ACME", n)))
			} else {
				prs = append(prs, pull(n, issueAt("ACME", n), changesRequested))
			}
		}
		return prs
	}()...)
	if n := len(mergewindow.Needed(sixteen)); n != 3064 {
		t.Fatalf("the 16/184 probe asks %d questions a pass, want 3,064", n)
	}
	cliff := window(append(queuedPulls(numbers1To(32)...),
		pull(50, issueAt("ACME", 60), layerOf(5, "main"), changesRequested),
		pull(51, issueAt("ACME", 1), layerOf(5, "b50")),
		pull(52, issueAt("ACME", 2)))...)
	if a, b := len(mergewindow.QuestionsOf(cliff, 51)), len(mergewindow.QuestionsOf(cliff, 52)); a != 64 || b != 33 || !slices.Equal(mergewindow.FirstTier(cliff), []int{51, 52}) {
		t.Fatalf("the cliff seed asks %d and %d questions with first tier %v, want 64 and 33 with [51 52]", a, b, mergewindow.FirstTier(cliff))
	}
	untaken := func(ineligible int) mergewindow.Snapshot {
		prs := queuedPulls(1)
		bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1000: {Take: true}}}
		for n := 2; n < 2+ineligible; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n)))
			bot.Takes[n] = mergewindow.BotTake{Take: false}
		}
		s := window(append(prs, pull(1000, issueAt("ACME", 1000)))...)
		s.Bot = bot
		return s
	}
	if q, tier := len(mergewindow.QuestionsOf(untaken(64), 1000)), mergewindow.FirstTier(untaken(64)); q != 1 || !slices.Contains(tier, 1000) {
		t.Fatalf("the bot-takes seed's #1000 asks %d questions in first tier %v, want 1, in it", q, tier)
	}
	h21 := conflicts.Question{Head: headOf(2), Protected: headOf(1)}
	seeds := []askCase{
		{name: "fixed-order starvation, 30 subjects, budget 128", s: thirty(), budget: 128, moveEvery: 1, passes: 40},
		{name: "persistent deadline error on (h2, h1)", s: thirty(), budget: 128, moveEvery: 1, failing: h21, fail: deadlineError, passes: 40},
		{name: "persistent git error on (h2, h1)", s: thirty(), budget: 128, moveEvery: 1, failing: h21, fail: gitError, passes: 40},
		{name: "#110 with 320 questions and #200, budget 256", s: stack110(), budget: 256, moveEvery: 1, passes: 40},
		{name: "#110 with 320 questions and #200, budget 256, one base", s: stack110(), budget: 256, passes: 40},
		{name: "200 holders, subjects of 200 and 201 answers, budget 256", s: twoBelowBudget, budget: 256, moveEvery: 1, passes: 12},
		{name: "oversized tail, #1135 with 134 questions, budget 256", s: tail, budget: 256, cut: 64, moveEvery: 1, passes: 12},
		{name: "oversized tail, #1135 with 134 questions, budget 128", s: tail, budget: 128, moveEvery: 1, passes: 12},
		{name: "oversized tail, #1135 with 134 questions, budget 128, one base", s: tail, budget: 128, passes: 12},
		{name: "#131 needs 64, #132 needs 63, capacity 63", s: lowCapacity, budget: 63, cut: 1, moveEvery: 1, passes: 11},
		{name: "two subjects of 64, 63 answers and a late one each pass", s: twoOf64, budget: 63, cut: 1, moveEvery: 1, passes: 11},
		{name: "two subjects of 64, capacity 63, one base", s: twoOf64, budget: 63, cut: 1, passes: 11},
		{name: "16 ready and 184 not ready, the worker answers 766", s: sixteen, budget: 766, cut: 64, moveEvery: 1, passes: 20},
		{name: "ready subjects of 64 and 33, the worker answers 63", s: cliff, budget: 63, cut: 1, moveEvery: 1, passes: 11},
		{name: "62 answers to #51's stack and one to the tail, out of order, at 63 a pass", s: cliff, budget: 63, cut: 200, tail: 1, moveEvery: 1, passes: 12},
		{name: "63 verdicts and a git error at the stack's last question, at 64 a pass", s: cliff, budget: 64, cut: 64, moveEvery: 1, passes: 12,
			failing: mergewindow.QuestionsOf(cliff, 51)[63], fail: gitError, judgedAt: map[int]int{52: 2}},
		{name: "64 ready the bot will not take above #1000, which it takes, one request a pass", s: untaken(64), budget: 64, moveEvery: 1, passes: 6, every: []int{1000}},
		{name: "63 ready the bot will not take above #1000, one request a pass (control)", s: untaken(63), budget: 64, moveEvery: 1, passes: 6, every: []int{1000}},
	}
	for _, c := range seeds {
		t.Run(c.name, func(t *testing.T) { runAskCase(t, c) })
	}
	rng := rand.New(rand.NewPCG(12464, 7964))
	for r := range 120 {
		n := 3 + rng.IntN(12)
		prs := queuedPulls(numbers1To(rng.IntN(40))...)
		var queuedNumbers []int
		for _, p := range prs {
			queuedNumbers = append(queuedNumbers, p.Number)
		}
		stack := 0
		for i := 100; i < 100+n; i++ {
			var change []func(*mergewindow.PullRequest)
			if rng.IntN(5) == 0 {
				change = append(change, changesRequested)
			}
			switch x := rng.IntN(10); {
			case x < 2 && i > 100:
				stack++
				change = append(change, layerOf(stack, fmt.Sprintf("b%d", i-1)))
			case x < 3 && i > 100:
				change = append(change, atHead(headOf(i-1)))
			}
			prs = append(prs, pull(i, issueAt("ACME", 1+rng.IntN(n)), change...))
		}
		s := capped(rng.IntN(n+1), inQueue(queuedNumbers...), prs...)
		var edges []edge
		needed := mergewindow.Needed(s)
		for _, q := range needed {
			if rng.IntN(5) == 0 {
				edges = append(edges, edge{q.Head, q.Protected})
			}
		}
		c := askCase{name: fmt.Sprintf("random window %d", r), s: s, edges: edges,
			budget: []int{1, 31, 63, 64, 96, 128, 256}[rng.IntN(7)], cut: rng.IntN(65), moveEvery: []int{0, 1, 3}[rng.IntN(3)],
			random: rng.IntN(3) == 0}
		if len(needed) > 0 && rng.IntN(3) == 0 {
			c.failing = needed[rng.IntN(len(needed))]
			c.fail = []func(conflicts.Question) conflicts.Answer{deadlineError, gitError}[rng.IntN(2)]
		}
		largest := 1
		for _, p := range s.PullRequests {
			largest = max(largest, len(mergewindow.QuestionsOf(s, p.Number)))
		}
		c.passes = min(80, (n+len(queuedNumbers))*((largest+c.budget-1)/c.budget+2))
		t.Run(c.name, func(t *testing.T) { runAskCase(t, c) })
	}
}

// The queue cap judges a head that many subjects wait on: 62, 63 and 64 pull requests at one head,
// one comparison of theirs unanswered, with one place free. The cap must not fail, whatever the
// number, and the pass judges each as a whole pass does or not at all (requireCutAgrees).
// When #30 also conflicts with the base, a whole pass gives #33 the only place and #40 waits.
// With #31's comparisons unanswered, the cap cannot judge #40.
func TestTheQueueCapJudgesHeadsManySubjectsWaitOn(t *testing.T) {
	t.Parallel()
	for _, many := range []int{62, 63, 64} {
		t.Run(fmt.Sprintf("%d subjects at one head", many), func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%d subjects at one head: panicked: %v", many, r)
				}
			}()
			prs := append(queuedPulls(1), pull(100, issueAt("ACME", 10)))
			for k := 1; k < many; k++ {
				prs = append(prs, pull(100+k, issueAt("ACME", 10), atHead(headOf(100))))
			}
			prs = append(prs, pull(300, issueAt("ACME", 40)))
			s := capped(2, inQueue(1), prs...)
			whole := answer(s)
			needed := mergewindow.Needed(s)
			shared := func(q conflicts.Question) bool { return q.Head == headOf(100) && q.Protected == headOf(1) }
			if !slices.ContainsFunc(needed, shared) {
				t.Fatalf("no pass asks the comparison of %s with %s", headOf(100), headOf(1))
			}
			requireCutAgrees(t, fmt.Sprintf("%d subjects, the shared comparison unanswered", many), s, whole, func(k int) bool { return !shared(needed[k]) })
		})
	}
	t.Run("enough room, #30 and #31 both conflict with the base", func(t *testing.T) {
		s := capped(2, inQueue(1), append(queuedPulls(1),
			pull(30, issueAt("ACME", 10), layerOf(7, "main")),
			pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
			pull(33, issueAt("ACME", 10), atHead(headOf(31))),
			pull(40, issueAt("ACME", 40)))...)
		whole := answer(s)
		own := func(q conflicts.Question) bool { return q.Head == headOf(31) && q.Below == headOf(30) }
		for k, a := range whole {
			if own(a.Question) || a.Question.Head == headOf(30) {
				whole[k] = conflicts.Answer{Question: a.Question, Verdict: conflicts.VerdictChangeConflictsBase, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
			}
		}
		if _, v := verdictOf(t, mergewindow.Evaluate(s, whole).Heads, 40); v.Kind != mergewindow.WaitsForCap {
			t.Fatalf("#40 in the whole pass: %+v, want waiting for the cap", v)
		}
		needed := mergewindow.Needed(s)
		cutEval := requireCutAgrees(t, "#31's own comparisons unanswered", s, whole, func(k int) bool { return !own(needed[k]) })
		if _, v := verdictOf(t, cutEval.Heads, 40); v.Kind == mergewindow.Free {
			t.Fatalf("#40 while #31's own comparisons are unanswered: %+v, want not judged", v)
		}
	})
}

// With a budget of 128, ready #53 has two unready lower layers and asks 96 questions. Ready #60 asks
// 33 questions, so a pass sends #53's 96 first. Only the pass's own deadline can change the budget.
// The next budget counts usable verdicts, wherever they occur among the questions sent.
//   - 62 verdicts and the last question sent, the rest the deadline's errors: the next budget falls
//     to 63, and the next pass sends #60's 33 first.
//   - 63 verdicts, 65 git errors and deadline errors for the rest: the next budget falls to 63 too.
//   - every answer but a fast HTTP 503 on the second request, which leaves its 64 questions with no
//     answer and no deadline error: the budget stays 128, and #53's 96 still go first.
func TestAnOutOfOrderPassSetsThePaceByItsAnswers(t *testing.T) {
	t.Parallel()
	s := window(append(queuedPulls(numbers1To(32)...),
		pull(51, issueAt("ACME", 60), layerOf(5, "main"), changesRequested),
		pull(52, issueAt("ACME", 61), layerOf(5, "b51"), changesRequested),
		pull(53, issueAt("ACME", 1), layerOf(5, "b52")),
		pull(60, issueAt("ACME", 2)))...)
	if a, b := len(mergewindow.QuestionsOf(s, 53)), len(mergewindow.QuestionsOf(s, 60)); a != 96 || b != 33 {
		t.Fatalf("#53 and #60 ask %d and %d questions, want 96 and 33", a, b)
	}
	ready := func(order []conflicts.Question) []conflicts.Question {
		return slices.DeleteFunc(slices.Clone(order), func(q conflicts.Question) bool {
			return !slices.Contains(mergewindow.QuestionsOf(s, 53), q) && !slices.Contains(mergewindow.QuestionsOf(s, 60), q)
		})
	}
	pass := func(e *mergewindow.Evaluator, base string, reply func(k int, sent []conflicts.Question) string) []conflicts.Question {
		at := s
		at.BaseSHA = base
		whole := answer(at)
		order := mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{})
		held := mergewindow.Answers{}
		for k, q := range order {
			key := mergewindow.ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}
			switch reply(k, order) {
			case "ok":
				held[key] = whole[key]
			case "git":
				held[key] = gitError(q)
			case "late":
				held[key] = deadlineError(q)
			}
		}
		mergewindow.Served(e, at.Repo, at, held, order, len(order))
		return order
	}
	for _, c := range []struct {
		name   string
		reply  func(k int, sent []conflicts.Question) string
		budget int
		first  []conflicts.Question
	}{
		{"62 verdicts and the last question sent", func(k int, sent []conflicts.Question) string {
			if k < 62 || k == len(sent)-1 {
				return "ok"
			}
			return "late"
		}, 63, mergewindow.QuestionsOf(s, 60)},
		{"63 verdicts, 65 git errors and deadline errors for the rest", func(k int, _ []conflicts.Question) string {
			switch {
			case k < 63:
				return "ok"
			case k < 128:
				return "git"
			}
			return "late"
		}, 63, mergewindow.QuestionsOf(s, 60)},
		{"a fast HTTP 503 on the second request and no deadline error", func(k int, _ []conflicts.Question) string {
			if k >= 64 && k < 128 {
				return "none"
			}
			return "ok"
		}, 128, mergewindow.QuestionsOf(s, 53)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &mergewindow.Evaluator{}
			for p := range 2 {
				pass(e, fmt.Sprintf("warm %d", p), func(k int, _ []conflicts.Question) string {
					if k < 128 {
						return "ok"
					}
					return "late"
				})
			}
			at := s
			at.BaseSHA = "cut"
			sets := ready(mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{}))
			if len(sets) != 129 || !slices.Equal(sets[:96], mergewindow.QuestionsOf(s, 53)) {
				t.Fatalf("at a budget of 128 the pass sends #53's and #60's %d questions, #53's first: %v, want 129, #53's 96 first", len(sets), sets[:min(3, len(sets))])
			}
			pass(e, "cut", c.reply)
			if budget, paced := mergewindow.Budget(e, s.Repo); !paced || budget != c.budget {
				t.Fatalf("after the pass the budget is %d (paced %t), want %d", budget, paced, c.budget)
			}
			next := pass(e, "next", func(k int, _ []conflicts.Question) string { return "ok" })
			if !slices.Equal(next[:len(c.first)], c.first) {
				t.Fatalf("the next pass sends %v first, want the %d questions of %s", next[:min(3, len(next))], len(c.first), c.first[0].Head)
			}
		})
	}
}
