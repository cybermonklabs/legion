package main

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/github"
)

// githubArtifacts is GitHub's own answer to the list of run 47573041552's artifacts
// (tools/bazelci/testdata/github/command.txt): 69 artifacts of a run before the change, none of
// them bazel-results-* or bazel-cache-*.
var githubArtifacts = filepath.Join("..", "..", "testdata", "github", "run-pull-request-artifacts.json")

const gib = int64(1 << 30)

// listedJSON is one artifact as GitHub's list of a run's artifacts gives it.
func listedJSON(id, run int64, name string, size int64, created, expires time.Time) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"size_in_bytes":%d,"expired":false,"created_at":%q,"expires_at":%q,"workflow_run":{"id":%d}}`,
		id, name, size, created.Format(time.RFC3339), expires.Format(time.RFC3339), run)
}

// pageJSON is one page of that list.
func pageJSON(total int, artifacts ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"artifacts":[%s]}`, total, strings.Join(artifacts, ","))
}

func sameUsage(got, want artifactUsage) bool {
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b)) }
	return got.Artifacts == want.Artifacts && got.Bytes == want.Bytes && near(got.ByteHours, want.ByteHours) && near(got.GBMonths, want.GBMonths)
}

func TestGitHubArtifactForecastKeepsEachFamilyForItsRetention(t *testing.T) {
	// The change's own full run 5 has two jobs. The shard was re-run, and the list gives its
	// second attempt first: its first attempt's two artifacts are left out. The newest attempts
	// hold 1 + 2 GiB of results and 0.5 + 0.5 GiB of cache.
	made := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	results, cache := made.AddDate(0, 0, 90), made.AddDate(0, 0, 30)
	list := pageJSON(6,
		listedJSON(3, 5, "bazel-results-shard-x86-64-1-2", gib, made, results),
		listedJSON(4, 5, "bazel-cache-shard-x86-64-1-2", gib/2, made, cache),
		listedJSON(1, 5, "bazel-results-shard-x86-64-1-1", 7*gib, made, results),
		listedJSON(2, 5, "bazel-cache-shard-x86-64-1-1", 7*gib, made, cache),
		listedJSON(5, 5, "bazel-results-lint-lint-1", 2*gib, made, results),
		listedJSON(6, 5, "bazel-cache-lint-lint-1", gib/2, made, cache),
	)
	arts, err := readArtifactPages(strings.NewReader(list))
	if err != nil {
		t.Fatal(err)
	}
	p, err := newPrototype(5, arts, []string{"shard-x86-64-1", "lint-lint"})
	if err != nil {
		t.Fatal(err)
	}
	if p.bytes != [2]int64{3 * gib, gib} || p.artifacts != [2]int{2, 2} || p.older != 2 {
		t.Fatalf("prototype %+v, want each job's newest attempt: 3 GiB of results and 1 GiB of cache in 2 artifacts each, 2 left out", p)
	}
	// Two runs start on 2027-02-01. Each keeps its results 90 days, to May 2: February, March and
	// April whole and one day of May's 31, 3 + 1/31 months (a month of 30 days would give 3). It
	// keeps its cache 30 days, to March 3: February whole and two days of March's 31, 1 + 2/31
	// months. A GB is 2^30 bytes.
	start := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	use := forecastArtifacts(p, []Run{{ID: 1, Start: start}, {ID: 2, Start: start}})
	want := [2]artifactUsage{
		{Artifacts: 4, Bytes: 6 * gib, ByteHours: float64(6*gib) * 90 * 24, GBMonths: 2 * 3 * (3 + 1.0/31)},
		{Artifacts: 4, Bytes: 2 * gib, ByteHours: float64(2*gib) * 30 * 24, GBMonths: 2 * 1 * (1 + 2.0/31)},
	}
	for i, f := range artifactFamilies {
		if !sameUsage(use[i], want[i]) {
			t.Errorf("%s: %+v, want %+v", f, use[i], want[i])
		}
	}
}

