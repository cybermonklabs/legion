package mergebot_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// halfDeparture is the departure a split recorded for one pull request, and whether its issue was
// told.
type halfDeparture struct {
	found              bool
	reason, head, test string
	told               bool
}

func readHalfDeparture(t *testing.T, r *stagingRig, split uuid.UUID, number int) halfDeparture {
	t.Helper()
	var d halfDeparture
	var count int
	if err := r.p.QueryRow(t.Context(), `select count(*),coalesce(max(l.reason),''),coalesce(max(l.head),''),coalesce(max(l.test),''),coalesce(bool_or(t.repo is not null),false)
		from merge_bot_staging_left l left join merge_bot_tells t on t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head
		where l.repo=$1 and l.staging=$2 and l.number=$3`, stagingRepo, split, number).Scan(&count, &d.reason, &d.head, &d.test, &d.told); err != nil {
		t.Fatal(err)
	}
	d.found = count == 1
	return d
}

// requireHalfDeparture fails t unless split recorded a told not_ready departure of number at head
// whose cause, its test, is want.
func requireHalfDeparture(t *testing.T, r *stagingRig, split uuid.UUID, number int, head, want string) {
	t.Helper()
	if d := readHalfDeparture(t, r, split, number); !d.found || d.reason != mergebot.LeftNotReady || d.head != head || d.test != want || !d.told {
		t.Fatalf("split %s recorded %+v for #%d; want a told not_ready departure at %s with %q; %s", split, d, number, head, want, r.logs.String())
	}
}

// halfChild is the staging started from a half of split, failing t if none started.
func halfChild(t *testing.T, r *stagingRig, split uuid.UUID) mergebot.Staging {
	t.Helper()
	all := r.all(t)
	i := slices.IndexFunc(all, func(s mergebot.Staging) bool { return s.HalfOf == split })
	if i < 0 {
		t.Fatalf("no half of split %s started: %+v; %s", split, all, r.logs.String())
	}
	return all[i]
}

func stagingNumbers(members []mergebot.Member) []int {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	return numbers
}

func consumedHalves(t *testing.T, r *stagingRig, split uuid.UUID) []int {
	t.Helper()
	var consumed []int
	if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	return consumed
}

// recordBuiltGroup records the group Build makes of in, as the bot does after a window pass, with
// the in-flight and pending staging members the store reads, and answers whether RecordGroup made
// a row; r's group is the one it built.
func recordBuiltGroup(t *testing.T, r *stagingRig, in mergebot.Input) bool {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	in.Repo, in.ID, in.Now, in.Mode, in.Size = stagingRepo, uuid.Must(uuid.NewV7()), now, mergebot.ModeStage, 4
	in.Evaluation.Judgement, in.Evaluation.PassAt = storetest.Judgement(t, r.p, now), now
	r.recordWindowDecision(t, in.Repo, in.Evaluation.InputFingerprint, now, in.Evaluation.Judgement)
	in.Results = map[int]mergebot.IssueResults{}
	for _, a := range in.Evaluation.Admissions {
		in.Results[a.Number] = mergebot.IssueResults{Read: true}
	}
	evidence, err := r.s.StagingEvidenceNumbers(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	in.EvidenceFor = evidence
	g := mergebot.Build(in)
	recorded, err := r.s.RecordGroup(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	r.group = g
	return recorded
}

// omitTwo is r's window pass in which the window gave #2 at head-2 a verdict of kind, with line
// as #2's line, and did not admit #2.
func omitTwo(r *stagingRig, kind mergewindow.VerdictKind, line string) mergebot.Input {
	in := r.readiness
	in.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(in.Evaluation.Admissions), func(a mergewindow.Admission) bool { return a.Number == 2 })
	in.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-2", Conclusion: "failure",
		PullRequests: []mergewindow.PullRequestVerdict{{Number: 2, Kind: kind, Line: line}}}}
	return in
}

func notJudgedLine(unread string) string { return "#2 is not judged. Not read: " + unread + "." }

