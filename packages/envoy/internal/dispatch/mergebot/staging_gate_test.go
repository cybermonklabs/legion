package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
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
		`insert into projects(key,name,default_assignee,visibility,owner,default_repo) values('GATE','Gate','alice','public','alice',$1)`,
		`insert into issues(key,project_key,number,title,status,created_by,rank,repo) values('GATE-1','GATE',1,'Gate','todo','{"kind":"user","id":"alice"}','U',$1)`,
	} {
		if _, err := r.p.Exec(t.Context(), query, r.group.Repo); err != nil {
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
		return acceptedIssueResults(), nil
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
		{`insert into issues(key,project_key,number,title,status,created_by,rank,repo) values($1,$2,1,$1,'todo','{"kind":"user","id":"alice"}','U',$3)`, []any{key, project, r.group.Repo}},
		{`insert into design_gate_publications(issue,published_at,open,open_present) values($1,now(),true,true)`, []any{key}},
	} {
		if _, err := r.p.Exec(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func requireDesignGateCheck(r *stagingRig, check string) {
	r.readiness.Snapshot.RequiredChecks = append(slices.Clone(r.readiness.Snapshot.RequiredChecks), check)
	r.readiness.Snapshot.Producer.DispatchApp = mergewindowtest.DispatchApp
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		o := pr.GitHubReadiness
		o.Rules.Required = append(o.Rules.Required, check)
		o.Rules.Checks.CheckApps[check] = []int64{mergewindowtest.DispatchApp}
		o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
			Name: check, Run: 10, App: mergewindowtest.DispatchApp, State: "COMPLETED", Conclusion: "SUCCESS",
		})
	}
}

func TestMergeBotReadyRequiresAnOpenPublishedGateAtTheStagingsEnd(t *testing.T) {
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.gateCase, 1)
			r.step(t)
			st := r.first(t)
			left := departures(t, r, st.ID)
			if st.Verdict != mergebot.StagingPassed || tc.ready != (len(left) == 0) || !tc.ready && (len(left) != 1 || left[1].reason != mergebot.LeftNotReady) {
				t.Fatalf("staging verdict = %s, departures %+v; want a pass with #1 gone not_ready unless its gate is open", st.Verdict, left)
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

func TestMergeBotReadyTakesALegionBranchOnlyAfterAcceptanceAndAnOpenDesignGate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		open, pass bool
		reason     mergebot.LeftOutReason
	}{
		{name: "neither", reason: mergebot.LeftOutDesignGateNotOpen},
		{name: "open gate only", open: true, reason: mergebot.LeftOutIssueAcceptanceNotPassed},
		{name: "acceptance only", pass: true, reason: mergebot.LeftOutDesignGateNotOpen},
		{name: "both", open: true, pass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
			const issue, branch = "GATE-1", "legion/GATE-1"
			const number = 2
			linkGateToPullRequest(t, r, gateCase{tc.name, true, true, new(tc.open)}, number, 0)
			pulls := r.readiness.Snapshot.PullRequests
			index := slices.IndexFunc(pulls, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
			pr := &pulls[index]
			head := strings.Repeat("a", 40)
			pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
			pr.HeadRef, pr.StoredHeadRef = branch, branch
			setStagingGitHubInputs(pr, r.readiness.Snapshot.BaseSHA)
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
			r.b.Results = apiMoveDelivery.NewGateReader(core.Deps{Store: &store.Store{Pool: r.p}, Attributor: delivery.NewAttributor()}, nil).ResultsAt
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
					t.Fatalf("group = %+v; want #2 admitted with both its acceptance and its gate", group)
				}
			} else if member || left < 0 || group.LeftOut[left].Reason != tc.reason {
				t.Fatalf("group = %+v; want #2 left out for %s", group, tc.reason)
			}
		})
	}
}

