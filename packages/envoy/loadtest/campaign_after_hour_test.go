package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignGivesItemTwosBoundToEachRunAtTheHeadsBuildAndPostsWhatItShipped(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"after-hour-lost"}, "n4-48/first": {"no-after-hour"}})
	tc.start = append(tc.start, "-after-hour-bound", "15m")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if time.Duration(st.Config.AfterHourBound) != 15*time.Minute || time.Duration(st.Config.AfterHourCollection) != 5*time.Minute ||
		time.Duration(st.Config.AfterHourRestart) != 3*time.Minute {
		t.Errorf("the state records item 2's bound %v, collection %v and restart %v, want 15m, 5m and 3m", st.Config.AfterHourBound, st.Config.AfterHourCollection, st.Config.AfterHourRestart)
	}
	controls, heads := 0, 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || tc.cluster.jobs[j.Name] == nil {
			continue
		}
		got, want := argAfter(tc.cluster.jobs[j.Name].args, "--after-hour-bound"), "900s"
		if j.Kind == shapeKindControl {
			controls++
			want = ""
		} else {
			heads++
		}
		if got != want {
			t.Errorf("%s's %s run was given --after-hour-bound %q, want %q", j.Shape, j.Kind, got, want)
		}
	}
	if controls == 0 || heads == 0 {
		t.Fatalf("the campaign made %d runs at the head's build and %d controls, want some of each", heads, controls)
	}
	for _, args := range tc.tools.plans {
		if got := argAfter(args, "-after-hour"); got != "23m0s" {
			t.Errorf("campaign-plan was given -after-hour %q, want 23m0s: the bound and the dry run's collection and restart", got)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	result := string(b)
	for _, want := range []string{"search_items_queue 0 at", "drained 240 s after the first ready pod", "search_term_queue 3 at",
		"the pass that started 580 s after the first restarted pod started", "item 2 lost: " + testAfterHourLost,
		"item 2 lost: the run shipped no " + afterHourFile, "the base's control runs no item 2 and keeps no line",
		"2400 lines (360000 bytes, 41000 gzipped)", "after_hour dispatch-7c4f-x1: a gap from", "the planned restart at",
		"1 write taken after a restart", "3 seconds counted, the largest 48, 1 missed",
		"the run shipped no round-trip-before.json", "the run shipped no round-trip-after.json"} {
		if !strings.Contains(result, want) {
			t.Errorf("%s posts no %q:\n%s", campaignResultFile, want, result)
		}
	}
}

func TestCampaignDryRunPostsAMarkAtItemTwosBoundAndGoesOn(t *testing.T) {
	t.Parallel()
	clean := newTestCampaign(t, nil)
	if err := clean.run(testDryRunStart(clean.start)...); err != nil {
		t.Fatalf("the dry run with no mark ended with %v; it printed:\n%s", err, &clean.out)
	}
	for _, want := range []string{"collection 300 s", "scale-down 60 s", "restart 150 s", "drain 240 s", "pass 60 s",
		"the related-terms pass waited 580 s after the first restarted pod started"} {
		if !strings.Contains(clean.out.String(), want) {
			t.Errorf("the dry run posts no %q; it printed:\n%s", want, &clean.out)
		}
	}
	marked := newTestCampaign(t, map[string][]string{"prod-32/first": {"after-hour-mark"}})
	err := marked.run(testDryRunStart(marked.start)...)
	if st := marked.stateNow(); err != nil || st.Outcome == nil || st.Outcome.Ended == "" || !strings.Contains(marked.out.String(), "search_items_queue "+afterHourMarkNotDrained) {
		t.Fatalf("the dry run whose prod-32 run marked search_items_queue at item 2's bound ended with %v and %+v, want the mark posted and its runs ended; it printed:\n%s", err, st.Outcome, &marked.out)
	}
	b, err := os.ReadFile(filepath.Join(marked.state, campaignResultFile))
	row := regexp.MustCompile(`(?m)^\| [^|]+ \| 1 \| 1 \| prod-32 \| first \|.*; search_items_queue \d+ at [0-9TZ:-]+, marked ` + afterHourMarkNotDrained + ` at the bound`)
	if err != nil || !row.Match(b) {
		t.Errorf("%s does not give the marked queue on its run's row (%v):\n%s", campaignResultFile, err, b)
	}
}

// A run ships network-limit.json at its end, after its judge read the hour, so the result sets the two
// beside each other.
func TestTheResultSetsARunsBytesOverItsInstancesNetworkLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if s := networkText(dir); !strings.Contains(s, "shipped no "+networkLimitFile) {
		t.Errorf("a run without the file reads %q, want it lost by name", s)
	}
	if err := writeIndentedJSON(filepath.Join(dir, networkLimitFile), networkLimit{Seconds: 60, Conns: 32, BytesPerS: 4e9}); err != nil {
		t.Fatal(err)
	}
	if s := networkText(dir); !strings.Contains(s, "at most 32.0 Gbit/s on 32 connections; the judge read no bytes") {
		t.Errorf("a run whose judge read no bytes reads %q", s)
	}
	if err := writeIndentedJSON(filepath.Join(dir, reportFile), map[string]any{"measures": []any{map[string]any{"id": "db.network.sent_bytes.max_1m", "value": 3e9}}}); err != nil {
		t.Fatal(err)
	}
	if s := networkText(dir); !strings.Contains(s, "the hour's highest minute sent 24.0, 0.75 of that") {
		t.Errorf("a run that sent 3e9 bytes a second of 4e9 reads %q", s)
	}
}

