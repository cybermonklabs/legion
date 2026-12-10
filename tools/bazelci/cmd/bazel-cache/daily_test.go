package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
)

// The daily comparison's harness: the bucket holds what real uploads of the captured fixture pairs
// wrote, and a case adds only the state no captured run gives (a failure entry for a digest whose
// capture passed, a second digest of one input key), named through bucket.Namespace and written as
// the upload writes it. Each daily run reads a real invocation's build events and compact log: the
// audit mode's (artifacts/audit, uploads/daily-fail, whose spawns have no digest) or another run's.

// uploadRun uploads the fixture pair set/name as the first attempt of a new merge-group run.
func uploadRun(t *testing.T, h *harness, id int64, set, name string) result {
	t.Helper()
	h.gh.addRun(runSpec{id: id, event: "merge_group", branch: "gh-readonly-queue/main/pr-2-" + strings.Repeat("b", 40), attempts: oneAttempt("success")})
	h.gh.addJob(id, stage(t, set, name, id, 1).job, t0.Add(10*time.Minute))
	return h.upload(id, 1, "workflow_run")
}

// daily runs bazel-cache daily over the events directory as a scheduled run on main does, with the
// harness's short waits; extra flags (a later --event or --branch) override those.
func (h *harness) daily(events string, extra ...string) result {
	h.t.Helper()
	args := []string{
		"daily", "--events", events,
		"--bucket", testBucket, "--region", testRegion, "--endpoint", h.endpoint, "--request-record", h.record,
		"--event", "schedule", "--branch", "main",
		"--deadline", "1m", "--retry-initial", "20ms", "--retry-max", "100ms", "--try-timeout", "30s",
	}
	args = append(args, extra...)
	var out bytes.Buffer
	status := execute(context.Background(), args, &out, &out)
	h.t.Logf("bazel-cache %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}
}

// requireComparisons fails unless the comparison lines of the output (a difference, a missing
// comparison, or the same status) are exactly want, in any order.
func (r result) requireComparisons(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for _, line := range strings.Split(r.out, "\n") {
		if strings.HasPrefix(line, "difference ") || strings.HasPrefix(line, "missing comparison ") || strings.HasPrefix(line, "same ") {
			got = append(got, line)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("the comparison lines are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// keyOf is the input key of label's test spawn in a fixture.
func keyOf(t *testing.T, set, name, label string) string {
	t.Helper()
	s, a := testSpawn(t, set, name, label)
	key, err := a.Log.InputKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// putFailure makes the bucket hold a failure entry for the digest, as the upload of a run that
// failed it writes one: over any entry, with no tag.
func putFailure(h *harness, ns bucket.Namespace, digest string, run int64) {
	h.fake.Put(ns.AC(digest), bucket.FailureEntry(1), bucket.Meta{Kind: bucket.KindFailure, Run: run, Attempt: 1}.Metadata(), nil, time.Time{})
}

// putRow makes the bucket hold the index row r, at the name and in the bytes the upload writes,
// with the tag the upload gives the row of a pass alone.
func putRow(t *testing.T, h *harness, ns bucket.Namespace, r row) {
	t.Helper()
	data, err := r.encode()
	if err != nil {
		t.Fatal(err)
	}
	var tags map[string]string
	if r.Status == statusPass {
		tags = expireTags
	}
	h.fake.Put(ns.IndexRow(r.InputKey, r.Digest, r.Run, r.Attempt, r.InvocationID, r.Shard), data, bucket.Meta{Kind: bucket.KindRow, Run: r.Run, Attempt: r.Attempt}.Metadata(), tags, time.Time{})
}

// The cache holds a failure for D, and the daily run passes on D's inputs: a difference, which
// fails the run. The audit run's spawns record no digest, so D comes from the index by the input
// key; the shard a difference names is Bazel's.
func TestDailyDifferenceAgainstCachedFailure(t *testing.T) {
	t.Run("audit", func(t *testing.T) {
		h := newHarness(t)
		uploadRun(t, h, 601, artifacts, "executed").require(t, 0)
		pass := digestOf(t, artifacts, "executed", "//:pass_test")
		putFailure(h, bucket.Shared, pass, 602)
		r := h.daily(testdata(artifacts, "audit", "results"))
		r.require(t, 1)
		r.requireComparisons(t,
			"difference //:pass_test shard 1: daily pass, cached failure for "+pass,
			"same //:reports_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "//:reports_test"),
			"same @@ext+//:ext_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "@@ext+//:ext_test"),
		)
	})
	t.Run("shard", func(t *testing.T) {
		h := newHarness(t)
		uploadRun(t, h, 603, artifacts, "sharded").require(t, 0)
		a := fixture(t, artifacts, "sharded")
		digests := map[int32]string{}
		for _, s := range a.Log.TestSpawns("//:sharded_test") {
			_, shard := coordinates(testDir(s))
			digests[shard] = s.Digest.Hash
		}
		if len(digests) != 2 {
			t.Fatalf("the sharded fixture's spawns are of shards %v, want 1 and 2", digests)
		}
		putFailure(h, bucket.Shared, digests[2], 604)
		r := h.daily(testdata(artifacts, "sharded", "results"))
		r.require(t, 1)
		r.requireComparisons(t,
			"same //:sharded_test shard 1: daily pass, cached pass for "+digests[1],
			"difference //:sharded_test shard 2: daily pass, cached failure for "+digests[2],
		)
	})
}

// The cache holds a pass for D, and the daily run fails on D's inputs: a difference. The daily
// comparison reads and writes nothing else: the upload records the failure.
func TestDailyDifferenceAgainstCachedPass(t *testing.T) {
	h := newHarness(t)
	flipRun(t, h, 611, "flip-pass", 1).require(t, 0)
	writes := len(h.fake.Writes())
	r := h.daily(testdata(uploads, "daily-fail", "results"))
	r.require(t, 1, "differences: 1, missing comparisons: 0")
	r.requireComparisons(t, "difference //:flaky_test shard 1: daily failure, cached pass for "+flipDigest(t))
	if got := len(h.fake.Writes()); got != writes {
		t.Errorf("the daily comparison wrote %d objects", got-writes)
	}
	h.requirePass(bucket.Shared.AC(flipDigest(t)), flipPassEntry(t))
}

// After D fails, the cache refuses each later pass for D, so the newest row of the key is a pass
// the cache never took: the comparison reads the entry the cache holds, not a row.
func TestDailyComparesTheEntryNotTheNewestRow(t *testing.T) {
	// c-daily's scratch/cache-flaky: a failure, a pass refused, and a daily pass.
	t.Run("daily pass", func(t *testing.T) {
		h := newHarness(t)
		s, _ := testSpawn(t, artifacts, "executed", "//:pass_test")
		key, pass := keyOf(t, artifacts, "executed", "//:pass_test"), s.Digest.Hash
		putFailure(h, bucket.Shared, pass, 621)
		putRow(t, h, bucket.Shared, row{
			InputKey: key, Digest: pass, DigestSize: s.Digest.SizeBytes, Status: statusFailure, Target: "//:pass_test",
			Shard: 1, BazelRun: 1, Run: 621, Attempt: 1, Job: "shard-x64-0", Invocation: "executed-0000",
			InvocationID: "00000000-0000-4000-8000-000000000621", HeadSHA: strings.Repeat("c", 40),
		})
		uploadRun(t, h, 622, artifacts, "executed").require(t, 0, "entry exists at "+bucket.Shared.AC(pass))
		rows := rowsOf(t, h, bucket.Shared, pass)
		newest := slices.MaxFunc(rows, func(a, b row) int { return int(a.Run - b.Run) })
		if len(rows) != 2 || newest.Run != 622 || newest.Status != statusPass {
			t.Fatalf("the rows of %s are %+v, want the failure's and, newest, run 622's refused pass", pass, rows)
		}
		r := h.daily(testdata(artifacts, "audit", "results"))
		r.require(t, 1)
		r.requireComparisons(t,
			"difference //:pass_test shard 1: daily pass, cached failure for "+pass,
			"same //:reports_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "//:reports_test"),
			"same @@ext+//:ext_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "@@ext+//:ext_test"),
		)
	})
	// The same state from real runs of one digest: a failure, then its refused pass, and a daily
	// failure, which the cached failure matches although the newest row is a pass.
	t.Run("daily failure", func(t *testing.T) {
		h := newHarness(t)
		flipRun(t, h, 623, "flip-fail", 1).require(t, 0)
		flipRun(t, h, 624, "flip-pass", 1).require(t, 0, "entry exists")
		rows := rowsOf(t, h, bucket.Shared, flipDigest(t))
		if newest := slices.MaxFunc(rows, func(a, b row) int { return int(a.Run - b.Run) }); newest.Run != 624 || newest.Status != statusPass {
			t.Fatalf("the newest row is %+v, want run 624's refused pass", newest)
		}
		r := h.daily(testdata(uploads, "daily-fail", "results"))
		r.require(t, 0, "no difference")
		r.requireComparisons(t, "same //:flaky_test shard 1: daily failure, cached failure for "+flipDigest(t))
	})
}

// A key no executed row holds (a key that differs between kinds of runs, or a target no run with
// the cache executed) is a missing comparison, which fails the run.
func TestDailyMissingRow(t *testing.T) {
	h := newHarness(t)
	// uploads/build executed //:pass_test alone of the audit run's three tests.
	uploadRun(t, h, 631, uploads, "build").require(t, 0)
	r := h.daily(testdata(artifacts, "audit", "results"))
	r.require(t, 1, "differences: 0, missing comparisons: 2")
	r.requireComparisons(t,
		"same //:pass_test shard 1: daily pass, cached pass for "+digestOf(t, uploads, "build", "//:pass_test"),
		"missing comparison //:reports_test: no executed row for key "+keyOf(t, artifacts, "audit", "//:reports_test"),
		"missing comparison @@ext+//:ext_test: no executed row for key "+keyOf(t, artifacts, "audit", "@@ext+//:ext_test"),
	)
}

// The index holds D and the cache no entry for it (c-daily's scratch/cache-absent: an index row is
// not a cached pass): a missing comparison.
func TestDailyMissingEntry(t *testing.T) {
	h := newHarness(t)
	flipRun(t, h, 641, "flip-pass", 1).require(t, 0)
	d := flipDigest(t)
	h.fake.Delete(bucket.Shared.AC(d))
	if len(rowsOf(t, h, bucket.Shared, d)) != 1 {
		t.Fatalf("the index holds no row of %s", d)
	}
	r := h.daily(testdata(uploads, "daily-fail", "results"))
	r.require(t, 1)
	r.requireComparisons(t, "missing comparison //:flaky_test: no cache entry for "+d)
}

// A key whose rows name two digests: each digest's entry is compared, and both are printed.
func TestDailyTwoDigestsForOneKey(t *testing.T) {
	h := newHarness(t)
	flipRun(t, h, 651, "flip-pass", 1).require(t, 0)
	d, key := flipDigest(t), keyOf(t, uploads, "flip-pass", "//:flaky_test")
	other := sha256Hex([]byte("another action digest of the same inputs"))
	putFailure(h, bucket.Shared, other, 652)
	putRow(t, h, bucket.Shared, row{
		InputKey: key, Digest: other, DigestSize: 140, Status: statusFailure, Target: "//:flaky_test",
		Shard: 1, BazelRun: 1, Run: 652, Attempt: 1, Job: "shard-arm64-0", Invocation: "flip-fail-0000",
		InvocationID: "00000000-0000-4000-8000-000000000652", HeadSHA: strings.Repeat("e", 40),
	})
	r := h.daily(testdata(uploads, "daily-fail", "results"))
	r.require(t, 1)
	r.requireComparisons(t,
		"difference //:flaky_test shard 1: daily failure, cached pass for "+d,
		"same //:flaky_test shard 1: daily failure, cached failure for "+other,
	)
}

// A row's name gives the digest whose entry the comparison reads, so a digest that is no
// lower-case hex SHA-256 names no entry: the comparison takes no digest from such a row, as the
// upload takes none, and reads no object by it.
func TestDailyTakesNoDigestThatIsNoSHA256FromARow(t *testing.T) {
	h := newHarness(t)
	flipRun(t, h, 656, "flip-pass", 1).require(t, 0)
	d, key := flipDigest(t), keyOf(t, uploads, "flip-pass", "//:flaky_test")
	forged := strings.ToUpper(d)
	putRow(t, h, bucket.Shared, row{
		InputKey: key, Digest: forged, DigestSize: 140, Status: statusPass, Target: "//:flaky_test",
		Shard: 1, BazelRun: 1, Run: 657, Attempt: 1, Job: "shard-x64-0", Invocation: "flip-pass-0000",
		InvocationID: "00000000-0000-4000-8000-000000000657", HeadSHA: strings.Repeat("e", 40),
	})
	r := h.daily(testdata(uploads, "daily-fail", "results"))
	r.require(t, 1)
	r.requireComparisons(t, "difference //:flaky_test shard 1: daily failure, cached pass for "+d)
	for _, req := range h.fake.Requests() {
		if strings.Contains(req.Key, forged) && !strings.Contains(req.Key, "index/") {
			t.Errorf("the comparison sent %s %s, named by a row's digest that is no SHA-256", req.Method, req.Key)
		}
	}
}

// A test the daily run fails by the one failure rule is a failure, though Bazel's own status of it
// is no failure: a TestResult with no status (NO_STATUS, as a TestResult Bazel writes with none),
// which the upload records as a failure too. A target the build events name as tested whose test
// never ran in the invocation (here Bazel's persistent action cache served each one, a real
// capture: no test spawn, so no key) has no daily result, a missing comparison.
func TestDailyNoDailyResult(t *testing.T) {
	t.Run("no status", func(t *testing.T) {
		h := newHarness(t)
		uploadRun(t, h, 671, artifacts, "executed").require(t, 0)
		events := filepath.Join(t.TempDir(), "audit")
		copyDir(t, testdata(artifacts, "audit", "results"), events)
		path := filepath.Join(events, "bep.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		edited := 0
		for i, line := range lines {
			if strings.HasPrefix(line, `{"id":{"testResult":{"label":"//:pass_test"`) {
				lines[i] = strings.Replace(line, `"status":"PASSED",`, "", 1)
				edited += strings.Count(line, `"status":"PASSED",`)
			}
		}
		if edited != 1 {
			t.Fatalf("the audit events hold %d statuses of //:pass_test's result, want 1", edited)
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		r := h.daily(events)
		r.require(t, 1)
		r.requireComparisons(t,
			"difference //:pass_test shard 1: daily failure, cached pass for "+digestOf(t, artifacts, "executed", "//:pass_test"),
			"same //:reports_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "//:reports_test"),
			"same @@ext+//:ext_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "@@ext+//:ext_test"),
		)
	})
	t.Run("no test spawn", func(t *testing.T) {
		h := newHarness(t)
		r := h.daily(testdata("bazel", "action-cache-hit"))
		r.require(t, 1)
		r.requireComparisons(t,
			"missing comparison //:pass_test: no daily result",
			"missing comparison //:reports_test: no daily result",
			"missing comparison @@ext+//:ext_test: no daily result",
		)
		if reqs := h.fake.Requests(); len(reqs) != 0 {
			t.Errorf("the bucket got %d requests for tests with no key", len(reqs))
		}
	})
}

// A browser row that failed and passed on its Playwright retry, inside one Bazel try that exited
// 0 and that Bazel records as PASSED, is a failure in the daily comparison as in the upload, which
// records a failure for its digest: the two agree.
func TestDailyTakesAPlaywrightRetryAsAFailure(t *testing.T) {
	h := newHarness(t)
	uploadRun(t, h, 661, uploads, "browser-retry").require(t, 0)
	d := digestOf(t, uploads, "browser-retry", "//:browser_retry_test")
	h.requireFailure(bucket.Shared.AC(d))
	r := h.daily(testdata(uploads, "browser-retry", "results"))
	r.require(t, 0, "no difference")
	r.requireComparisons(t, "same //:browser_retry_test shard 1: daily failure, cached failure for "+d)
}

// An invocation whose compact log is cut short, or whose two files are of two invocations, has no
// comparison, named, and fails the run: its tests after the cut would go uncompared, unsaid.
func TestDailyRefusesACutLogAndTwoInvocations(t *testing.T) {
	h := newHarness(t)
	events := t.TempDir()
	nativePair(t, filepath.Join(events, "cut"), testdata("bazel", "cold", "bep.json"), testdata("bazel", "cut", "execution-log.binpb.zst"))
	nativePair(t, filepath.Join(events, "two"), testdata("bazel", "cold", "bep.json"), testdata("bazel", "remote-hit", "execution-log.binpb.zst"))
	r := h.daily(events)
	r.require(t, 1, "differences: 0, missing comparisons: 2",
		"missing comparison of the invocation cut: ", "so the pair misses each spawn after it",
		"missing comparison of the invocation two: ", "they are two invocations")
	if reqs := h.fake.Requests(); len(reqs) != 0 {
		t.Errorf("the bucket got %d requests for invocations it cannot read", len(reqs))
	}
}

// nativePair puts an invocation's two native files, copies of bep and log, in dir.
func nativePair(t *testing.T, dir, bep, log string) {
	t.Helper()
	for src, name := range map[string]string{bep: "bep.json", log: "execution-log.binpb.zst"} {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A build-only target has no test spawn and no comparison, though the bucket holds its entry:
// uploads/build's genrule //:gen beside //:pass_test.
func TestDailyComparesNoBuildOnlyTarget(t *testing.T) {
	h := newHarness(t)
	uploadRun(t, h, 681, uploads, "build").require(t, 0)
	h.object(bucket.Shared.AC(executedDigest(t, uploads, "build", "//:gen", "Genrule")))
	r := h.daily(testdata(uploads, "build", "results"))
	r.require(t, 0, "no difference")
	r.requireComparisons(t, "same //:pass_test shard 1: daily pass, cached pass for "+digestOf(t, uploads, "build", "//:pass_test"))
	if strings.Contains(r.out, "//:gen") {
		t.Errorf("the output names the build-only target //:gen")
	}
}

// A drill's dispatched audit run of a scratch/ branch compares within the scratch/ namespace, which
// only dispatched runs of scratch/ branches write; a run on main reads the shared one.
func TestDailyReadsTheScratchNamespaceOfAScratchDispatch(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 691, event: "workflow_dispatch", branch: "scratch/cache-flaky", attempts: oneAttempt("success")})
	h.gh.addJob(691, stage(t, uploads, "flip-pass", 691, 1).job, t0.Add(10*time.Minute))
	h.upload(691, 1, "workflow_run").require(t, 0, "namespace scratch/")
	events := testdata(uploads, "daily-fail", "results")
	scratch := h.daily(events, "--event", "workflow_dispatch", "--branch", "scratch/cache-flaky")
	scratch.require(t, 1, "namespace scratch/")
	scratch.requireComparisons(t, "difference //:flaky_test shard 1: daily failure, cached pass for "+flipDigest(t))
	shared := h.daily(events)
	shared.require(t, 1, "namespace shared")
	shared.requireComparisons(t, "missing comparison //:flaky_test: no executed row for key "+keyOf(t, uploads, "daily-fail", "//:flaky_test"))
}

// The events directory of a job holds one directory for each of its invocations, as the job keeps
// them (<configuration>-0000/bep.json and execution-log.binpb.zst): each is compared, and one with
// no build events (an invocation that ended before Bazel wrote them) is named and fails the run.
func TestDailyReadsEveryInvocationOfTheJob(t *testing.T) {
	h := newHarness(t)
	uploadRun(t, h, 701, artifacts, "executed").require(t, 0)
	flipRun(t, h, 702, "flip-pass", 1).require(t, 0)
	events := t.TempDir()
	copyDir(t, testdata(artifacts, "audit", "results"), filepath.Join(events, "x86-64-0000"))
	copyDir(t, testdata(uploads, "daily-fail", "results"), filepath.Join(events, "x86-64-flaky-0000"))
	if err := os.Mkdir(filepath.Join(events, "x86-64-race-900-0000"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := h.daily(events)
	r.require(t, 1, "4 test spawns in 3 invocations", "differences: 1, missing comparisons: 1")
	r.requireComparisons(t,
		"same //:pass_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "//:pass_test"),
		"same //:reports_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "//:reports_test"),
		"same @@ext+//:ext_test shard 1: daily pass, cached pass for "+digestOf(t, artifacts, "executed", "@@ext+//:ext_test"),
		"difference //:flaky_test shard 1: daily failure, cached pass for "+flipDigest(t),
		"missing comparison of the invocation x86-64-race-900-0000: it holds no bep.json",
	)
	// A command line without the events directory or the bucket is a usage error.
	for _, args := range [][]string{{"daily", "--bucket", testBucket, "--region", testRegion, "--request-record", filepath.Join(t.TempDir(), "s3-requests")}, {"daily", "--events", events}} {
		var out bytes.Buffer
		if status := execute(context.Background(), args, &out, &out); status != 2 {
			t.Errorf("bazel-cache %s exited %d, want 2:\n%s", strings.Join(args, " "), status, out.String())
		}
	}
}

// externalNoSandbox are the tags test_tags (bazel/sh/defs.bzl) gives a test tagged no-sandbox, in
// the sorted order Bazel writes a target's tags attribute into its TargetConfigured event.
var externalNoSandbox = []string{"external", "no-sandbox"}

// editEvent replaces old with with in the one event of the build events at path whose line begins
// with prefix, and fails unless there is one such event and it holds old once.
func editEvent(t *testing.T, path, prefix, old, with string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	edited := 0
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if n := strings.Count(line, old); n != 1 {
			t.Fatalf("%s: the event that begins %s holds %d of %s, want 1", path, prefix, n, old)
		}
		lines[i] = strings.Replace(line, old, with, 1)
		edited++
	}
	if edited != 1 {
		t.Fatalf("%s holds %d events that begin %s, want 1", path, edited, prefix)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dropEvent removes the one event of the build events at path whose line begins with prefix.
func dropEvent(t *testing.T, path, prefix string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, prefix) {
			kept = append(kept, line)
		}
	}
	if dropped := strings.Count(string(data), "\n") + 1 - len(kept); dropped != 1 {
		t.Fatalf("%s holds %d events that begin %s, want 1", path, dropped, prefix)
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tagTargets gives each label's TargetConfigured event in the build events at path the tags, in
// the field where Bazel writes the target's tags attribute (TargetConfigured.tag). No capture holds
// a test tagged external, so a case gives a captured invocation's target the tags and changes
// nothing else.
func tagTargets(t *testing.T, path string, tags []string, labels ...string) {
	t.Helper()
	field, err := json.Marshal(tags)
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range labels {
		editEvent(t, path, `{"id":{"targetConfigured":{"label":"`+label+`"}}`, `"configured":{`, `"configured":{"tag":`+string(field)+`,`)
	}
}

// taggedCopy copies the invocation directory src to dst, tags labels there as tagTargets does, and
// answers dst.
func taggedCopy(t *testing.T, src, dst string, tags []string, labels ...string) string {
	t.Helper()
	copyDir(t, src, dst)
	tagTargets(t, filepath.Join(dst, "bep.json"), tags, labels...)
	return dst
}

// linesFor answers the output's lines of one kind (same, external, missing comparison, …) for one
// target: each that begins with the kind, a space and the label, and then a space or a colon.
func (r result) linesFor(kind, label string) []string {
	var got []string
	for _, line := range strings.Split(r.out, "\n") {
		if rest, ok := strings.CutPrefix(line, kind+" "+label); ok && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, ":")) {
			got = append(got, line)
		}
	}
	return got
}

// labelsOf answers each group's label, in order.
func labelsOf(groups []*testGroup) []string {
	labels := []string{}
	for _, g := range groups {
		labels = append(labels, g.label)
	}
	return labels
}

// listRequests counts the bucket's list requests from its first'th request on: the comparison
// sends one for each input key it asks the index for.
func listRequests(h *harness, first int) int {
	n := 0
	for _, req := range h.fake.Requests()[first:] {
		if req.Key == "" && slices.Contains(req.Query, "list-type") {
			n++
		}
	}
	return n
}

// resultOf answers the identity of label's one TestResult in the invocation directory dir.
func resultOf(t *testing.T, dir, label string) bep.ResultID {
	t.Helper()
	a, err := bep.ReadInvocation(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []bep.ResultID
	for _, r := range a.Stream.TestResults {
		if r.ID.Label == label {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("%s holds the TestResults %+v of %s, want 1", dir, ids, label)
	}
	return ids[0]
}

// The native external tag requires a fresh test execution. The comparison lists that execution
// without an index lookup. An eligible sibling whose key is also absent still fails, as does the
// same target when it is not tagged external.
func TestDailyListsAnExternalTargetForItsAbsentEntry(t *testing.T) {
	h := newHarness(t)
	// uploads/build executed //:pass_test alone of the audit run's three tests.
	uploadRun(t, h, 711, uploads, "build").require(t, 0)
	audit := testdata(artifacts, "audit", "results")
	same := "same //:pass_test shard 1: daily pass, cached pass for " + digestOf(t, uploads, "build", "//:pass_test")
	extMissing := "missing comparison @@ext+//:ext_test: no executed row for key " + keyOf(t, artifacts, "audit", "@@ext+//:ext_test")

	first := len(h.fake.Requests())
	untagged := h.daily(audit)
	untagged.require(t, 1, "differences: 0, missing comparisons: 2")
	untagged.requireComparisons(t, same, extMissing,
		"missing comparison //:reports_test: no executed row for key "+keyOf(t, artifacts, "audit", "//:reports_test"))
	untaggedLists := listRequests(h, first)

	events := taggedCopy(t, audit, filepath.Join(t.TempDir(), "audit"), externalNoSandbox, "//:reports_test")
	first = len(h.fake.Requests())
	r := h.daily(events)
	r.require(t, 1, "3 test spawns in 1 invocations", "differences: 0, missing comparisons: 1")
	r.requireComparisons(t, same, extMissing)
	if got := r.linesFor("external", "//:reports_test"); len(got) != 1 {
		t.Errorf("the output lists //:reports_test in %d lines, want 1: %q", len(got), got)
	}
	if got := listRequests(h, first); got != untaggedLists-1 {
		t.Errorf("the comparison listed %d input keys, want %d: each but the external target's", got, untaggedLists-1)
	}
	inv := readDailyInvocation(events)
	if got := labelsOf(inv.external); !slices.Equal(got, []string{"//:reports_test"}) || inv.external[0].result() != statusPass {
		t.Errorf("the external test spawns are of %v, want //:reports_test's, with its daily pass", got)
	}
	if got := labelsOf(inv.tests); !slices.Equal(got, []string{"//:pass_test", "@@ext+//:ext_test"}) {
		t.Errorf("the compared test spawns are of %v, want //:pass_test's and @@ext+//:ext_test's", got)
	}
	if len(inv.served) != 0 || len(inv.untested) != 0 || inv.problem != "" {
		t.Errorf("the invocation has served results %+v, untested targets %v and problem %q, want none", inv.served, inv.untested, inv.problem)
	}

	// With each target whose key the index lacks tagged external, nothing is missing.
	both := taggedCopy(t, audit, filepath.Join(t.TempDir(), "audit"), externalNoSandbox, "//:reports_test", "@@ext+//:ext_test")
	all := h.daily(both)
	all.require(t, 0, "3 test spawns in 1 invocations: no difference")
	all.requireComparisons(t, same)
	for _, label := range []string{"//:reports_test", "@@ext+//:ext_test"} {
		if got := all.linesFor("external", label); len(got) != 1 {
			t.Errorf("the output lists %s in %d lines, want 1: %q", label, len(got), got)
		}
	}
}

// Only the tag external makes a target external: neither a tag test_tags adds it beside, nor a
// label, nor a spawn that may not use a cache (each audit-mode test spawn is one) does. A target
// the events tag no-sandbox and requires-network alone (no output of test_tags) and
// @@ext+//:ext_test, whose label names the module ext, are each compared, and each key of theirs
// that the index lacks is a missing comparison.
func TestDailyTakesNoOtherTagAsExternal(t *testing.T) {
	h := newHarness(t)
	uploadRun(t, h, 721, uploads, "build").require(t, 0)
	tags := []string{"no-sandbox", "requires-network"}
	events := taggedCopy(t, testdata(artifacts, "audit", "results"), filepath.Join(t.TempDir(), "audit"), tags, "//:reports_test", "@@ext+//:ext_test")
	a, err := bep.ReadInvocation(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range a.Stream.Configured {
		if c.Label != "//:pass_test" && !slices.Equal(c.Tags, tags) {
			t.Fatalf("the events tag %s %v, want %v", c.Label, c.Tags, tags)
		}
	}
	r := h.daily(events)
	r.require(t, 1, "differences: 0, missing comparisons: 2")
	r.requireComparisons(t,
		"same //:pass_test shard 1: daily pass, cached pass for "+digestOf(t, uploads, "build", "//:pass_test"),
		"missing comparison //:reports_test: no executed row for key "+keyOf(t, artifacts, "audit", "//:reports_test"),
		"missing comparison @@ext+//:ext_test: no executed row for key "+keyOf(t, artifacts, "audit", "@@ext+//:ext_test"),
	)
	inv := readDailyInvocation(events)
	if len(inv.external) != 0 || len(inv.tests) != 3 {
		t.Errorf("the invocation has external test spawns of %v and compared ones of %v, want all three compared", labelsOf(inv.external), labelsOf(inv.tests))
	}
	for _, label := range []string{"//:pass_test", "//:reports_test", "@@ext+//:ext_test"} {
		if got := r.linesFor("external", label); len(got) != 0 {
			t.Errorf("the output lists %s as external: %q", label, got)
		}
	}
}

// A result of an external target that a cache served is a missing comparison, though no test group
// holds it: analyze skips a cache hit, so each served invocation here, a real capture, has no
// executed test spawn. The events record a disk or remote cache's hit (artifacts/served,
// cachedRemotely) and Bazel's own action cache's (bazel/action-cache-hit, cachedLocally); where the
// TestResult records neither (bazel/remote-hit with the flag cleared), the compact log's cache hit
// alone says the result was served. The targets the events do not tag keep their own missing
// comparison, no daily result.
func TestDailyFailsAnExternalResultACacheServed(t *testing.T) {
	for _, c := range []struct {
		name, src string
		// how is the TestResult's record of the cache that served it; "" clears cachedRemotely, so
		// only the compact log says it.
		how string
	}{
		{"remote cache", testdata(artifacts, "served", "results"), "cachedRemotely"},
		{"action cache", testdata("bazel", "action-cache-hit"), "cachedLocally"},
		{"compact log", testdata("bazel", "remote-hit"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			dir := taggedCopy(t, c.src, filepath.Join(t.TempDir(), "served"), externalNoSandbox, "//:pass_test")
			id := resultOf(t, dir, "//:pass_test")
			if c.how == "" {
				editEvent(t, filepath.Join(dir, "bep.json"), `{"id":{"testResult":{"label":"//:pass_test"`, `"cachedRemotely":true`, `"cachedRemotely":false`)
			}
			inv := readDailyInvocation(dir)
			if len(inv.tests)+len(inv.external) != 0 {
				t.Fatalf("the served invocation has executed test spawns of %v and %v", labelsOf(inv.tests), labelsOf(inv.external))
			}
			if len(inv.served) != 1 || inv.served[0].id != id || (c.how != "" && inv.served[0].how != c.how) {
				t.Errorf("the served results are %+v, want //:pass_test's %+v (%s)", inv.served, id, c.how)
			}
			wantUntested := []bep.ResultID{resultOf(t, dir, "//:reports_test"), resultOf(t, dir, "@@ext+//:ext_test")}
			if !slices.Equal(inv.untested, wantUntested) {
				t.Errorf("the untested identities are %+v, want %+v", inv.untested, wantUntested)
			}
			r := h.daily(dir)
			r.require(t, 1, "0 test spawns in 1 invocations", "differences: 0, missing comparisons: 3",
				"missing comparison //:reports_test: no daily result", "missing comparison @@ext+//:ext_test: no daily result")
			got := r.linesFor("missing comparison", "//:pass_test")
			if len(got) != 1 || got[0] == "missing comparison //:pass_test: no daily result" {
				t.Errorf("the output's missing comparisons of //:pass_test are %q, want one for its served result", got)
			}
			if got := r.linesFor("external", "//:pass_test"); len(got) != 0 {
				t.Errorf("the output lists the served //:pass_test as run: %q", got)
			}
			if reqs := h.fake.Requests(); len(reqs) != 0 {
				t.Errorf("the bucket got %d requests for results no test spawn ran", len(reqs))
			}
		})
	}
}

// The tag in one invocation's events makes its own target external and no other: the same target
// in another invocation of the job, whose events do not tag it, is compared, and its difference
// fails the run; and an invocation whose pair cannot be read is a missing comparison, though its
// events tag each of its targets external.
func TestDailyExternalTagHidesNoOtherInvocation(t *testing.T) {
	h := newHarness(t)
	uploadRun(t, h, 731, artifacts, "executed").require(t, 0)
	pass := digestOf(t, artifacts, "executed", "//:pass_test")
	putFailure(h, bucket.Shared, pass, 732)
	events := t.TempDir()
	audit := testdata(artifacts, "audit", "results")
	tagged := taggedCopy(t, audit, filepath.Join(events, "x86-64-0000"), externalNoSandbox, "//:pass_test")
	untagged := filepath.Join(events, "x86-64-race-900-0000")
	copyDir(t, audit, untagged)
	cut := filepath.Join(events, "x86-64-cut-0000")
	nativePair(t, cut, testdata("bazel", "cold", "bep.json"), testdata("bazel", "cut", "execution-log.binpb.zst"))
	tagTargets(t, filepath.Join(cut, "bep.json"), externalNoSandbox, "//:pass_test", "//:reports_test", "@@ext+//:ext_test")
	cutInv := readDailyInvocation(cut)
	if cutInv.problem == "" || len(cutInv.tests)+len(cutInv.external)+len(cutInv.served) != 0 {
		t.Fatalf("the cut invocation reads as %+v, want a problem and nothing else", cutInv)
	}
	r := h.daily(events)
	r.require(t, 1, "6 test spawns in 3 invocations", "differences: 1, missing comparisons: 1")
	reports := "same //:reports_test shard 1: daily pass, cached pass for " + digestOf(t, artifacts, "executed", "//:reports_test")
	ext := "same @@ext+//:ext_test shard 1: daily pass, cached pass for " + digestOf(t, artifacts, "executed", "@@ext+//:ext_test")
	r.requireComparisons(t,
		// The tagged invocation's comparisons.
		reports, ext,
		// The untagged invocation's comparisons.
		"difference //:pass_test shard 1: daily pass, cached failure for "+pass, reports, ext,
		plain("missing comparison of the invocation x86-64-cut-0000: "+cutInv.problem),
	)
	if got := r.linesFor("external", "//:pass_test"); len(got) != 1 {
		t.Errorf("the output lists //:pass_test in %d lines, want the tagged invocation's 1: %q", len(got), got)
	}
	if inv := readDailyInvocation(tagged); !slices.Equal(labelsOf(inv.external), []string{"//:pass_test"}) || len(inv.tests) != 2 {
		t.Errorf("the tagged invocation's external test spawns are of %v and its compared ones of %v", labelsOf(inv.external), labelsOf(inv.tests))
	}
	if inv := readDailyInvocation(untagged); len(inv.external) != 0 || len(inv.tests) != 3 {
		t.Errorf("the untagged invocation's external test spawns are of %v and its compared ones of %v", labelsOf(inv.external), labelsOf(inv.tests))
	}
}

// A test spawn of an external target needs a daily result, as any test spawn does: a shard whose
// try matches no TestResult (a real pair of a sharded test with that shard's event left out) is a
// missing comparison, though no cache entry is wanted for it, and the other shard's result does
// not hide it. A failed external execution is still listed with its daily failure. This command
// compares cache behavior; it does not replace the Bazel job's own failure status.
func TestDailyNeedsADailyResultOfAnExternalTarget(t *testing.T) {
	t.Run("no result", func(t *testing.T) {
		h := newHarness(t)
		dir := filepath.Join(t.TempDir(), "sharded")
		nativePair(t, dir, testdata("bazel", "sharded", "bep.json"), testdata("bazel", "sharded", "execution-log.binpb.zst"))
		path := filepath.Join(dir, "bep.json")
		dropEvent(t, path, `{"id":{"testResult":{"label":"//:sharded_test","run":1,"shard":1,`)
		tagTargets(t, path, externalNoSandbox, "//:sharded_test")
		inv := readDailyInvocation(dir)
		if inv.problem == "" || len(inv.external)+len(inv.tests) != 0 {
			t.Fatalf("the missing announced shard was usable: %+v", inv)
		}
		r := h.daily(dir)
		r.require(t, 1, "differences: 0, missing comparisons: 1")
		if got := r.linesFor("missing comparison of the invocation", filepath.Base(dir)); len(got) != 1 {
			t.Errorf("incomplete invocation lines: %q", got)
		}
		if reqs := h.fake.Requests(); len(reqs) != 0 {
			t.Errorf("the bucket got %d requests for an external target", len(reqs))
		}
	})
	t.Run("failure", func(t *testing.T) {
		h := newHarness(t)
		dir := taggedCopy(t, testdata(uploads, "daily-fail", "results"), filepath.Join(t.TempDir(), "failed"), externalNoSandbox, "//:flaky_test")
		a, err := bep.ReadInvocation(dir)
		if err != nil {
			t.Fatal(err)
		}
		if a.Stream.Finished == nil || a.Stream.Finished.ExitCode == 0 {
			t.Fatal("the failed capture must retain Bazel's own failing job status")
		}
		inv := readDailyInvocation(dir)
		if got := labelsOf(inv.external); !slices.Equal(got, []string{"//:flaky_test"}) || inv.external[0].result() != statusFailure {
			t.Fatalf("the external test spawns are of %v, want //:flaky_test's daily failure", got)
		}
		r := h.daily(dir)
		r.require(t, 0, "1 test spawns in 1 invocations: no difference")
		r.requireComparisons(t)
		if got := r.linesFor("external", "//:flaky_test"); len(got) != 1 || !strings.Contains(got[0], statusFailure) {
			t.Errorf("the output lists //:flaky_test as %q, want its daily %s", got, statusFailure)
		}
		if reqs := h.fake.Requests(); len(reqs) != 0 {
			t.Errorf("the bucket got %d requests for an external target", len(reqs))
		}
	})
}

// dropDailyTry removes one whole captured spawn entry, not its TestResult or its BEP announcement.
// The remaining compact entries, references and invocation id are unchanged.
func dropDailyTry(t *testing.T, dir, label string, run, shard, attempt int32) bep.ResultID {
	t.Helper()
	a, err := bep.ReadInvocation(dir)
	if err != nil {
		t.Fatal(err)
	}
	entry := -1
	attempts := map[string]int32{}
	for _, s := range a.Log.TestSpawns(label) {
		where := testDir(s)
		attempts[where]++
		r, sh := coordinates(where)
		if r == run && sh == shard && attempts[where] == attempt {
			entry = s.Entry
		}
	}
	var want []bep.ResultID
	for _, r := range a.Stream.TestResults {
		if r.ID.Label == label && r.ID.Run == run && r.ID.Shard == shard && r.ID.Attempt == attempt {
			want = append(want, r.ID)
		}
	}
	if entry < 0 || len(want) != 1 {
		t.Fatalf("cannot remove %s run %d shard %d attempt %d: entry %d, results %+v", label, run, shard, attempt, entry, want)
	}
	path := filepath.Join(dir, "execution-log.binpb.zst")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := dec.DecodeAll(data, nil)
	dec.Close()
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for ordinal := 0; len(raw) > 0; ordinal++ {
		msg, n := protowire.ConsumeBytes(raw)
		if n < 0 {
			t.Fatal(protowire.ParseError(n))
		}
		raw = raw[n:]
		if ordinal != entry {
			out = protowire.AppendBytes(out, msg)
		}
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := os.WriteFile(path, enc.EncodeAll(out, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	return want[0]
}

// requireDailyMissingTry checks native identity and command status without fixing diagnostic prose.
func requireDailyMissingTry(t *testing.T, h *harness, dir string, id bep.ResultID, external bool) {
	t.Helper()
	inv := readDailyInvocation(dir)
	if inv.problem != "" || len(inv.incomplete) != 0 || !slices.Equal(inv.untested, []bep.ResultID{id}) {
		t.Fatalf("daily evidence: problem %q, incomplete %+v, missing %+v; want only %+v", inv.problem, inv.incomplete, inv.untested, id)
	}
	first := len(h.fake.Requests())
	r := h.daily(dir)
	r.require(t, 1, "differences: 0, missing comparisons: 1")
	if got := r.linesFor("missing comparison", id.Label); len(got) != 1 {
		t.Errorf("missing result lines: %q; want one for %+v", got, id)
	}
	if external {
		if got := r.linesFor("external", id.Label); len(got) != 1 {
			t.Errorf("external execution lines: %q; want the executed sibling", got)
		}
		if got := len(h.fake.Requests()) - first; got != 0 {
			t.Errorf("external comparison sent %d bucket requests", got)
		}
	} else if got := r.linesFor("same", id.Label); len(got) != 1 {
		t.Errorf("eligible comparison lines: %q; want the executed sibling", got)
	}
}

// One shard's execution must not cover another shard that has a native result but no test spawn.
// Both shapes use the real two-shard capture with exactly the second shard's spawn removed.
func TestDailyRequiresEveryExecutedShard(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			uploadRun(t, h, 751, artifacts, "sharded").require(t, 0)
			dir := filepath.Join(t.TempDir(), "sharded")
			copyDir(t, testdata(artifacts, "sharded", "results"), dir)
			if external {
				tagTargets(t, filepath.Join(dir, "bep.json"), externalNoSandbox, "//:sharded_test")
			}
			id := dropDailyTry(t, dir, "//:sharded_test", 1, 2, 1)
			requireDailyMissingTry(t, h, dir, id, external)
		})
	}
}

// A failed first attempt still cannot cover an absent second executed attempt. Comparing the
// remaining failed group with its cached failure must not turn the incomplete retry into success.
func TestDailyRequiresEveryExecutedAttempt(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			uploadRun(t, h, 752, artifacts, "retry").require(t, 0)
			dir := filepath.Join(t.TempDir(), "retry")
			copyDir(t, testdata(artifacts, "retry", "results"), dir)
			if external {
				tagTargets(t, filepath.Join(dir, "bep.json"), externalNoSandbox, "//:flaky_test")
			}
			id := dropDailyTry(t, dir, "//:flaky_test", 1, 1, 2)
			requireDailyMissingTry(t, h, dir, id, external)
		})
	}
}

// dailyNativeID is the build events' id of one target's kind of child: its label and
// configuration, and for a testResult its run, shard and attempt.
func dailyNativeID(kind string, id bep.ResultID) map[string]any {
	native := map[string]any{
		"label": id.Label, "configuration": map[string]string{"id": id.Configuration},
	}
	if kind == "testResult" {
		native["run"], native["shard"], native["attempt"] = id.Run, id.Shard, id.Attempt
	}
	return native
}

// announceDaily adds a native child id to one target's completion event in a temporary copy.
func announceDaily(t *testing.T, dir, label, kind string, id bep.ResultID) {
	t.Helper()
	data, err := json.Marshal(map[string]any{kind: dailyNativeID(kind, id)})
	if err != nil {
		t.Fatal(err)
	}
	editEvent(t, filepath.Join(dir, "bep.json"), `{"id":{"targetCompleted":{"label":"`+label+`"`, `"children":[`, `"children":[`+string(data)+`,`)
}

// postDaily adds one native event before BuildFinished in a temporary refusal-control pair.
func postDaily(t *testing.T, dir, kind string, id bep.ResultID, payload map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"id": map[string]any{kind: dailyNativeID(kind, id)}, kind: payload})
	if err != nil {
		t.Fatal(err)
	}
	prefix := `{"id":{"buildFinished"`
	editEvent(t, filepath.Join(dir, "bep.json"), prefix, prefix, string(data)+"\n"+prefix)
}

// An announced and posted second run with no executed spawn cannot disappear behind run 1.
// The extra native metadata is a refusal control derived from the single-run capture.
func TestDailyRequiresEveryAnnouncedRun(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			uploadRun(t, h, 753, uploads, "build").require(t, 0)
			dir := filepath.Join(t.TempDir(), "two-runs")
			nativePair(t, dir, testdata(uploads, "build", "results", "bep.json"), testdata(uploads, "build", "results", "execution-log.binpb.zst"))
			id := resultOf(t, dir, "//:pass_test")
			id.Run = 2
			announceDaily(t, dir, id.Label, "testResult", id)
			postDaily(t, dir, "testResult", id, map[string]any{"status": "PASSED"})
			path := filepath.Join(dir, "bep.json")
			prefix := `{"id":{"testSummary":{"label":"//:pass_test"`
			editEvent(t, path, prefix, `"runCount":1`, `"runCount":2`)
			editEvent(t, path, prefix, `"totalRunCount":1`, `"totalRunCount":2`)
			editEvent(t, path, prefix, `"attemptCount":1`, `"attemptCount":2`)
			if external {
				tagTargets(t, path, externalNoSandbox, id.Label)
			}
			requireDailyMissingTry(t, h, dir, id, external)
		})
	}
}

// A summary announcement for another configuration requires evidence for that configuration even
// if the same label already has a complete, executed result in the first configuration.
func TestDailyRequiresEveryAnnouncedConfiguration(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			uploadRun(t, h, 754, uploads, "build").require(t, 0)
			dir := filepath.Join(t.TempDir(), "two-configurations")
			copyDir(t, testdata(uploads, "build", "results"), dir)
			id := resultOf(t, dir, "//:pass_test")
			id.Configuration = strings.Repeat("f", 64)
			announceDaily(t, dir, id.Label, "testSummary", id)
			postDaily(t, dir, "testSummary", id, map[string]any{
				"overallStatus": "PASSED", "totalRunCount": 1, "runCount": 1, "attemptCount": 1,
			})
			if external {
				tagTargets(t, filepath.Join(dir, "bep.json"), externalNoSandbox, id.Label)
			}
			inv := readDailyInvocation(dir)
			want := dailyTarget{id.Label, id.Configuration}
			if inv.problem != "" || len(inv.incomplete) != 1 || inv.incomplete[0].target != want {
				t.Fatalf("daily evidence: problem %q, incomplete %+v; want only %+v", inv.problem, inv.incomplete, want)
			}
			r := h.daily(dir)
			r.require(t, 1, "differences: 0, missing comparisons: 1")
			if got := r.linesFor("missing comparison", id.Label); len(got) != 1 {
				t.Errorf("incomplete configuration lines: %q", got)
			}
		})
	}
}

// A missing summary, omitted counts, or a summary that requires an otherwise unannounced sibling
// cannot establish successful zero work. The executed first shard alone is insufficient.
func TestDailyRefusesIncompleteTestCounts(t *testing.T) {
	for _, c := range []string{"missing summary", "missing run count", "missing attempt count", "unannounced shard"} {
		t.Run(c, func(t *testing.T) {
			h := newHarness(t)
			uploadRun(t, h, 755, uploads, "build").require(t, 0)
			dir := taggedCopy(t, testdata(uploads, "build", "results"), filepath.Join(t.TempDir(), "incomplete"), externalNoSandbox, "//:pass_test")
			path := filepath.Join(dir, "bep.json")
			prefix := `{"id":{"testSummary":{"label":"//:pass_test"`
			switch c {
			case "missing summary":
				dropEvent(t, path, prefix)
			case "missing run count":
				editEvent(t, path, prefix, `"runCount":1,`, "")
			case "missing attempt count":
				editEvent(t, path, prefix, `,"attemptCount":1`, "")
			case "unannounced shard":
				editEvent(t, path, prefix, `"runCount":1`, `"runCount":1,"shardCount":2`)
			}
			inv := readDailyInvocation(dir)
			if c == "missing summary" {
				if inv.problem == "" || len(inv.external) != 0 {
					t.Fatalf("missing announced summary was usable: %+v", inv)
				}
			} else if inv.problem != "" || len(inv.incomplete) != 1 || len(inv.external) != 1 || len(inv.untested) != 0 {
				t.Fatalf("daily evidence: problem %q, incomplete %+v, external %v, missing %+v", inv.problem, inv.incomplete, labelsOf(inv.external), inv.untested)
			}
			r := h.daily(dir)
			r.require(t, 1, "differences: 0, missing comparisons: 1")
		})
	}
}

// Two configurations with identical coordinates cannot share the one executed try in this pair.
// The second configuration's native metadata is a refusal control, not a captured execution.
func TestDailyRefusesAmbiguousExecutedConfiguration(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			dir := filepath.Join(t.TempDir(), "ambiguous")
			nativePair(t, dir, testdata(uploads, "build", "results", "bep.json"), testdata(uploads, "build", "results", "execution-log.binpb.zst"))
			first := resultOf(t, dir, "//:pass_test")
			second := first
			second.Configuration = strings.Repeat("f", 64)
			announceDaily(t, dir, first.Label, "testResult", second)
			announceDaily(t, dir, first.Label, "testSummary", second)
			postDaily(t, dir, "testResult", second, map[string]any{"status": "PASSED"})
			postDaily(t, dir, "testSummary", second, map[string]any{
				"overallStatus": "PASSED", "totalRunCount": 1, "runCount": 1, "attemptCount": 1,
			})
			if external {
				tagTargets(t, filepath.Join(dir, "bep.json"), externalNoSandbox, first.Label)
			}
			inv := readDailyInvocation(dir)
			want := []bep.ResultID{first, second}
			slices.SortFunc(want, compareDailyID)
			if inv.problem != "" || len(inv.incomplete) != 0 || !slices.Equal(inv.untested, want) {
				t.Fatalf("ambiguous execution accounted for a configuration: problem %q, incomplete %+v, missing %+v; want %+v",
					inv.problem, inv.incomplete, inv.untested, want)
			}
			r := h.daily(dir)
			r.require(t, 1)
			if got := r.linesFor("same", first.Label); len(got) != 0 {
				t.Errorf("ambiguous execution was compared as complete: %q", got)
			}
			if got := r.linesFor("external", first.Label); len(got) != 0 {
				t.Errorf("ambiguous execution was listed as complete: %q", got)
			}
			if reqs := h.fake.Requests(); len(reqs) != 0 {
				t.Errorf("ambiguous execution sent %d bucket requests", len(reqs))
			}
		})
	}
}

