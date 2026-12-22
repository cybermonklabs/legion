package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const (
	nativePass         = "PASS"
	nativeFail         = "FAIL"
	nativeIncomplete   = "INCOMPLETE"
	nativeTestCommand  = "test"
	nativeBuildCommand = "build"
)

// A check verdict and evidence completeness are independent: FAIL survives missing evidence.
// Reasons contain native statuses and identities, never interpretations of diagnostic text.
type nativeJudgment struct {
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
}

type nativeConfigurationVerdict struct {
	Configuration string `json:"configuration"`
	nativeJudgment
}

type nativeTargetVerdict struct {
	Label string `json:"label"`
	nativeJudgment
	// Status is for merge-bot-check failed-targets, which reads no BEP of its own.
	Status string `json:"status,omitempty"`
	// Failure is the target's own failed build, also for failed-targets; nil where its build did
	// not fail.
	Failure        *nativeFailure               `json:"failure,omitempty"`
	Configurations []nativeConfigurationVerdict `json:"configurations"`
}

// failureLogLimit bounds a failure's log line, in bytes.
const failureLogLimit = 500

// nativeFailure is a failed build of a target: its class, the category and code of the failure
// detail of its TargetCompleted ("spawn.NON_ZERO_EXIT", or the category alone where the detail
// names no code), and its log line, the first line that holds text of the stderr of the failing
// action its event names as root cause, cut to failureLogLimit bytes, empty where there is none to
// read, and its exit, the failure detail's spawn exit code (128 plus a signal's number where a
// signal ended the spawn), absent where the detail gives none. Bazel gives all three; the class is
// no interpretation of the text.
type nativeFailure struct {
	Class string `json:"class"`
	Log   string `json:"log"`
	Exit  int32  `json:"exit,omitempty"`
}

type testWorkReport struct {
	Seconds  *float64 `json:"seconds"`
	Complete bool     `json:"complete"`
}

type nativeReport struct {
	nativeJudgment
	Targets  []nativeTargetVerdict `json:"targets"`
	TestWork testWorkReport        `json:"test_work"`
	// DeletedPackages is null where the BEP holds no canonical command line.
	DeletedPackages []string `json:"deleted_packages"`
	// InfrastructureExit is BuildFinished's exit where it is none of 0, 1 and 3: Bazel did not run
	// every target it asked for to a result, so merge-bot-check failed-targets marks the leg's
	// file infrastructure and the merge bot names no member from it. Zero for any other run.
	InfrastructureExit int32 `json:"infrastructure_exit,omitempty"`
}

func newNativeJudgment() nativeJudgment {
	return nativeJudgment{Outcome: nativePass, Complete: true, Reasons: []string{}}
}

func (v *nativeJudgment) incomplete(reason string) {
	v.Complete = false
	if v.Outcome != nativeFail {
		v.Outcome = nativeIncomplete
	}
	v.Reasons = append(v.Reasons, reason)
}

func (v *nativeJudgment) fail(reason string) {
	v.Outcome = nativeFail
	v.Reasons = append(v.Reasons, reason)
}

func (v *nativeJudgment) include(other nativeJudgment) {
	v.Complete = v.Complete && other.Complete
	if other.Outcome == nativeFail || v.Outcome == nativePass {
		v.Outcome = other.Outcome
	}
}

func (v *nativeJudgment) includeReasons(other nativeJudgment) {
	v.include(other)
	v.Reasons = append(v.Reasons, other.Reasons...)
}

