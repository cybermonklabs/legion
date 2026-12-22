package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Bazel 8.9.0 gives these different configuration checksums to otherwise identical test
// invocations when the second adds --nocache_test_results, --noremote_accept_cached and
// --noremote_upload_local_results. Cache policy is not a cross-invocation test identity.
const (
	dailyCachedConfig = "c5c171101b26aaaa46afb6c1101587724450fc2447cb97ced43593e790c16a43"
	dailyFreshConfig  = "000e0b2d561947cecb4882e825d751e50dbb738fb23353339c1a4e4cb9d80abf"
)

// Captured BEPs, not uploader manifests or execution logs, are the comparator's inputs.
// Synthetic protocol edges below use the same event mutation helpers as native verdict tests.
func dailyPass(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(testdata(uploads, "build", "results", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Change only the invocation UUID so matching fixtures represent two independent runs.
func dailyOtherInvocation(t *testing.T, data []byte) []byte {
	t.Helper()
	return alterNative(t, data, func(e map[string]any) bool {
		if nativeID(e, "started") != nil {
			e["started"].(map[string]any)["uuid"] = "00000000-0000-4000-8000-000000000001"
		}
		return true
	})
}

// Keep native parent/child identities consistent while changing only the policy checksum.
func dailyFreshConfiguration(t *testing.T, data []byte) []byte {
	t.Helper()
	rewriteID := func(id map[string]any) {
		for _, kind := range []string{"targetCompleted", "testResult", "testSummary"} {
			native, _ := id[kind].(map[string]any)
			config, _ := native["configuration"].(map[string]any)
			if config != nil && config["id"] == dailyCachedConfig {
				config["id"] = dailyFreshConfig
			}
		}
		if config, _ := id["configuration"].(map[string]any); config != nil && config["id"] == dailyCachedConfig {
			config["id"] = dailyFreshConfig
		}
	}
	return alterNative(t, data, func(e map[string]any) bool {
		rewriteID(e["id"].(map[string]any))
		children, _ := e["children"].([]any)
		for _, child := range children {
			rewriteID(child.(map[string]any))
		}
		return true
	})
}

func runDaily(t *testing.T, cached, fresh []byte, labels ...string) (result, string) {
	t.Helper()
	dir := t.TempDir()
	cachedPath, freshPath := filepath.Join(dir, "cached.jsonl"), filepath.Join(dir, "fresh.jsonl")
	for path, data := range map[string][]byte{cachedPath: cached, freshPath: fresh} {
		if data != nil {
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	artifacts := filepath.Join(dir, "pairs")
	args := []string{"daily", "--cached-bep", cachedPath, "--fresh-bep", freshPath, "--suite", "daily-suite", "--artifacts", artifacts}
	for _, label := range labels {
		args = append(args, "--target", label)
	}
	var out bytes.Buffer
	status := execute(context.Background(), args, &out, &out)
	t.Logf("bazel-cache %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}, artifacts
}

func dailyPair(t *testing.T, artifacts, label string, match bool) (dailyEvidence, dailyEvidence) {
	t.Helper()
	cached, fresh, _ := dailyRecord(t, artifacts, label, match)
	return cached, fresh
}

// dailyRecord reads a target's kept pair and its comparison.json, and checks the envelope.
func dailyRecord(t *testing.T, artifacts, label string, match bool) (dailyEvidence, dailyEvidence, dailyComparison) {
	t.Helper()
	rel, err := dailyTargetPath(label)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(artifacts, "daily-suite", rel)
	var cached, fresh dailyEvidence
	var comparison dailyComparison
	for name, value := range map[string]any{"cached.json": &cached, "fresh.json": &fresh, "comparison.json": &comparison} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, value); err != nil {
			t.Fatal(err)
		}
	}
	if comparison.Match != match || comparison.Target != label || comparison.Suite != "daily-suite" || (len(comparison.Problems) == 0) != match {
		t.Fatalf("comparison = %+v, want match %t for %s", comparison, match, label)
	}
	if match != (comparison.Result == dailySame) {
		t.Fatalf("comparison result %q disagrees with match %t", comparison.Result, match)
	}
	if comparison.CachedConfiguration != cached.Configuration || comparison.FreshConfiguration != fresh.Configuration {
		t.Fatalf("comparison lost native configuration identities: %+v", comparison)
	}
	for _, e := range []*dailyEvidence{&cached, &fresh} {
		if e.Target != label || e.Suite != "daily-suite" || e.Source == "" || e.BEP == nil {
			t.Fatalf("incomplete artifact envelope: %+v", e)
		}
	}
	return cached, fresh, comparison
}

// The comparison names its result and where the first side's results came from as fields, so a
// reader never parses the problems' wording.
func TestDailyResultAndCachedOrigin(t *testing.T) {
	t.Parallel()
	pass := dailyPass(t)
	served := func(e map[string]any) {
		if nativeID(e, "testResult") != nil {
			e["testResult"].(map[string]any)["executionInfo"].(map[string]any)["cachedRemotely"] = true
		}
	}
	remote := alterNative(t, pass, func(e map[string]any) bool {
		served(e)
		return true
	})
	local := alterNative(t, pass, func(e map[string]any) bool {
		if nativeID(e, "testResult") != nil {
			e["testResult"].(map[string]any)["cachedLocally"] = true
		}
		return true
	})
	sharded := nativeFixture(t, "sharded")
	first := true
	mixed := alterNative(t, sharded, func(e map[string]any) bool {
		if nativeID(e, "testResult") != nil && first {
			served(e)
			first = false
		}
		return true
	})
	for _, test := range []struct {
		name, label           string
		cached, fresh         []byte
		status                int
		result, origin        string
		cachedStat, freshStat string
	}{
		{"served remotely, the same", "//:pass_test", remote, dailyOtherInvocation(t, pass), 0, dailySame, dailyFromCache, "PASSED", "PASSED"},
		{"served locally, the same", "//:pass_test", local, dailyOtherInvocation(t, pass), 0, dailySame, dailyFromCache, "PASSED", "PASSED"},
		{"both executed, the same", "//:pass_test", pass, dailyOtherInvocation(t, pass), 0, dailySame, dailyExecuted, "PASSED", "PASSED"},
		{"some shards served", "//:sharded_test", mixed, dailyOtherInvocation(t, sharded), 0, dailySame, dailyMixed, "PASSED", "PASSED"},
		{"served, then differs", "//:pass_test", remote, dailyStatus(t, dailyOtherInvocation(t, pass), "FAILED"), 1, dailyDiffers, dailyFromCache, "PASSED", "FAILED"},
		{"equal failures, executed", "//:fail_test", nativeFixture(t, "failure"), dailyOtherInvocation(t, nativeFixture(t, "failure")), 0, dailySame, dailyExecuted, "FAILED", "FAILED"},
		{"fresh reused: evidence, not a difference", "//:pass_test", pass, dailyOtherInvocation(t, remote), 1, dailyUnknown, dailyExecuted, "PASSED", "PASSED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, artifacts := runDaily(t, test.cached, test.fresh, test.label)
			r.require(t, test.status)
			_, _, c := dailyRecord(t, artifacts, test.label, test.result == dailySame)
			if c.Result != test.result || c.CachedOrigin != test.origin || c.CachedStatus != test.cachedStat || c.FreshStatus != test.freshStat {
				t.Fatalf("comparison = %+v, want result %q, origin %q, statuses %q/%q", c, test.result, test.origin, test.cachedStat, test.freshStat)
			}
		})
	}
	// A target neither side holds: no result, no origin, and unknown rather than a difference.
	r, artifacts := runDaily(t, pass, dailyOtherInvocation(t, pass), "//:pass_test", "//:missing_test")
	r.require(t, 1)
	_, _, c := dailyRecord(t, artifacts, "//:missing_test", false)
	if c.Result != dailyUnknown || c.CachedOrigin != "" {
		t.Fatalf("missing target comparison = %+v, want unknown with no origin", c)
	}
}

func TestDailyAgreement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, label string
		data        []byte
		results     int
	}{
		{"passed", "//:pass_test", dailyPass(t), 1},
		{"failed", "//:fail_test", nativeFixture(t, "failure"), 1},
		{"timeout", "//:timeout_test", nativeFixture(t, "timeout"), 1},
		{"sharded", "//:sharded_test", nativeFixture(t, "sharded"), 2},
		{"retry", "//:flaky_test", nativeFixture(t, "flaky"), 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, artifacts := runDaily(t, test.data, dailyOtherInvocation(t, test.data), test.label)
			r.require(t, 0, "same "+test.label)
			cached, fresh := dailyPair(t, artifacts, test.label, true)
			for _, e := range []dailyEvidence{cached, fresh} {
				if len(e.Problems) != 0 || len(e.BEP.TestResults) != test.results || len(e.BEP.TestSummaries) != 1 || e.BEP.Started == nil || e.BEP.Finished == nil || !e.BEP.LastMessage {
					t.Fatalf("lost complete native evidence: %+v", e)
				}
				if len(e.BEP.TestResults[0].Outputs) == 0 {
					t.Fatal("artifact lost test output references")
				}
			}
			if cached.BEP.Started.UUID == fresh.BEP.Started.UUID {
				t.Fatal("agreeing fixtures must represent different invocations")
			}
		})
	}
}