func TestGitHubArtifactPrototypeIsTheNamedRunsList(t *testing.T) {
	// GitHub's own list of run 47573041552, taken as run 5's, names its first artifact, which is
	// of run 47573041552.
	if _, err := readPrototypeArtifacts(t.Context(), publicRepository, 5, githubArtifacts, "", io.Discard); err == nil || !strings.Contains(err.Error(), "15958104651") {
		t.Errorf("another run's list was taken as run 5's: %v", err)
	}
	arts, err := readPrototypeArtifacts(t.Context(), publicRepository, 47573041552, githubArtifacts, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// That run, from before the change, holds no artifact of the jobs: each is named, and none
	// counts as no bytes.
	_, err = newPrototype(47573041552, arts, []string{"changes", "shard-x86-64-1", "browser-report"})
	for _, gap := range []string{"changes: no artifact", "shard-x86-64-1: no artifact", "browser-report: no artifact"} {
		if err == nil || !strings.Contains(err.Error(), gap) {
			t.Errorf("the refusal does not name %q: %v", gap, err)
		}
	}
}

func TestGitHubArtifactPrototypePairsEachJobsNewestAttempt(t *testing.T) {
	made := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	results := func(id int64, attempt int, size int64) string {
		return listedJSON(id, 5, fmt.Sprintf("bazel-results-shard-x86-64-1-%d", attempt), size, made, made.AddDate(0, 0, 90))
	}
	cache := func(id int64, attempt int, size int64) string {
		return listedJSON(id, 5, fmt.Sprintf("bazel-cache-shard-x86-64-1-%d", attempt), size, made, made.AddDate(0, 0, 30))
	}
	read := func(listed ...string) []github.Artifact {
		t.Helper()
		arts, err := readArtifactPages(strings.NewReader(pageJSON(len(listed), listed...)))
		if err != nil {
			t.Fatal(err)
		}
		return arts
	}
	job := []string{"shard-x86-64-1"}
	for _, tc := range []struct {
		name, gap string
		arts      []github.Artifact
	}{
		// Attempt 2 re-ran the job and kept its results alone: attempt 1's cache does not stand in.
		{"newest results beside an earlier cache", "shard-x86-64-1 attempt 2: no bazel-cache-* artifact", read(results(1, 1, gib), cache(2, 1, gib), results(3, 2, gib))},
		{"newest results and no cache", "shard-x86-64-1 attempt 2: no bazel-cache-* artifact", read(results(3, 2, gib))},
		{"newest cache beside earlier results", "shard-x86-64-1 attempt 2: no bazel-results-* artifact", read(results(1, 1, gib), cache(2, 1, gib), cache(4, 2, gib))},
		{"one name twice", "two artifacts named bazel-results-shard-x86-64-1-1", read(results(1, 1, gib), results(5, 1, gib), cache(2, 1, gib))},
	} {
		if p, err := newPrototype(5, tc.arts, job); err == nil || !strings.Contains(err.Error(), tc.gap) {
			t.Errorf("%s: prototype %+v, error %v; want it refused naming %q", tc.name, p, err, tc.gap)
		}
	}
	// Attempt 2's pair counts, and attempt 1's pair is left out.
	p, err := newPrototype(5, read(results(1, 1, 7*gib), cache(2, 1, 7*gib), results(3, 2, gib), cache(4, 2, gib/2)), job)
	if err != nil || p.jobs != 1 || p.bytes != [2]int64{gib, gib / 2} || p.artifacts != [2]int{1, 1} || p.older != 2 {
		t.Errorf("prototype %+v, error %v; want attempt 2's pair of 1 GiB and 0.5 GiB, attempt 1's 2 artifacts left out", p, err)
	}
}

func TestGitHubArtifactPrototypeCoversEveryJobOfTheShardPlan(t *testing.T) {
	plan, err := ReadShardPlan(writeShardPlan(t, `{"head":"h","shard":[{"entry":"x86-64-1","architecture":"x86-64","groups":[{"configuration":"ci","command":"test","labels_file":"test.txt","count":1}]}],`+
		`"browser":[{"entry":"alone","architecture":"x86-64","groups":[{"configuration":"browser","command":"test","labels_file":"browser.txt","count":1}]}],`+
		`"lint":[{"entry":"lint","architecture":"x86-64","groups":[{"configuration":"lint","command":"build","labels_file":"lint.txt","count":1}]}]}`,
		map[string]string{"test.txt": "//:pass_test\n", "browser.txt": "//:fail_test\n", "lint.txt": "//:gen\n"}))
	if err != nil {
		t.Fatal(err)
	}
	// ci.yaml names an entry's artifacts by its matrix and its entry, so the lint entry's are
	// lint-lint's, though the replay names that job lint.
	jobs := producers(plan.Jobs)
	made := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	pairs := func(jobs ...string) []github.Artifact {
		t.Helper()
		var listed []string
		for i, job := range jobs {
			listed = append(listed,
				listedJSON(int64(2*i+1), 5, "bazel-results-"+job+"-1", gib, made, made.AddDate(0, 0, 90)),
				listedJSON(int64(2*i+2), 5, "bazel-cache-"+job+"-1", gib/2, made, made.AddDate(0, 0, 30)))
		}
		arts, err := readArtifactPages(strings.NewReader(pageJSON(len(listed), listed...)))
		if err != nil {
			t.Fatal(err)
		}
		return arts
	}
	p, err := newPrototype(5, pairs("changes", "shard-x86-64-1", "browser-alone", "lint-lint", "browser-report"), jobs)
	if err != nil || p.jobs != 5 || p.bytes != [2]int64{5 * gib, 5 * gib / 2} || p.artifacts != [2]int{5, 5} {
		t.Errorf("the full run: prototype %+v, error %v; want each of the 5 jobs' pair", p, err)
	}
	for _, tc := range []struct {
		name, gap string
		arts      []github.Artifact
	}{
		{"no browser-report", "browser-report: no artifact", pairs("changes", "shard-x86-64-1", "browser-alone", "lint-lint")},
		{"no lint entry", "lint-lint: no artifact", pairs("changes", "shard-x86-64-1", "browser-alone", "browser-report")},
		{"a job the plan does not hold", "shard-x86-64-9: no job of the shard plan", pairs(append(slices.Clone(jobs), "shard-x86-64-9")...)},
	} {
		if p, err := newPrototype(5, tc.arts, jobs); err == nil || !strings.Contains(err.Error(), tc.gap) {
			t.Errorf("%s: prototype %+v, error %v; want it refused naming %q", tc.name, p, err, tc.gap)
		}
	}
}

func TestGitHubArtifactListRefusesTwoBillingsForOneID(t *testing.T) {
	made := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	name := "bazel-results-shard-x86-64-1-1"
	first := pageJSON(1, listedJSON(1, 5, name, 100, made, made.AddDate(0, 0, 90)))
	// The same page twice is one artifact.
	if arts, err := readArtifactPages(strings.NewReader(first + first)); err != nil || len(arts) != 1 || arts[0].SizeInBytes != 100 {
		t.Errorf("a page saved twice read as %+v, error %v", arts, err)
	}
	// An artifact is immutable, so one id with another size, expiry or name is no list to bill.
	for change, second := range map[string]string{
		"size":   pageJSON(1, listedJSON(1, 5, name, 200, made, made.AddDate(0, 0, 90))),
		"expiry": pageJSON(1, listedJSON(1, 5, name, 100, made, made.AddDate(0, 0, 30))),
		"name":   pageJSON(1, listedJSON(1, 5, "bazel-cache-shard-x86-64-1-1", 100, made, made.AddDate(0, 0, 90))),
	} {
		if arts, err := readArtifactPages(strings.NewReader(first + second)); err == nil {
			t.Errorf("artifact 1 listed again with another %s read as %+v", change, arts)
		}
	}
}

func TestGitHubArtifactReadingChargesEachFamilyItsHoursInsideTheWindow(t *testing.T) {
	// The window holds 4 days of February 2027's 672 hours and 3 of March's 744.
	since := time.Date(2027, 2, 25, 0, 0, 0, 0, time.UTC)
	until := time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)
	inside := time.Date(2027, 2, 26, 0, 0, 0, 0, time.UTC)
	before := time.Date(2027, 1, 27, 12, 0, 0, 0, time.UTC)
	gone := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	page := pageJSON(6,
		// Made inside the window and kept past it: 1 GiB from February 26, 72 hours of February
		// and 72 of March.
		listedJSON(1, 10, "bazel-results-shard-x86-64-1-1", gib, inside, inside.AddDate(0, 0, 90)),
		// Made before the window and expired inside it, at noon on February 26: 2 GiB for 36
		// hours of February.
		listedJSON(2, 10, "bazel-cache-shard-x86-64-1-1", 2*gib, before, before.AddDate(0, 0, 30)),
		// A re-run's artifact made at the window's end, and one that expired before it began.
		listedJSON(3, 10, "bazel-cache-shard-x86-64-1-2", gib, until, until.AddDate(0, 0, 30)),
		listedJSON(4, 10, "bazel-results-lint-lint-1", gib, gone, gone.AddDate(0, 0, 90)),
		// Of no family, and a family's prefix with no attempt.
		listedJSON(5, 10, "go-test-events-145863328812", 5*gib, inside, inside.AddDate(0, 0, 90)),
		listedJSON(6, 10, "bazel-results-lint", gib, inside, inside.AddDate(0, 0, 90)),
	)
	dir := t.TempDir()
	// The page saved twice: each artifact counts once.
	writeFile(t, filepath.Join(dir, "10.json"), page+"\n"+page+"\n")
	// A run that kept no artifact is a genuine zero.
	writeFile(t, filepath.Join(dir, "11.json"), pageJSON(0))
	runs := []artifactRun{{10, filepath.Join(dir, "10.json")}, {11, filepath.Join(dir, "11.json")}}
	r := readArtifactStorage(runs, since, until)
	want := [2]artifactUsage{
		{Artifacts: 1, Bytes: gib, ByteHours: float64(gib) * 144, GBMonths: 72.0/672 + 72.0/744},
		{Artifacts: 1, Bytes: 2 * gib, ByteHours: float64(2*gib) * 36, GBMonths: 2 * 36.0 / 672},
	}
	for i, f := range artifactFamilies {
		if !sameUsage(r.use[i], want[i]) {
			t.Errorf("%s: %+v, want %+v", f, r.use[i], want[i])
		}
	}
	if r.read != 2 || len(r.unknown) != 0 || r.outside != 2 || r.other != 1 || len(r.strays) != 1 {
		t.Errorf("read %d, unknown %q, outside %d, other %d, strays %q; want 2 read, 2 outside, 1 other and 1 stray", r.read, r.unknown, r.outside, r.other, r.strays)
	}
}

