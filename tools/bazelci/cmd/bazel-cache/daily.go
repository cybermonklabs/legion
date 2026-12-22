package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// daily compares only native test evidence from two different BEP invocations. The first may
// read a cache and, as a normal CI invocation, may test targets outside the list; the second
// must execute every requested test and nothing else. Neither the uploader's input keys and
// index nor execution logs and downloaded test reports are inputs to this command.
type dailyOptions struct {
	cachedBEP string
	freshBEP  string
	suite     string
	targets   []string
	artifacts string
}

func newDaily(stdout io.Writer) *cobra.Command {
	var o dailyOptions
	cmd := &cobra.Command{
		Use:   "daily --cached-bep FILE --fresh-bep FILE --suite NAME --target LABEL [--target LABEL ...] --artifacts DIR",
		Short: "Compare two BEP files and keep each target's cached and fresh evidence",
		Long: "Compare the native test summaries and every run, shard and attempt of the authoritative, repeatable --target list in two JSON-lines BEP files. " +
			"The files must have different BuildStarted UUIDs; replaying one invocation fails. " +
			"The first invocation may read a cache and may also test targets outside the list; any test outside the list or any local or remote test-result reuse in the second invocation fails the comparison. " +
			"Matching non-pass statuses may agree. Missing, malformed or incomplete evidence fails. " +
			"--suite is an artifact namespace, not a target selector. Targets must be explicit main-workspace labels (//package:target). " +
			"Keep each pair and its comparison at DIR/NAME/<package>/<target>/{cached.json,fresh.json,comparison.json}, even on a difference, reuse or same-invocation replay. " +
			"The caller keeps the raw BEP files separately; no bucket, uploader index or execution log is read.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := o.validate(); err != nil {
				return usageError{err}
			}
			return o.compare(stdout)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.cachedBEP, "cached-bep", "", "the first invocation's JSON-lines BEP file, which may report cached results")
	f.StringVar(&o.freshBEP, "fresh-bep", "", "the second invocation's JSON-lines BEP file, which must report no reused test result")
	f.StringVar(&o.suite, "suite", "", "the suite's artifact namespace, a single path component")
	f.StringArrayVar(&o.targets, "target", nil, "an expected test label (repeat for every target in the suite)")
	f.StringVar(&o.artifacts, "artifacts", "", "the directory in which to keep each target's evidence pair and comparison")
	return cmd
}

func (o dailyOptions) validate() error {
	if o.cachedBEP == "" || o.freshBEP == "" || o.suite == "" || len(o.targets) == 0 || o.artifacts == "" {
		return errors.New("--cached-bep, --fresh-bep, --suite, at least one --target and --artifacts are required")
	}
	if !dailyPathComponent(o.suite) {
		return fmt.Errorf("--suite %q is not a safe artifact namespace", o.suite)
	}
	seen := make(map[string]bool, len(o.targets))
	for _, label := range o.targets {
		if _, err := dailyTargetPath(label); err != nil {
			return err
		}
		if seen[label] {
			return fmt.Errorf("duplicate --target %q", label)
		}
		seen[label] = true
	}
	return nil
}

// Package and target components are kept literal, never cleaned into a different label.
// Restricting them also keeps different labels from sharing an artifact directory.
func dailyPathComponent(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '+') {
			return false
		}
	}
	return true
}

func dailyTargetPath(label string) (string, error) {
	invalid := func() (string, error) {
		return "", fmt.Errorf("--target %q must be an explicit //package:target label with safe path components", label)
	}
	if !strings.HasPrefix(label, "//") {
		return invalid()
	}
	pkg, target, ok := strings.Cut(label[2:], ":")
	if !ok || !dailyPathComponent(target) {
		return invalid()
	}
	if pkg != "" {
		for part := range strings.SplitSeq(pkg, "/") {
			if !dailyPathComponent(part) {
				return invalid()
			}
		}
	}
	return filepath.Join(filepath.FromSlash(pkg), target), nil
}

// The target-local stream retains the native identities, payloads, output references,
// announcements and invocation boundaries used to establish completeness. It is evidence,
// not a replacement verdict; matching FAILED, TIMEOUT or FLAKY results can compare equal.
type dailyEvidence struct {
	Suite         string      `json:"suite"`
	Target        string      `json:"target"`
	Source        string      `json:"source"`
	Configuration string      `json:"configuration"`
	BEP           *bep.Stream `json:"bep"`
	Problems      []string    `json:"problems"`
}