func TestDailyRejectsSameInvocationAndKeepsPair(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		separateCopy bool
	}{
		{name: "same path"},
		{name: "separate copies", separateCopy: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			cachedPath := filepath.Join(dir, "cached.jsonl")
			freshPath := cachedPath
			data := dailyPass(t)
			if err := os.WriteFile(cachedPath, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if test.separateCopy {
				freshPath = filepath.Join(dir, "fresh.jsonl")
				if err := os.WriteFile(freshPath, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			artifacts := filepath.Join(dir, "pairs")
			args := []string{"daily", "--cached-bep", cachedPath, "--fresh-bep", freshPath, "--suite", "daily-suite", "--target", "//:pass_test", "--artifacts", artifacts}
			var out bytes.Buffer
			status := execute(context.Background(), args, &out, &out)
			r := result{status: status, out: out.String()}
			r.require(t, 1, "difference //:pass_test", "same BuildStarted UUID", "two different invocations are required")
			if strings.Contains(r.out, "same //:pass_test") {
				t.Fatal("same-invocation replay was reported as agreement")
			}
			cached, fresh := dailyPair(t, artifacts, "//:pass_test", false)
			if cached.Source != cachedPath || fresh.Source != freshPath || cached.BEP.Started == nil || fresh.BEP.Started == nil || cached.BEP.Started.UUID == "" || cached.BEP.Started.UUID != fresh.BEP.Started.UUID {
				t.Fatal("replayed invocation identities or source paths were not kept")
			}
			for _, e := range []dailyEvidence{cached, fresh} {
				if len(e.Problems) != 0 || len(e.BEP.TestResults) != 1 || len(e.BEP.TestSummaries) != 1 || e.BEP.Finished == nil || !e.BEP.LastMessage {
					t.Fatalf("replay discarded complete native evidence: %+v", e)
				}
			}
			comparison, err := os.ReadFile(filepath.Join(artifacts, "daily-suite", "pass_test", "comparison.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(comparison, []byte("same BuildStarted UUID")) || !bytes.Contains(comparison, []byte(cached.BEP.Started.UUID)) {
				t.Fatalf("comparison lost the replay failure: %s", comparison)
			}
		})
	}
}

func TestDailyCachePolicyConfigurations(t *testing.T) {
	t.Parallel()
	cachedData := dailyPass(t)
	freshData := dailyFreshConfiguration(t, dailyOtherInvocation(t, cachedData))
	r, artifacts := runDaily(t, cachedData, freshData, "//:pass_test")
	r.require(t, 0, "same //:pass_test")
	cached, fresh := dailyPair(t, artifacts, "//:pass_test", true)
	for _, side := range []struct {
		e      dailyEvidence
		config string
	}{{cached, dailyCachedConfig}, {fresh, dailyFreshConfig}} {
		if side.e.Configuration != side.config || side.e.BEP.TestResults[0].ID.Configuration != side.config || side.e.BEP.TestSummaries[0].Configuration != side.config {
			t.Fatalf("raw configuration was normalized in the kept evidence: %+v", side.e)
		}
		for _, id := range side.e.BEP.AnnouncedTests {
			if id.Configuration != side.config {
				t.Fatalf("announcement configuration = %q, want %q", id.Configuration, side.config)
			}
		}
	}
	// A policy-dependent checksum must neither cause a difference nor hide one.
	r, artifacts = runDaily(t, cachedData, dailyStatus(t, freshData, "FAILED"), "//:pass_test")
	r.require(t, 1, "//:pass_test", dailyCachedConfig, dailyFreshConfig, `cached "PASSED", fresh "FAILED"`)
	dailyPair(t, artifacts, "//:pass_test", false)

	reused := alterNative(t, freshData, func(e map[string]any) bool {
		if nativeID(e, "testResult") != nil {
			e["testResult"].(map[string]any)["executionInfo"].(map[string]any)["cachedRemotely"] = true
		}
		return true
	})
	r, artifacts = runDaily(t, cachedData, reused, "//:pass_test")
	r.require(t, 1, "//:pass_test", dailyFreshConfig, "cachedRemotely=true")
	dailyPair(t, artifacts, "//:pass_test", false)
}

func TestDailyRejectsAmbiguousConfigurations(t *testing.T) {
	t.Parallel()
	cachedData := dailyPass(t)
	secondConfig := dailyFreshConfiguration(t, cachedData)
	var extra bytes.Buffer
	for line := range bytes.Lines(secondConfig) {
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"targetCompleted", "testResult", "testSummary"} {
			if id := nativeID(e, kind); id != nil && id["label"] == "//:pass_test" {
				extra.Write(line)
			}
		}
	}
	// Keep a single invocation boundary and two otherwise complete configurations.
	// Both sides with the same ambiguity must fail, not arbitrarily pair one of them.
	var mixed bytes.Buffer
	for line := range bytes.Lines(cachedData) {
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if nativeID(e, "buildFinished") != nil {
			mixed.Write(extra.Bytes())
		}
		mixed.Write(line)
	}
	for _, test := range []struct {
		name          string
		cached, fresh []byte
	}{
		{"cached", mixed.Bytes(), cachedData},
		{"fresh", cachedData, mixed.Bytes()},
		{"both", mixed.Bytes(), mixed.Bytes()},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, artifacts := runDaily(t, test.cached, dailyOtherInvocation(t, test.fresh), "//:pass_test")
			r.require(t, 1, "//:pass_test", "expected exactly one test configuration, got 2", dailyCachedConfig, dailyFreshConfig)
			cached, fresh := dailyPair(t, artifacts, "//:pass_test", false)
			for _, side := range []struct {
				e        dailyEvidence
				multiple bool
			}{{cached, test.name != "fresh"}, {fresh, test.name != "cached"}} {
				if side.multiple && (side.e.Configuration != "" || len(side.e.BEP.TestResults) != 2 || len(side.e.BEP.TestSummaries) != 2) {
					t.Fatalf("ambiguous evidence was discarded or arbitrarily selected: %+v", side.e)
				}
			}
		})
	}
}

