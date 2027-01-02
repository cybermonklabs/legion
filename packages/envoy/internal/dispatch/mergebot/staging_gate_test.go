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
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"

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
			r.b.Results = apidelivery.NewGateReader(core.Deps{Store: &store.Store{Pool: r.p}, Attributor: delivery.NewAttributor()}, nil).ResultsAt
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
	r.b.Results = apidelivery.NewGateReader(core.Deps{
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
	if evidence.failures.Load() == 0 || !strings.Contains(landingFailure(t, r), mergebot.LeftOutFactIssueResults) {
		t.Fatalf("the final gate did not block on the failed CI read: failed reads=%d landing failure=%q logs=%s",
			evidence.failures.Load(), landingFailure(t, r), r.logs.String())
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

type taskReadinessReview struct {
	version      int
	state        string
	person       bool
	answers      bool
	verification bool
}

type taskReadinessCase struct {
	name         string
	pull         int
	positional   bool
	mergeOnly    bool
	steps        []string
	versions     int
	verification bool
	request      int
	reviews      []taskReadinessReview
	standing     *bool
	attempts     []string
	ready        bool
}

// An issue whose work runs as tasks is ready once its work has started and, where its project
// gates a step, the step's document has had its first authorized approval. A later draft or a later
// version sent back does not close it, and the daemon's design gate publication changes no answer.
// An issue whose newest plan is not in task form still takes its answer from the publication alone.
func TestMergeBotReadyAnswersATaskIssuesDesignReadinessFromDispatch(t *testing.T) {
	t.Parallel()
	approvedByAPerson := taskReadinessReview{version: 1, state: "approved", person: true}
	verificationApproved := taskReadinessReview{version: 1, state: "approved", person: true, verification: true}
	work, spec := []string{"implementer"}, []string{model.GatedStepSpec}
	specAndCriteria := []string{model.GatedStepSpec, model.GatedStepCriteria}
	cases := []taskReadinessCase{
		{name: "approval required and never given", steps: spec, versions: 1, attempts: work},
		{name: "approval required and given only by an agent", steps: spec, versions: 1,
			reviews: []taskReadinessReview{{version: 1, state: "approved"}}, attempts: work},
		{name: "first approval given and work started", steps: spec, versions: 1,
			reviews: []taskReadinessReview{approvedByAPerson}, standing: new(true), attempts: work, ready: true},
		{name: "a positional receipt does not start native work before approval", mergeOnly: true, pull: 2, steps: spec, versions: 1},
		{name: "a positional receipt does not start native work after approval", mergeOnly: true, pull: 2, steps: spec, versions: 1,
			reviews: []taskReadinessReview{approvedByAPerson}},
		{name: "a newer draft after the first approval", steps: spec, versions: 2,
			reviews: []taskReadinessReview{approvedByAPerson}, attempts: work, ready: true},
		{name: "a newer version waiting for its approval", steps: spec, versions: 2, request: 2,
			reviews: []taskReadinessReview{approvedByAPerson}, attempts: work, ready: true},
		{name: "a newer version sent back after the first approval", steps: spec, versions: 2, request: 2,
			reviews:  []taskReadinessReview{approvedByAPerson, {version: 2, state: "changes_requested", person: true, answers: true}},
			standing: new(false), attempts: work, ready: true},
		{name: "first approval given and no work started", steps: spec, versions: 1,
			reviews: []taskReadinessReview{approvedByAPerson}},
		{name: "a required step with no document", steps: specAndCriteria, versions: 1,
			reviews: []taskReadinessReview{approvedByAPerson}, attempts: work},
		{name: "the spec approved and the Verification document not", steps: specAndCriteria, versions: 1, verification: true,
			reviews: []taskReadinessReview{approvedByAPerson}, attempts: work},
		{name: "the spec and the Verification document approved", steps: specAndCriteria, versions: 1, verification: true,
			reviews: []taskReadinessReview{approvedByAPerson, verificationApproved}, attempts: work, ready: true},
		{name: "approval not required and work started", versions: 1, attempts: work, ready: true},
		{name: "approval not required and only the plan started", versions: 1, attempts: []string{"planner"}},
		{name: "approval not required and no work started", versions: 1},
	}
	publications := []gateCase{
		{"no publication", false, false, nil},
		{"publication open=false", true, true, new(false)},
		{"publication open=true", true, true, new(true)},
	}
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		for _, tc := range cases {
			for _, publication := range publications {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, tc.name, publication.name), func(t *testing.T) {
					t.Parallel()
					assertTaskReadiness(t, mode, tc, publication, tc.ready)
				})
			}
		}
		positional := taskReadinessCase{name: "no task-form plan", positional: true, steps: spec, versions: 1,
			reviews: []taskReadinessReview{approvedByAPerson}, attempts: work}
		for _, publication := range publications {
			t.Run(fmt.Sprintf("%s/%s/%s", mode, positional.name, publication.name), func(t *testing.T) {
				t.Parallel()
				assertTaskReadiness(t, mode, positional, publication, publication.open != nil && *publication.open)
			})
		}
	}
}