type dailyComparison struct {
	Suite               string   `json:"suite"`
	Target              string   `json:"target"`
	CachedConfiguration string   `json:"cachedConfiguration"`
	FreshConfiguration  string   `json:"freshConfiguration"`
	Match               bool     `json:"match"`
	Result              string   `json:"result"`
	CachedOrigin        string   `json:"cachedOrigin"`
	CachedStatus        string   `json:"cachedStatus"`
	FreshStatus         string   `json:"freshStatus"`
	Problems            []string `json:"problems"`
}

const (
	dailySame      = "same"
	dailyDiffers   = "differs"
	dailyUnknown   = "unknown"
	dailyFromCache = "cache"
	dailyExecuted  = "executed"
	dailyMixed     = "mixed"
)

func (o dailyOptions) compare(out io.Writer) error {
	cached := readDailyBEP(o.cachedBEP, o.suite, o.targets, false)
	fresh := readDailyBEP(o.freshBEP, o.suite, o.targets, true)
	var failures []error
	for _, label := range o.targets {
		c := compareDailyTarget(cached[label], fresh[label])
		rel, _ := dailyTargetPath(label) // validate has already checked every expected label.
		dir := filepath.Join(o.artifacts, o.suite, rel)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			failures = append(failures, fmt.Errorf("%s artifacts: %w", label, err))
		} else {
			// Try all three writes even when one fails, and keep later targets too.
			for _, file := range []struct {
				name  string
				value any
			}{{"cached.json", cached[label]}, {"fresh.json", fresh[label]}, {"comparison.json", c}} {
				if err := writeDailyJSON(filepath.Join(dir, file.name), file.value); err != nil {
					failures = append(failures, fmt.Errorf("%s artifacts: %w", label, err))
				}
			}
		}
		if c.Match {
			fmt.Fprintf(out, "same %s\n", label)
		} else {
			for _, problem := range c.Problems {
				fmt.Fprintf(out, "difference %s: %s\n", label, plain(problem))
			}
			failures = append(failures, fmt.Errorf("%s: %s", label, strings.Join(c.Problems, "; ")))
		}
	}
	return errors.Join(failures...)
}

func writeDailyJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func readDailyBEP(path, suite string, labels []string, fresh bool) map[string]*dailyEvidence {
	var s *bep.Stream
	var readErr error
	f, err := os.Open(path)
	if err != nil {
		readErr = err
	} else {
		s, readErr = bep.ReadPrefix(f)
		readErr = errors.Join(readErr, f.Close())
	}
	if s == nil {
		s = &bep.Stream{}
	}
	var problems []string
	if readErr != nil {
		problems = append(problems, fmt.Sprintf("BEP read: %v", readErr))
	}
	if s.Started == nil || s.Started.UUID == "" || s.Started.Command != nativeTestCommand {
		problems = append(problems, "missing BuildStarted test invocation identity")
	}
	if s.Finished == nil || !s.Finished.HasExitCode {
		problems = append(problems, "missing BuildFinished payload or exit code")
	}
	if !s.LastMessage {
		problems = append(problems, "missing lastMessage invocation end")
	}
	evidence := make(map[string]*dailyEvidence, len(labels))
	for _, label := range labels {
		evidence[label] = &dailyEvidence{Suite: suite, Target: label, Source: path, Problems: []string{}, BEP: &bep.Stream{
			Events: s.Events, Started: s.Started, Finished: s.Finished, LastMessage: s.LastMessage,
		}}
	}
	unexpected := map[string]bool{}
	for _, c := range s.Configured {
		if e := evidence[c.Label]; e != nil {
			e.BEP.Configured = append(e.BEP.Configured, c)
		} else if c.Aspect == "" && isTestConfigured(&c) {
			unexpected[c.Label] = true
		}
	}
	for _, c := range s.Completed {
		if e := evidence[c.Label]; e != nil {
			e.BEP.Completed = append(e.BEP.Completed, c)
		}
	}
	for _, id := range s.AnnouncedTargets {
		if e := evidence[id.Label]; e != nil {
			e.BEP.AnnouncedTargets = append(e.BEP.AnnouncedTargets, id)
		}
	}
	for _, id := range s.AnnouncedTests {
		if e := evidence[id.Label]; e != nil {
			e.BEP.AnnouncedTests = append(e.BEP.AnnouncedTests, id)
		} else {
			unexpected[id.Label] = true
		}
	}
	for _, r := range s.TestResults {
		if e := evidence[r.ID.Label]; e != nil {
			e.BEP.TestResults = append(e.BEP.TestResults, r)
		} else {
			unexpected[r.ID.Label] = true
		}
	}
	for _, ts := range s.TestSummaries {
		if e := evidence[ts.Label]; e != nil {
			e.BEP.TestSummaries = append(e.BEP.TestSummaries, ts)
		} else {
			unexpected[ts.Label] = true
		}
	}
	// A normal CI invocation tests more than the suite, such as the job's own steps test, so
	// the first side keeps only the listed targets. The second side runs only the list.
	if fresh {
		for _, label := range slices.Sorted(maps.Keys(unexpected)) {
			problems = append(problems, fmt.Sprintf("unexpected test target %q outside the suite's --target list", label))
		}
	}
	// Reuse the native verdict reader's identity, payload, announcement and coverage checks,
	// but not its pass/fail policy: this command compares statuses rather than requiring a pass.
	report := nativeVerdicts(s, readErr, labels, nativeTestCommand)
	for _, target := range report.Targets {
		e := evidence[target.Label]
		e.Problems = append(e.Problems, problems...)
		if !target.Complete {
			e.Problems = append(e.Problems, target.Reasons...)
		}
		if len(e.BEP.TestResults) == 0 || len(e.BEP.TestSummaries) == 0 {
			e.Problems = append(e.Problems, "missing TestResult or TestSummary evidence")
		}
		if len(target.Configurations) == 1 {
			e.Configuration = target.Configurations[0].Configuration
		} else {
			configs := make([]string, 0, len(target.Configurations))
			for _, config := range target.Configurations {
				configs = append(configs, config.Configuration)
			}
			e.Problems = append(e.Problems, fmt.Sprintf("expected exactly one test configuration, got %d: %q", len(configs), configs))
		}
		for _, config := range target.Configurations {
			// Target completeness includes configuration completeness, but its reasons
			// are kept separately. Only incomplete configurations make these problems:
			// complete FAILED or FLAKY evidence can still agree across the pair.
			if !config.Complete {
				for _, reason := range config.Reasons {
					e.Problems = append(e.Problems, fmt.Sprintf("configuration %s: %s", config.Configuration, reason))
				}
			}
			hasResult, hasSummary := false, false
			for _, r := range e.BEP.TestResults {
				hasResult = hasResult || r.ID.Configuration == config.Configuration
			}
			for _, ts := range e.BEP.TestSummaries {
				hasSummary = hasSummary || ts.Configuration == config.Configuration
			}
			if !hasResult || !hasSummary {
				e.Problems = append(e.Problems, fmt.Sprintf("configuration %s has no complete test evidence", config.Configuration))
			}
		}
		for _, completed := range e.BEP.Completed {
			if completed.Aspect == "" && completed.HasPayload && !completed.Success {
				e.Problems = append(e.Problems, "target build failed; no complete test execution established")
			}
		}
		for _, r := range e.BEP.TestResults {
			if fresh && (r.CachedLocally || r.ExecutionInfo.CachedRemotely) {
				e.Problems = append(e.Problems, fmt.Sprintf("fresh result reused for configuration %s run %d shard %d attempt %d (cachedLocally=%t, cachedRemotely=%t)", r.ID.Configuration, r.ID.Run, r.ID.Shard, r.ID.Attempt, r.CachedLocally, r.ExecutionInfo.CachedRemotely))
			}
			if r.Status == "PASSED" && r.ExecutionInfo.ExitCode != 0 {
				e.Problems = append(e.Problems, "PASSED TestResult has a nonzero action exit code")
			}
		}
		for _, ts := range e.BEP.TestSummaries {
			if ts.TotalNumCached < 0 || ts.TotalNumCached > ts.TotalRunCount {
				e.Problems = append(e.Problems, "TestSummary has an invalid totalNumCached")
			}
			if fresh && ts.TotalNumCached > 0 {
				e.Problems = append(e.Problems, fmt.Sprintf("fresh TestSummary reports %d cached results", ts.TotalNumCached))
			}
			hasPass, hasNonPass, hasSummaryStatus := false, false, false
			for _, r := range e.BEP.TestResults {
				if r.ID.Configuration == ts.Configuration {
					hasPass = hasPass || r.Status == "PASSED"
					hasNonPass = hasNonPass || r.Status != "PASSED"
					hasSummaryStatus = hasSummaryStatus || r.Status == ts.OverallStatus
				}
			}
			consistent := hasSummaryStatus
			switch ts.OverallStatus {
			case "PASSED":
				consistent = hasPass && !hasNonPass
			case "FLAKY":
				consistent = hasSummaryStatus || hasPass && hasNonPass
			}
			if !consistent {
				e.Problems = append(e.Problems, fmt.Sprintf("TestSummary %s disagrees with TestResult statuses in configuration %s", ts.OverallStatus, ts.Configuration))
			}
		}
	}
	return evidence
}

