package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A campaign whose copies call the GitHub fake starts only with a readable cost table for its
// GraphQL queries, and refuses a start without one, or with one the fake would refuse, before it
// makes a Job.
func TestCampaignRefusesAGitHubFakeWithNoGraphQLCosts(t *testing.T) {
	t.Parallel()
	malformed := filepath.Join(t.TempDir(), "malformed.json")
	if err := os.WriteFile(malformed, []byte(`[{"kind":"example"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"no table", nil, "no --github-fake-graphql-costs"},
		{"a table of no fingerprint", []string{"--github-fake-graphql-costs", malformed}, malformed},
		{"no file", []string{"--github-fake-graphql-costs", malformed + ".absent"}, malformed + ".absent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			args := append([]string{"--github-fake", "sample", "--github-fake-image", "example.invalid/github-fake" + testDigest}, c.extra...)
			err := tc.run(withCampaignArgs(t, tc.start, "-up-args", args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the campaign answered %v, want a refusal naming %s", err, c.want)
			}
			if len(tc.cluster.creates) != 0 {
				t.Errorf("the refused campaign made %v", tc.cluster.creates)
			}
		})
	}
}

// The dry run on a seed fetches the seed's parts once, into a directory of its state, before its
// first prepare Job; makes both copies, the prepared copy and the A' copy, each by prepare's
// restore of the seed from the manifest the campaign keeps under its own name and the seed's issue,
// and neither from a dump's prefix; starts one carrier for each of their Jobs; and voids no copy for
// the seed's snapshot, weeks before the restores, since no snapshot bounds a seed's copies.
func TestCampaignDryRunMakesBothCopiesFromTheSeed(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	manifest, start := testSeedStart(t, tc)
	if err := tc.run(start...); err != nil {
		t.Fatalf("the dry run on the seed ended with %v; it printed:\n%s", err, &tc.out)
	}
	want, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	st := tc.stateNow()
	var copies []string
	for _, j := range st.Jobs {
		if j.Role != campaignRolePrepare {
			continue
		}
		copies = append(copies, j.Copy)
		args := tc.cluster.jobs[j.Name].args
		kept := argAfter(args, "--seed-manifest")
		got, err := os.ReadFile(kept)
		if err != nil || !bytes.Equal(got, want) || filepath.Base(kept) != filepath.Base(manifest) ||
			argAfter(args, "--seed-issue") != restoreTestSeedIssue || slices.Contains(args, "--dump-bucket") || slices.Contains(args, "--dump-prefix") {
			t.Errorf("the copy %s's prepare takes %v (its manifest read %v); want the seed's manifest under its own name and its issue, and no dump's bucket or prefix", j.Copy, args, err)
		}
	}
	slices.Sort(copies)
	if !slices.Equal(copies, []string{tableCopyAPrime, tableCopyPrepared}) {
		t.Errorf("the dry run on the seed made the copies %v; want the prepared copy and the A' copy", copies)
	}
	if decision := reportDecision(t, st.Reports[0]); !strings.Contains(decision, "restarts not run yet") {
		t.Errorf("the first report, made when a measured step ended, decides %q, want it to say that the restarts are still to come", decision)
	}
	last := st.Reports[len(st.Reports)-1]
	if decision := reportDecision(t, last); strings.Contains(decision, "not complete") {
		t.Errorf("the dry run whose every Job ended with the record of each step decides %q", decision)
	}
	sum, _, err := readStepFile[shapesSummary](filepath.Join(last, shapesReportFile), "report", "a shapes report", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			if pass, ok := r.Record.versionPass(); !ok || pass.Value != "off" || pass.Rule != "the value given with -version-pass, for a dry run" || pass.Set == nil || !*pass.Set || r.NotCounted != "" {
				t.Errorf("the seed run %s records the version pass %+v and is not counted for %q, want its value, that a dry run was given it and that its servers took it", r.Dir, pass, r.NotCounted)
			}
			if !strings.Contains(r.WindowFrom, shapeSeedCopyBound) {
				t.Errorf("the seed run %s's window is judged from %q, want its copy known as the seed's", r.Dir, r.WindowFrom)
			}
		}
	}
	if d := st.Dumps[0]; slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Dead != "" }) {
		t.Errorf("a copy of the seed died: %+v", d.Copies)
	}
	if f := tc.tools.seedFetches; len(f) != 1 || f[0].prepared != 0 || f[0].issue != restoreTestSeedIssue ||
		!strings.HasPrefix(f[0].dir, tc.state+string(filepath.Separator)) || filepath.Base(f[0].manifest) != filepath.Base(manifest) {
		t.Errorf("the dry run fetched the seed as %+v; want once, before any prepare Job, the kept manifest's parts of %s into a directory of its state %s", f, restoreTestSeedIssue, tc.state)
	}
	carried := tc.tools.carried()
	for _, job := range testSeedCopyJobs(st) {
		if carried[job] != 1 {
			t.Errorf("the copy Job %s had %d carriers, want one: %v", job, carried[job], carried)
		}
	}
	if len(carried) != 2 {
		t.Errorf("the dry run started carriers for %v; want its two copies' prepare Jobs alone", carried)
	}
}

// -seed-manifest is the dry run's alone, in place of the dump's flags, and needs the seed's issue:
// the counted campaign refuses it, and so does a start that gives it beside a dump's flag or without
// -seed-issue, each before anything is made. A run on a seed's copy stages stored pull requests for
// delivery reconcile's attribution pass, so the start also refuses a seed whose -up-args give no
// --github-fake or whose -replay-args give no --merges-per-day.
func TestCampaignRefusesTheSeedOutsideTheDryRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start func(tc *testCampaign, seedStart []string) []string
		names string
	}{
		{"the counted campaign", func(tc *testCampaign, seedStart []string) []string {
			return append(dropFlags(tc.start, "-dump-bucket", "-dump-prefix", "-dump-snapshot", "-public-projects"), seedStart[len(seedStart)-4:]...)
		}, "-dry-run"},
		{"a dump's bucket beside it", func(tc *testCampaign, seedStart []string) []string {
			return append(seedStart, "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/2026-12-20T06:00:00Z/", "-dump-snapshot", "2026-12-20T06:00:00Z")
		}, "-dump-bucket"},
		{"no issue", func(_ *testCampaign, seedStart []string) []string { return dropFlags(seedStart, "-seed-issue") }, "-seed-issue"},
		{"an issue of no key", func(_ *testCampaign, seedStart []string) []string {
			return append(dropFlags(seedStart, "-seed-issue"), "-seed-issue", "dispatch://EXAMPLE-639")
		}, "-seed-issue"},
		{"no GitHub fake", func(tc *testCampaign, seedStart []string) []string {
			return append(dropFlags(seedStart, "-up-args"), "-up-args", argAfter(tc.start, "-up-args"))
		}, "--github-fake"},
		{"no merges rate", func(tc *testCampaign, seedStart []string) []string {
			return append(dropFlags(seedStart, "-replay-args"), "-replay-args", argAfter(tc.start, "-replay-args"))
		}, "--merges-per-day"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			_, seedStart := testSeedStart(t, tc)
			err := tc.run(c.start(tc, seedStart)...)
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Errorf("%s: the campaign answered %v; want a refusal naming %s", c.name, err, c.names)
			}
			if len(tc.cluster.creates) != 0 || len(tc.tools.seedFetches) != 0 {
				t.Errorf("%s: the refused campaign made %v and fetched %v", c.name, tc.cluster.creates, tc.tools.seedFetches)
			}
		})
	}
}

// A prepare Job of the seed that has not ended, whose carrier recorded no success when the issue
// pod was replaced, gets its carrier again when the campaign is taken up, which fetches (checks) the
// seed's parts again first; a carrier that failed stops nothing by itself, and its error is posted
// beside the failure of its copy's Job.
func TestCampaignStartsAnUnfinishedSeedCarrierAgainOnResume(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails"}})
	_, start := testSeedStart(t, tc)
	tc.tools.carryErr = map[string]string{"*": "seed-carry: the restore pod restore-q8x4m never wrote /work/seed/waiting within 1h0m0s"}
	tc.cluster.crashAt = 2
	err := tc.run(start...)
	if err == nil {
		t.Fatalf("the dry run whose pod was replaced after its second create ended with no error; it printed:\n%s", &tc.out)
	}
	prepared := slices.IndexFunc(tc.stateNow().Jobs, func(j *campaignJob) bool { return j.Copy == tableCopyPrepared })
	preparedJob := tc.stateNow().Jobs[prepared].Name
	err = tc.run("-state", tc.state, "-resume")
	st := tc.stateNow()
	carried := tc.tools.carried()
	if carried[preparedJob] != 2 {
		t.Errorf("the prepared copy's Job %s had %d carriers across the replaced pod and its resume, want its carrier started again once: %v", preparedJob, carried[preparedJob], carried)
	}
	if len(tc.tools.seedFetches) != 2 {
		t.Errorf("the campaign fetched the seed %d times, want once at its start and once on its resume: %+v", len(tc.tools.seedFetches), tc.tools.seedFetches)
	}
	if st.Outcome == nil || !strings.Contains(st.Outcome.Stopped, "never wrote /work/seed/waiting") {
		t.Errorf("the campaign whose prepared copy failed after its carrier did ended with %v and the outcome %+v; want the carrier's error posted beside the copy's failure", err, st.Outcome)
	}
}

func TestCampaignDryRunOnTheSeedChoosesNoShapeAndSaysHowItsCheckEnded(t *testing.T) {
	t.Parallel()
	fail := []string{"fail"}
	for name, c := range map[string]struct {
		outcomes map[string][]string
		check    string
	}{
		"a miss":                    {map[string][]string{"recall/prepared": {"recall-miss"}}, "missed"},
		"no result":                 {map[string][]string{"recall/prepared": {"recall-none"}}, "no result"},
		"every shape's run failing": {map[string][]string{"prod-32/first": fail, "large-48/first": fail, "shared-64/first": fail, "shared-96/ladder": fail, "alone-32/first": fail, "n4-48/first": fail, "n4-48-inrow/first": fail, "ep-32-cache/first": fail, "alone-64/ladder": fail, "alone-96/ladder": fail}, "passed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, c.outcomes)
			_, start := testSeedStart(t, tc)
			err := tc.run(append(start, "-one-recall-check", "-no-controls")...)
			st := tc.stateNow()
			if st.Outcome == nil {
				t.Fatalf("the dry run ended with %v and no outcome; it printed:\n%s", err, &tc.out)
			}
			for _, file := range []string{campaignResultFile, campaignPostDatabase, campaignPostStorage} {
				lines := testResultLines(t, tc, file)
				first := lines[2]
				_, check, _ := strings.Cut(first, "copy prepared: ")
				check, _, _ = strings.Cut(check, "; dump 1's copy ")
				if !strings.HasPrefix(first, "This is a dry run on the seed") || !strings.Contains(first, "no shape") || !strings.Contains(check, c.check) {
					t.Errorf("%s opens with %q, want what the run is, that it chooses no shape, and that its check ended %q", file, first, c.check)
				}
				if i := slices.IndexFunc(lines, testClaimsAShape); i >= 0 {
					t.Errorf("%s of a dry run claims a chosen shape: %q", file, lines[i])
				}
			}
			out := strings.Split(tc.out.String(), "\n")
			if i := slices.IndexFunc(out, testClaimsAShape); i >= 0 {
				t.Errorf("the dry run printed a claim of a chosen shape: %q", out[i])
			}
		})
	}
}

// The two halves of the dry run are one run each, through every step. A second run would cost what the
// first did and choose no shape, so only a void run is made again; and no half's missed limit ends the
// dry run while the other half still goes on or waits for its place.
func TestCampaignDryRunMakesEachShapesRunOnce(t *testing.T) {
	t.Parallel()
	const word = "dispatch://example/comment/first-passed"
	both := []string{"ep-32-cache/first", "seed-shared/first"}
	for _, c := range []struct {
		name     string
		shapes   int
		places   int
		alone    bool
		outcomes map[string][]string
		want     []string
		stopped  string
	}{
		{name: "one shape", shapes: 1, places: 1, want: both[:1]},
		{name: "one shape that goes alone, at its word", shapes: 1, places: 1, alone: true, want: both[:1]},
		{name: "two shapes at once", shapes: 2, places: 2, want: both},
		{name: "two shapes, one alone until its word", shapes: 2, places: 2, alone: true, want: both},
		{name: "a missed limit while the other half runs", shapes: 2, places: 2, want: both,
			outcomes: map[string][]string{"ep-32-cache/first": {"fail"}, "seed-shared/first": {"measures-late"}}},
		{name: "a missed limit while the other half waits for its place", shapes: 2, places: 1, want: both, outcomes: map[string][]string{"ep-32-cache/first": {"fail"}}},
		{name: "a void run", shapes: 2, places: 2, want: append(slices.Clone(both), "seed-shared/rerun"), outcomes: map[string][]string{"seed-shared/first": {"void-cpu"}}},
		{name: "a missed limit in each half", shapes: 2, places: 2, want: both, stopped: "no candidate of the case meets",
			outcomes: map[string][]string{"ep-32-cache/first": {"fail"}, "seed-shared/first": {"fail"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, c.outcomes)
			table := testShapeTable()
			shared, ep := testTableShapeAt(table, 0), testTableShapeAt(table, 5)
			shared["name"] = "seed-shared"
			table["shapes"], table["ladders"] = []any{ep, shared}[:c.shapes], map[string]any{"shared": []any{}, "alone": []any{}}
			if c.shapes == 1 {
				table["ladders"] = map[string]any{"alone": []any{}}
			}
			table["fleet"].(map[string]any)["places"] = c.places
			table["fleet"].(map[string]any)["larger"].(map[string]any)["places"] = c.places
			delete(table, "ladder_disk_limits")
			start := append(dropFlags(testDryRunStart(tc.start), "-aprime-sql"), "-table", writeShapeTable(t, t.TempDir(), table),
				"-first-wave-waits", table["shapes"].([]any)[c.shapes-1].(map[string]any)["name"].(string), "-one-recall-check", "-no-controls")
			var exit exitStatusError
			if c.alone {
				if err := tc.run(append(start, "-first-alone", "ep-32-cache")...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
					t.Fatalf("the dry run ended with %v, want its wait for -first-passed; it printed:\n%s", err, &tc.out)
				}
				start = []string{"-state", tc.state, "-resume", "-first-passed", word}
			}
			err := tc.run(start...)
			st := tc.stateNow()
			runs := shapeJobs(st, 0)
			slices.Sort(runs)
			if !slices.Equal(runs, c.want) {
				t.Errorf("the dry run made %v, want %v; it ended with %v and printed:\n%s", runs, c.want, err, &tc.out)
			}
			for _, j := range st.Jobs {
				if j.Role == campaignRoleShape && !j.Judged {
					t.Errorf("%s's %s run was not judged", j.Shape, j.Kind)
				}
			}
			switch {
			case c.stopped != "":
				if !errors.As(err, &exit) || exit.status != campaignExitStopped || !strings.Contains(err.Error(), c.stopped) {
					t.Errorf("the dry run whose halves both missed a limit ended with %v, want its stop by name", err)
				}
			case err != nil || st.Outcome == nil || st.Outcome.Ended == "" || st.Outcome.Named != "" || st.Outcome.Stopped != "":
				t.Errorf("the dry run ended with %v and %+v, want it ended once each shape had its run", err, st.Outcome)
			}
		})
	}
}

func testClaimsAShape(line string) bool {
	line = strings.ToLower(line)
	return !strings.HasPrefix(line, "rule: ") && slices.ContainsFunc([]string{"the named shape is", "names prod-32", "names alone-32", "the shape the database's architect takes", "the shape the database owner takes", "no shape is named while"},
		func(claim string) bool { return strings.Contains(line, claim) })
}

func TestCampaignStartsTheSeedRunOfShapesAloneWithNoRecallCheck(t *testing.T) {
	t.Parallel()
	const said = "recall check: comes with seed-shared"
	tc := newTestCampaign(t, nil)
	if err := tc.run(append(dropRecallCheck(testSeedAloneStart(t, tc)), "-no-recall-check", "-no-controls")...); err != nil {
		t.Fatalf("the seed run of ep-32-cache with no recall check ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, name := range tc.cluster.creates {
		if tc.cluster.jobs[name].role == campaignRoleRecall {
			t.Errorf("the seed run with no recall check made the check's Job %s", name)
		}
	}
	for _, cp := range st.Dumps[0].Copies {
		if cp.Recall == nil || cp.Recall.NotRun != said {
			t.Errorf("the state says of the copy %s's check %+v, want %q", cp.Key, cp.Recall, said)
		}
	}
	last := st.Reports[len(st.Reports)-1]
	for _, file := range []string{filepath.Join(last, shapesReportMarkdownFile), filepath.Join(last, shapesReportFile), filepath.Join(tc.state, campaignResultFile)} {
		b, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(b), said) || strings.Contains(string(b), "rehearsal (") || strings.Contains(string(b), "has given no record") {
			t.Errorf("%s (%v) does not say %q alone of the check, or calls the run a rehearsal:\n%s", filepath.Base(file), err, said, b)
		}
	}
	sum := readShapesSummary(t, last)
	if len(sum.Shapes) != 1 || sum.Shapes[0].Name != "ep-32-cache" || len(sum.Shapes[0].Runs) != 1 || !sum.Shapes[0].Runs[0].Counted || sum.Shapes[0].Runs[0].Pending != "" {
		t.Errorf("the last report holds %+v, want ep-32-cache's one run, counted and waiting on no check, as the start of the paid runs reads it", sum.Shapes)
	}
}
