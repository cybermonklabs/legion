package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// approvalCase is what Dispatch records of GATE-1's approval (recordApproval).
type approvalCase struct {
	name               string
	required, approved bool
}

var (
	approvedCase = approvalCase{"approved", true, true}
	missingCase  = approvalCase{"missing", true, false}
)

var approvalCases = []struct {
	approvalCase
	ready bool
}{
	{approvedCase, true},
	{approvalCase{"not required", false, false}, true},
	{missingCase, false},
}

func gatedLandingRig(t *testing.T, ac approvalCase, number int) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGate(t, r, ac, number)
	return r
}

func linkGate(t *testing.T, r *stagingRig, ac approvalCase, number int) {
	t.Helper()
	linkGateToPullRequest(t, r, ac, number, number)
}

func linkGateToPullRequest(t *testing.T, r *stagingRig, ac approvalCase, number, daemonPR int) {
	t.Helper()
	for _, query := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('GATE','Gate','alice','public','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('GATE-1','GATE',1,'Gate','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	recordApproval(t, r, "GATE-1", ac.required, ac.approved)
	if daemonPR != 0 {
		ctx := t.Context()
		tx, err := r.p.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		step := workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: "GATE-1", Task: new("build"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1)),
			StartedAt: new(botPassAt), PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: daemonPR},
		}
		if _, _, err := workflowstore.PutStep(ctx, tx, step, model.Actor{Kind: "session", ID: "legion-daemon:GATE", Proven: true}, botPassAt); err != nil {
			t.Fatalf("record the daemon's step of #%d: %v", daemonPR, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	index := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
	pr := &r.readiness.Snapshot.PullRequests[index]
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "GATE-1"
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		return mergebot.IssueResults{Read: true}, nil
	}
}

// recordUngatedIssue records issue key in a project that gates no step, so it requires no
// approval.
func recordUngatedIssue(t *testing.T, r *stagingRig, key string) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects(key,name,default_assignee,visibility,owner) values($1,$1,'alice','public','alice') on conflict do nothing`, []any{project}},
		{`insert into issues(key,project_key,number,title,status,created_by,rank) values($1,$2,1,$1,'todo','{"kind":"user","id":"alice"}','U')`, []any{key, project}},
	} {
		if _, err := r.p.Exec(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func requireDesignGateCheck(r *stagingRig, check string) {
	r.readiness.Snapshot.RequiredChecks = append(slices.Clone(r.readiness.Snapshot.RequiredChecks), check)
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), check)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), check)
	}
}

// recordApproval records what Dispatch holds of issue's approval: where required, its project
// gates the spec, and the issue's spec stands at version 1, approved by Alice where approved.
func recordApproval(t *testing.T, r *stagingRig, issue string, required, approved bool) {
	t.Helper()
	ctx := t.Context()
	project, _, _ := strings.Cut(issue, "-")
	if required {
		if _, err := r.p.Exec(ctx, `update projects set gated_steps = $1 where key = $2`, []string{model.GatedStepSpec}, project); err != nil {
			t.Fatalf("gate %s's spec: %v", project, err)
		}
	}
	var spec string
	if err := r.p.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id::text`, issue, project).Scan(&spec); err != nil {
		t.Fatalf("record %s's spec: %v", issue, err)
	}
	if _, err := r.p.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'The spec.')`, spec); err != nil {
		t.Fatalf("record version 1 of %s's spec: %v", issue, err)
	}
	if approved {
		if _, err := r.p.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, actor) values ($1, 1, 'approved', '{"kind":"user","id":"alice"}')`, spec); err != nil {
			t.Fatalf("approve version 1 of %s's spec: %v", issue, err)
		}
	}
}