func dailyStatus(t *testing.T, data []byte, status string) []byte {
	t.Helper()
	return alterNative(t, data, func(e map[string]any) bool {
		if nativeID(e, "testResult") != nil {
			p := e["testResult"].(map[string]any)
			p["status"] = status
			p["executionInfo"].(map[string]any)["exitCode"] = 1
		}
		if nativeID(e, "testSummary") != nil {
			e["testSummary"].(map[string]any)["overallStatus"] = status
		}
		if nativeID(e, "buildFinished") != nil {
			p := e["finished"].(map[string]any)
			p["overallSuccess"] = false
			p["exitCode"] = map[string]any{"code": 3, "name": "TESTS_FAILED"}
		}
		return true
	})
}

func TestDailyDifferenceNamesTargetAndKeepsPair(t *testing.T) {
	t.Parallel()
	pass := dailyPass(t)
	fail := dailyStatus(t, dailyOtherInvocation(t, pass), "FAILED")
	r, artifacts := runDaily(t, pass, fail, "//:pass_test")
	r.require(t, 1, "difference //:pass_test", `cached "PASSED", fresh "FAILED"`)
	cached, fresh := dailyPair(t, artifacts, "//:pass_test", false)
	if cached.BEP.TestResults[0].Status != "PASSED" || fresh.BEP.TestResults[0].Status != "FAILED" || fresh.BEP.TestSummaries[0].OverallStatus != "FAILED" {
		t.Fatal("a differing pair was not kept intact")
	}
	// The returned error itself names the target, not only the streamed comparison output.
	var stdout, stderr bytes.Buffer
	root := newRoot(&stdout, &stderr)
	root.SetArgs([]string{"daily", "--cached-bep", cached.Source, "--fresh-bep", fresh.Source, "--suite", "suite", "--target", "//:pass_test", "--artifacts", t.TempDir()})
	if err := root.ExecuteContext(context.Background()); err == nil || !strings.Contains(err.Error(), "//:pass_test") {
		t.Fatalf("error = %v, want the differing label", err)
	}
}