func assertTaskReadiness(t *testing.T, mode string, tc taskReadinessCase, publication gateCase, ready bool) {
	t.Helper()
	const issue, number = "GATE-1", 2
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mode
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGateToPullRequest(t, r, publication, number, 0)
	pulls := r.readiness.Snapshot.PullRequests
	pr := &pulls[slices.IndexFunc(pulls, func(pr mergewindow.PullRequest) bool { return pr.Number == number })]
	pr.StoredHeadRef = "legion/" + issue
	if tc.mergeOnly {
		const branch = "deps/existing"
		head := strings.Repeat("a", 40)
		pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
		pr.HeadRef, pr.StoredHeadRef = branch, branch
		setStagingGitHubInputs(pr, r.readiness.Snapshot.BaseSHA)
		for i := range r.readiness.Evaluation.Admissions {
			if r.readiness.Evaluation.Admissions[i].Number == number {
				r.readiness.Evaluation.Admissions[i].Head = head
			}
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), r.p, nil, delivery.PullRequestHead{
			Repo: stagingRepo, Number: number, HeadRef: branch, HeadSHA: pr.Head, BaseRef: pr.BaseRef, State: "open",
			IssueKey: new(issue), AttributionSource: "title", AttributionComplete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(t.Context(), r.p, func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
				ID: uuid.NewString(), Issue: issue, Task: new("review"), Place: new(1), Generation: new(int64(1)),
				Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), StartedAt: new(botPassAt),
				EndedAt: new(botPassAt), Result: new(workflowstore.ResultPassed), EndCommit: new(pr.Head),
				PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: number},
			}, model.Actor{Kind: "session", ID: "legion-daemon:GATE", Proven: true}, botPassAt)
			return err
		}); err != nil {
			t.Fatalf("record the daemon's acceptance of the existing pull at %s: %v", pr.Head, err)
		}
		r.b.Results = apidelivery.NewGateReader(core.Deps{Store: &store.Store{Pool: r.p}, Attributor: delivery.NewAttributor()}, nil).ResultsAt
	}
	seedTaskReadiness(t, r, issue, tc)

	recheckGroup(t, r)
	group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found {
		t.Fatalf("last group = %v %v", found, err)
	}
	member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == number })
	held := slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
		return l.Number == number && l.Reason == mergebot.LeftOutDesignGateNotOpen
	})
	if member != ready || held == ready {
		t.Fatalf("group = %+v; want #%d a member %t, left out for its design %t", group, number, ready, !ready)
	}
}

