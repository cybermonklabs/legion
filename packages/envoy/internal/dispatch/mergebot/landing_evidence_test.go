package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestMergeBotKeepsKnownFailuresWhenGroupSelectionIsMissing(t *testing.T) {
	const block, label = "group-check", "//pkg:mixed"
	for _, tc := range []struct {
		name            string
		failed, missing int
	}{
		{"failed_before_missing", 1, 2},
		{"missing_before_failed", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			st := r.first(t)
			if len(st.Members) < 2 || st.Members[0].Number != 1 || st.Members[1].Number != 2 {
				t.Fatalf("want #1 and #2 as the first two members, got %+v", st.Members)
			}
			attachIssueTeller(t, r)
			for i := range r.readiness.Snapshot.PullRequests {
				pr := &r.readiness.Snapshot.PullRequests[i]
				if pr.Number == tc.failed || pr.Number == tc.missing {
					pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
				}
			}
			r.b.Results = func(_ context.Context, issue, head, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				if issue != "TEST-1" || head != fmt.Sprintf("head-%d", number) || (number != tc.failed && number != tc.missing) {
					return mergebot.IssueResults{}, fmt.Errorf("unexpected issue read: %s #%d at %s", issue, number, head)
				}
				result := acceptedIssueResults()
				result.GroupChecks = []mergebot.GroupTargetCheck{{Block: block, Target: label}}
				return result, nil
			}
			failedHead := fmt.Sprintf("head-%d", tc.failed)
			seedFailedGroupEvidence(t, r, st, citarget.GroupMember{Number: tc.failed, Head: failedHead}, label)
			holdNewStagings(r)
			r.step(t)
			if len(g.posts()) != 0 || len(g.merges()) != 0 || r.first(t).EndedAt.IsZero() {
				t.Fatalf("incomplete group merged, posted, or stayed active: %v", g.calls)
			}
			left := recoveryLeft(t, r)
			if len(left) != len(st.Members) {
				t.Fatalf("departures = %+v, want one per member", left)
			}
			for _, member := range left {
				if member.Number == tc.failed {
					if member.Reason != mergebot.LeftGroupCheckFailed || member.Test != block {
						t.Errorf("failed member #%d lost its known failed check: %+v", tc.failed, member)
					}
				} else if member.Reason != mergebot.LeftSelectionMissing {
					t.Errorf("member #%d without a proved failure has departure %+v", member.Number, member)
				}
			}
			heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, st.Members)
			if err != nil || len(heads) != 1 || !slices.Equal(heads[tc.failed], []string{failedHead}) {
				t.Errorf("excluded heads = %v (%v), want #%d at %s alone", heads, err, tc.failed, failedHead)
			}
			cooldown, err := r.s.StagingCooldown(t.Context(), stagingRepo, st.Members)
			if err != nil || !cooldown.Active {
				t.Errorf("missing selection did not defer the exact group: %+v (%v)", cooldown, err)
			}
			r.step(t)
			bodies := issueCommentBodies(t, r)
			if len(bodies) != 2 {
				t.Fatalf("want one notice for each linked issue check, got %q", bodies)
			}
			for _, body := range bodies {
				if strings.HasPrefix(body, fmt.Sprintf("#%d at ", tc.failed)) {
					if !strings.Contains(body, "holds this head until a new head") || !strings.Contains(body, "Unproved check:\n```\n"+block+"\n```") {
						t.Errorf("proved failure needs its check and head hold: %q", body)
					}
				} else if !strings.HasPrefix(body, fmt.Sprintf("#%d at ", tc.missing)) ||
					!strings.Contains(body, "selection evidence for the group is incomplete") || strings.Contains(body, "holds this head") {
					t.Errorf("notice must describe the incomplete group without blaming a head: %q", body)
				}
			}
		})
	}
}