func newVerdict(stdout io.Writer) *cobra.Command {
	var requested, marker, command, actionLogs string
	var follow bool
	cmd := &cobra.Command{
		Use:   "verdict --requested LABELS [--command test|build] BEP",
		Short: "Read native check verdicts for an explicit set of expanded target labels",
		Long: "Read BEP without reports, an execution log or credentials. LABELS holds already-expanded labels exactly as the native events name them, one per line; blank lines and lines starting with # are ignored.\n" +
			"Print one JSON object with the overall outcome, evidence completeness and each requested target/configuration's outcome and reasons. --command defaults to test, which requires test results for test targets. --command build accepts a successful compile-only build of a test target. A nonempty BuildStarted command must match --command. Any confirmed failed attempt remains FAIL after retries or missing evidence. A BuildFinished exit other than 0, 1 and 3 makes the verdict incomplete, also beside a failed target: Bazel ends with those three only where every target it asked for ran to a result.\n" +
			"All reported outcomes (PASS, FAIL and INCOMPLETE) exit 0. Exit 1 is a command/output error and exit 2 is a usage error. With --follow --failure-marker FILE (Linux), stdin EOF signals producer completion; cancellation stops observation without JSON. Each first confirmed failed target/configuration is appended to the fresh marker before output. Exit 3 means a confirmed native failure could not be recorded; stderr identifies it. The test_work object reports uncached executed attempt seconds and their completeness, independently of the verdict. Each target's status names its native status (a summary's non-PASSED overall status, else FAILED_TO_BUILD, else PASSED), its failure names its own failed build's class (the failure detail's category and code), log line (the first line that holds text of the stderr of the failed action its TargetCompleted names as root cause) and exit (the failure detail's spawn exit code, 128 plus the signal's number where a signal ended the spawn), and deleted_packages lists every --deleted_packages of the canonical command line, null without one; merge-bot-check failed-targets reads them. --action-logs DIR reads each stderr from DIR by its base name, where leg-evidence.sh keeps them, since the next Bazel command of the output base empties bazel-out/_tmp/actions; without it, and with --follow, each is read where the BEP names it. This reader does not establish selection completeness or declared-input semantics outside BEP.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if requested == "" {
				return usageError{fmt.Errorf("--requested is required")}
			}
			if command != nativeTestCommand && command != nativeBuildCommand {
				return usageError{fmt.Errorf("--command must be test or build, not %q", command)}
			}
			if follow != cmd.Flags().Changed("failure-marker") || (follow && marker == "") {
				return usageError{fmt.Errorf("--follow and --failure-marker must be used together")}
			}
			if follow {
				return followNativeVerdict(cmd.Context(), cmd.InOrStdin(), stdout, requested, args[0], marker, command)
			}
			labels, err := readNativeRequested(requested)
			if err != nil {
				r := nativeReport{nativeJudgment: newNativeJudgment(), Targets: []nativeTargetVerdict{}}
				r.incomplete(fmt.Sprintf("requested labels: %v", err))
				return json.NewEncoder(stdout).Encode(r)
			}
			var stream *bep.Stream
			f, err := os.Open(args[0])
			if err == nil {
				stream, err = bep.ReadPrefix(f)
				f.Close()
			}
			return json.NewEncoder(stdout).Encode(nativeVerdictsLogged(stream, err, labels, command, failureLogReader(actionLogs)))
		},
	}
	cmd.Flags().StringVar(&requested, "requested", "", "a file of requested, already-expanded native target labels")
	cmd.Flags().StringVar(&command, "command", nativeTestCommand, "the expected Bazel command: test requires test execution, build permits compile-only test targets")
	cmd.Flags().BoolVar(&follow, "follow", false, "follow a regular BEP file until stdin EOF (Linux only)")
	cmd.Flags().StringVar(&marker, "failure-marker", "", "a fresh append-only native failure marker; requires --follow")
	cmd.Flags().StringVar(&actionLogs, "action-logs", "", "a directory holding each failed action's stderr by its base name, read for each failed build's log line in place of the path the BEP names")
	return cmd
}

// testWork sums validated attempts, retaining a prefix if the BEP is incomplete.
func testWork(s *bep.Stream, readErr error) testWorkReport {
	if s == nil || s.Events == 0 {
		return testWorkReport{}
	}
	partial := readErr != nil || s.Started == nil || s.Finished == nil || !s.Finished.HasExitCode || !s.LastMessage
	results := make(map[bep.ResultID]bool, len(s.TestResults))
	var seconds float64
	for _, result := range s.TestResults {
		results[result.ID] = true
		if !result.HasPayload || result.Aborted != nil || result.Status == "NO_STATUS" {
			partial = true
			continue
		}
		if result.CachedLocally || result.ExecutionInfo.CachedRemotely {
			continue
		}
		if !result.HasDuration {
			partial = true
			continue
		}
		seconds += result.Duration.Seconds()
	}
	for _, id := range s.AnnouncedTests {
		if !results[id] {
			partial = true
		}
	}
	return testWorkReport{Seconds: &seconds, Complete: !partial}
}