func TestDailyFreshReuseRejectedAndPairKept(t *testing.T) {
	t.Parallel()
	pass := dailyPass(t)
	for _, test := range []struct {
		name string
		edit func(map[string]any)
		text string
	}{
		{"local", func(e map[string]any) {
			if nativeID(e, "testResult") != nil {
				e["testResult"].(map[string]any)["cachedLocally"] = true
			}
		}, "cachedLocally=true"},
		{"remote", func(e map[string]any) {
			if nativeID(e, "testResult") != nil {
				e["testResult"].(map[string]any)["executionInfo"].(map[string]any)["cachedRemotely"] = true
			}
		}, "cachedRemotely=true"},
		{"summary alone", func(e map[string]any) {
			if nativeID(e, "testSummary") != nil {
				e["testSummary"].(map[string]any)["totalNumCached"] = 1
			}
		}, "TestSummary reports 1 cached results"},
	} {
		t.Run(test.name, func(t *testing.T) {
			reused := alterNative(t, pass, func(e map[string]any) bool {
				test.edit(e)
				return true
			})
			r, artifacts := runDaily(t, pass, dailyOtherInvocation(t, reused), "//:pass_test")
			r.require(t, 1, "//:pass_test", test.text)
			_, fresh := dailyPair(t, artifacts, "//:pass_test", false)
			if len(fresh.BEP.TestResults) != 1 || len(fresh.BEP.TestSummaries) != 1 || len(fresh.Problems) == 0 {
				t.Fatal("reuse discarded the evidence")
			}
			// Exactly the same evidence is allowed on the first side.
			r, artifacts = runDaily(t, reused, dailyOtherInvocation(t, pass), "//:pass_test")
			r.require(t, 0)
			dailyPair(t, artifacts, "//:pass_test", true)
		})
	}
}