func TestMergeBotReadyDoesNotRestageAMemberItsDesignGateHolds(t *testing.T) {
	r := gatedLandingRig(t, gateCase{"closed", true, true, new(false)}, 2)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || len(got.Members) != 4 || len(departures(t, r, got.ID)) != 1 || departures(t, r, got.ID)[2].reason != mergebot.LeftNotReady {
		t.Fatalf("first staging = %+v, want the recorded four-member group passed with #2 alone gone not_ready", got)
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
				st := r.first(t)
				if left := departures(t, r, st.ID); st.Verdict != mergebot.StagingPassed || len(left) != 1 || left[1].reason != mergebot.LeftNotReady {
					t.Fatalf("staging verdict = %s, departures %+v; want a pass with #1 alone gone not_ready", st.Verdict, left)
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
			r.landSteps(t, g, 2)
			want := []string{"merge #1 head-1", "merge #2 head-2"}
			if !row.merged {
				want = want[:1]
			}
			d := departures(t, r, r.first(t).ID)[2]
			if !slices.Equal(g.merges(), want) || !landed(t, r) ||
				!row.merged && (g.check("head-2") == "success" || d.reason != mergebot.LeftNotReady) {
				t.Fatalf("merges=%v #2 departure=%+v head-2 %q staging=%+v; want merges %v and #2 gone unless its gate is open",
					g.merges(), d, g.check("head-2"), r.first(t), want)
			}
		})
	}
}

const (
	ciGateIssue = "GATE-1"
	ciGateCheck = "verify-build"
	ciGateRun   = "go-checks"
	ciGateHead  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type failingGateCIRead struct {
	store       cievents.StoreReader
	unavailable atomic.Bool
	failures    atomic.Int32
}

func (r *failingGateCIRead) Read(ctx context.Context, repo, head string) (cievents.Head, error) {
	if r.unavailable.Load() && repo == stagingRepo && head == ciGateHead {
		r.failures.Add(1)
		return cievents.Head{}, errors.New("the CI record read failed")
	}
	return r.store.Read(ctx, repo, head)
}

func (r *failingGateCIRead) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	if r.unavailable.Load() && slices.Contains(refs, cievents.HeadRef{Repo: stagingRepo, SHA: ciGateHead}) {
		r.failures.Add(1)
		return nil, errors.New("the CI record read failed")
	}
	return r.store.ReadHeads(ctx, refs)
}

func (r *failingGateCIRead) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	if owner+"/"+repo != stagingRepo || sha != ciGateHead {
		return cirecord.State{}, false, nil
	}
	if r.unavailable.Load() {
		r.failures.Add(1)
		return cirecord.State{}, false, errors.New("the listener's CI record read failed")
	}
	const suite, started, completed = "80", "2026-12-01T09:00:00Z", "2026-12-01T09:05:00Z"
	return cirecord.State{
		Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true,
		Checks: map[string]cirecord.Check{ciGateRun: {
			Name: ciGateRun, CheckRunID: 81, AppID: contracts.GithubActionsAppID, SuiteID: suite,
			Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: completed, ObservedAt: completed,
		}},
		SuiteFacts: map[string]cirecord.SuiteFacts{suite: {
			Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: suite,
			Attempts: []cirecord.Attempt{{Number: 1, StartedAt: started}},
		}},
	}, true, nil
}

func ciGateStaging(t *testing.T, eventCI bool) (*stagingRig, *failingGateCIRead) {
	t.Helper()
	return ciGateStagingWithMembers(t, eventCI, 1)
}

