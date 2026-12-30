package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignDryRunsTheRecallPartOnlyOnAMarkedFrozenCopy(t *testing.T) {
	t.Parallel()
	recallOnly := func(t *testing.T, change func(rec map[string]any)) (*testCampaign, error) {
		tc := newTestCampaign(t, nil)
		tc.start = append(testDryRunStart(tc.start), "-recall-only", "-recall-value", "window_rows=500")
		kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
			if change == nil || tc.cluster.jobs[name].role != campaignRolePrepare {
				return
			}
			path := filepath.Join(dir, "prepare.json")
			rec := map[string]any{}
			b, err := os.ReadFile(path)
			if err == nil {
				err = json.Unmarshal(b, &rec)
			}
			if err == nil {
				change(rec)
				b, err = json.Marshal(rec)
			}
			if err == nil {
				err = os.WriteFile(path, b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}}
		return tc, tc.runOn(kube, tc.tools, tc.start...)
	}
	recallJobs := func(tc *testCampaign) []*fakeCampaignJob {
		return slices.DeleteFunc(slices.Collect(maps.Values(tc.cluster.jobs)), func(j *fakeCampaignJob) bool { return j.role != campaignRoleRecall })
	}
	tc, err := recallOnly(t, nil)
	if err != nil {
		t.Fatalf("the recall part's dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	var rec struct {
		FrozenAt    *time.Time `json:"frozen_at"`
		GuardBefore string     `json:"guard_before"`
		GuardAfter  string     `json:"guard_after"`
		Mark        *struct {
			Instance string `json:"instance"`
		} `json:"mark"`
	}
	b, err := os.ReadFile(filepath.Join(jobOfName(tc.stateNow(), cp.Job).Dir, "prepare.json"))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if jobs := recallJobs(tc); err != nil || len(jobs) != 1 || rec.Mark == nil || rec.Mark.Instance != cp.Instance || rec.GuardBefore != "refused" || rec.GuardAfter != "passed" ||
		cp.FrozenAt == nil || rec.FrozenAt == nil || !cp.FrozenAt.Equal(*rec.FrozenAt) || !slices.Contains(checkArgs(jobs[0].args, "--check-env"), "CB_RECALL_FROZEN_AT="+cp.FrozenAt.UTC().Format(time.RFC3339Nano)) {
		t.Errorf("the recall part's copy %+v, of the record %s (%v), ran its check %d times, want once, on a copy marked on its instance, guarded before and after, and frozen, its frozen_at passed",
			cp, b, err, len(recallJobs(tc)))
	}
	for _, c := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"a guard that passed it before its mark", func(r map[string]any) { r["guard_before"] = "passed" }},
		{"a guard that refused it after its mark", func(r map[string]any) { r["guard_after"] = "refused" }},
		{"no mark", func(r map[string]any) { r["mark"] = nil }},
		{"a mark on another instance", func(r map[string]any) {
			r["mark"] = map[string]any{"sha256": strings.Repeat("b", 64), "instance": "example-scratch-other"}
		}},
		{"no frozen_at", func(r map[string]any) { r["finished_at"], r["frozen_at"] = r["frozen_at"], nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc, err := recallOnly(t, c.change)
			if err == nil || len(recallJobs(tc)) != 0 {
				t.Errorf("the recall part's dry run on a copy with %s ended with %v and ran its check %d times, want it failed before its check; it printed:\n%s", c.name, err, len(recallJobs(tc)), &tc.out)
			}
		})
	}
}