func TestDailyComparesEveryShardAndAttempt(t *testing.T) {
	t.Parallel()
	sharded := nativeFixture(t, "sharded")
	shardFailure := func(shard float64) []byte {
		return alterNative(t, sharded, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["shard"] == shard {
				p := e["testResult"].(map[string]any)
				p["status"] = "FAILED"
				p["executionInfo"].(map[string]any)["exitCode"] = 1
			}
			if nativeID(e, "testSummary") != nil {
				e["testSummary"].(map[string]any)["overallStatus"] = "FAILED"
			}
			return true
		})
	}
	r, artifacts := runDaily(t, shardFailure(1), dailyOtherInvocation(t, shardFailure(2)), "//:sharded_test")
	r.require(t, 1, "//:sharded_test", "shard 1 attempt 1", "shard 2 attempt 1")
	dailyPair(t, artifacts, "//:sharded_test", false)

	flaky := nativeFixture(t, "flaky")
	changed := alterNative(t, dailyOtherInvocation(t, flaky), func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil && id["attempt"] == float64(1) {
			e["testResult"].(map[string]any)["status"] = "TIMEOUT"
		}
		return true
	})
	r, artifacts = runDaily(t, flaky, changed, "//:flaky_test")
	r.require(t, 1, "//:flaky_test", "attempt 1", `cached "FAILED", fresh "TIMEOUT"`)
	dailyPair(t, artifacts, "//:flaky_test", false)
}