func compareDailyTarget(cached, fresh *dailyEvidence) dailyComparison {
	c := dailyComparison{
		Suite: cached.Suite, Target: cached.Target, CachedConfiguration: cached.Configuration, FreshConfiguration: fresh.Configuration,
		Result: dailyUnknown, CachedOrigin: dailyOrigin(cached.BEP.TestResults), Problems: []string{},
	}
	for _, ts := range cached.BEP.TestSummaries {
		c.CachedStatus = ts.OverallStatus
	}
	for _, ts := range fresh.BEP.TestSummaries {
		c.FreshStatus = ts.OverallStatus
	}
	for _, side := range []struct {
		name string
		e    *dailyEvidence
	}{{"cached", cached}, {"fresh", fresh}} {
		for _, problem := range side.e.Problems {
			c.Problems = append(c.Problems, side.name+": "+problem)
		}
	}
	if a, b := cached.BEP.Started, fresh.BEP.Started; a != nil && b != nil && a.UUID != "" && a.UUID == b.UUID {
		c.Problems = append(c.Problems, fmt.Sprintf("same BuildStarted UUID %q in cached and fresh BEPs; two different invocations are required", a.UUID))
	}
	// Cache-policy flags such as --nocache_test_results change Bazel's configuration
	// checksum. Each side must have one unambiguous configuration, but those checksums
	// need not agree. Keep them in the evidence and diagnostics, never in the pairing key.
	if cached.Configuration == "" || fresh.Configuration == "" {
		return c
	}
	type testID struct{ run, shard, attempt int32 }
	results := map[testID][2]string{}
	for side, e := range []*dailyEvidence{cached, fresh} {
		for _, r := range e.BEP.TestResults {
			id := testID{run: r.ID.Run, shard: r.ID.Shard, attempt: r.ID.Attempt}
			pair := results[id]
			pair[side] = r.Status
			results[id] = pair
		}
	}
	differs := false
	if c.CachedStatus != c.FreshStatus {
		differs = true
		c.Problems = append(c.Problems, fmt.Sprintf("summary (cached configuration %s, fresh configuration %s): cached %q, fresh %q", cached.Configuration, fresh.Configuration, c.CachedStatus, c.FreshStatus))
	}
	// Comparing every run, shard and attempt keeps an agreeing summary from hiding a
	// different failed shard or retry.
	ids := slices.Collect(maps.Keys(results))
	slices.SortFunc(ids, func(a, b testID) int {
		return cmp.Or(cmp.Compare(a.run, b.run), cmp.Compare(a.shard, b.shard), cmp.Compare(a.attempt, b.attempt))
	})
	for _, id := range ids {
		pair := results[id]
		if pair[0] != pair[1] {
			differs = true
			c.Problems = append(c.Problems, fmt.Sprintf("run %d shard %d attempt %d (cached configuration %s, fresh configuration %s): cached %q, fresh %q", id.run, id.shard, id.attempt, cached.Configuration, fresh.Configuration, pair[0], pair[1]))
		}
	}
	c.Match = len(c.Problems) == 0
	switch {
	case differs:
		c.Result = dailyDiffers
	case c.Match:
		c.Result = dailySame
	}
	return c
}

func dailyOrigin(results []bep.TestResult) string {
	served := 0
	for _, r := range results {
		if r.CachedLocally || r.ExecutionInfo.CachedRemotely {
			served++
		}
	}
	switch {
	case len(results) == 0:
		return ""
	case served == len(results):
		return dailyFromCache
	case served == 0:
		return dailyExecuted
	}
	return dailyMixed
}