func seedTaskReadiness(t *testing.T, r *stagingRig, issue string, tc taskReadinessCase) {
	t.Helper()
	ctx := t.Context()
	gated := append([]string{}, tc.steps...)
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:GATE", Proven: true}
	plans := [][]workflowstore.PlanTask{{{ID: "build", Role: "implementer"}}}
	if tc.mergeOnly {
		plans[0] = []workflowstore.PlanTask{{ID: "review", Role: "reviewer", Repository: stagingRepo, PullRequest: tc.pull}}
	}
	if tc.positional {
		plans = append(plans, []workflowstore.PlanTask{{ID: "build", Steps: []string{"implementer"}}})
	}
	var planID, document, verification string
	if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update projects set gated_steps = $2 where key = split_part($1, '-', 1)`, issue, gated); err != nil {
			return err
		}
		for generation, tasks := range plans {
			plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
				ID: uuid.NewString(), Issue: issue, Generation: new(int64(generation + 1)), Source: new(workflowstore.PlanSourceDefault),
				Tasks: tasks,
			}, daemon, botPassAt)
			if err != nil {
				return err
			}
			planID = plan.ID
		}
		if err := tx.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, project_key, 'spec-md', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from issues where key = $1
			returning id::text`, issue).Scan(&document); err != nil || !tc.verification {
			return err
		}
		return tx.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			select key, project_key, 'verification-md', 'verification.md', 'doc', $2, '{"kind":"user","id":"alice"}' from issues where key = $1
			returning id::text`, issue, model.ArtifactRoleVerification).Scan(&verification)
	}); err != nil {
		t.Fatalf("seed %s's project, plans and documents: %v", issue, err)
	}
	if plan, err := workflowstore.NewestPlan(ctx, r.p, issue); err != nil || plan == nil || plan.ID != planID || plan.TaskForm() == tc.positional {
		t.Fatalf("%s's newest plan = %+v, %v; want %s, in task form %t", issue, plan, err, planID, !tc.positional)
	}
	documents := docs.New(docs.Deps{Store: &store.Store{Pool: r.p}, Events: events.NewBroker()})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	for _, written := range []struct {
		id       string
		versions int
	}{{document, tc.versions}, {verification, 1}} {
		if written.id == "" {
			continue
		}
		for version := 1; version <= written.versions; version++ {
			if err := writeDocumentVersion(ctx, r.p, documents, written.id, version); err != nil {
				t.Fatalf("write version %d of %s's document %s: %v", version, issue, written.id, err)
			}
		}
		var latest int
		if err := r.p.QueryRow(ctx, `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, written.id).Scan(&latest); err != nil || latest != written.versions {
			t.Fatalf("%s's document %s holds %d versions, %v; want %d", issue, written.id, latest, err, written.versions)
		}
	}
	var request *string
	if tc.request > 0 {
		approval := fmt.Sprintf(`{"artifact_id":%[1]q,"name":"spec.md","version":%[2]d,"requested_version":%[2]d,
			"documents":[{"artifact_id":%[1]q,"name":"spec.md","version":%[2]d,"requested_version":%[2]d}]}`, document, tc.request)
		request = new("")
		if err := r.p.QueryRow(ctx, `insert into asks (issue_key, author, question, kind, approval)
			values ($1, '{"kind":"session","id":"legion-daemon:GATE","proven":true}', 'Approve the spec?', 'approval', $2::jsonb)
			returning id::text`, issue, approval).Scan(request); err != nil {
			t.Fatalf("ask a person to approve version %d of %s's spec: %v", tc.request, issue, err)
		}
	}
	for _, review := range tc.reviews {
		actor := `{"kind":"session","id":"legion-daemon:GATE","proven":true}`
		if review.person {
			actor = `{"kind":"user","id":"alice"}`
		}
		var answers *string
		if review.answers {
			answers = request
		}
		target := document
		if review.verification {
			target = verification
		}
		if _, err := r.p.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, kind, actor, ask_id)
			values ($1, $2, $3, 'person', $4::jsonb, $5::uuid)`, target, review.version, review.state, actor, answers); err != nil {
			t.Fatalf("record %+v on %s's document %s: %v", review, issue, target, err)
		}
	}
	if tc.standing != nil {
		if basis, err := core.ReadTaskApprovalBasis(ctx, r.p, document); err != nil || basis.Approved != *tc.standing {
			t.Fatalf("the rule a task's start reads finds %s's spec approved %t at version %d, %v; want approved %t",
				issue, basis.Approved, basis.Version, err, *tc.standing)
		}
	}
	for _, role := range tc.attempts {
		id, key := "build", "default/build"
		if role == "planner" {
			id, key = workflowstore.PlanningTaskKey, workflowstore.PlanningTaskKey
		}
		if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3) on conflict do nothing`,
				issue, key, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `with attempt as (
					insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
					values ($1, $2, $3, gen_random_uuid(), split_part($1, '-', 1), $5, 1, jsonb_build_object('id', $3::text, 'role', $4::text))
					returning id
				)
				update workflow_task_slots s set attempt = attempt.id from attempt where s.issue_key = $1 and s.task_key = $2`,
				issue, key, id, role, planID)
			return err
		}); err != nil {
			t.Fatalf("start a %s attempt on %s: %v", role, issue, err)
		}
	}
}

func writeDocumentVersion(ctx context.Context, p *store.Pool, documents *docs.Service, document string, version int) error {
	var replaced *model.EditPrecondition
	if version > 1 {
		_, token, err := documents.TextWithToken(ctx, document)
		if err != nil {
			return err
		}
		replaced = &model.EditPrecondition{Document: token}
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	text := fmt.Sprintf("# Design\n\nVersion %d of the document.\n", version)
	if _, err := docs.WriteDocumentText(joined, documents, document, text, model.Actor{Kind: "user", ID: "alice"}, nil, version == 1, replaced); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}