func TestDailySummaryCountsRunsPerShard(t *testing.T) {
	t.Parallel()
	// In Bazel's summary attemptCount is the largest sum of attempts over runs in a
	// shard, not the highest attempt number in a single run. Each run here has attempt 1.
	data := nativeAttemptStream(t, nativeAttemptShape{
		runs: 2, shards: 2, totalRuns: 4, attemptCount: 2,
		cells: []nativeAttempts{
			{run: 1, shard: 1, attempts: 1}, {run: 1, shard: 2, attempts: 1},
			{run: 2, shard: 1, attempts: 1}, {run: 2, shard: 2, attempts: 1},
		},
	})
	r, artifacts := runDaily(t, data, dailyOtherInvocation(t, data), "//:sharded_test")
	r.require(t, 0)
	cached, _ := dailyPair(t, artifacts, "//:sharded_test", true)
	if len(cached.BEP.TestResults) != 4 {
		t.Fatalf("kept %d results, want 4", len(cached.BEP.TestResults))
	}
}

func TestDailyMissingTargetKeepsEveryPair(t *testing.T) {
	t.Parallel()
	pass := dailyPass(t)
	r, artifacts := runDaily(t, pass, dailyOtherInvocation(t, pass), "//:pass_test", "//:missing_test")
	r.require(t, 1, "same //:pass_test", "difference //:missing_test")
	dailyPair(t, artifacts, "//:pass_test", true)
	cached, fresh := dailyPair(t, artifacts, "//:missing_test", false)
	if len(cached.BEP.TestResults) != 0 || len(fresh.BEP.TestResults) != 0 {
		t.Fatal("missing target borrowed another target's evidence")
	}
}

func TestDailyRejectsIncompleteAndMalformedEvidence(t *testing.T) {
	t.Parallel()
	pass := dailyPass(t)
	otherInvocation := dailyOtherInvocation(t, pass)
	edit := func(f func(map[string]any) bool) []byte { return alterNative(t, pass, f) }
	type invalidEvidence struct {
		name string
		data []byte
		text string
	}
	rows := []invalidEvidence{
		{"missing file", nil, "BEP read:"},
		{"empty", []byte{}, "missing BuildStarted"},
		{"malformed", []byte("{not JSON}\n"), "BEP read:"},
		{"truncated JSON", nativeFailurePrefix(t, nativeFixture(t, "failure")), "BEP read:"},
		{"missing result", edit(func(e map[string]any) bool { return nativeID(e, "testResult") == nil }), "missing announced TestResult"},
		{"missing summary", edit(func(e map[string]any) bool { return nativeID(e, "testSummary") == nil }), "expected one TestSummary"},
		{"missing completion", edit(func(e map[string]any) bool { return nativeID(e, "targetCompleted") == nil }), "target build completion"},
		{"missing finish", edit(func(e map[string]any) bool { return nativeID(e, "buildFinished") == nil }), "missing BuildFinished"},
		{"missing final marker", edit(func(e map[string]any) bool { delete(e, "lastMessage"); return true }), "missing lastMessage"},
		{"wrong command", edit(func(e map[string]any) bool {
			if nativeID(e, "started") != nil {
				e["started"].(map[string]any)["command"] = "build"
			}
			return true
		}), "BuildStarted test invocation"},
		{"no result payload", edit(func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil {
				delete(e, "testResult")
			}
			return true
		}), "no testResult payload"},
		{"no result status", edit(func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil {
				delete(e["testResult"].(map[string]any), "status")
			}
			return true
		}), "NO_STATUS"},
		{"aborted result", edit(func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil {
				e["aborted"] = map[string]any{"reason": "USER_INTERRUPTED"}
			}
			return true
		}), "aborted"},
		{"invalid coordinates", edit(func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil {
				id["attempt"] = 0
			}
			return true
		}), "invalid native coordinates"},
		{"missing count", edit(func(e map[string]any) bool {
			if nativeID(e, "testSummary") != nil {
				delete(e["testSummary"].(map[string]any), "runCount")
			}
			return true
		}), "missing or invalid run/shard/attempt counts"},
		{"inconsistent summary", edit(func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil {
				e["testResult"].(map[string]any)["status"] = "FAILED"
			}
			return true
		}), "disagrees with TestResult statuses"},
		{"inconsistent non-pass summary", edit(func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil {
				e["testResult"].(map[string]any)["status"] = "TIMEOUT"
			}
			if nativeID(e, "testSummary") != nil {
				e["testSummary"].(map[string]any)["overallStatus"] = "FAILED"
			}
			return true
		}), "disagrees with TestResult statuses"},
		{"negative cached count", edit(func(e map[string]any) bool {
			if nativeID(e, "testSummary") != nil {
				e["testSummary"].(map[string]any)["totalNumCached"] = -1
			}
			return true
		}), "invalid totalNumCached"},
	}
	for _, kind := range []string{"testResult", "testSummary", "targetCompleted"} {
		var event []byte
		for line := range bytes.Lines(pass) {
			var e map[string]any
			if err := json.Unmarshal(line, &e); err != nil {
				t.Fatal(err)
			}
			if id := nativeID(e, kind); id != nil && id["label"] == "//:pass_test" {
				event = bytes.Clone(line)
				break
			}
		}
		if len(event) == 0 {
			t.Fatalf("fixture has no %s to duplicate", kind)
		}
		rows = append(rows, invalidEvidence{"duplicate " + kind, append(event, pass...), map[string]string{"testResult": "second TestResult", "testSummary": "expected one TestSummary", "targetCompleted": "occurs more than once"}[kind]})
	}
	for _, test := range rows {
		t.Run(test.name, func(t *testing.T) {
			for _, side := range []string{"cached", "fresh"} {
				t.Run(side, func(t *testing.T) {
					cached, fresh := test.data, otherInvocation
					if side == "fresh" {
						cached, fresh = otherInvocation, test.data
					}
					r, artifacts := runDaily(t, cached, fresh, "//:pass_test")
					r.require(t, 1, "//:pass_test", test.text)
					dailyPair(t, artifacts, "//:pass_test", false)
				})
			}
		})
	}
}

