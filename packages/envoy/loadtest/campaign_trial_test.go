package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// trialCluster gives the campaign what cluster.sh trial makes, in the place of a real Job's results.
type trialCluster struct{ *fakeCampaignCluster }

func (c *trialCluster) Fetch(ctx context.Context, name string, _, _ time.Time, dir string) error {
	j := c.jobs[name]
	if !j.ended || (j.role != campaignRolePrepare && j.role != campaignRoleShape) {
		return nil
	}
	made := c.t.TempDir()
	for file, text := range map[string]string{"mark.sql": testMarkSQL, "guard.sql": testGuardSQL} {
		if err := os.WriteFile(filepath.Join(made, file), []byte(text), 0o644); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, "bash", append([]string{"-c", `source cluster/cluster.sh; now() { printf %s "$TRIAL_TEST_NOW"; }; main trial files "$@"`,
		"cluster.sh", j.role, made}, j.args[1:]...)...)
	cmd.Env = append(os.Environ(), "LOADTEST_RUN_NAME="+name, "TRIAL_TEST_NOW="+strconv.FormatInt(c.clock.now().Unix(), 10))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("cluster.sh trial files %s of %s: %w: %s", j.role, name, err, &stderr)
	}
	for file := range strings.FieldsSeq(string(out)) {
		b, err := os.ReadFile(filepath.Join(made, file))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, file), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func testTrialStart(t *testing.T, tc *testCampaign) []string {
	t.Helper()
	table := testShapeTable()
	alone, shared := testTableShapeAt(table, 5), testTableShapeAt(table, 6)
	// The fake shape-price takes a judged run at this size alone, and a made-up report measures no disk.
	alone["storage_gb"], shared["storage_gb"] = 7000, 7000
	table["shapes"] = []any{alone, shared}
	table["ladders"] = map[string]any{"alone": []any{}, "shared": []any{}}
	delete(table, "ladder_disk_limits")
	fleet := table["fleet"].(map[string]any)
	fleet["places"], fleet["larger"].(map[string]any)["places"] = 1, 1
	manifest := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifest, fmt.Appendf(nil, `{"schema": 1, "seed": {"dump_sha256": %q, "parts": [{"file": "part-0", "sha256": %q, "bytes": 1}]}, "window": {"to": %q}}`,
		strings.Repeat("a", 64), strings.Repeat("b", 64), testCampaignSnapshot.Format(time.RFC3339)), 0o644); err != nil {
		t.Fatal(err)
	}
	start := slices.DeleteFunc(testDryRunStart(tc.start), func(a string) bool { return a == "-recall-launcher" })
	start = dropFlags(start, "-recall-command", "-recall-input", "-recall-source", "-recall-commit", "-recall-goarch", "-recall-build-lock", "-recall-root-issue",
		"-recall-time", "-depth-constant", "-schedule", "-schedule-full-count", "-neighbour-releases", "-dump-bucket", "-dump-prefix", "-dump-snapshot",
		"-public-projects", "-aprime-sql", "-table")
	start = withCampaignArgs(t, start, "-up-args", "--github-fake", "sample", "--github-fake-image", "example.invalid/github-fake"+testDigest,
		"--github-fake-graphql-costs", testGraphQLCosts(t))
	start = withCampaignArgs(t, start, "-replay-args", "--merges-per-day", "1450")
	return append(start, "-table", writeShapeTable(t, t.TempDir(), table), "-first-wave-waits", shared["name"].(string), "-rehearsal", "a trial with made-up results", "-floors", "none", "-no-recall-check",
		"-campaign", "c0a03", "-seed-claim", "example-seed", "-seed-sha256", strings.Repeat("a", 64), "-seed-manifest", manifest, "-seed-issue", "EXAMPLE-3")
}

func TestTrialCampaignCutInItsFirstRunMakesOnePreparationAndEndsAtNoNamedShape(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"ep-32-cache/first": {"long-later-steps"}})
	cluster := &trialCluster{tc.cluster}
	tc.cluster.crashAt = 2
	if err := tc.runOn(cluster, tc.tools, testTrialStart(t, tc)...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first start ended with %v, want its pod lost with the first run under way; it printed:\n%s", err, &tc.out)
	}
	tc.losePod()
	var exit exitStatusError
	if err := tc.runOn(cluster, tc.tools, tc.resume()...); !errors.As(err, &exit) || exit.status != campaignExitStopped {
		t.Fatalf("the second start ended with %v, want the stop of a campaign that names no shape; it printed:\n%s", err, &tc.out)
	}
	if want := []string{"c0a03-d1-c1", "c0a03-d1-w1-r1", "c0a03-d1-w1-r2"}; !slices.Equal(tc.cluster.creates, want) {
		t.Errorf("the two starts made the Jobs %v, want %v", tc.cluster.creates, want)
	}
	if got := tc.cluster.yields["c0a03-d1-w1-r1"]; !strings.HasPrefix(got, "prewarm-") {
		t.Errorf("the first run was asked to give its place up at %q, want one of its prewarm steps", got)
	}
	st := tc.stateNow()
	if st.CheckFault != "" || !strings.Contains(st.Outcome.Stopped, "names none") {
		t.Errorf("the campaign stopped with %q and the fault %q, want no fault and no shape named", st.Outcome.Stopped, st.CheckFault)
	}
}