// A Legion pull request is ready by design when Dispatch's own record of its issue's approval says
// so: no approval is required, or the required one is recorded. Dispatch holds no design-gate
// publication of the issue. The control is a required approval Dispatch does not hold, which
// leaves the pull request out.
func TestMergeBotReadyReadsTheIssuesApprovalFromDispatch(t *testing.T) {
	for _, row := range []struct {
		name               string
		required, approved bool
		member             bool
	}{
		{name: "the required approval is recorded", required: true, approved: true, member: true},
		{name: "no approval is required", member: true},
		{name: "control: the required approval is missing", required: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
			linkGate(t, r, approvalCase{row.name, row.required, row.approved}, 2)
			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 })
			held := slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
				return l.Number == 2 && l.Reason == mergebot.LeftOutDesignGateNotOpen
			})
			if member != row.member || held == row.member {
				t.Fatalf("group = %+v; want #2 a member %t, left out as %s %t", group, row.member, mergebot.LeftOutDesignGateNotOpen, !row.member)
			}
		})
	}
}

func TestMergeBotReadyRequiresTheIssuesApprovalAtTheStagingsEnd(t *testing.T) {
	for _, tc := range approvalCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.approvalCase, 1)
			r.step(t)
			want := mergebot.StagingNotReady
			if tc.ready {
				want = mergebot.StagingPassed
			}
			if got := r.first(t).Verdict; got != want {
				t.Fatalf("staging verdict = %s, want %s", got, want)
			}
		})
	}
}

func TestMergeBotReadySkipsTheDesignGateForNonLegionPullRequests(t *testing.T) {
	for _, row := range []struct {
		name     string
		daemonPR int
	}{
		{name: "no daemon step"},
		{name: "daemon runs the issue but names another pull request", daemonPR: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
			linkGateToPullRequest(t, r, missingCase, 2, row.daemonPR)
			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			if !slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
				t.Fatalf("group = %+v; want #2 admitted without reading its issue's approval", group)
			}
		})
	}
}

func TestMergeBotReadyReadsTheDesignGateOnALegionBranchBeforeAnyDaemonRun(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGateToPullRequest(t, r, missingCase, 2, 0)
	pulls := r.readiness.Snapshot.PullRequests
	index := slices.IndexFunc(pulls, func(pr mergewindow.PullRequest) bool { return pr.Number == 2 })
	pulls[index].StoredHeadRef = "legion/GATE-1"

	recheckGroup(t, r)
	group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found {
		t.Fatalf("last group = %v %v", found, err)
	}
	if !slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
		return l.Number == 2 && l.Reason == mergebot.LeftOutDesignGateNotOpen
	}) {
		t.Fatalf("group = %+v; want #2 left out for its missing approval before any daemon run", group)
	}
}

func TestMergeBotReadyTakesALegionBranchOnlyAfterAcceptanceAndItsApproval(t *testing.T) {
	for _, tc := range []struct {
		name           string
		approved, pass bool
		reason         mergebot.LeftOutReason
	}{
		{name: "neither", reason: mergebot.LeftOutDesignGateNotOpen},
		{name: "approval only", approved: true, reason: mergebot.LeftOutIssueAcceptanceNotPassed},
		{name: "acceptance only", pass: true, reason: mergebot.LeftOutDesignGateNotOpen},
		{name: "both", approved: true, pass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
			const issue, branch = "GATE-1", "legion/GATE-1"
			const number = 2
			linkGateToPullRequest(t, r, approvalCase{tc.name, true, tc.approved}, number, 0)
			pulls := r.readiness.Snapshot.PullRequests
			index := slices.IndexFunc(pulls, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
			pr := &pulls[index]
			head := strings.Repeat("a", 40)
			pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
			pr.HeadRef, pr.StoredHeadRef = branch, branch
			for i := range pr.Approvals {
				pr.Approvals[i].Commit = head
			}
			for i := range r.readiness.Evaluation.Admissions {
				if r.readiness.Evaluation.Admissions[i].Number == number {
					r.readiness.Evaluation.Admissions[i].Head = head
				}
			}
			ctx := t.Context()
			if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
				Repo: stagingRepo, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: pr.BaseRef, State: "open",
				IssueKey: new(issue), AttributionSource: "title", AttributionComplete: true,
			}); err != nil {
				t.Fatal(err)
			}
			r.b.Results = api.NewGateReader(api.Deps{Store: &store.Store{Pool: r.p}, Attributor: delivery.NewAttributor()}, nil).ResultsAt
			if tc.pass {
				actor := model.Actor{Kind: "session", ID: "legion-daemon:GATE", Proven: true}
				if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
					if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
						ID: uuid.NewString(), Issue: issue, Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
						Tasks: []workflowstore.PlanTask{{ID: "build", Steps: []string{"acceptance:owner"}}},
					}, actor, botPassAt); err != nil {
						return err
					}
					_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
						ID: uuid.NewString(), Issue: issue, Task: new("build"), Place: new(1),
						Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
						StartedAt: new(botPassAt), EndedAt: new(botPassAt), Result: new(workflowstore.ResultPassed), EndCommit: new(head),
						PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: number},
					}, actor, botPassAt)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}

			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(ctx, stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == number })
			left := slices.IndexFunc(group.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == number })
			if tc.reason == "" {
				if !member || left != -1 {
					t.Fatalf("group = %+v; want #2 admitted with both its acceptance and its approval", group)
				}
			} else if member || left < 0 || group.LeftOut[left].Reason != tc.reason {
				t.Fatalf("group = %+v; want #2 left out for %s", group, tc.reason)
			}
		})
	}
}

