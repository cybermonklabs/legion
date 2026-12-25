package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestZZTesterAnOlderUnprovenMergeLeavesADefaultBranchPassStanding(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/widgets"
		olderMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		olderHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		onMain     = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	)
	for _, row := range []struct {
		name          string
		olderUnproven bool
	}{
		{"control: both merges proven", false},
		{"the older merge unproven, the newer proven", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "Two merges into main", afterMergeChecks)
			rig.github.carry("main", olderMerge, afterMergeM, onMain)
			rig.github.hold(olderMerge, afterMergeM, onMain)
			rig.github.hold(afterMergeM, onMain)
			for _, m := range []struct {
				number       int
				head, commit string
				after        time.Duration
				unproven     bool
			}{
				{69, olderHead, olderMerge, 0, row.olderUnproven},
				{70, afterMergeH1, afterMergeM, time.Hour, false},
			} {
				mergedAt := mergedHeadsAt.Add(m.after)
				put := delivery.PullRequestHead{
					Repo: repo, Number: m.number, HeadSHA: m.head, HeadRef: fmt.Sprintf("work/%d", m.number), BaseRef: "main",
					State: "merged", MergedAt: &mergedAt, MergeCommitSHA: m.commit,
					Title: "Merge into main", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, m.number),
					IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, put); err != nil {
					t.Fatalf("store the merge of #%d: %v", m.number, err)
				}
				if !m.unproven {
					continue
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `update pull_request_heads
					set attribution_source = 'commit_message', attribution_whole_read_at = null
					where repo = $1 and number = $2`, repo, m.number); err != nil {
					t.Fatalf("leave the credit of #%d unproven: %v", m.number, err)
				}
				rig.github.setPull(m.number, nil, http.StatusBadGateway)
			}
			k5 := rig.record(t, issue, "k5", "tester", "pass", onMain)
			k6 := rig.record(t, issue, "k6", "tester", "pass", onMain)
			read := rig.read(t, issue)
			t.Logf("k5: compared %+v nothing %q stands %+v", read["k5"].ComparedWith, read["k5"].ComparedNothing, read["k5"].PassStands)
			t.Logf("k6: compared %+v nothing %q stands %+v", read["k6"].ComparedWith, read["k6"].ComparedNothing, read["k6"].PassStands)
			if read["k5"].PassStands.Answer != "yes" {
				t.Errorf("k5 (after_merge) pass %s reads %+v, want yes: the older unproven merge cannot be the newest", k5, read["k5"].PassStands)
			}
			if read["k6"].PassStands.Answer == model.PassStandsUnknown {
				t.Errorf("k6 (default_branch) pass %s reads %+v (compared_nothing %q), want it known: no answer about the older merge's credit changes the required heads",
					k6, read["k6"].PassStands, read["k6"].ComparedNothing)
			}
		})
	}
}