func TestMergeBotKeepsKnownFailuresWhenALaterMemberIsNotReady(t *testing.T) {
	const block, label = "group-check", "//pkg:mixed"
	r, g := newLandingRig(t)
	st := r.first(t)
	attachIssueTeller(t, r)
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		switch pr.Number {
		case 1:
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
		case 2:
			pr.Draft = true
		}
	}
	r.b.Results = func(_ context.Context, issue, head, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		if issue != "TEST-1" || head != "head-1" || number != 1 {
			return mergebot.IssueResults{}, fmt.Errorf("unexpected issue read: %s #%d at %s", issue, number, head)
		}
		result := acceptedIssueResults()
		result.GroupChecks = []mergebot.GroupTargetCheck{{Block: block, Target: label}}
		return result, nil
	}
	seedFailedGroupEvidence(t, r, st, citarget.GroupMember{Number: 1, Head: "head-1"}, label)
	holdNewStagings(r)
	r.step(t)
	if len(g.posts()) != 0 || len(g.merges()) != 0 || r.first(t).EndedAt.IsZero() {
		t.Fatalf("not-ready group merged, posted, or stayed active: %v", g.calls)
	}
	left := recoveryLeft(t, r)
	if len(left) != 2 || left[0].Number != 1 || left[0].Reason != mergebot.LeftGroupCheckFailed || left[0].Test != block ||
		left[1].Number != 2 || left[1].Reason != mergebot.LeftNotReady {
		t.Errorf("departures = %+v, want #1's known failed check and #2 not ready", left)
	}
	heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, st.Members)
	if err != nil || len(heads) != 1 || !slices.Equal(heads[1], []string{"head-1"}) {
		t.Errorf("excluded heads = %v (%v), want #1 at head-1 alone", heads, err)
	}
}