func TestMergeBotReadyDoesNotRestageAMemberItsDesignGateHolds(t *testing.T) {
	r := gatedLandingRig(t, missingCase, 2)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingNotReady || len(got.Members) != 4 {
		t.Fatalf("first staging = %+v, want the recorded four-member group ended not_ready", got)
	}
	recheckGroup(t, r)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || slices.ContainsFunc(all[1].Members, func(m mergebot.Member) bool { return m.Number == 2 }) || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("stagings = %+v, want a second staging without #2 that passed", all)
	}
}

func TestMergeBotReadyStillReadsTheDesignGateWhenTheRulesetRequiresTheDispatchCheck(t *testing.T) {
	for _, check := range []string{"", "Legion verification", "Dispatch verification"} {
		t.Run(fmt.Sprintf("check=%s/group", check), func(t *testing.T) {
			r := gatedLandingRig(t, missingCase, 2)
			if check != "" {
				requireDesignGateCheck(r, check)
			}
			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			if slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }) ||
				!slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
					return l.Number == 2 && l.Reason == mergebot.LeftOutDesignGateNotOpen
				}) {
				t.Fatalf("group = %+v; want #2 left out for its missing approval", group)
			}
		})
		t.Run(fmt.Sprintf("check=%s/conclusion", check), func(t *testing.T) {
			r := gatedLandingRig(t, missingCase, 1)
			if check != "" {
				requireDesignGateCheck(r, check)
			}
			r.step(t)
			if got, want := r.first(t).Verdict, mergebot.StagingNotReady; got != want {
				t.Fatalf("staging verdict = %s, want %s", got, want)
			}
		})
	}
}

// The bot rereads the issue's approval before merging, so an approval Dispatch does not record
// prevents the merge even when the required Dispatch check still passes.
func TestMergeBotReadyRereadsTheDesignGateBeforeTheMerge(t *testing.T) {
	for _, row := range []struct {
		ac     approvalCase
		check  string
		merged bool
	}{
		{approvedCase, "", true},
		{missingCase, "", false},
		{missingCase, "Legion verification", false},
		{missingCase, "Dispatch verification", false},
	} {
		t.Run(fmt.Sprintf("%s/check=%s", row.ac.name, row.check), func(t *testing.T) {
			r, g := newLandingRig(t)
			linkGate(t, r, row.ac, 2)
			if row.check != "" {
				requireDesignGateCheck(r, row.check)
			}
			r.step(t)
			merged := len(g.merges()) == len(r.group.Members)
			if merged != row.merged || !row.merged && (g.check("head-2") == "success" || r.first(t).Verdict != mergebot.StagingNotReady) {
				t.Fatalf("merges=%v staging=%+v; want the group merged %t", g.merges(), r.first(t), row.merged)
			}
		})
	}
}

func recheckGroup(t *testing.T, r *stagingRig) {
	t.Helper()
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = r.group.Judgement, r.group.PassAt
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("recording the group failed: %s", r.logs.String())
	}
}