// A failed spawn is not complete daily evidence by itself. Removing its result, summary and their
// announcements must still fail even if the remaining failure matches the cached failure.
func TestDailyRefusesAnUnjudgedFailure(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "eligible"
		if external {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			flipRun(t, h, 756, "flip-fail", 1).require(t, 0)
			dir := filepath.Join(t.TempDir(), "unjudged")
			nativePair(t, dir, testdata(uploads, "daily-fail", "results", "bep.json"), testdata(uploads, "daily-fail", "results", "execution-log.binpb.zst"))
			path := filepath.Join(dir, "bep.json")
			dropEvent(t, path, `{"id":{"testResult":{"label":"//:flaky_test"`)
			dropEvent(t, path, `{"id":{"testSummary":{"label":"//:flaky_test"`)
			editEvent(t, path, `{"id":{"targetConfigured":{"label":"//:flaky_test"`, `,"testSize":"MEDIUM"`, "")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			prefix := `{"id":{"targetCompleted":{"label":"//:flaky_test"`
			for _, line := range strings.Split(string(data), "\n") {
				if !strings.HasPrefix(line, prefix) {
					continue
				}
				var event map[string]json.RawMessage
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				delete(event, "children")
				updated, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				editEvent(t, path, prefix, line, string(updated))
			}
			if external {
				tagTargets(t, path, externalNoSandbox, "//:flaky_test")
			}
			inv := readDailyInvocation(dir)
			groups := append(slices.Clone(inv.tests), inv.external...)
			if inv.problem != "" || len(groups) != 1 || !groups[0].unjudged || groups[0].result() != statusFailure || len(inv.incomplete) != 1 {
				t.Fatalf("unjudged failure evidence: problem %q, groups %+v, incomplete %+v", inv.problem, groups, inv.incomplete)
			}
			r := h.daily(dir)
			r.require(t, 1, "differences: 0, missing comparisons: 1")
		})
	}
}
