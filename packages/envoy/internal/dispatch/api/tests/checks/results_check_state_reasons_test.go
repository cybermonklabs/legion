//go:build testhooks

package checks_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	noNewReasonHead       = "1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
	noNewReasonUnheaded   = "2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
	noNewReasonMergedHead = "3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	noNewReasonMerge      = "4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
	noNewReasonOnMain     = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	noNewReasonOtherHead  = "6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d"
)

var noNewReasonChecks = apitest.CheckStatesTwoChecks + "\n" +
	apitest.CheckStatesBlock("k5", `when="after_merge"`, "Production answers at the merged commit.")

func noNewReasonRead(t *testing.T, rig *testserver.CheckStatesRig, issue string) map[string]displaymodel.CheckBlock {
	t.Helper()
	body, _, err := api.ServerReadIssueChecksForTest(rig.Served, t.Context(), issue, "", false, nil, nil)
	if err != nil {
		t.Fatalf("setup: the read of %s on the server with a GitHub App: %v; GitHub took %v", issue, err, rig.Github.Logged())
	}
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range body.Checks {
		checks[check.BlockID] = check
	}
	return checks
}

// TestTheCheckStateEventNeverCarriesANewReason puts two results-only reasons in the results read.
// The first issue has a pass at a commit whose pull requests were never recorded. The second has
// a pass on main whose comparison with the merge cannot run after the comparison budget is spent.
// Both issues must publish check.state_changed events with reasons the daemon's intake accepts.
func TestTheCheckStateEventNeverCarriesANewReason(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, noNewReasonChecks)
	ctx, pool, unrecorded := t.Context(), rig.Database.Pool, rig.Issue
	pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", noNewReasonHead, unrecorded, time.Now())
	testserver.EachHeadResult(t, rig.Handler, unrecorded, "k1", "tester", "pass", noNewReasonHead)
	testserver.EachHeadResult(t, rig.Handler, unrecorded, "k1", "tester", "pass", noNewReasonUnheaded)

	spent := rig.FileIssue(t, "A change merged into main")
	rig.Upload(t, spent, noNewReasonChecks)
	pushHead(t, rig.Database, apitest.CiJobRepository, 72, "", noNewReasonOtherHead, spent, time.Now())
	testserver.EachHeadResult(t, rig.Handler, spent, "k1", "tester", "pass", noNewReasonOtherHead)
	mergedAt := time.Now().Add(-time.Hour)
	head := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.CiJobRepository, Number: 71, HeadSHA: noNewReasonMergedHead, HeadRef: "legion/merged", BaseRef: "main",
		State: "merged", IssueKey: &spent, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CiJobRepository, 71), EventAt: &mergedAt, CheckedAt: &mergedAt,
		MergeCommitSHA: noNewReasonMerge, MergedAt: &mergedAt,
	})
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store the merge of #71 into main at %.7s: %v", noNewReasonMerge, err)
	}
	apitest.SeedAfterMergeMain(t, rig.Database, apitest.CiJobRepository, noNewReasonOnMain)
	atX := testserver.EachHeadResult(t, rig.Handler, spent, "k5", "tester", "pass", noNewReasonOnMain)
	share := &delivery.SendAllowance{Pool: pool, Name: delivery.ResultsComparisonAllowance, PerHour: delivery.ResultsComparisonSendsPerHour}
	for send := range 60 {
		if err := share.Permit(ctx); err != nil {
			t.Fatalf("spend send %d of the results_comparison share: %v", send+1, err)
		}
	}

	var setup []string
	if stands := noNewReasonRead(t, rig, unrecorded)["k1"].PassStands; stands.Reason != "not_recorded" {
		setup = append(setup, fmt.Sprintf("%s: k1's pass_stands is %q (reason %q), want the reason \"not_recorded\"", unrecorded, stands.Answer, stands.Reason))
	}
	placed := false
	for _, result := range noNewReasonRead(t, rig, spent)["k5"].Results {
		if result.ID != atX {
			continue
		}
		placed = true
		if result.CommitStands == nil {
			setup = append(setup, fmt.Sprintf("%s: k5's pass at %.7s carries no commit_stands, want \"unknown\" (reason \"comparison_budget_spent\")", spent, noNewReasonOnMain))
		} else if result.CommitStands.Answer != "unknown" || result.CommitStands.Reason != "comparison_budget_spent" {
			setup = append(setup, fmt.Sprintf("%s: k5's pass at %.7s stands %q (reason %q), want \"unknown\" (reason \"comparison_budget_spent\")",
				spent, noNewReasonOnMain, result.CommitStands.Answer, result.CommitStands.Reason))
		}
	}
	if !placed {
		setup = append(setup, fmt.Sprintf("%s: k5 holds no result %s at %.7s", spent, atX, noNewReasonOnMain))
	}
	if len(setup) > 0 {
		t.Fatalf("setup: the reads on the server with a GitHub App do not make both new causes; GitHub took %v:\n%s",
			rig.Github.Logged(), strings.Join(setup, "\n"))
	}

	rig.Owe(t, unrecorded)
	rig.Owe(t, spent)
	events := testserver.SettleOwed(t, rig)
	for _, issue := range []string{unrecorded, spent} {
		if !slices.ContainsFunc(events, func(event apitest.CheckStatesEvent) bool { return event.Issue == issue }) {
			t.Errorf("the settle published no check.state_changed event for %s, so none of its reasons was checked; it published %v", issue, apitest.EventLines(events))
		}
	}
	accepted := []string{"", "fail", "no_result", "pass_and_fail", "read_failed"}
	for _, event := range events {
		if !slices.Contains(accepted, event.Payload.Reason) {
			t.Errorf("the check.state_changed event of seq %d (%s) carries the reason %q, which the daemon's intake refuses; it takes only %q: %s",
				event.Seq, event.Line(), event.Payload.Reason, accepted, event.Raw)
		}
	}
}
