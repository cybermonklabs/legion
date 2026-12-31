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

func testSeedStart(t *testing.T, tc *testCampaign) (string, []string) {
	t.Helper()
	seed := writeRestoreTestSeedParts(t, []byte("a seed's dump"))
	start := dropFlags(testDryRunStart(tc.start), "-dump-bucket", "-dump-prefix", "-dump-snapshot", "-public-projects")
	start = withCampaignArgs(t, start, "-up-args", "--github-fake", "sample", "--github-fake-image", "example.invalid/github-fake"+testDigest,
		"--github-fake-graphql-costs", testGraphQLCosts(t))
	start = withCampaignArgs(t, start, "-replay-args", "--merges-per-day", "1450")
	return seed.manifest, append(start, "-seed-claim", testSeedClaim, "-seed-sha256", sha256Hex(seed.dump), "-seed-manifest", seed.manifest, "-seed-issue", restoreTestSeedIssue)
}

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

// The dry run on a seed makes both copies, the prepared copy and the A' copy, each by prepare's
// restore of the seed from its claim, held to the seed's SHA-256, with the manifest the campaign
// keeps, the seed's issue and the plain names of the mark, the guard and the A' SQL, and neither from
// a dump's prefix; and voids no copy for the seed's snapshot, weeks before the restores, since no
// snapshot bounds a seed's copies.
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
		if err != nil || !bytes.Equal(got, want) || filepath.Base(kept) != "manifest.json" ||
			argAfter(args, "--seed-claim") != testSeedClaim || argAfter(args, "--seed-sha256") != sha256Hex([]byte("a seed's dump")) || argAfter(args, "--mark-sql") != "mark.sql" || argAfter(args, "--guard-sql") != "guard.sql" ||
			argAfter(args, "--before-multiply-sql") != map[string]string{tableCopyAPrime: "aprime.sql"}[j.Copy] ||
			argAfter(args, "--seed-issue") != restoreTestSeedIssue || slices.Contains(args, "--dump-bucket") || slices.Contains(args, "--dump-prefix") {
			t.Errorf("the copy %s's prepare takes %v (its manifest read %v); want the seed's claim, its SHA-256, its manifest and its issue, the plain names of the SQL, and no dump's bucket or prefix", j.Copy, args, err)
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
			if pass, ok := r.Record.versionPass(); !ok || pass.Value != "off" || pass.Set == nil || !*pass.Set || r.NotCounted != "" {
				t.Errorf("the seed run %s records the version pass %+v and is not counted for %q, want its value and that its servers took it", r.Dir, pass, r.NotCounted)
			}
			if !strings.Contains(r.WindowFrom, shapeSeedCopyBound) {
				t.Errorf("the seed run %s's window is judged from %q, want its copy known as the seed's", r.Dir, r.WindowFrom)
			}
		}
	}
	if d := st.Dumps[0]; slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Dead != "" }) {
		t.Errorf("a copy of the seed died: %+v", d.Copies)
	}
}

// The mark and the guard of a seed's copy come from the namespace's ConfigMap: a copy that took
// another file than the campaign was given ends the dry run before a run of it is made.
func TestCampaignRefusesASeedsCopyWithAnotherGuard(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"other-guard"}})
	_, start := testSeedStart(t, tc)
	err := tc.run(start...)
	if err == nil || !strings.Contains(err.Error(), strings.Repeat("c", 64)) || !strings.Contains(err.Error(), sha256Hex([]byte(testGuardSQL))) {
		t.Errorf("the dry run on a copy with another guard ended with %v, want a refusal naming both SHA-256s", err)
	}
	if slices.ContainsFunc(tc.stateNow().Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State != jobQueued }) {
		t.Errorf("the dry run made a run on that copy: %v", tc.cluster.creates)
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
			return append(dropFlags(tc.start, "-dump-bucket", "-dump-prefix", "-dump-snapshot", "-public-projects"), seedStart[len(seedStart)-8:]...)
		}, "-dry-run"},
		{"a dump's bucket beside it", func(tc *testCampaign, seedStart []string) []string {
			return append(seedStart, "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/2026-12-20T06:00:00Z/", "-dump-snapshot", "2026-12-20T06:00:00Z")
		}, "-dump-bucket"},
		{"no claim", func(_ *testCampaign, seedStart []string) []string { return dropFlags(seedStart, "-seed-claim") }, "-seed-claim"},
		{"a claim of no name", func(_ *testCampaign, seedStart []string) []string {
			return append(dropFlags(seedStart, "-seed-claim"), "-seed-claim", "Example_seed")
		}, "-seed-claim"},
		{"no SHA-256", func(_ *testCampaign, seedStart []string) []string { return dropFlags(seedStart, "-seed-sha256") }, "-seed-sha256"},
		{"another dump's SHA-256", func(_ *testCampaign, seedStart []string) []string {
			return append(dropFlags(seedStart, "-seed-sha256"), "-seed-sha256", strings.Repeat("0", 64))
		}, sha256Hex([]byte("a seed's dump"))},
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
			if len(tc.cluster.creates) != 0 {
				t.Errorf("%s: the refused campaign made %v", c.name, tc.cluster.creates)
			}
		})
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