func ciGateStagingWithMembers(t *testing.T, eventCI bool, members int) (*stagingRig, *failingGateCIRead) {
	t.Helper()
	requireDatabaseInCI(t)
	r := newStagingRig(t)
	linkGateToPullRequest(t, r, gateCase{}, members, 0)
	r.group.Size = members
	r.group.Members = r.group.Members[:members]
	r.group.Members[members-1].Head = ciGateHead
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: members}
	snapshot, evaluation := &r.readiness.Snapshot, &r.readiness.Evaluation
	snapshot.PullRequests = snapshot.PullRequests[:members]
	evaluation.Admissions = evaluation.Admissions[:members]
	pr := &snapshot.PullRequests[members-1]
	pr.Head, pr.FactsHead, pr.ChecksHead = ciGateHead, ciGateHead, ciGateHead
	pr.StoredHeadRef = pr.HeadRef
	mergewindowtest.SetGitHubInputs(pr, snapshot.BaseSHA)
	snapshot.EventCIEvidence = eventCI
	pr.SuccessfulChecks = append(pr.SuccessfulChecks, ciGateRun)
	evaluation.Admissions[members-1].Head = ciGateHead

	ctx := t.Context()
	if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
		Repo: stagingRepo, Number: pr.Number, HeadSHA: pr.Head, HeadRef: pr.HeadRef, BaseRef: pr.BaseRef,
		State: "open", IssueKey: new(ciGateIssue), AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatalf("store the open pull request head: %v", err)
	}
	const verification = ":::check{#" + ciGateCheck + " negative_control=\"A build whose server does not build.\" ci_check=\"" + ciGateRun + "\"}\n" +
		"The server builds at the pull request's head.\n:::\n"
	actor := model.Actor{Kind: "user", ID: "alice"}
	var artifactID string
	if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set repo = $2, assignee = 'alice' where key = $1`, ciGateIssue, stagingRepo); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			select key, project_key, 'verification-md', 'verification.md', 'doc', 'verification', $2
			from issues where key = $1
			returning id::text
		`, ciGateIssue, actor).Scan(&artifactID); err != nil {
			return err
		}
		_, _, err := workflowstore.PutOwnAcceptance(ctx, tx, workflowstore.StepWrite{
			ID: workflowstore.AcceptanceStepID(ciGateIssue, stagingRepo, pr.Number, ciGateHead), Issue: ciGateIssue,
			Task: new("assignee-acceptance"), Place: new(1), Kind: new(workflowstore.StepKindStep),
			Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)), EndedAt: new(botPassAt),
			Result: new(workflowstore.ResultPassed), EndCommit: new(ciGateHead),
			PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: pr.Number},
		}, actor, botPassAt)
		return err
	}); err != nil {
		t.Fatalf("store verification and acceptance at the staged head: %v", err)
	}
	if eventCI {
		cieventstest.ServeForTest(t, r.p)
		cieventstest.New(t, r.p).Head(cieventstest.Run{
			Repo: stagingRepo, SHA: ciGateHead, Name: ciGateRun, ID: 81, SuiteID: 80, Conclusion: "success",
		})
	}

	db := &store.Store{Pool: r.p}
	documents := docs.New(docs.Deps{Store: db, Events: events.NewBroker()})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	tx, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := docs.WriteDocumentText(joined, documents, artifactID, verification, actor, nil, true, nil); err != nil {
		t.Fatalf("write the Verification document's check: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the Verification document: %v", err)
	}
	evidence := &failingGateCIRead{store: cievents.StoreReader{Queryer: r.p}}
	r.b.Results = apiMoveDelivery.NewGateReader(core.Deps{
		Store: db, Docs: documents, Attributor: delivery.NewAttributor(),
		StagedCI: true, CIEvidence: evidence, CIRecords: evidence,
	}, nil).ResultsAt
	return r, evidence
}

type ciGateLandWrites struct {
	mergebotgithub.LandWrites
	landing *landingGitHub
}

func (w ciGateLandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	return w.landing.PostCheck(ctx, repo, post, beforeSend)
}

func TestMergeBotBlocksLandingWhenTheCIReadFails(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name  string
		event bool
	}{{"listener record", false}, {"stored record", true}} {
		t.Run(mode.name, func(t *testing.T) {
			for _, fail := range []bool{false, true} {
				t.Run(fmt.Sprintf("read_failed=%t", fail), func(t *testing.T) {
					testMergeBotLandingCIRead(t, mode.event, fail)
				})
			}
		})
	}
}