// A half of a split starts without a member that the latest group holds no row for, because the
// merge window did not admit it: it could not judge it, or it conflicts with main. That member
// leaves the split, with the window's line for it at its head as the cause, and its issue is told
// (R8). A member that merged meanwhile is not told.
func TestStagingHalfTellsAMemberTheWindowDidNotAdmit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		kind   mergewindow.VerdictKind
		line   string
		merged bool
	}{
		{"not judged", mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"), false},
		{"conflicts with main", mergewindow.ConflictsWithBase, "#2 conflicts with main: GitHub holds it until main is merged into it, and the window judges it then.", false},
		{"merged", mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
			if !recordBuiltGroup(t, r, omitTwo(r, row.kind, row.line)) {
				t.Fatal("the group without #2 was not recorded")
			}
			if row.merged {
				r.g.pull[2] = mergebot.PullRequestState{Head: "head-2", Merged: true, Closed: true}
			}
			r.step(t)
			child := halfChild(t, r, split.ID)
			if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
				t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
			}
			r.step(t)
			if row.merged {
				if d := readHalfDeparture(t, r, split.ID, 2); d.found {
					t.Fatalf("split %s recorded %+v for #2, which merged; want no departure", split.ID, d)
				}
				return
			}
			requireHalfDeparture(t, r, split.ID, 2, "head-2", row.line)
		})
	}
}

// A member of a half turned back to a draft: the merge window gives a draft no verdict, so the
// group records that snapshot fact for it. The member leaves the split naming the draft, not as a
// pull request the window's read did not include, and its issue is told (R8).
func TestStagingHalfTellsAMemberTurnedDraft(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	in := r.readiness
	in.Snapshot.PullRequests = slices.Clone(in.Snapshot.PullRequests)
	in.Snapshot.PullRequests[slices.IndexFunc(in.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })].Draft = true
	in.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(in.Evaluation.Admissions), func(a mergewindow.Admission) bool { return a.Number == 2 })
	in.Evaluation.Heads = nil
	if !recordBuiltGroup(t, r, in) {
		t.Fatal("the group without #2 was not recorded")
	}
	r.step(t)
	child := halfChild(t, r, split.ID)
	if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
		t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 2, "head-2", "the merge window did not judge #2: it is a draft")
}

// A half that the group can no longer stage is retired with no staging of its own, and the next
// half starts without a member. Each member dropped leaves the split with its own cause, and its
// issue is told (R8): one the group holds no row for, one an unknown result holds, and one the
// group leaves out at its head.
func TestStagingHalfRetiredOrStartedTellsEachDropsCause(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 4, Head: "head-4"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 3, Head: "head-3", Reason: mergebot.LeftOutCIOKNotPassed}}
	r.recordGroup(t)
	seedSelectionEnding(t, r, []mergebot.Member{{Number: 2, Head: "head-2"}}, r.group.BaseSHA, mergebot.StagingUnknown, nil)
	r.step(t)
	if got := consumedHalves(t, r, split.ID); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("split %s consumed halves %v, want [1 2]; %s", split.ID, got, r.logs.String())
	}
	child := halfChild(t, r, split.ID)
	if got := stagingNumbers(child.Members); !slices.Equal(got, []int{4}) {
		t.Fatalf("the second half started with %v, want [4]; %s", got, r.logs.String())
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 1, "head-1", fmt.Sprintf("the merge window's read behind group %s did not include #1", r.group.ID))
	requireHalfDeparture(t, r, split.ID, 2, "head-2", "held: 1 unknown result(s) of these exact heads, the last on base base")
	requireHalfDeparture(t, r, split.ID, 3, "head-3", string(mergebot.LeftOutCIOKNotPassed))
}

// A half whose every member closed, merged or moved is retired (StagingHalfObsolete). A member
// whose head moved leaves the split with its old and new heads, and its issue is told (R8); one
// that merged is not told.
func TestStagingRetiredObsoleteHalfTellsTheMovedMember(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.g.pull[1] = mergebot.PullRequestState{Head: "head-1b"}
	r.g.pull[2] = mergebot.PullRequestState{Head: "head-2", Merged: true, Closed: true}
	r.step(t)
	if got := consumedHalves(t, r, split.ID); !slices.Contains(got, 1) {
		t.Fatalf("split %s consumed halves %v, want the obsolete half 1 retired; %s", split.ID, got, r.logs.String())
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 1, "head-1", "its head moved from head-1 to head-1b")
	if d := readHalfDeparture(t, r, split.ID, 2); d.found {
		t.Fatalf("split %s recorded %+v for #2, which merged; want no departure", split.ID, d)
	}
}

