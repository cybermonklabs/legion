package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

const (
	repo    = "cybermonklabs/legion"
	keyA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	keyB    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	onMain  = "1000000000000000000000000000000000000000"
	offMain = "2000000000000000000000000000000000000000"
	// emptyDigest is the SHA-256 of no bytes: the digest the fake GitHub lists for an artifact
	// with no archive.
	emptyDigest = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

var cutoff = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

// mk is an executed row of target at key with status, in GitHub run run, of a merge group whose
// head is offMain, in an invocation of two executed actions, of the leg artifact run*10+1.
func mk(target, key, status string, run int64, change ...func(*sourceRow)) sourceRow {
	r := sourceRow{
		Target:     target,
		Run:        runIdentity{ID: run, Attempt: 1, Repository: repo, HeadRepository: repo, HeadSHA: offMain, HeadBranch: "gh-readonly-queue/main/pr-1", Event: "merge_group", Workflow: ".github/workflows/ci.yaml"},
		Artifact:   artifactIdentity{ID: run*10 + 1, Name: "bazel-bep-test-arm64-1", Digest: emptyDigest},
		Job:        jobIdentity{Token: "test-arm64-1", ID: run*100 + 1, Name: "test-arm64 (1)"},
		Invocation: invocationIdentity{Run: "ordinary", UUID: fmt.Sprintf("uuid-%d", run), Configs: []string{"ci"}, Whole: true, Executed: 2, Failed: 1},
		Row: results.Row{Result: bep.ResultID{Label: target, Configuration: "cfg", Run: 1, Shard: 1, Attempt: 1}, OutputDirectory: "k8-fastbuild", CPU: "k8",
			Status: status, Start: cutoff.Add(-2 * time.Hour), DurationMillis: 1000, Source: results.SourceExecuted, Key: key, Candidates: []int{7}},
	}
	for _, c := range change {
		c(&r)
	}
	return r
}

func at(interval int) func(*sourceRow) {
	return func(r *sourceRow) { r.Start = cutoff.Add(-time.Duration(interval)*24*time.Hour - 2*time.Hour) }
}

func served(r *sourceRow) { r.Source = results.SourceRemoteCache }

func headOnMain(r *sourceRow) {
	r.Run.HeadSHA, r.Run.Event, r.Run.HeadBranch = onMain, "schedule", "main"
}

func withCases(cases ...results.Case) func(*sourceRow) {
	return func(r *sourceRow) { r.Cases = cases }
}

func pass(name string) results.Case {
	return results.Case{Classname: "f.e2e.ts", Name: name, Status: results.CasePassed}
}
func fail(name string) results.Case {
	return results.Case{Classname: "f.e2e.ts", Name: name, Status: results.CaseFailed}
}

// reading is a collection of seven complete intervals ending at cutoff, each row in the interval
// its start falls in and published, with its leg artifact, when it ended, with onMain on main.
func reading(rows ...sourceRow) collection {
	c := collection{Repository: repo, Until: cutoff, Commits: []string{onMain}}
	for k := range readingDays {
		until := cutoff.Add(-time.Duration(k) * 24 * time.Hour)
		iv := loadedInterval{Record: intervalRecord{Schema: intervalSchema, Repository: repo, From: until.Add(-24 * time.Hour), Until: until, Complete: true}}
		for _, r := range rows {
			if !r.Start.Before(iv.Record.From) && r.Start.Before(until) {
				r.Artifact.CreatedAt = r.End()
				r.Report = &artifactIdentity{ID: r.Run.ID*10 + 9, Name: "ci-results-1", CreatedAt: r.End()}
				iv.Rows = append(iv.Rows, r)
			}
		}
		c.Intervals = append(c.Intervals, iv)
	}
	return c
}

func named(a analysis) []string {
	var out []string
	for _, f := range a.Flaky.Tests {
		name := f.Target + "@" + f.InputKey[:1]
		if f.Case != nil {
			name += "#" + f.Case.Name
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestTheReadingNamesATestThatFailedAndPassedAtOneKey(t *testing.T) {
	t.Parallel()
	a := analyzeCollection(reading(
		mk("//:flaky_test", keyA, "FAILED", 1),
		mk("//:flaky_test", keyA, "PASSED", 2, at(6)),
		mk("//:timeout_test", keyA, "TIMEOUT", 3),
		mk("//:timeout_test", keyA, "PASSED", 4, at(1)),
	), dailyWindow)
	if got := named(a); !slices.Equal(got, []string{"//:flaky_test@a", "//:timeout_test@a"}) {
		t.Fatalf("named %v, want flaky_test and timeout_test at key a", got)
	}
	f := a.Flaky.Tests[0]
	if !slices.Equal(f.Failed, []string{runLink(repo, 1, 1)}) || !slices.Equal(f.Passed, []string{runLink(repo, 2, 1)}) {
		t.Errorf("links %v and %v, want run 1 failed and run 2 passed", f.Failed, f.Passed)
	}
	if !a.Complete || len(a.Problems) != 0 {
		t.Errorf("complete %v, problems %v; want a complete reading", a.Complete, a.Problems)
	}
}

func TestTheReadingNamesNothingWithoutASameKeyExecutedPassOfTheSameRepository(t *testing.T) {
	t.Parallel()
	fork := func(r *sourceRow) { r.Run.HeadRepository = "someone/legion" }
	for name, rows := range map[string][]sourceRow{
		"flaky-names-nothing-for-different-keys":       {mk("//:t", keyA, "FAILED", 1), mk("//:t", keyB, "PASSED", 2)},
		"flaky-names-nothing-for-a-failure-alone":      {mk("//:t", keyA, "FAILED", 1)},
		"flaky-names-nothing-for-an-unknown-key":       {mk("//:t", results.KeyUnknown, "FAILED", 1), mk("//:t", results.KeyUnknown, "PASSED", 2)},
		"flaky-names-nothing-for-a-served-pass":        {mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 2, served)},
		"flaky-names-nothing-for-a-fork-run":           {mk("//:t", keyA, "FAILED", 1, fork), mk("//:t", keyA, "PASSED", 2, fork)},
		"flaky-names-nothing-for-a-failure-of-day-two": {mk("//:t", keyA, "FAILED", 1, at(1)), mk("//:t", keyA, "PASSED", 2, at(2))},
		"flaky-names-nothing-for-another-target":       {mk("//:t", keyA, "FAILED", 1), mk("//:u", keyA, "PASSED", 2)},
	} {
		if got := named(analyzeCollection(reading(rows...), dailyWindow)); len(got) != 0 {
			t.Errorf("%s: named %v, want nothing", name, got)
		}
	}
}

func TestTheReadingNamesACaseThatFailedAndPassedAtOneKey(t *testing.T) {
	t.Parallel()
	retried := results.Case{Classname: "f.e2e.ts", Name: "retried", Status: results.CasePassed, Retries: []string{"flakyFailure"}}
	threw := results.Case{Classname: "f.e2e.ts", Name: "threw", Status: results.CasePassed, Retries: []string{"flakyError"}}
	inOtherFile := results.Case{Classname: "g.e2e.ts", Name: "same", Status: results.CasePassed}
	a := analyzeCollection(reading(
		mk("//:browser_test", keyA, "PASSED", 1, withCases(retried, threw, fail("same"))),
		mk("//:browser_test", keyA, "PASSED", 2, at(3), withCases(inOtherFile)),
	), dailyWindow)
	if got := named(a); !slices.Equal(got, []string{"//:browser_test@a#retried", "//:browser_test@a#threw"}) {
		t.Errorf("named %v, want the two cases that failed and passed in one action, and not one name in two files", got)
	}
}

func TestATargetsNameCarriesTheCasesThatFailedAndPassed(t *testing.T) {
	t.Parallel()
	a := analyzeCollection(reading(
		mk("//:t", keyA, "FAILED", 1, withCases(fail("x"), pass("y"))),
		mk("//:t", keyA, "PASSED", 2, withCases(pass("x"), pass("y"))),
	), dailyWindow)
	if len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Case != nil || len(a.Flaky.Tests[0].Cases) != 1 || a.Flaky.Tests[0].Cases[0].Name != "x" {
		t.Errorf("tests %+v, want //:t named once with its case x", a.Flaky.Tests)
	}
}

func entries(a analysis) []string {
	var out []string
	for _, e := range a.Confirmed.Entries {
		out = append(out, e.Target+"@"+e.InputKey[:1])
	}
	return out
}

func TestMainsKeyConfirmsAMergeGroupPair(t *testing.T) {
	t.Parallel()
	failed := mk("//:t", keyA, "FAILED", 1, withCases(fail("x")))
	passed := mk("//:t", keyA, "PASSED", 2, at(2), withCases(pass("x")))
	keyRow := mk("//:t", keyA, "PASSED", 3, served, headOnMain, func(r *sourceRow) { r.DurationMillis = 3_600_000 })
	a := analyzeCollection(reading(failed, passed, keyRow), dailyWindow)
	if got := entries(a); !slices.Equal(got, []string{"//:t@a"}) {
		t.Fatalf("entries %v, want //:t at a", got)
	}
	e := a.Confirmed.Entries[0]
	if e.MainCommit != onMain || e.KeyRow.RunID != 3 || len(e.Failed) != 1 || len(e.Passed) != 1 || e.Failed[0].RunID != 1 || e.Passed[0].RunID != 2 {
		t.Errorf("entry %+v, want main's commit, key row run 3, failed run 1 and passed run 2", e)
	}
	if !slices.Equal(e.Runs, []int64{1, 2, 3}) || !e.EvidenceEnd.Equal(keyRow.End()) {
		t.Errorf("runs %v, evidence end %v; want runs 1, 2 and 3 and the key row's end %v", e.Runs, e.EvidenceEnd, keyRow.End())
	}
	if len(e.Cases) != 1 || e.Cases[0].Name != "x" || len(a.Confirmed.Cases) != 1 || a.Confirmed.Cases[0].Case.Name != "x" {
		t.Errorf("entry cases %v and case confirmations %+v, want x in both", e.Cases, a.Confirmed.Cases)
	}
}

func TestNoEntryWithoutMainsKey(t *testing.T) {
	t.Parallel()
	for name, keyRow := range map[string]sourceRow{
		"no-entry-without-mains-key":       mk("//:t", keyB, "PASSED", 3, headOnMain),
		"a-head-not-on-main-binds-nothing": mk("//:t", keyA, "PASSED", 3, func(r *sourceRow) { r.Run.HeadBranch, r.Run.Event = "main", "schedule" }),
		"a-local-hit-binds-nothing":        mk("//:t", "", "PASSED", 3, headOnMain, func(r *sourceRow) { r.Source = results.SourceLocalCache }),
	} {
		a := analyzeCollection(reading(mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 2), keyRow), dailyWindow)
		if got := entries(a); len(got) != 0 {
			t.Errorf("%s: entries %v, want none", name, got)
		}
		if got := named(a); len(got) != 1 {
			t.Errorf("%s: named %v, want the pair named in flaky-tests.json still", name, got)
		}
	}
}

func TestWholeActionsDecideAnEntry(t *testing.T) {
	t.Parallel()
	keyRow := mk("//:t", keyA, "PASSED", 9, at(5), served, headOnMain)
	infra := func(r *sourceRow) { r.Invocation.Executed, r.Invocation.Failed = 10, 9 }
	cases := map[string]struct {
		rows  []sourceRow
		entry bool
	}{
		"a-passing-case-in-a-failed-action-is-no-pass": {[]sourceRow{
			mk("//:t", keyA, "FAILED", 1, withCases(fail("x"))), mk("//:t", keyA, "FAILED", 2, withCases(pass("x"))), keyRow}, false},
		"an-infrastructure-invocation-is-no-witness": {[]sourceRow{
			mk("//:t", keyA, "FAILED", 1, infra), mk("//:t", keyA, "PASSED", 2), keyRow}, false},
		"eight-of-ten-failed-is-a-witness": {[]sourceRow{
			mk("//:t", keyA, "FAILED", 1, func(r *sourceRow) { r.Invocation.Executed, r.Invocation.Failed = 10, 8 }), mk("//:t", keyA, "PASSED", 2), keyRow}, true},
		"a-fork-pair-at-mains-key-is-no-witness": {[]sourceRow{
			mk("//:t", keyA, "FAILED", 1, func(r *sourceRow) { r.Run.HeadRepository = "x/y" }), mk("//:t", keyA, "PASSED", 2), keyRow}, false},
	}
	for name, c := range cases {
		if got := entries(analyzeCollection(reading(c.rows...), dailyWindow)); (len(got) == 1) != c.entry {
			t.Errorf("%s: entries %v, want an entry: %v", name, got, c.entry)
		}
	}
}

func TestAWholeActionPairConfirmsNoCaseAndACaseConfirmationIsNoEntry(t *testing.T) {
	t.Parallel()
	keyRow := mk("//:browser_test", keyA, "PASSED", 9, at(5), served, headOnMain)
	a := analyzeCollection(reading(
		mk("//:browser_test", keyA, "TIMEOUT", 1, withCases(pass("x"))),
		mk("//:browser_test", keyA, "PASSED", 2, withCases(pass("x"), pass("z"))),
		keyRow), dailyWindow)
	if len(a.Confirmed.Entries) != 1 || len(a.Confirmed.Entries[0].Cases) != 0 || len(a.Confirmed.Cases) != 0 {
		t.Errorf("a TIMEOUT with no failed case: entries %+v, cases %+v; want one entry naming no case", a.Confirmed.Entries, a.Confirmed.Cases)
	}
	retried := results.Case{Classname: "f.e2e.ts", Name: "y", Status: results.CasePassed, Retries: []string{"flakyFailure"}}
	b := analyzeCollection(reading(mk("//:browser_test", keyA, "PASSED", 1, withCases(retried)), keyRow), dailyWindow)
	if len(b.Confirmed.Entries) != 0 || len(b.Confirmed.Cases) != 1 || b.Confirmed.Cases[0].Case.Name != "y" || len(b.Confirmed.Cases[0].Failed) != 1 || b.Confirmed.Cases[0].Failed[0].RunID != 1 {
		t.Errorf("a flakyFailure in a passed action: entries %+v, cases %+v; want case y confirmed by its one action, and no entry", b.Confirmed.Entries, b.Confirmed.Cases)
	}
}

func TestEachWitnessKeepsItsIdentity(t *testing.T) {
	t.Parallel()
	failed := mk("//:t", keyA, "FAILED", 1, func(r *sourceRow) { r.Result.Attempt, r.Run.Attempt, r.Candidates = 2, 1, []int{4, 9} })
	a := analyzeCollection(reading(failed, mk("//:t", keyA, "PASSED", 2), mk("//:t", keyA, "PASSED", 3, served, headOnMain)), dailyWindow)
	if len(a.Confirmed.Entries) != 1 {
		t.Fatalf("entries %+v, want one", a.Confirmed.Entries)
	}
	w := a.Confirmed.Entries[0].Failed[0]
	if w.ResultID.Attempt != 2 || w.RunAttempt != 1 || w.Job.Token != "test-arm64-1" || w.InvocationUUID != "uuid-1" || !slices.Equal(w.Candidates, []int{4, 9}) ||
		w.Artifact.ID != 11 || w.Report == nil || w.Report.ID != 19 || w.InvocationExecuted != 2 || w.InvocationFailed != 1 || !slices.Equal(w.Configs, []string{"ci"}) {
		t.Errorf("witness %+v, want Bazel attempt 2 of GitHub attempt 1 with its job, invocation, candidates, artifacts and counts", w)
	}
}

// The 7-day join keeps one copy of each row by its original source identity, as a late report and
// its leg's original, in two days' collections, hold it. GitHub's run_attempt and Bazel's attempt
// are part of that identity: a re-run leg and a retry within one attempt are rows of their own.
func TestTheJoinKeepsOneCopyOfEachRowByItsSourceIdentity(t *testing.T) {
	t.Parallel()
	failed := mk("//:t", keyA, "FAILED", 1)
	c := reading(failed, mk("//:t", keyA, "PASSED", 2))
	copied := c.Intervals[0].Rows[0]
	copied.Report = nil
	c.Intervals[1].Rows = append(c.Intervals[1].Rows, copied)
	if a := analyzeCollection(c, dailyWindow); len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Failures != 1 {
		t.Errorf("tests %+v, want one failure, read once from the two days that hold it", a.Flaky.Tests)
	}
	for name, change := range map[string]func(*sourceRow){
		"a re-run of the leg":          func(r *sourceRow) { r.Run.Attempt = 2 },
		"Bazel's retry in one attempt": func(r *sourceRow) { r.Result.Attempt = 2 },
	} {
		again := failed
		change(&again)
		if a := analyzeCollection(reading(failed, again, mk("//:t", keyA, "PASSED", 2)), dailyWindow); len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Failures != 2 {
			t.Errorf("%s: tests %+v, want two failures", name, a.Flaky.Tests)
		}
	}
}

func TestAMissingIntervalOrAnUnreadSourceMakesTheReadingIncomplete(t *testing.T) {
	t.Parallel()
	missing := reading(mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 2))
	missing.Intervals = missing.Intervals[:6]
	if a := analyzeCollection(missing, dailyWindow); a.Complete || len(a.Problems) != 1 || !strings.Contains(a.Problems[0], "2026-12-12T00Z") {
		t.Errorf("a missing interval: complete %v, problems %v; want incomplete, naming the interval", a.Complete, a.Problems)
	}
	unread := reading()
	unread.Intervals[0].Record.Unread = []unreadSource{{Run: 5, Attempt: 1, Reason: "the reading's deadline passed"}}
	unread.Intervals[0].Record.Complete = false
	if a := analyzeCollection(unread, dailyWindow); a.Complete {
		t.Error("an unread source: complete, want incomplete")
	}
	// An invocation no later reading can read (a cut log) is still evidence the reading lacks: its
	// interval is incomplete, whether its unread source is final or not.
	final := newInterval(repo, cutoff.Add(-24*time.Hour), cutoff)
	final.Catalog.Discovery = true
	final.Record.Unread = []unreadSource{{Run: 5, Attempt: 1, Final: true, Reason: "a cut log"}}
	if final.complete() {
		t.Error("an interval that left a cut log unread: complete, want incomplete")
	}
	finalReading := reading()
	finalReading.Intervals[0].Record.Unread, finalReading.Intervals[0].Record.Complete = final.Record.Unread, final.complete()
	if a := analyzeCollection(finalReading, dailyWindow); a.Complete || len(a.Unread) != 1 {
		t.Errorf("a source that can never be read: complete %v, unread %v; want incomplete, naming it", a.Complete, a.Unread)
	}
	before := reading()
	for k := 3; k < readingDays; k++ {
		before.Intervals[k] = loadedInterval{Record: intervalRecord{Schema: intervalSchema, Repository: repo, From: before.Intervals[k].Record.From, Until: before.Intervals[k].Record.Until, BeforeProducer: true, Complete: true}}
	}
	if a := analyzeCollection(before, dailyWindow); !a.Complete {
		t.Errorf("intervals before the producer: incomplete %v, want complete", a.Problems)
	}
}

func TestTheWindowsDecideWhatCounts(t *testing.T) {
	t.Parallel()
	hoursBefore := func(h int) func(*sourceRow) {
		return func(r *sourceRow) { r.Start = cutoff.Add(-time.Duration(h) * time.Hour) }
	}
	old := reading(mk("//:t", keyA, "FAILED", 1, hoursBefore(25)), mk("//:t", keyA, "PASSED", 2))
	if got := named(analyzeCollection(old, dailyWindow)); len(got) != 0 {
		t.Errorf("a failure 25 hours before the cutoff: named %v, want nothing", got)
	}
	c := reading(mk("//:t", keyA, "FAILED", 1, hoursBefore(13)), mk("//:t", keyA, "PASSED", 2, at(5)))
	for name, w := range map[string]window{"a failure before 12 hours": {hours: 12, days: 7}, "a pass before 5 days": {hours: 24, days: 5}} {
		if got := named(analyzeCollection(c, w)); len(got) != 0 {
			t.Errorf("%s: named %v, want nothing", name, got)
		}
	}
	if got := named(analyzeCollection(c, dailyWindow)); !slices.Equal(got, []string{"//:t@a"}) {
		t.Errorf("the daily window: named %v, want //:t", got)
	}
}

// assembled is a valid, complete collection of the legs' fixture's report, published an hour
// before the cutoff. The fixture's browser leg, which it never downloads, and its x86_64 leg with
// no compact log are left out of the run: either would leave the collection incomplete.
func assembled(t *testing.T) string {
	t.Helper()
	legs, meta := legsFixture(t)
	meta.Artifacts = slices.DeleteFunc(meta.Artifacts, func(a gh.Artifact) bool {
		return a.Name == "bazel-bep-test-browser-1" || a.Name == "bazel-bep-test-x86_64-2"
	})
	report := t.TempDir()
	if err := writeLegsReport(legs, meta, report); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := assemble(cutoff, repo, []string{onMain}, []publishedReport{{dir: report, published: cutoff.Add(-time.Hour)}}, out); err != nil {
		t.Fatal(err)
	}
	return out
}

// plant rewrites the JSON file name of dir through change.
func plant(t *testing.T, name string, change func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	change(v)
	if data, err = json.Marshal(v); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAnalyzeRefusesACollectionThatIsNoReadingOfItsNewInterval(t *testing.T) {
	t.Parallel()
	args := func(dir string) []string {
		return []string{"--input", dir, "--cutoff", cutoff.Format(time.RFC3339), "--hours", "24", "--days", "7", "--out", t.TempDir()}
	}
	if status, err := analyzeCommand(args(assembled(t))); status != 0 || err != nil {
		t.Fatalf("the valid collection: status %d, %v; want 0", status, err)
	}
	newest := func(dir string) string { return filepath.Join(dir, intervalsDir, stamp(cutoff)) }
	for name, c := range map[string]struct {
		plant func(dir string)
		cause string
	}{
		"a-mixed-cutoff": {func(dir string) {
			plant(t, filepath.Join(dir, intervalsDir, stamp(cutoff), catalogFile), func(v map[string]any) {
				v["until"] = cutoff.Add(24 * time.Hour).Format(time.RFC3339)
			})
		}, "its catalog is of"},
		"a-mixed-catalog-digest": {func(dir string) {
			plant(t, filepath.Join(dir, collectionFile), func(v map[string]any) { v["catalog_sha256"] = strings.Repeat("0", 64) })
		}, "names the catalog"},
		"a-source-read-and-unread": {func(dir string) {
			plant(t, filepath.Join(newest(dir), intervalFile), func(v map[string]any) {
				v["unread"] = append(v["unread"].([]any), map[string]any{"source": "report:1", "run": 77, "attempt": 1, "artifact": map[string]any{"id": 1, "name": "", "digest": "", "created_at": cutoff}, "final": true, "reason": "planted"})
			})
		}, "both read and unread"},
		"a-dropped-catalog-source": {func(dir string) {
			plant(t, filepath.Join(newest(dir), intervalFile), func(v map[string]any) { v["reports"] = []any{} })
		}, "neither read nor unread"},
		"a-changed-catalog": {func(dir string) {
			plant(t, filepath.Join(newest(dir), catalogFile), func(v map[string]any) { v["sources"] = []any{} })
		}, "SHA-256"},
		"a-reused-new-interval": {func(dir string) {
			plant(t, filepath.Join(dir, collectionFile), func(v map[string]any) { v["own_intervals"] = []any{} })
		}, "never stands for it"},
	} {
		dir := assembled(t)
		c.plant(dir)
		if status, err := analyzeCommand(args(dir)); status != 1 || err == nil || !strings.Contains(err.Error(), c.cause) {
			t.Errorf("%s: status %d, %v; want 1 naming %q", name, status, err, c.cause)
		}
	}
	output := t.TempDir()
	if err := os.WriteFile(filepath.Join(output, manifestFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, err := analyzeCommand(args(output)); status != 1 || err == nil || !strings.Contains(err.Error(), "a reading's output") {
		t.Errorf("a prior reading's output in place of the collection: status %d, %v; want 1 naming it", status, err)
	}
	// A whole, valid collection of the day before is no collection of this reading's cutoff.
	legs, meta := legsFixture(t)
	report, yesterday := t.TempDir(), t.TempDir()
	if err := writeLegsReport(legs, meta, report); err != nil {
		t.Fatal(err)
	}
	if err := assemble(cutoff.Add(-24*time.Hour), repo, []string{onMain}, []publishedReport{{dir: report, published: cutoff.Add(-25 * time.Hour)}}, yesterday); err != nil {
		t.Fatal(err)
	}
	if status, err := analyzeCommand(args(yesterday)); status != 1 || err == nil || !strings.Contains(err.Error(), "this reading's cutoff is 2026-12-18T00:00:00Z") {
		t.Errorf("the day before's collection: status %d, %v; want 1 naming the cutoff", status, err)
	}
}

func TestTheIncompleteModeNamesUnknownDiscovery(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	status, err := analyzeCommand([]string{"--incomplete", "--run", "40", "--cutoff", cutoff.Format(time.RFC3339), "--out", out})
	if status != 1 || err != nil {
		t.Fatalf("no collection: status %d, %v; want 1", status, err)
	}
	data, err := os.ReadFile(filepath.Join(out, manifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m readingManifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.Complete || m.Run != 40 || !slices.ContainsFunc(m.Problems, func(p string) bool { return strings.Contains(p, "discovery is unknown") }) {
		t.Errorf("manifest %+v, want an incomplete reading of run 40 naming unknown discovery", m)
	}
	// A collection whose reading stopped before one catalog source: that source is named unread.
	dir := assembled(t)
	plant(t, filepath.Join(dir, intervalsDir, stamp(cutoff), intervalFile), func(v map[string]any) { v["reports"] = []any{}; v["complete"] = false })
	if err := os.WriteFile(filepath.Join(dir, intervalsDir, stamp(cutoff), rowsFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _ := analyzeCommand([]string{"--incomplete", "--input", dir, "--out", out}); status != 1 {
		t.Fatalf("a stopped collection: status %d, want 1", status)
	}
	data, err = os.ReadFile(filepath.Join(out, unreadFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"source": "report:1"`) {
		t.Errorf("unread.json %s, want report 1 named unread", data)
	}
}