func TestDailyTestsOutsideTheListOnlyOnTheFirstSide(t *testing.T) {
	t.Parallel()
	// The captured cold invocation tests //:reports_test and @@ext+//:ext_test beside
	// //:pass_test, as a normal CI invocation also tests a job's own steps target.
	cold, pass := nativeFixture(t, "cold"), dailyPass(t)
	projected := func(e dailyEvidence) {
		t.Helper()
		for _, r := range e.BEP.TestResults {
			if r.ID.Label != "//:pass_test" {
				t.Fatalf("evidence of //:pass_test holds %s", r.ID.Label)
			}
		}
		if len(e.BEP.TestResults) != 1 || len(e.BEP.TestSummaries) != 1 || e.BEP.TestSummaries[0].Label != "//:pass_test" {
			t.Fatalf("evidence of //:pass_test is not its own: %+v", e.BEP)
		}
	}
	r, artifacts := runDaily(t, cold, pass, "//:pass_test")
	r.require(t, 0, "same //:pass_test")
	cached, _ := dailyPair(t, artifacts, "//:pass_test", true)
	projected(cached)

	r, artifacts = runDaily(t, pass, cold, "//:pass_test")
	r.require(t, 1, "difference //:pass_test", `unexpected test target "//:reports_test"`, `unexpected test target "@@ext+//:ext_test"`)
	_, fresh := dailyPair(t, artifacts, "//:pass_test", false)
	projected(fresh)

	// A configured test with no execution is outside the list too.
	configured := alterNative(t, pass, func(e map[string]any) bool {
		if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == "//:gen" {
			e["configured"].(map[string]any)["targetKind"] = "sh_test rule"
		}
		return true
	})
	r, artifacts = runDaily(t, configured, dailyOtherInvocation(t, pass), "//:pass_test")
	r.require(t, 0, "same //:pass_test")
	dailyPair(t, artifacts, "//:pass_test", true)
	r, artifacts = runDaily(t, pass, dailyOtherInvocation(t, configured), "//:pass_test")
	r.require(t, 1, "difference //:pass_test", `unexpected test target "//:gen"`)
	dailyPair(t, artifacts, "//:pass_test", false)

	// The first side's extra tests never stand in for a listed target it lacks.
	r, artifacts = runDaily(t, cold, pass, "//:pass_test", "//:missing_test")
	r.require(t, 1, "same //:pass_test", "difference //:missing_test")
	dailyPair(t, artifacts, "//:missing_test", false)
}

