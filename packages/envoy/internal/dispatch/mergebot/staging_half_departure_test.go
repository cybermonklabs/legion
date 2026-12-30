package mergebot_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func requireHalfDeparture(t *testing.T, r *stagingRig, split uuid.UUID, number int, head, want string) {
	t.Helper()
	if d := readHalfDeparture(t, r, split, number); !d.found || d.reason != mergebot.LeftNotReady || d.head != head || d.test != want || !d.told {
		t.Fatalf("split %s recorded %+v for #%d; want a told not_ready departure at %s with %q; %s", split, d, number, head, want, r.logs.String())
	}
}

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

func recordBuiltGroup(t *testing.T, r *stagingRig, in mergebot.Input) bool {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	in.Repo, in.ID, in.Now, in.Mode, in.Size = stagingRepo, uuid.Must(uuid.NewV7()), now, mergebot.ModeStage, 4
	in.Evaluation.Judgement, in.Evaluation.PassAt = storetest.Judgement(t, r.p, now), now
	r.recordWindowDecision(t, in.Repo, in.Evaluation.InputFingerprint, now, in.Evaluation.Judgement)
	given := in.Results
	in.Results = map[int]mergebot.IssueResults{}
	for _, a := range in.Evaluation.Admissions {
		results, held := given[a.Number]
		if !held {
			results = mergebot.IssueResults{Read: true}
		}
		in.Results[a.Number] = results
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
	// The bot holds the judgment its group came from, as Bot.Step records a group and then holds its
	// evaluation; it starts no group of a later judgment than it holds.
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = in.Evaluation.Judgement, now
	return recorded
}

func omitTwo(r *stagingRig, kind mergewindow.VerdictKind, line string, named ...int) mergebot.Input {
	in := r.readiness
	in.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(in.Evaluation.Admissions), func(a mergewindow.Admission) bool { return a.Number == 2 })
	in.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-2", Conclusion: "failure",
		PullRequests: []mergewindow.PullRequestVerdict{{Number: 2, Kind: kind, Line: line, Named: named}}}}
	return in
}

func notJudgedLine(unread string) string { return "#2 is not judged. Not read: " + unread + "." }

func TestStagingHalfTellsAMemberTheWindowDidNotAdmit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		kind   mergewindow.VerdictKind
		line   string
		named  []int
		merged bool
	}{
		{"not judged", mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"), nil, false},
		{"conflicts with main", mergewindow.ConflictsWithBase, "#2 conflicts with main: GitHub holds it until main is merged into it, and the window judges it then.", nil, false},
		{"waits for a layer", mergewindow.WaitsForLayer, "#2 waits for #11517, a layer below it.", []int{11517}, false},
		{"merged", mergewindow.NotJudged, notJudgedLine("the checks of #11517 at 5d6e8bd"), nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
			if !recordBuiltGroup(t, r, omitTwo(r, row.kind, row.line, row.named...)) {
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
			requireDeparturesName(t, r, map[int][]int{2: row.named})
		})
	}
}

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
	requireDeparturesName(t, r, map[int][]int{2: {}})
}

func TestStagingHalfRetiredOrStartedTellsEachDropsCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failed, cause           string
		ci                            *mergebot.OwnCI
		draft, unreadDefault, layered bool
		named                         []int
	}{
		{"required ci", mergebot.CICheck, "check_not_passed: ci", nil, false, false, false, nil},
		{"required ci-ok", mergebot.CIOKCheck, "ci_ok_not_passed", nil, false, false, false, nil},
		{"required ci-ok in an unproven stack", mergebot.CIOKCheck, "stack_not_proven: ci-ok", nil, false, false, true, nil},
		{"numbered required check", "Compatibility with PR #42", "check_not_passed: Compatibility with PR #42", nil, false, false, false, nil},
		{"own ci", "", "check_not_passed: ci", &mergebot.OwnCI{State: mergebot.OwnCINotPassed}, false, false, false, []int{}},
		{"own ci in an unproven stack", "", "stack_not_proven: ci", &mergebot.OwnCI{State: mergebot.OwnCINotPassed}, false, false, true, []int{}},
		{"fixed draft reason", "", "draft", nil, true, false, false, []int{}},
		{"fixed unread fact", "", "fact_not_read: default_branch", nil, false, true, false, []int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := readyPull(3, 3)
			if tc.layered {
				pr = stackBottom(pr)
			}
			in := botInput([]mergewindow.PullRequest{pr}, 4)
			if tc.layered {
				in.Mode = mergebot.ModeLand
			}
			if p := &in.Snapshot.PullRequests[0]; tc.failed == mergebot.CIOKCheck {
				observedCheck(p, mergebot.CIOKCheck).Conclusion = "FAILURE"
			} else if tc.failed != "" {
				o := p.GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, tc.failed)
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: tc.failed, Run: 9, App: 99, State: "COMPLETED", Conclusion: "FAILURE"})
			}
			in.Snapshot.PullRequests[0].Draft = tc.draft
			if tc.unreadDefault {
				in.Snapshot.DefaultBranch = ""
			}
			in.Results[3] = mergebot.IssueResults{Read: true, CI: tc.ci}
			g := mergebot.Build(in)
			selected := mergebot.SelectStagingCandidates([]mergebot.Member{{Number: 3, Head: pr.Head}}, g, nil, nil)
			if len(selected.Drops) != 1 || selected.Drops[0].Member.Number != 3 || selected.Drops[0].Cause != tc.cause || !reflect.DeepEqual(selected.Drops[0].Named, tc.named) {
				t.Fatalf("drops = %+v from left-out members %+v; want #3 with %q and names %#v", selected.Drops, g.LeftOut, tc.cause, tc.named)
			}
		})
	}
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 4, Head: "head-4"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 3, Head: "head-3", Reason: mergebot.LeftOutCheckNotPassed, Check: "Compatibility with PR #42"}}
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
	requireHalfDeparture(t, r, split.ID, 3, "head-3", "check_not_passed: Compatibility with PR #42")
	requireDeparturesName(t, r, map[int][]int{1: {}, 2: {}, 3: nil})
}