// The reading's negative control: a run whose list it cannot read prints as UNKNOWN with its id
// and the reason, and the sums are the read run's alone.
func TestGitHubArtifactReadingNamesEachRunItCouldNotRead(t *testing.T) {
	root := t.TempDir()
	since := time.Date(2027, 2, 25, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	made := since.Add(24 * time.Hour)
	member := func(run int64) string {
		return listedJSON(run*10, run, "bazel-results-shard-x86-64-1-1", gib, made, made.AddDate(0, 0, 90))
	}
	other, err := filepath.Abs(githubArtifacts)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "22.json"), pageJSON(2, member(22)))
	writeFile(t, filepath.Join(root, "23.json"), pageJSON(1, `{"id":230,"name":"bazel-cache-shard-x86-64-1-1","size_in_bytes":5,"created_at":"2027-02-26T00:00:00Z","workflow_run":{"id":23}}`))
	writeFile(t, filepath.Join(root, "24.json"), "")
	writeFile(t, filepath.Join(root, "25.json"), pageJSON(1, member(25)))
	writeFile(t, filepath.Join(root, "artifact-lists.txt"), "# run, then its artifact list\n20 20.json\n21 "+other+"\n22 22.json\n23 23.json\n24 24.json\n25 25.json\n")
	writeFile(t, filepath.Join(root, "jobs.txt"), "101 jobs/101\n")
	writeFile(t, filepath.Join(root, "start.json"), `{}`)
	writeFile(t, filepath.Join(root, "end.json"), `{}`)
	var stdout, stderr bytes.Buffer
	code := execute(t.Context(), []string{"bazel-replay", "costs",
		"--since", since.Format(time.RFC3339), "--until", until.Format(time.RFC3339), "--merged", "1",
		"--jobs", filepath.Join(root, "jobs.txt"), "--start-listing", filepath.Join(root, "start.json"), "--end-listing", filepath.Join(root, "end.json"),
		"--artifact-lists", filepath.Join(root, "artifact-lists.txt")}, &stdout, &stderr)
	out := stdout.String()
	if code != 0 {
		t.Fatalf("exit %d; stderr: %s\nstdout:\n%s", code, stderr.String(), out)
	}
	for _, line := range []string{
		"6 listed, 1 read, 5 UNKNOWN",
		"UNKNOWN run 20: its artifact list " + filepath.Join(root, "20.json") + " is gone\n",
		"UNKNOWN run 21: " + other + " lists artifact go-test-events-145863328812 (15958104651) of run 47573041552\n",
		"UNKNOWN run 22: ",
		"UNKNOWN run 23: ",
		"UNKNOWN run 24: ",
		"artifact downloads: not measured, $0",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("the output holds no %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "UNKNOWN run 25") {
		t.Errorf("the run whose list reads is UNKNOWN:\n%s", out)
	}
	runs, err := readArtifactRuns(filepath.Join(root, "artifact-lists.txt"))
	if err != nil {
		t.Fatal(err)
	}
	r := readArtifactStorage(runs, since, until)
	// Run 25's one artifact, from February 26 to the window's end: 72 hours of February, 72 of
	// March.
	want := artifactUsage{Artifacts: 1, Bytes: gib, ByteHours: float64(gib) * 144, GBMonths: 72.0/672 + 72.0/744}
	if !sameUsage(r.use[0], want) || r.use[1] != (artifactUsage{}) || r.read != 1 {
		t.Errorf("the sums take more than run 25's artifact: %+v", r)
	}
}