// A beyond-size member of a half is read again before the half starts. A read that fails drops it,
// and it leaves the split, told (R8), with a plain cause; the raw error goes to the log, not to the
// issue.
func TestStagingHalfFreshReadFailureTellsItsCause(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Head: "head-2", Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.pullErr = errors.New("GitHub answered 502")
	r.step(t)
	child := halfChild(t, r, split.ID)
	if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
		t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 2, "head-2", "the merge bot could not read #2 from GitHub")
	if !strings.Contains(r.logs.String(), "GitHub answered 502") {
		t.Fatalf("the log does not name the failed read's error: %s", r.logs.String())
	}
}

// A half whose every member is beyond size and unreadable falls back to the group's own members,
// which is no consume: the half stays pending and records no departure, and the failed reads are
// not told. When a later step reads the members again and one has a new head, the half starts
// without it, and that member leaves the split with its old and new heads, told (R8).
func TestStagingHalfFallbackLeavesTheHalfPendingUntilItIsConsumed(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = nil
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Head: "head-1", Reason: mergebot.LeftOutBeyondSize}, {Number: 2, Head: "head-2", Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.pullErr = errors.New("GitHub answered 502")
	r.step(t)
	if got := consumedHalves(t, r, split.ID); len(got) != 0 {
		t.Fatalf("the fallback consumed halves %v of split %s, want none; %s", got, split.ID, r.logs.String())
	}
	for _, number := range []int{1, 2} {
		if d := readHalfDeparture(t, r, split.ID, number); d.found {
			t.Fatalf("the fallback recorded %+v for #%d of split %s, want no departure", d, number, split.ID)
		}
	}
	r.g.pullErr = nil
	r.g.pull[1] = mergebot.PullRequestState{Head: "head-1"}
	r.g.pull[2] = mergebot.PullRequestState{Head: "head-2b"}
	r.step(t)
	child := halfChild(t, r, split.ID)
	if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
		t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 2, "head-2", "its head moved from head-2 to head-2b")
	if d := readHalfDeparture(t, r, split.ID, 1); d.found {
		t.Fatalf("split %s recorded %+v for #1, which its half holds; want no departure", split.ID, d)
	}
}