func TestStagingHalfTellsWhetherALeftOutRowsNamesWereKnown(t *testing.T) {
	t.Parallel()
	notPassed := &mergebot.OwnCI{State: mergebot.OwnCINotPassed}
	for _, row := range []struct {
		name     string
		required bool
		ci       *mergebot.OwnCI
		older    bool
		named    []int
	}{
		{"its own ci", false, notPassed, false, []int{}},
		{"a required check named ci", true, nil, false, nil},
		{"its own ci, recorded by an older build", false, notPassed, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
			in := r.readiness
			in.Results = map[int]mergebot.IssueResults{2: {Read: true, CI: row.ci}}
			if row.required {
				in.Snapshot.PullRequests = slices.Clone(in.Snapshot.PullRequests)
				for i := range in.Snapshot.PullRequests {
					pr := &in.Snapshot.PullRequests[i]
					o := *pr.GitHubReadiness
					rules, checks := *o.Rules, *o.HeadChecks
					rules.Required = append(slices.Clone(rules.Required), mergebot.CICheck)
					conclusion := "SUCCESS"
					if pr.Number == 2 {
						conclusion = "FAILURE"
					}
					checks.Contexts = append(slices.Clone(checks.Contexts), mergewindow.GitHubCheckEvidence{Name: mergebot.CICheck, Run: 9, App: 99, State: "COMPLETED", Conclusion: conclusion})
					o.Rules, o.HeadChecks = &rules, &checks
					pr.GitHubReadiness = &o
				}
			}
			if !recordBuiltGroup(t, r, in) {
				t.Fatal("the group without #2 was not recorded")
			}
			if row.older {
				tag, err := r.p.Exec(t.Context(), `update merge_bot_groups set left_out=(select jsonb_agg(l - 'names_known') from jsonb_array_elements(left_out) l)
					where repo=$1 and id=$2 and left_out @> '[{"number": 2, "names_known": true}]'`, stagingRepo, r.group.ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("take the key out of the stored row: %v, %d groups, want one", err, tag.RowsAffected())
				}
			}
			r.step(t)
			child := halfChild(t, r, split.ID)
			if got := stagingNumbers(child.Members); !slices.Equal(got, []int{1}) {
				t.Fatalf("the half started with %v, want [1]; %s", got, r.logs.String())
			}
			r.step(t)
			requireHalfDeparture(t, r, split.ID, 2, "head-2", "check_not_passed: ci")
			requireDeparturesName(t, r, map[int][]int{2: row.named})
		})
	}
}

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
	requireHalfDeparture(t, r, split.ID, 2, "head-2", "the merge bot could not read #2")
	if !strings.Contains(r.logs.String(), "GitHub answered 502") {
		t.Fatalf("the log does not name the failed read's error: %s", r.logs.String())
	}
}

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

func TestStagingHalfMemberOnAnotherTrunkNamesBothBranches(t *testing.T) {
	t.Parallel()
	in := botInput(readyPulls(2), 4)
	other := &in.Snapshot.PullRequests[1]
	other.BaseRef, other.StackKnown = "release/#42", true
	in.EvidenceFor = []int{other.Number}
	in.Evaluation.Admissions = in.Evaluation.Admissions[:1]
	in.Evaluation.Heads = nil
	g := mergebot.Build(in)
	selected := mergebot.SelectStagingCandidates([]mergebot.Member{{Number: other.Number, Head: other.Head}}, g, nil, nil)
	want := fmt.Sprintf("the merge window did not judge #%d: it lands on release/#42, not %s", other.Number, in.Snapshot.DefaultBranch)
	if len(selected.Drops) != 1 || selected.Drops[0].Cause != want || selected.Drops[0].Named != nil {
		t.Fatalf("drops = %+v from evidence %+v; want #%d with %q and names that are not known", selected.Drops, g.Verdicts, other.Number, want)
	}
}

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