func TestGitHubArtifactPriceIsZeroOnlyForTheRepositoryReadAsPublic(t *testing.T) {
	price, known, rule := artifactStoragePrice(publicRepository)
	if price != 0 || !known || !strings.Contains(rule, githubBilling) || !strings.Contains(rule, githubRead) {
		t.Errorf("%s: $%g a GB-month, known %t, rule %q; want $0 with its source and the day it was read", publicRepository, price, known, rule)
	}
	use := [2]artifactUsage{{Artifacts: 2, Bytes: 2 * gib, ByteHours: float64(2*gib) * 720, GBMonths: 2}}
	for repo, dollars := range map[string]string{publicRepository: "0.000000", "example/private": "unknown"} {
		var b strings.Builder
		printArtifactRows(&b, repo, use, 1)
		var row, downloads string
		for _, line := range strings.Split(b.String(), "\n") {
			switch {
			case strings.Contains(line, artifactFamilies[0].String()):
				row = line
			case strings.Contains(line, "artifact downloads"):
				downloads = line
			}
		}
		// The price is the visibility's, never one made up for a repository whose visibility was
		// not read.
		if !strings.HasSuffix(row, " "+dollars) {
			t.Errorf("%s: the storage row %q does not end in %s", repo, row, dollars)
		}
		// A download price of $0 is no quantity of 0.
		if !strings.Contains(downloads, "not measured") || !strings.Contains(downloads, "$0") || !strings.Contains(downloads, githubBilling) {
			t.Errorf("%s: downloads %q, want not measured, at $0, with the source", repo, downloads)
		}
	}
}

func TestGitHubArtifactForecastNeedsTheChangesFullRun(t *testing.T) {
	full := []string{"bazel-replay", "--runs=" + filepath.Join(t.TempDir(), "runs.json"), "--git-dir=g", "--graph=g", "--shard-plan=p", "--held-back=h", "--artifacts=a", "--fixed-costs=f"}
	for _, tc := range []struct {
		name   string
		args   []string
		status int
		says   string
	}{
		{"no prototype run", nil, 2, "--prototype-run"},
		{"saved pages saved again", []string{"--prototype-run=5", "--prototype-artifacts=p.json", "--save-prototype-artifacts=s.json"}, 2, "--save-prototype-artifacts"},
		// Read before the runs: the saved list of another run fails, naming its artifact.
		{"another run's list", []string{"--prototype-run=5", "--prototype-artifacts=" + githubArtifacts}, 1, "15958104651"},
	} {
		var stdout, stderr bytes.Buffer
		status := execute(t.Context(), append(full, tc.args...), &stdout, &stderr)
		if status != tc.status || !strings.Contains(stderr.String(), tc.says) {
			t.Errorf("%s: exit %d, want %d naming %s; stderr: %s", tc.name, status, tc.status, tc.says, stderr.String())
		}
	}
}