func testMergeBotLandingCIRead(t *testing.T, eventCI, fail bool) {
	t.Helper()
	var serverLanding atomic.Pointer[landingGitHub]
	endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "PUT /repos/" + stagingRepo + "/pulls/1/merge":
			if r.Header.Get("Authorization") != "Bearer stack-placeholder-"+brokertokens.GITHUB_MERGE_BOT_LAND {
				t.Error("the squash request did not use the merge grant")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			landing := serverLanding.Load()
			var body struct {
				Head    string `json:"sha"`
				Method  string `json:"merge_method"`
				Message string `json:"commit_message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Head != ciGateHead || body.Method != "squash" {
				t.Errorf("merge request = %+v (%v); want squash pinned to %s", body, err, ciGateHead)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sha, err := landing.SquashMerge(r.Context(), stagingRepo, 1, body.Head, body.Message, false)
			if err != nil {
				t.Errorf("fake GitHub refused a merge at the staged head: %v", err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			const merged = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			landing.mu.Lock()
			landing.commits[merged] = landing.commits[sha]
			landing.main, landing.pulls[1].mergeCommit = merged, merged
			landing.mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"merged":true,"sha":%q}`, merged)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	r, evidence := ciGateStaging(t, eventCI)
	_, landing := passedLanding(t, r)
	serverLanding.Store(landing)
	_, pem := githubtest.Key(t)
	writer, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ci-gate", ID: mergewindow.MergeBotApp, PEM: pem}, endpoint)
	if err != nil || writer == nil {
		t.Fatalf("create the merge writer's GitHub client: %v", err)
	}
	r.b.Writes = ciGateLandWrites{LandWrites: mergebotgithub.NewLandWrites(writer, r.p, stackGrants{}), landing: landing}
	if fail {
		evidence.unavailable.Store(true)
	}
	r.step(t)

	if !fail {
		if merges := landing.merges(); !slices.Equal(merges, []string{"merge #1 " + ciGateHead}) || !landed(t, r) {
			t.Fatalf("control with readable CI: merges=%v failure=%q logs=%s", merges, landingFailure(t, r), r.logs.String())
		}
		return
	}
	if merges := landing.merges(); len(merges) != 0 || landing.check(ciGateHead) == "success" {
		t.Fatalf("the bot authorized a merge after the CI read became unavailable at %s: merges=%v check=%q", ciGateHead, merges, landing.check(ciGateHead))
	}
	if d := departures(t, r, r.first(t).ID)[1]; evidence.failures.Load() == 0 || d.reason != mergebot.LeftNotReady ||
		!strings.Contains(d.test, mergebot.LeftOutFactIssueResults) {
		t.Fatalf("the final gate did not take #1 out on the failed CI read: failed reads=%d departure=%+v landing failure=%q logs=%s",
			evidence.failures.Load(), d, landingFailure(t, r), r.logs.String())
	}
}

func TestMergeBotRereadsCIForTheNextLandingUnit(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		fail bool
	}{{"CI stays readable", false}, {"CI fails after the first squash", true}} {
		t.Run(scenario.name, func(t *testing.T) {
			r, evidence := ciGateStagingWithMembers(t, true, 2)
			_, g := passedLanding(t, r)
			staging := r.first(t)
			if units := mergebot.StagingUnits(staging.Members); len(units) != 2 || len(units[0]) != 1 || len(units[1]) != 1 ||
				units[0][0].Number != 1 || units[1][0].Number != 2 || units[1][0].Head != ciGateHead {
				t.Fatalf("the passed staging contains units %v; want #1 then #2 at %s", units, ciGateHead)
			}
			if scenario.fail {
				g.onMerge = func() {
					if slices.Equal(g.applied, []int{1}) {
						evidence.unavailable.Store(true)
					}
				}
			}

			r.landSteps(t, g, 2)

			if !scenario.fail {
				want := []string{"merge #1 head-1", "merge #2 " + ciGateHead}
				if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
					t.Fatalf("control with readable CI: merge writes = %v, want %v, the second after the window read main at the first's merge; failure=%q logs=%s",
						got, want, landingFailure(t, r), r.logs.String())
				}
				return
			}
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || !slices.Equal(g.applied, []int{1}) || g.check(ciGateHead) == "success" {
				t.Fatalf("after the first successful squash made #2's CI unreadable: writes=%v merged=%v #2 check=%q failed reads=%d; want only #1 merged",
					got, g.applied, g.check(ciGateHead), evidence.failures.Load())
			}
			left := departures(t, r, staging.ID)
			if evidence.failures.Load() == 0 || len(left) != 1 || left[2].reason != mergebot.LeftNotReady {
				t.Fatalf("after #2's CI read became unavailable: failed reads=%d departures=%+v logs=%s",
					evidence.failures.Load(), left, r.logs.String())
			}
		})
	}
}

func recheckGroup(t *testing.T, r *stagingRig) {
	t.Helper()
	r.evaluate(t, r.b)
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("recording the group failed: %s", r.logs.String())
	}
}