func TestDailyRejectsMissingShardsAndAttempts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		shape, label, coordinate string
	}{
		{"sharded", "//:sharded_test", "shard"},
		{"flaky", "//:flaky_test", "attempt"},
	} {
		t.Run(test.shape, func(t *testing.T) {
			complete := nativeFixture(t, test.shape)
			missing := alterNative(t, dailyOtherInvocation(t, complete), func(e map[string]any) bool {
				id := nativeID(e, "testResult")
				return id == nil || id[test.coordinate] != float64(2)
			})
			r, artifacts := runDaily(t, complete, missing, test.label)
			r.require(t, 1, test.label, "missing announced TestResult")
			dailyPair(t, artifacts, test.label, false)
		})
	}
}

func TestDailyArtifactLayout(t *testing.T) {
	t.Parallel()
	label := "//packages/example/api:api_test"
	data := alterNative(t, dailyPass(t), func(e map[string]any) bool {
		for _, kind := range []string{"targetConfigured", "targetCompleted", "testResult", "testSummary"} {
			if id := nativeID(e, kind); id != nil && id["label"] == "//:pass_test" {
				id["label"] = label
			}
			children, _ := e["children"].([]any)
			for _, child := range children {
				if id, _ := child.(map[string]any)[kind].(map[string]any); id != nil && id["label"] == "//:pass_test" {
					id["label"] = label
				}
			}
		}
		return true
	})
	r, artifacts := runDaily(t, data, dailyOtherInvocation(t, data), label)
	r.require(t, 0)
	dailyPair(t, artifacts, label, true)
	for _, name := range []string{"cached.json", "fresh.json", "comparison.json"} {
		if _, err := os.Stat(filepath.Join(artifacts, "daily-suite", "packages", "example", "api", "api_test", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDailyRejectsUnsafeAndMissingFlags(t *testing.T) {
	t.Parallel()
	base := []string{"daily", "--cached-bep", "unused-cached", "--fresh-bep", "unused-fresh", "--suite", "suite", "--target", "//pkg:test", "--artifacts", t.TempDir()}
	for _, flag := range []string{"--cached-bep", "--fresh-bep", "--suite", "--target", "--artifacts"} {
		t.Run("missing "+flag, func(t *testing.T) {
			args := make([]string, 0, len(base)-2)
			for i := 0; i < len(base); i++ {
				if base[i] == flag {
					i++
				} else {
					args = append(args, base[i])
				}
			}
			var out bytes.Buffer
			if status := execute(context.Background(), args, &out, &out); status != 2 {
				t.Fatalf("exit %d, want usage error: %s", status, out.String())
			}
		})
	}
	for _, test := range []struct{ flag, value string }{
		{"--suite", "../outside"}, {"--suite", ".."}, {"--suite", "."}, {"--suite", "/absolute"}, {"--suite", `suite\other`},
		{"--target", "//../pkg:test"}, {"--target", "//pkg/../other:test"}, {"--target", "//pkg//other:test"},
		{"--target", "//pkg:../test"}, {"--target", "//pkg:test/other"}, {"--target", `//pkg:test\other`},
		{"--target", "//pkg:.."}, {"--target", "//pkg:test:other"}, {"--target", "//pkg:"}, {"--target", "//pkg"},
		{"--target", "@repo//pkg:test"}, {"--target", "//..."}, {"--target", "//pkg:all" + "\n"},
	} {
		t.Run(test.flag+"="+test.value, func(t *testing.T) {
			args := append([]string(nil), base...)
			for i := range args {
				if args[i] == test.flag {
					args[i+1] = test.value
				}
			}
			var out bytes.Buffer
			if status := execute(context.Background(), args, &out, &out); status != 2 {
				t.Fatalf("exit %d, want usage error: %s", status, out.String())
			}
		})
	}
	for _, extra := range [][]string{{"--target", "//pkg:test"}, {"--events", "obsolete"}, {"--bucket", "obsolete"}, {"positional"}} {
		var out bytes.Buffer
		if status := execute(context.Background(), append(append([]string(nil), base...), extra...), &out, &out); status != 2 {
			t.Errorf("extra %v exited %d, want usage error: %s", extra, status, out.String())
		}
	}
	entries, err := os.ReadDir(base[len(base)-1])
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid arguments wrote artifacts: %v, %v", entries, err)
	}
}
