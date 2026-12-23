package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
			r, g := newLandingRig(t)
			linkGate(t, r, row.gc, 2)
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

// The landing reads each member's issue facts again just before the merge. A read that fails with
// GitHub's text, as the acceptance carry's token mint and forward-merge read can, ends the landing
// before any merge and records the member's departure. In each form the text takes, the
// departure's test, the landing's failure and the staging's discard store it with each lone
// carriage return a line feed.
func TestMergeBotReadyStoresTheTextOfAFailedRereadWithLineFeeds(t *testing.T) {
	for _, text := range gitHubTexts(http.StatusForbidden) {
		t.Run(text.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			linkGate(t, r, gateCase{"open", true, true, new(true)}, 2)
			r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				return mergebot.IssueResults{}, errors.New(text.text)
			}
			r.step(t)
			staging := r.first(t)
			if staging.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 {
				t.Fatalf("staging = %+v merges = %v, want the landing ended before any merge", staging, g.merges())
			}
			got := departures(t, r, staging.ID)
			two, left := got[2]
			if !left || len(got) != 1 || two.reason != mergebot.LeftNotReady {
				t.Fatalf("departures = %+v, want #2 alone, not_ready", got)
			}
			reason := "member #2 issue facts are unreadable: " + text.stored
			if two.test != reason {
				t.Errorf("merge_bot_staging_left.test = %q, want %q", two.test, reason)
			}
			if failure := landingFailure(t, r); failure != reason {
				t.Errorf("landing_failure = %q, want %q", failure, reason)
			}
			if discard := discardReason(t, r); discard != reason {
				t.Errorf("discard_reason = %q, want %q", discard, reason)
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