func seedFailedGroupEvidence(t *testing.T, r *stagingRig, st mergebot.Staging, member citarget.GroupMember, label string) {
	t.Helper()
	push := st.Pushes[len(st.Pushes)-1]
	h := citarget.Header{Repository: stagingRepo, Commit: st.SHA, EventName: "push", Ref: "refs/heads/" + push.Ref,
		RunID: push.Run, RunAttempt: 1, CheckRunID: 9001, Job: "selection-report", Members: []citarget.GroupMember{member}}
	if _, err := cireports.AppendSelection(t.Context(), r.p, "ACME", h, st.BaseSHA,
		[]citarget.SelectedTarget{{Label: label, Selected: true, Tags: []string{}}}); err != nil {
		t.Fatal(err)
	}
	h.Job, h.CheckRunID, h.Unit, h.Invocation = "tests", 9002, "tests-1", "test"
	if _, err := cireports.AppendTarget(t.Context(), r.p, "ACME", citarget.Report{
		Header: h,
		Records: []citarget.Record{{
			ID:     citarget.ResultID{Label: label, Configuration: citarget.ConfigurationID{ID: "config"}, Run: 1, Shard: 1, Attempt: 1},
			Status: "FAILED", Execution: "executed",
		}},
		Summaries: []citarget.Summary{{Label: label, Configuration: "config", Status: "FAILED", Runs: 1, Shards: 1, Total: 1}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMergeBotLandsDirectExcludesOnlyAReviewRefusal(t *testing.T) {
	for _, row := range []struct {
		name, decision string
		excluded       bool
	}{
		{"review_required", "REVIEW_REQUIRED", true},
		{"changes_requested", "CHANGES_REQUESTED", true},
		{"unrelated_refusal", "APPROVED", false},
		{"undecided_refusal", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.reviewDecisions = map[int]string{1: row.decision}
			g.refuse[1] = "The pull request is blocked by the repository rules."
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("merges = %v, want the refused merge of #1 alone", got)
			}
			if !slices.Contains(g.calls, "review decision #1 head-1") {
				t.Fatalf("no fresh review decision of the refused head: %v", g.calls)
			}
			m := r.group.Members[0]
			heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
			if err != nil || slices.Contains(heads[m.Number], m.Head) != row.excluded {
				t.Fatalf("excluded heads = %v (%v), want #1 excluded=%t", heads, err, row.excluded)
			}
			if !row.excluded {
				return
			}
			if _, err := r.p.Exec(t.Context(), `insert into merge_window_events
				(repo,number,head,kind,source,source_id,event_at,recorded_at)
				values($1,1,$2,'approved','github','after-refusal',clock_timestamp(),clock_timestamp())`,
				stagingRepo, m.Head); err != nil {
				t.Fatal(err)
			}
			heads, err = r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
			if err != nil || slices.Contains(heads[m.Number], m.Head) {
				t.Fatalf("excluded heads after a new review = %v (%v), want #1 released", heads, err)
			}
		})
	}
}

func TestMergeBotLandsDirectExcludesAReviewRefusedStackLayer(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.reviewDecisions = map[int]string{2: "REVIEW_REQUIRED", 3: "APPROVED"}
	g.pending = 1
	r.step(t)
	r.landSteps(t, g, 1)
	if len(g.requests) != 1 {
		t.Fatalf("stack merge requests = %v, want one pending request", g.requests)
	}
	for id := range g.requests {
		g.failRequest(id, "The pull request is blocked by the repository rules.")
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) ||
		g.check("head-2") != "failure" || g.check("head-3") != "failure" || r.first(t).EndedAt.IsZero() {
		t.Fatalf("stack refusal did not stop landing: merges %v, calls %v", got, g.calls)
	}
	heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
	if err != nil || len(heads) != 1 || !slices.Equal(heads[2], []string{"head-2"}) {
		t.Fatalf("excluded heads = %v (%v), want only #2 at head-2 after the stack refusal", heads, err)
	}
}

func TestMergeBotPostsOnlyWhereTheGroupProvesTheIssuesChecks(t *testing.T) {
	const block, label = "check-group-2", "//pkg:proved"
	for _, row := range []struct {
		name, report string
		reached      bool
		wantMerge    bool
	}{
		{"reached_failed", "failed", true, false},
		{"reached_missing", "missing", true, false},
		{"wrong_member", "wrong_member", true, false},
		{"wrong_head", "wrong_head", true, false},
		{"agent_recorded_not_group", "missing", true, true},
		{"member_head_not_group", "member_head", true, false},
		{"all_proved_pass", "passed", true, true},
		{"not_selected", "wrong_member", false, true},
		{"empty_reached_set", "missing", false, true},
		{"target_only_in_universe", "missing", false, true},
		{"selection_missing", "missing", false, false},
		{"failed_member_excluded", "failed", true, false},
		{"failure_comment", "failed", true, false},
		{"other_members_restage", "failed", true, false},
		{"checks_before_first_merge", "failed", true, false},
		{"atomic_failure", "failed", true, false},
		{"group_only_not_due_at_head", "passed", true, true},
		{"wrong_staging_commit", "wrong_commit", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			useGate := row.name == "agent_recorded_not_group" || row.name == "group_only_not_due_at_head"
			fixture := newStagingRig(t)
			if useGate {
				// Use one full commit ID at the staging, window and GitHub boundaries.
				head := strings.Repeat("b", 40)
				fixture.group.Members[1].Head = head
				pr := &fixture.readiness.Snapshot.PullRequests[1]
				pr.Head = head
				pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
				setStagingGitHubInputs(pr, fixture.readiness.Snapshot.BaseSHA)
				fixture.readiness.Evaluation.Admissions[1].Head = head
				usePostingGate(t, fixture, "TEST-1", head, block, label, row.name == "agent_recorded_not_group")
			}
			r, g := startLandingRig(t, fixture)
			st := r.first(t)
			push := st.Pushes[len(st.Pushes)-1]
			checkedHead := st.Members[1].Head
			const issueKey = "TEST-1"
			if !useGate {
				attachIssueTeller(t, r)
			}
			for i := range r.readiness.Snapshot.PullRequests {
				pr := &r.readiness.Snapshot.PullRequests[i]
				if pr.Number == 2 || row.name == "atomic_failure" && pr.Number == 3 || row.name == "selection_missing" {
					pr.Rank.HasIssue, pr.Rank.IssueKey = true, issueKey
				}
			}
			if !useGate {
				r.b.Results = func(_ context.Context, issue, head, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					if row.name == "selection_missing" && number != 2 {
						return acceptedIssueResults(), nil
					}
					if issue != issueKey || (number != 2 && !(row.name == "atomic_failure" && number == 3)) || head != fmt.Sprintf("head-%d", number) {
						return mergebot.IssueResults{}, fmt.Errorf("wrong issue read: %s #%d at %s", issue, number, head)
					}
					result := acceptedIssueResults()
					result.GroupChecks = []mergebot.GroupTargetCheck{{Block: block, Target: label}}
					return result, nil
				}
			}
			members := make([]citarget.GroupMember, 0, len(st.Members))
			for _, m := range st.Members {
				members = append(members, citarget.GroupMember{Number: m.Number, Head: m.Head})
			}
			header := citarget.Header{Repository: stagingRepo, Commit: st.SHA, EventName: "push", Ref: "refs/heads/" + push.Ref,
				RunID: push.Run, RunAttempt: 1, CheckRunID: 9001, Job: "selection-report", Members: members}
			selected := []citarget.SelectedTarget{{Label: label, Selected: row.reached, Tags: []string{}}}
			if row.name == "empty_reached_set" {
				selected = selected[:0]
			}
			if row.name != "selection_missing" {
				if _, err := cireports.AppendSelection(t.Context(), r.p, "ACME", header, st.BaseSHA, selected); err != nil {
					t.Fatal(err)
				}
			}
			if row.report != "missing" {
				header.Job, header.CheckRunID, header.Unit, header.Invocation = "tests", 9002, "tests-1", "test"
				switch row.report {
				case "wrong_member":
					header.Members = append(slices.Clone(members[:1]), members[2:]...)
				case "wrong_head":
					header.Members = slices.Clone(members)
					header.Members[1].Head = "earlier-head-2"
				case "member_head":
					header.Commit, header.EventName, header.Members = "head-2", "pull_request", nil
				case "wrong_commit":
					header.Commit = "another-staging-commit"
				}
				status := "PASSED"
				if row.report == "failed" {
					status = "FAILED"
				}
				if _, err := cireports.AppendTarget(t.Context(), r.p, "ACME", citarget.Report{
					Header: header,
					Records: []citarget.Record{{
						ID:     citarget.ResultID{Label: label, Configuration: citarget.ConfigurationID{ID: "config"}, Run: 1, Shard: 1, Attempt: 1},
						Status: status, Execution: "executed",
					}},
					Summaries: []citarget.Summary{{Label: label, Configuration: "config", Status: status, Runs: 1, Shards: 1, Total: 1}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			holdNewStagings(r)
			if row.name == "atomic_failure" {
				if _, err := r.p.Exec(t.Context(), `alter table merge_bot_staging_left add constraint planted_departure_failure check (number <> 3)`); err != nil {
					t.Fatal(err)
				}
				r.step(t)
				after := r.first(t)
				var revoked bool
				if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, st.ID).Scan(&revoked); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(r.logs.String(), "planted_departure_failure") {
					t.Fatalf("the second insert did not hit the planted failure: %s", r.logs.String())
				}
				if departures := recoveryLeft(t, r); len(departures) != 0 || landingFailure(t, r) != "" || !after.EndedAt.IsZero() ||
					after.Verdict != st.Verdict || revoked || len(g.posts()) != 0 || len(g.merges()) != 0 {
					t.Fatalf("partially committed failed landing: departures=%+v, staging=%+v, failure=%q, calls=%v",
						departures, after, landingFailure(t, r), g.calls)
				}
				if _, err := r.p.Exec(t.Context(), `alter table merge_bot_staging_left drop constraint planted_departure_failure`); err != nil {
					t.Fatal(err)
				}
			}
			r.step(t)
			if row.wantMerge {
				// Later units re-read their GitHub observations at the base the previous unit made.
				r.landSteps(t, g, len(st.Members)-1)
				if len(g.merges()) != 4 || g.check(checkedHead) != "success" || !landed(t, r) {
					t.Fatalf("the group did not land: merges=%v checks=%v logs=%s", g.merges(), g.posts(), r.logs.String())
				}
				return
			}
			if len(g.merges()) != 0 || len(g.posts()) != 0 {
				t.Fatalf("the group posted or merged before all reached issue checks passed: merges=%v posts=%v", g.merges(), g.posts())
			}
			if row.name == "failed_member_excluded" || row.name == "failure_comment" || row.name == "other_members_restage" {
				left := recoveryLeft(t, r)
				if len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftGroupCheckFailed || !strings.Contains(left[0].Test, block) {
					t.Fatalf("departures = %+v, want #2 alone and its check %s", left, block)
				}
				heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
				if err != nil || len(heads) != 1 || !slices.Contains(heads[2], "head-2") {
					t.Fatalf("excluded heads = %v (%v), want #2 at head-2 alone", heads, err)
				}
			}
			if row.name == "failure_comment" {
				// The next staging tick drains departures, even if no other staging can start.
				r.step(t)
				bodies := issueCommentBodies(t, r)
				if len(bodies) != 1 || !strings.Contains(bodies[0], "The merge bot holds this head until a new head.\nUnproved check:\n```\n"+block+"\n```") ||
					!strings.Contains(bodies[0], fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d", stagingRepo, push.Run)) {
					t.Fatalf("failed check notice = %q; want exactly one comment for %s and run %d; logs: %s", bodies, block, push.Run, r.logs.String())
				}
			}
			if row.name == "selection_missing" {
				r.step(t)
				if stages := r.all(t); len(stages) != 1 || stages[0].EndedAt.IsZero() || len(g.merges()) != 0 || len(g.posts()) != 0 {
					t.Fatalf("missing selection did not cool down the same group: %d stagings, merges %v, posts %v", len(stages), g.merges(), g.posts())
				}
				cooldown, err := r.s.StagingCooldown(t.Context(), stagingRepo, st.Members)
				if err != nil || !cooldown.Active || cooldown.Until.Sub(r.first(t).EndedAt) != 30*time.Minute {
					t.Fatalf("missing selection cooldown = %+v (%v), want 30 minutes", cooldown, err)
				}
				if !strings.Contains(r.logs.String(), `level=ERROR msg="dispatch: merge bot: the staging run sent no selection report`) {
					t.Fatalf("the blocked landing did not log the missing selection as an error: %s", r.logs.String())
				}
				heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, st.Members)
				if err != nil || len(heads) != 0 || slices.ContainsFunc(recoveryLeft(t, r), func(left mergebot.StagingLeft) bool {
					return left.Reason == mergebot.LeftGroupCheckFailed
				}) {
					t.Fatalf("missing selection blamed a member: %v (%v)", heads, err)
				}
				bodies := issueCommentBodies(t, r)
				if len(bodies) != len(st.Members) {
					t.Fatalf("missing selection notices = %q; want one per member", bodies)
				}
				for _, body := range bodies {
					if !strings.Contains(body, "selection evidence for the group is incomplete") ||
						!strings.Contains(body, fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d", stagingRepo, push.Run)) {
						t.Fatalf("missing selection notice does not explain the blocked run: %q", body)
					}
				}
			}
			if row.name == "atomic_failure" {
				left := recoveryLeft(t, r)
				if len(left) != 2 || left[0].Number != 2 || left[1].Number != 3 || !slices.Equal([]string{left[0].Reason, left[1].Reason},
					[]string{mergebot.LeftGroupCheckFailed, mergebot.LeftGroupCheckFailed}) || landingFailure(t, r) == "" || r.first(t).EndedAt.IsZero() {
					t.Fatalf("retry did not commit both departures and end the landing: departures=%+v, failure=%q", left, landingFailure(t, r))
				}
			}
			if row.name == "other_members_restage" {
				r.step(t)
				if len(g.merges()) != 0 || len(g.posts()) != 0 || r.first(t).EndedAt.IsZero() {
					t.Fatalf("the failed staging was reused: merges=%v posts=%v", g.merges(), g.posts())
				}
				stages := r.all(t)
				if len(stages) != 2 || !slices.EqualFunc(stages[1].Members, append(slices.Clone(st.Members[:1]), st.Members[2:]...),
					func(x, y mergebot.Member) bool { return x.Number == y.Number && x.Head == y.Head }) {
					t.Fatalf("restaging = %+v, want the other three members once", stages)
				}
			}
		})
	}
}

func usePostingGate(t *testing.T, r *stagingRig, issue, head, block, label string, recorded bool) {
	t.Helper()
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	ctx := t.Context()
	deps := attachIssueTeller(t, r)
	deps.Attributor = delivery.NewAttributor()
	project := "TEST"
	if _, err := r.p.Exec(ctx, `update projects set default_repo=$2 where key=$1`, project, stagingRepo); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
		Repo: stagingRepo, Number: 2, HeadSHA: head, HeadRef: "branch-2", BaseRef: botBranch,
		IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		CheckedAt: new(botPassAt),
		URL:       fmt.Sprintf("https://github.com/%s/pull/2", stagingRepo),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(ctx, `insert into design_gate_publications(issue,published_at,open,open_present) values($1,now(),true,true)`, issue); err != nil {
		t.Fatal(err)
	}
	acceptor := model.Actor{Kind: "session", ID: "legion-daemon:TEST", Proven: true}
	if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
		if _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: issue, Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
			Tasks: []workflowstore.PlanTask{{ID: "build", Steps: []string{"acceptance:owner"}}},
		}, acceptor, botPassAt); err != nil {
			return err
		}
		_, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: issue, Task: new("build"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
			StartedAt: new(botPassAt), EndedAt: new(botPassAt), Result: new(workflowstore.ResultPassed), EndCommit: new(head),
			PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: 2},
		}, acceptor, botPassAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "user", ID: "alice"}
	role := model.ArtifactRoleVerification
	artifact, _, err := docs.CreateDocument(joined, deps.Docs, docs.NewArtifact{
		IssueKey: &issue, Project: &project, RefPrefix: issue, Slug: "verification-md",
		Name: "verification.md", Role: &role, CreatedBy: actor,
	}, fmt.Sprintf(":::check{#%s ci_target=%q negative_control=\"Fail the target.\"}\nThe target passes.\n:::\n", block, label))
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := deps.Docs.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatal(err)
	}
	if recorded {
		tag, err := r.p.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id,
			check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, commit_repo)
			select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2,
				'pass', '{"kind":"session","id":"ses-tester"}', $3
			from document_blocks where artifact_id=$4 and block_id=$5`, issue, head, stagingRepo, artifact.ID, block)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("seed the agent's check result: %v, wrote %d rows", err, tag.RowsAffected())
		}
	} else {
		h := citarget.Header{Repository: stagingRepo, Commit: head, EventName: "pull_request", CheckRunID: 9000}
		if _, err := cireports.AppendSelection(ctx, r.p, project, h, strings.Repeat("a", 40),
			[]citarget.SelectedTarget{{Label: label, Selected: false, Tags: []string{}}}); err != nil {
			t.Fatal(err)
		}
	}
	r.b.Results = api.NewGateReader(deps, nil).ResultsAt
}