// readNativeRequested reads the label-list format shared by verdict and ran --compare.
func readNativeRequested(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var labels []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		if line := strings.TrimSpace(s.Text()); line != "" && !strings.HasPrefix(line, "#") {
			labels = append(labels, line)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return labels, nil
}

type nativeTargetEvidence struct {
	kindKnown      bool
	test           bool
	configurations map[string]*nativeConfigurationEvidence
}

type nativeConfigurationEvidence struct {
	completed []*bep.Completed
	results   []*bep.TestResult
	summaries []*bep.TestSummary
	targets   map[bep.TargetID]bool
	tests     map[bep.ResultID]bool
}

// isTestConfigured says a TargetConfigured event names a test rule: test_size is Bazel's
// marker, and rule kinds keep a test with a missing test_size from reading as build-only.
func isTestConfigured(c *bep.Configured) bool {
	return c.TestSize != "" || strings.HasSuffix(c.TargetKind, "_test rule")
}

// nativeVerdicts consumes the existing BEP structures, not analyze's artifact-pair/cache
// policy. Like analyze, it never retries a failed attempt to green. Unlike that strict cache
// reader, it can retain a proven failure in a validated prefix and mark the rest incomplete. It
// reads no failed build's log line.
func nativeVerdicts(s *bep.Stream, readErr error, requested []string, command string) nativeReport {
	return nativeVerdictsLogged(s, readErr, requested, command, nil)
}

// nativeVerdictsLogged is nativeVerdicts that reads each failed build's log line with readLog
// (failureLogReader).
func nativeVerdictsLogged(s *bep.Stream, readErr error, requested []string, command string, readLog func(bep.File) string) nativeReport {
	r := nativeReport{nativeJudgment: newNativeJudgment(), Targets: []nativeTargetVerdict{}, TestWork: testWork(s, readErr)}
	if readErr != nil {
		r.incomplete(fmt.Sprintf("BEP read: %v", readErr))
	}
	if s == nil {
		s = &bep.Stream{}
	}
	if s.Started == nil || s.Started.UUID == "" {
		r.incomplete("missing BuildStarted invocation identity")
	}
	if s.Started != nil && s.Started.Command != "" && s.Started.Command != command {
		r.incomplete(fmt.Sprintf("BuildStarted command %q does not match expected %q", s.Started.Command, command))
	}
	if s.Finished == nil || !s.Finished.HasExitCode {
		r.incomplete("missing BuildFinished payload or exit code")
	}
	if !s.LastMessage {
		r.incomplete("missing lastMessage invocation end")
	}
	targets := map[string]*nativeTargetEvidence{}
	for _, label := range requested {
		targets[label] = &nativeTargetEvidence{configurations: map[string]*nativeConfigurationEvidence{}}
	}
	if len(targets) == 0 {
		r.incomplete("empty requested set does not establish that selection completed")
	}
	configuration := func(label, config string) *nativeConfigurationEvidence {
		t := targets[label]
		if t == nil {
			return nil
		}
		c := t.configurations[config]
		if c == nil {
			c = &nativeConfigurationEvidence{targets: map[bep.TargetID]bool{}, tests: map[bep.ResultID]bool{}}
			t.configurations[config] = c
		}
		return c
	}
	for i := range s.Configured {
		c := &s.Configured[i]
		if t := targets[c.Label]; t != nil && c.Aspect == "" {
			t.kindKnown = t.kindKnown || c.TargetKind != ""
			t.test = t.test || isTestConfigured(c)
		}
	}
	for _, id := range s.AnnouncedTargets {
		if c := configuration(id.Label, id.Configuration); c != nil {
			c.targets[id] = true
		}
	}
	for _, id := range s.AnnouncedTests {
		if c := configuration(id.Label, id.Configuration); c != nil {
			c.tests[id] = true
		}
	}
	for i := range s.Completed {
		v := &s.Completed[i]
		if c := configuration(v.Label, v.Configuration); c != nil {
			c.completed = append(c.completed, v)
		}
	}
	for i := range s.TestResults {
		v := &s.TestResults[i]
		if c := configuration(v.ID.Label, v.ID.Configuration); c != nil {
			c.results = append(c.results, v)
		}
	}
	for i := range s.TestSummaries {
		v := &s.TestSummaries[i]
		if c := configuration(v.Label, v.Configuration); c != nil {
			c.summaries = append(c.summaries, v)
		}
	}
	for _, label := range slices.Sorted(maps.Keys(targets)) {
		e := targets[label]
		t := nativeTargetVerdict{Label: label, nativeJudgment: newNativeJudgment(), Configurations: []nativeConfigurationVerdict{}}
		if len(e.configurations) == 0 {
			t.incomplete("requested target has no native terminal evidence")
		}
		for _, config := range slices.Sorted(maps.Keys(e.configurations)) {
			v := nativeConfigurationVerdict{Configuration: config, nativeJudgment: judgeNativeConfiguration(e, e.configurations[config], command)}
			if config == "" {
				v.incomplete("missing native configuration identity")
			}
			t.include(v.nativeJudgment)
			t.Configurations = append(t.Configurations, v)
		}
		t.Status = nativeStatus(e)
		t.Failure = nativeFailedBuild(e, readLog)
		r.include(t.nativeJudgment)
		r.Targets = append(r.Targets, t)
	}
	if s.Canonical != nil {
		r.DeletedPackages = []string{}
		for _, option := range s.Canonical.Options {
			if list, ok := strings.CutPrefix(option, "--deleted_packages="); ok && list != "" {
				r.DeletedPackages = append(r.DeletedPackages, strings.Split(list, ",")...)
			}
		}
	}
	if f := s.Finished; f != nil && f.HasExitCode && f.ExitCode != 0 {
		switch {
		case f.ExitCode != 1 && f.ExitCode != 3:
			// Bazel ends with 1 (BUILD_FAILURE) or 3 (TESTS_FAILED) only where every target it
			// asked for ran to a result. Any other exit, such as 34 (remote), 36 (local
			// environment), 37 (internal), 39 (remote cache eviction) or 8 (interrupted), says
			// the run did not, so a target that failed beside it may not show its own result.
			r.incomplete(fmt.Sprintf("BuildFinished exit %d (%s) is none of 0, 1 and 3, so not every target ran to a result", f.ExitCode, f.ExitName))
			r.InfrastructureExit = f.ExitCode
		case r.Outcome != nativeFail:
			// An unsuccessful invocation with no confirmed check failure can be a
			// preparation/selection failure. Its exit alone establishes no check verdict.
			r.incomplete(fmt.Sprintf("BuildFinished exit %d (%s) does not establish a check verdict", f.ExitCode, f.ExitName))
		}
	}
	return r
}

// nativeFailedBuild is the target's own failed build, nil where it has none: of its configurations
// in order, the first whose own TargetCompleted (no aspect) holds its payload, was not aborted and
// failed, as nativeStatus reads FAILED_TO_BUILD. A nil readLog reads no log line.
func nativeFailedBuild(e *nativeTargetEvidence, readLog func(bep.File) string) *nativeFailure {
	for _, config := range slices.Sorted(maps.Keys(e.configurations)) {
		for _, b := range e.configurations[config].completed {
			if b.Aspect != "" || b.Aborted != nil || !b.HasPayload || b.Success {
				continue
			}
			f := &nativeFailure{Class: failureClass(b.FailureDetail)}
			if b.FailureDetail != nil {
				f.Exit = b.FailureDetail.SpawnExitCode
			}
			if readLog != nil && b.Stderr != nil {
				f.Log = readLog(*b.Stderr)
			}
			return f
		}
	}
	return nil
}

// failureClass is a failure detail's category and code, "spawn.NON_ZERO_EXIT", or its category
// alone where it names no code; empty where there is no detail or it names no category.
func failureClass(d *bep.FailureDetail) string {
	switch {
	case d == nil || d.Category == "":
		return ""
	case d.Code == "":
		return d.Category
	}
	return d.Category + "." + d.Code
}

// failureLogReader reads a failed build's log line from its failing action's stderr reference:
// from dir by the file's base name where dir is given (leg-evidence.sh keeps each failed action's
// stderr there, since the next Bazel command of the output base empties bazel-out/_tmp/actions),
// else from the local path the reference names. A stderr it cannot read gives no log line.
func failureLogReader(dir string) func(bep.File) string {
	return func(stderr bep.File) string {
		path, err := stderr.LocalPath()
		if err != nil {
			return ""
		}
		if dir != "" {
			path = filepath.Join(dir, filepath.Base(path))
		}
		f, err := os.Open(path)
		if err != nil {
			return ""
		}
		defer f.Close()
		head, err := io.ReadAll(io.LimitReader(f, 64<<10))
		if err != nil {
			return ""
		}
		return logLine(string(head))
	}
}

// logLine is the first line of text that holds more than space, trimmed, as valid UTF-8, cut to
// failureLogLimit bytes at a rune's start.
func logLine(text string) string {
	for line := range strings.Lines(text) {
		line = strings.ToValidUTF8(strings.TrimSpace(line), "\uFFFD")
		if line == "" {
			continue
		}
		if len(line) > failureLogLimit {
			cut := failureLogLimit
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			line = line[:cut]
		}
		return line
	}
	return ""
}

func nativeStatus(e *nativeTargetEvidence) string {
	failedBuild, passed := false, false
	for _, config := range slices.Sorted(maps.Keys(e.configurations)) {
		c := e.configurations[config]
		for _, ts := range c.summaries {
			switch {
			case ts.Aborted != nil || !ts.HasPayload:
			case ts.OverallStatus != "PASSED":
				return ts.OverallStatus
			default:
				passed = true
			}
		}
		for _, b := range c.completed {
			failedBuild = failedBuild || (b.Aspect == "" && b.Aborted == nil && b.HasPayload && !b.Success)
		}
	}
	switch {
	case failedBuild:
		return "FAILED_TO_BUILD"
	case passed:
		return "PASSED"
	}
	return ""
}

func judgeNativeConfiguration(target *nativeTargetEvidence, c *nativeConfigurationEvidence, command string) nativeJudgment {
	v := newNativeJudgment()
	built := map[bep.TargetID]int{}
	own := 0
	ownFailed := false
	for _, b := range c.completed {
		id := bep.TargetID{Label: b.Label, Configuration: b.Configuration, Aspect: b.Aspect}
		built[id]++
		if b.Aspect == "" {
			own++
		}
		judgment := judgeNativeCompleted(b)
		v.includeReasons(judgment)
		ownFailed = ownFailed || (b.Aspect == "" && judgment.Outcome == nativeFail)
		if built[id] > 1 {
			v.incomplete(fmt.Sprintf("TargetCompleted aspect %q occurs more than once", b.Aspect))
		}
	}
	if own != 1 {
		v.incomplete(fmt.Sprintf("expected one target build completion, got %d", own))
	}
	for id := range c.targets {
		if built[id] == 0 {
			v.incomplete(fmt.Sprintf("missing announced TargetCompleted aspect %q", id.Aspect))
		}
	}
	executions := len(c.results) > 0 || len(c.summaries) > 0 || len(c.tests) > 0
	switch {
	case command == nativeBuildCommand && !executions && own == 1 && !ownFailed:
		// bazel build compiles test rules without running them. Preserve any incomplete
		// build evidence above, but require no test execution for a compile-only target.
	case target.test && own == 1 && ownFailed && !executions:
		// Bazel 8.9 announces test results and a summary only for a successful test build
		// (TargetCompleteEvent.createFailed passes isTest=false), and the streamer discards
		// the zero-run summary it aggregates for an unbuilt test. The failed build is final.
	case target.test || executions:
		judgeNativeTests(&v, c)
	case !target.kindKnown:
		v.incomplete("missing TargetConfigured kind; cannot establish a build-only target")
	}
	slices.Sort(v.Reasons)
	return v
}

// These event-local judgments are also used by the incremental failure observer. Payload
// presence and abort precedence must stay identical in live markers and batch verdicts.
func judgeNativeCompleted(b *bep.Completed) nativeJudgment {
	v := newNativeJudgment()
	switch {
	case b.Aborted != nil:
		v.incomplete(fmt.Sprintf("TargetCompleted aspect %q aborted: %s", b.Aspect, b.Aborted.Reason))
	case !b.HasPayload:
		v.incomplete(fmt.Sprintf("TargetCompleted aspect %q has no completed payload", b.Aspect))
	case !b.Success:
		// Presence of completed matters: proto3 omits success when it is false.
		v.fail(fmt.Sprintf("TargetCompleted aspect %q reports a failed target build", b.Aspect))
	}
	return v
}

func judgeNativeResult(r *bep.TestResult) nativeJudgment {
	v := newNativeJudgment()
	id := r.ID
	switch {
	case r.Aborted != nil:
		v.incomplete(fmt.Sprintf("TestResult run %d shard %d attempt %d aborted: %s", id.Run, id.Shard, id.Attempt, r.Aborted.Reason))
	case !r.HasPayload:
		v.incomplete(fmt.Sprintf("TestResult run %d shard %d attempt %d has no testResult payload", id.Run, id.Shard, id.Attempt))
	case r.Status != "PASSED" || r.ExecutionInfo.ExitCode != 0:
		where := fmt.Sprintf("TestResult run %d shard %d attempt %d", id.Run, id.Shard, id.Attempt)
		nativeTestStatus(&v, where, r.Status)
		if r.ExecutionInfo.ExitCode != 0 {
			v.fail(fmt.Sprintf("%s check action exited %d", where, r.ExecutionInfo.ExitCode))
		}
	}
	return v
}

func judgeNativeSummary(ts *bep.TestSummary) nativeJudgment {
	v := newNativeJudgment()
	switch {
	case ts.Aborted != nil:
		v.incomplete("TestSummary aborted: " + ts.Aborted.Reason)
	case !ts.HasPayload:
		v.incomplete("TestSummary has no testSummary payload")
	default:
		nativeTestStatus(&v, "TestSummary", ts.OverallStatus)
	}
	return v
}

// nativeTestStatus interprets only the native enum. StatusDetails and abort descriptions are
// for people; neither is evidence of a check execution or of the outer hook's deadline.
func nativeTestStatus(v *nativeJudgment, where, status string) {
	switch status {
	case "PASSED":
	case "FAILED", "TIMEOUT", "FLAKY", "FAILED_TO_BUILD":
		v.fail(where + " reports " + status)
	default:
		v.incomplete(where + " has no confirmed check verdict: " + status)
	}
}

func judgeNativeTests(v *nativeJudgment, c *nativeConfigurationEvidence) {
	results := map[bep.ResultID]bool{}
	type coordinates struct{ run, shard int32 }
	type attempts struct{ count, highest int32 }
	groups := map[coordinates]attempts{}
	shardAttempts := map[int32]int32{}
	for _, r := range c.results {
		id := r.ID
		results[id] = true
		v.includeReasons(judgeNativeResult(r))
		if id.Run < 1 || id.Shard < 1 || id.Attempt < 1 {
			v.incomplete(fmt.Sprintf("TestResult run %d shard %d attempt %d has invalid native coordinates", id.Run, id.Shard, id.Attempt))
		}
		key := coordinates{id.Run, id.Shard}
		g := groups[key]
		g.count++
		g.highest = max(g.highest, id.Attempt)
		groups[key] = g
		shardAttempts[id.Shard]++
	}
	for id := range c.tests {
		if !results[id] {
			v.incomplete(fmt.Sprintf("missing announced TestResult run %d shard %d attempt %d", id.Run, id.Shard, id.Attempt))
		}
	}
	for _, ts := range c.summaries {
		v.includeReasons(judgeNativeSummary(ts))
	}
	if len(c.summaries) != 1 {
		v.incomplete(fmt.Sprintf("expected one TestSummary, got %d", len(c.summaries)))
		return
	}
	ts := c.summaries[0]
	// A zero shard_count is Bazel's unsharded case. run_count and attempt_count are
	// positive in a complete summary, including native local/remote cache hits.
	shards := max(ts.ShardCount, 1)
	if ts.RunCount < 1 || ts.ShardCount < 0 || ts.AttemptCount < 1 || ts.TotalRunCount < 1 {
		v.incomplete("TestSummary has missing or invalid run/shard/attempt counts")
	}
	// Bazel adds each run's attempts to its shard's total and reports the largest total
	// (TestResultAggregator.incrementalAnalyze, TestSummary.getNumAttempts), not the
	// highest attempt number within one run.
	var attemptCount int32
	for _, n := range shardAttempts {
		attemptCount = max(attemptCount, n)
	}
	if int64(len(c.results)) != int64(ts.TotalRunCount) || int64(len(groups)) != int64(ts.RunCount)*int64(shards) || attemptCount != ts.AttemptCount {
		v.incomplete("TestResults do not cover TestSummary's runs, shards and attempts")
	}
	for key, g := range groups {
		if key.run > ts.RunCount || key.shard > shards || g.highest != g.count {
			v.incomplete(fmt.Sprintf("incomplete or out-of-range TestResults for run %d shard %d", key.run, key.shard))
		}
	}
}
