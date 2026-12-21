package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type gateCase struct {
	name                   string
	published, openPresent bool
	open                   *bool
}

var gateCases = []struct {
	gateCase
	ready bool
}{
	{gateCase{"open", true, true, new(true)}, true},
	{gateCase{"closed", true, true, new(false)}, false},
	{gateCase{"unknown", true, true, nil}, false},
	{gateCase{"absent", false, false, nil}, false},
	{gateCase{"legacy", true, false, nil}, false},
}

func gatedLandingRig(t *testing.T, gc gateCase, number int) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGate(t, r, gc, number)
	return r
}

func linkGate(t *testing.T, r *stagingRig, gc gateCase, number int) {
	t.Helper()
	linkGateToPullRequest(t, r, gc, number, number)
}

func linkGateToPullRequest(t *testing.T, r *stagingRig, gc gateCase, number, daemonPR int) {
	t.Helper()
	for _, query := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('GATE','Gate','alice','public','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('GATE-1','GATE',1,'Gate','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	if gc.published {
		if _, err := r.p.Exec(t.Context(), `insert into design_gate_publications(issue,published_at,open,open_present) values('GATE-1',now(),$1,$2)`, gc.open, gc.openPresent); err != nil {
			t.Fatal(err)
		}
	}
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
		if _, err := workflowstore.PutStep(ctx, tx, step, model.Actor{Kind: "session", ID: "legion-daemon:GATE", Proven: true}, botPassAt); err != nil {
			t.Fatalf("record the daemon's step of #%d: %v", daemonPR, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	index := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
	pr := &r.readiness.Snapshot.PullRequests[index]
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "GATE-1"
	r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		return mergebot.IssueResults{Read: true}, nil
	}
}

func publishOpenGate(t *testing.T, r *stagingRig, key string) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects(key,name,default_assignee,visibility,owner) values($1,$1,'alice','public','alice') on conflict do nothing`, []any{project}},
		{`insert into issues(key,project_key,number,title,status,created_by,rank) values($1,$2,1,$1,'todo','{"kind":"user","id":"alice"}','U')`, []any{key, project}},
		{`insert into design_gate_publications(issue,published_at,open,open_present) values($1,now(),true,true)`, []any{key}},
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
		o := pr.GitHubReadiness
		o.Rules.Required = append(o.Rules.Required, check)
		o.Rules.Checks.CheckApps[check] = []int64{5341305}
		o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
			Name: check, Run: 10, App: 5341305, State: "COMPLETED", Conclusion: "SUCCESS",
		})
	}
}

func TestMergeBotReadyRequiresAnOpenPublishedGateAtTheStagingsEnd(t *testing.T) {
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.gateCase, 1)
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

func TestMergeBotReadyLeavesOutAMemberWhoseDesignGateIsNotOpen(t *testing.T) {
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.gateCase, 2)
			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			held := slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
				return l.Number == 2 && l.Reason == mergebot.LeftOutDesignGateNotOpen
			})
			if member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }); member != tc.ready || held == tc.ready {
				t.Fatalf("group = %+v; want #2 a member %t, left out for its design gate %t", group, tc.ready, !tc.ready)
			}
		})
	}
}

func TestMergeBotReadySkipsTheDesignGateForNonLegionPullRequests(t *testing.T) {
	for _, gc := range []gateCase{{"closed", true, true, new(false)}, {"absent", false, false, nil}} {
		for _, row := range []struct {
			name     string
			daemonPR int
		}{
			{name: "no daemon step"},
			{name: "daemon runs the issue but names another pull request", daemonPR: 3},
		} {
			t.Run(gc.name+"/"+row.name, func(t *testing.T) {
				r := newStagingRig(t)
				r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
				linkGateToPullRequest(t, r, gc, 2, row.daemonPR)
				recheckGroup(t, r)
				group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
				if err != nil || !found {
					t.Fatalf("last group = %v %v", found, err)
				}
				if !slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
					t.Fatalf("group = %+v; want #2 admitted without reading its design gate", group)
				}
			})
		}
	}
}

func TestMergeBotReadyReadsTheDesignGateOnALegionBranchBeforeAnyDaemonRun(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGateToPullRequest(t, r, gateCase{"closed", true, true, new(false)}, 2, 0)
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
		t.Fatalf("group = %+v; want #2 left out for its closed design gate before any daemon run", group)
	}
}

func TestMergeBotReadyDoesNotRestageAMemberItsDesignGateHolds(t *testing.T) {
	r := gatedLandingRig(t, gateCase{"closed", true, true, new(false)}, 2)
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
	for _, gc := range []gateCase{{"closed", true, true, new(false)}, {"absent", false, false, nil}} {
		for _, check := range []string{"", "Legion verification", "Dispatch verification"} {
			t.Run(fmt.Sprintf("%s/check=%s/group", gc.name, check), func(t *testing.T) {
				r := gatedLandingRig(t, gc, 2)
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
					t.Fatalf("group = %+v; want #2 left out for its closed design gate", group)
				}
			})
			t.Run(fmt.Sprintf("%s/check=%s/conclusion", gc.name, check), func(t *testing.T) {
				r := gatedLandingRig(t, gc, 1)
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
}

// The bot rereads the design gate before merging, so a gate that closes after staging prevents
// the merge even when the required Dispatch check still passes.
func TestMergeBotReadyRereadsTheDesignGateBeforeTheMerge(t *testing.T) {
	for _, row := range []struct {
		gc     gateCase
		check  string
		merged bool
	}{
		{gateCase{"open", true, true, new(true)}, "", true},
		{gateCase{"closed", true, true, new(false)}, "", false},
		{gateCase{"absent", false, false, nil}, "", false},
		{gateCase{"closed", true, true, new(false)}, "Legion verification", false},
		{gateCase{"closed", true, true, new(false)}, "Dispatch verification", false},
	} {
		t.Run(fmt.Sprintf("%s/check=%s", row.gc.name, row.check), func(t *testing.T) {
			r, g := newLandingRigWithSize(t, 2)
			linkGate(t, r, row.gc, 2)
			if row.check != "" {
				requireDesignGateCheck(r, row.check)
			}
			r.step(t)
			if row.merged && len(g.merges()) == 1 {
				r.readiness.Snapshot.BaseSHA = g.main
				for i := range r.readiness.Snapshot.PullRequests {
					r.readiness.Snapshot.PullRequests[i].GitHubReadiness.Base = g.main
				}
				r.step(t)
			}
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