// A recheck in which the window's line for a member of a pending half changed records a new
// group, though the group holds and leaves out the same pull requests: the group keeps the
// window's verdict of each pending half's members as evidence.
func TestStagingGroupRecheckWithAChangedVerdictRecordsANewRow(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	if !recordBuiltGroup(t, r, omitTwo(r, mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"))) {
		t.Fatal("the group without #2 was not recorded")
	}
	first := r.group.ID
	if !recordBuiltGroup(t, r, omitTwo(r, mergewindow.NotJudged, notJudgedLine("the stack of #2"))) {
		last, _, err := r.s.LastGroup(t.Context(), stagingRepo)
		t.Fatalf("a pass whose line for #2, a member of a pending half, changed recorded no new group: the last is %s (first %s, %v)", last.ID, first, err)
	}
}

// The group keeps no evidence for an open pull request in no in-flight staging and no pending
// half, so a pass in which only that pull request's line changed records no new group: lines that
// change as checks run across every open pull request do not record a group at each pass.
func TestStagingGroupLineChangeOutsideAPendingHalfRecordsNoRow(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	seedStagingSplit(t, r, [][]int{{1}, {3, 4}})
	if !recordBuiltGroup(t, r, omitTwo(r, mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"))) {
		t.Fatal("the group without #2 was not recorded")
	}
	first := r.group.ID
	if recordBuiltGroup(t, r, omitTwo(r, mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 9a0b1c2"))) {
		t.Fatalf("a pass whose only change is the line for #2, in no pending half, recorded group %s after %s; want no new row", r.group.ID, first)
	}
}

// A half can be consumed with a group recorded before its split: a step may record no group
// before it stages. The group recorded while the split staging was in flight keeps the window's
// evidence for that staging's members, so a member of its half that the group omits leaves the
// split with the window's line as its cause, with no new group recorded, and is told (R8).
func TestStagingHalfOfASplitAfterTheGroupTellsTheVerdict(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: "old-base", Members: r.group.Members}
	if ok, err := r.s.StartStaging(t.Context(), split, nil); err != nil || !ok {
		t.Fatalf("start the staging that splits = %t %v", ok, err)
	}
	line := notJudgedLine("the checks of #11517 at 5d6e8bd")
	if !recordBuiltGroup(t, r, omitTwo(r, mergewindow.NotJudged, line)) {
		t.Fatal("the group without #2 was not recorded")
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, split.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{1, 2}, {3, 4}}, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("split = %t %v", ok, err)
	}
	groups := func() int {
		var n int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_groups where repo=$1`, stagingRepo).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := groups()
	r.step(t)
	child := halfChild(t, r, split.ID)
	if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
		t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
	}
	if after := groups(); after != before {
		t.Fatalf("the step recorded %d groups, want none: the half must take the group recorded before its split", after-before)
	}
	r.step(t)
	requireHalfDeparture(t, r, split.ID, 2, "head-2", line)
}

// The group keeps the snapshot fact, not a sentence naming the group, for a pull request the
// window read but gave no verdict: two passes with nothing else changed record one group.
func TestStagingGroupUnjudgedFactRecordsOneRow(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	in := r.readiness
	in.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(in.Evaluation.Admissions), func(a mergewindow.Admission) bool { return a.Number == 2 })
	in.Evaluation.Heads = nil
	if !recordBuiltGroup(t, r, in) {
		t.Fatal("the group without #2 was not recorded")
	}
	first := r.group.ID
	if recordBuiltGroup(t, r, in) {
		t.Fatalf("a second pass with no change recorded group %s after %s; want no new row", r.group.ID, first)
	}
}

// Two builds of the same pass, which differ in their group id alone, hold the same evidence for a
// pull request the window read and gave no verdict: the evidence names nothing of its pass, so
// SameGroup answers true and RecordGroup writes one row.
func TestMergeBotSameGroupIgnoresTheGroupIDInUnjudgedEvidence(t *testing.T) {
	t.Parallel()
	in := botInput(readyPulls(2), 4)
	in.EvidenceFor = []int{in.Snapshot.PullRequests[1].Number}
	in.Evaluation.Admissions = in.Evaluation.Admissions[:1]
	in.Evaluation.Heads = nil
	first := mergebot.Build(in)
	in.ID = uuid.Must(uuid.NewV7())
	second := mergebot.Build(in)
	if len(first.Verdicts) != 1 || first.Verdicts[0].Fact != mergebot.WindowFactUnjudged {
		t.Fatalf("the group's evidence is %+v, want one unjudged fact for #%d", first.Verdicts, in.EvidenceFor[0])
	}
	if first.ID == second.ID || !mergebot.SameGroup(first, second) {
		t.Fatalf("two builds of one pass differ: %+v and %+v", first.Verdicts, second.Verdicts)
	}
}

// A member of a half whose trunk is another branch gets no verdict from the window. The group
// keeps that fact with the trunk and the default branch, and the member's cause names both.
func TestStagingHalfMemberOnAnotherTrunkNamesBothBranches(t *testing.T) {
	t.Parallel()
	in := botInput(readyPulls(2), 4)
	other := &in.Snapshot.PullRequests[1]
	other.BaseRef, other.StackKnown = "release", true
	in.EvidenceFor = []int{other.Number}
	in.Evaluation.Admissions = in.Evaluation.Admissions[:1]
	in.Evaluation.Heads = nil
	g := mergebot.Build(in)
	selected := mergebot.SelectStagingCandidates([]mergebot.Member{{Number: other.Number, Head: other.Head}}, g, nil, nil)
	want := fmt.Sprintf("the merge window did not judge #%d: it lands on release, not %s", other.Number, in.Snapshot.DefaultBranch)
	if len(selected.Drops) != 1 || selected.Drops[0].Cause != want {
		t.Fatalf("drops = %+v from evidence %+v; want #%d with %q", selected.Drops, g.Verdicts, other.Number, want)
	}
}

// A half retired with no staging of its own: one member's read fails and another's shows it
// merged. The merged member is not told, whatever the other read did; the failed read leaves only
// its own member unknown.
func TestStagingHalfConsumeKeepsTheFactsThatWereRead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}
	r.recordGroup(t)
	seedSelectionEnding(t, r, []mergebot.Member{{Number: 1, Head: "head-1"}}, r.group.BaseSHA, mergebot.StagingUnknown, nil)
	r.g.pullErrs = map[int]error{1: errors.New("GitHub answered 502")}
	r.g.pull[2] = mergebot.PullRequestState{Head: "head-2", Merged: true, Closed: true}
	r.step(t)
	if got := consumedHalves(t, r, split.ID); !slices.Contains(got, 1) {
		t.Fatalf("split %s consumed halves %v, want half 1 consumed; %s", split.ID, got, r.logs.String())
	}
	if d := readHalfDeparture(t, r, split.ID, 2); d.found {
		t.Fatalf("split %s recorded %+v for #2, which merged; want no departure", split.ID, d)
	}
}