func TestTheResultPostsTheFixedComputationOfTheIdleInstance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if s := speedText(dir); !strings.Contains(s, "shipped no "+serverSpeedFile) {
		t.Errorf("a run without the file reads %q, want it lost by name", s)
	}
	if err := writeIndentedJSON(filepath.Join(dir, serverSpeedFile), serverSpeed{Seconds: []float64{1.0114, 0.998, 1.25}}); err != nil {
		t.Fatal(err)
	}
	if s := speedText(dir); !strings.Contains(s, "took 1.011, 0.998, 1.250 s on the idle instance") {
		t.Errorf("three times read %q", s)
	}
}

func TestTheResultPostsTheFixedCalculationOfEachStep(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if got := (&campaign{}).readingsAfterHourText(&campaignJob{Dir: dir, Kind: shapeKindControl}); !slices.ContainsFunc(got, func(l string) bool { return strings.Contains(l, "hold no "+fixedCalculationFile) }) {
		t.Errorf("a run without the file reads %q, want it lost by name", got)
	}
	for file, record := range map[string]string{
		fixedCalculationFile:                  `[{"when": "before", "where": "database", "seconds": [3.25, 3.5]}, {"when": "after", "where": "dispatch-a", "node": "node-1", "seconds": [1.125], "error": "ended with 137"}]`,
		"fixed-calculation-headroom-1.2.json": `[{"when": "after", "where": "database", "seconds": null, "error": "connection refused"}]`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := (&campaign{}).readingsAfterHourText(&campaignJob{Dir: dir, Kind: shapeKindControl})
	for _, want := range []string{
		"fixed calculation (fixed-calculation.json): before the load, database took 3.250, 3.500 s; after the load, dispatch-a on node-1 took 1.125 s failed: ended with 137",
		"fixed calculation (fixed-calculation-headroom-1.2.json): after the load, database failed: connection refused",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("the result lacks %q: %q", want, got)
		}
	}
}

func TestTheResultPostsTheRoundTripAndMarksOneAboveAMillisecond(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lines := roundTripText(dir)
	if len(lines) != 2 || !strings.Contains(lines[0], "shipped no round-trip-before.json") || !strings.Contains(lines[1], "shipped no round-trip-after.json") {
		t.Fatalf("a run without the files reads %q, want each reading lost by name", lines)
	}
	write := func(name string, median, p95 float64) {
		if err := writeIndentedJSON(filepath.Join(dir, name), map[string]any{"at": "2026-12-01T10:00:00Z", "route": "proxy", "times": 1000, "median_ms": median, "p95_ms": p95}); err != nil {
			t.Fatal(err)
		}
	}
	const mark = "must be looked at before the run's response times count"
	write("round-trip-before.json", 1, 1.25)
	write("round-trip-after.json", 1.0104, 2.5)
	lines = roundTripText(dir)
	if !strings.Contains(lines[0], "1.000 ms") || !strings.Contains(lines[0], "1.250 ms") || !strings.Contains(lines[0], "1000 calls") || !strings.Contains(lines[0], "through the Auth Proxy") || strings.Contains(lines[0], mark) {
		t.Errorf("a median of 1 ms over the proxy reads %q, want it with its p95 and its number of calls, and no mark", lines[0])
	}
	if !strings.Contains(lines[1], "1.010 ms") || !strings.Contains(lines[1], mark) {
		t.Errorf("a median above 1 ms reads %q, want it marked", lines[1])
	}
	if err := os.WriteFile(filepath.Join(dir, "round-trip-after.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lines = roundTripText(dir); !strings.Contains(lines[1], "round-trip-after.json") || strings.Contains(lines[1], " ms") {
		t.Errorf("a file with no call reads %q, want the reading lost by name", lines[1])
	}
}

func TestCampaignNamesTheRulingOnItsCalibration(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(append(testDryRunStart(tc.start), "-neighbour-tier-ruling", "1.13,dispatch://EX-1/comment/1")...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	const want = "the highest minute is 1.127 of its target: allowed by 1.13,dispatch://EX-1/comment/1"
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := tc.stateNow().NeighbourRuled; got != want || !strings.Contains(string(b), want) {
		t.Errorf("state.json holds %q and the result page names the miss and its ruling: %t; want both to hold %q", got, strings.Contains(string(b), want), want)
	}
}
