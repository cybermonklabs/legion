package mergebot

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/runner"
)

type bazelFailedTargetEvent struct {
	runner.BazelBEPFrame
	ID struct {
		Summary   *configuredBazelTarget `json:"testSummary"`
		Result    *configuredBazelTarget `json:"testResult"`
		Completed *configuredBazelTarget `json:"targetCompleted"`
	}
	Summary *struct{ OverallStatus string } `json:"testSummary"`
	Result  *struct {
		ExecutionInfo struct{ ExitCode int32 }
	} `json:"testResult"`
	Completed *struct {
		Success       bool
		FailureDetail json.RawMessage
	}
	Aborted       *struct{}
	BuildMetadata struct {
		Metadata struct {
			CommitSHA string `json:"COMMIT_SHA"`
		}
	}
	CommandLine *runner.BazelCommandLine    `json:"structuredCommandLine"`
	Arguments   *struct{ Args []string }    `json:"unstructuredCommandLine"`
	Options     *struct{ CmdLine []string } `json:"optionsParsed"`
}

type configuredBazelTarget struct {
	Label         string
	Aspect        string
	Configuration struct{ ID string }
}

func (id configuredBazelTarget) recorderKey() configuredBazelTarget {
	if strings.HasPrefix(id.Label, "@@//") {
		id.Label = id.Label[2:]
	}
	return id
}

func (id configuredBazelTarget) normalized() (configuredBazelTarget, bool) {
	id = id.recorderKey()
	return id, id.Aspect == "" && runner.ValidBazelLabel(id.Label)
}

type bazelTestEvidence struct {
	summary        string
	otherSummaries []string
	signal         int32
}

// FailedTargetsFromBEP keeps labels for failed tests or failed target builds.
// Without source inputs, the labels cannot name a member or clear the group.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	stream, err := ReadBazelFailureStream(r)
	if err != nil {
		return nil, err
	}
	return stream.File, nil
}

// BazelFailureStream describes one invocation. A complete event stream can
// still report an interrupted command or a failure without target labels.
type BazelFailureStream struct {
	Command                     string
	InvocationID                string
	HeadSHA                     string
	BaseSHA                     string
	BaseKind                    string
	RegistryMode                string
	BuildTestsOnly              bool
	Started                     time.Time
	ExitCode                    int
	Complete                    bool
	BuildFailed                 bool
	ConflictingBuildCompletions bool
	ConflictingTestSummaries    bool
	File                        *FailedTargetsFile
	tests                       map[configuredBazelTarget]bazelTestEvidence
	buildFailures               map[configuredBazelTarget]struct{}
}

// MatchesTestSummary checks the event outcome before configurations are folded into labels.
func (s BazelFailureStream) MatchesTestSummary(label, configuration, status string) bool {
	var id configuredBazelTarget
	id.Label, id.Configuration.ID = label, configuration
	id, valid := id.normalized()
	test := s.tests[id]
	return valid && status != "" && test.summary == status && len(test.otherSummaries) == 0
}

// MatchesBuildFailure checks the configured target the recorder reports as failed.
func (s BazelFailureStream) MatchesBuildFailure(label, configuration string) bool {
	var id configuredBazelTarget
	id.Label, id.Configuration.ID = label, configuration
	_, found := s.buildFailures[id.recorderKey()]
	return found && !s.ConflictingBuildCompletions
}

type BazelFailureOutcome struct {
	Label, Configuration, Status string
}

// FailureOutcomes yields configured build failures and failed or flaky test summaries.
// Individual test attempts can carry signals without a recorder outcome.
func (s BazelFailureStream) FailureOutcomes(yield func(BazelFailureOutcome) bool) {
	for id := range s.buildFailures {
		if !yield(BazelFailureOutcome{id.Label, id.Configuration.ID, "FAILED_TO_BUILD"}) {
			return
		}
	}
	if s.Command != "test" {
		return
	}
	for id, test := range s.tests {
		for _, status := range append([]string{test.summary}, test.otherSummaries...) {
			switch status {
			case "FAILED", "TIMEOUT", "FLAKY":
				if !yield(BazelFailureOutcome{id.Label, id.Configuration.ID, status}) {
					return
				}
			}
		}
	}
}

func (s *BazelFailureStream) recordBuildFailure(id configuredBazelTarget) {
	if s.Command == "" || id.Label == "" || id.Aspect != "" {
		return
	}
	if s.buildFailures == nil {
		s.buildFailures = map[configuredBazelTarget]struct{}{}
	}
	s.buildFailures[id.recorderKey()] = struct{}{}
}

func (s *BazelFailureStream) repoEnv(option string) {
	name, value, _ := strings.Cut(option, "=")
	switch name {
	case "LEGION_BASE_SHA":
		s.BaseSHA = value
	case "LEGION_BASE_KIND":
		s.BaseKind = value
	case "REGISTRY_MODE":
		s.RegistryMode = value
	}
}

// The split test and the old combined test both write bep.json. The
// effective command options distinguish them if the build file was lost.
func (s *BazelFailureStream) readOptions(event *bazelFailedTargetEvent) {
	var args []string
	if event.Arguments != nil {
		args = event.Arguments.Args
	} else if event.Options != nil {
		args = event.Options.CmdLine
	}
	for _, arg := range args {
		switch arg {
		case "--build_tests_only", "--build_tests_only=1", "--build_tests_only=true":
			s.BuildTestsOnly = true
		case "--nobuild_tests_only", "--build_tests_only=0", "--build_tests_only=false":
			s.BuildTestsOnly = false
		default:
			if value, ok := strings.CutPrefix(arg, "--repo_env="); ok {
				s.repoEnv(value)
			}
		}
	}
	line := event.CommandLine
	if line == nil || line.Label != "canonical" {
		return
	}
	for _, section := range line.Sections {
		for _, option := range section.Options.Options {
			switch option.Name {
			case "build_tests_only":
				s.BuildTestsOnly = option.Value == "1" || option.Value == "true"
			case "repo_env":
				s.repoEnv(option.Value)
			}
		}
	}
}

// ReadBazelFailureStream collects the invocation and its diagnostics in one pass.
// A valid finish without the closure marker can supply diagnostics with ErrIncompleteBazelBEP.
func ReadBazelFailureStream(r io.Reader) (BazelFailureStream, error) {
	var stream BazelFailureStream
	tests := map[configuredBazelTarget]bazelTestEvidence{}
	completions := map[configuredBazelTarget]bool{}
	var failedBuilds map[string]FailedTarget
	var buildFailure bool
	run, err := runner.ScanBazelBEP[bazelFailedTargetEvent](r, func(event *bazelFailedTargetEvent) error {
		stream.readOptions(event)
		if start := event.Started; start != nil {
			stream.Command = start.Command
			stream.InvocationID = start.UUID
			if json.Unmarshal(start.StartTime, &stream.Started) != nil || stream.Started.IsZero() {
				millis, err := strconv.ParseInt(strings.Trim(string(start.StartTimeMillis), `"`), 10, 64)
				if err == nil && millis > 0 {
					stream.Started = time.UnixMilli(millis)
				}
			}
		}
		if sha := event.BuildMetadata.Metadata.CommitSHA; sha != "" {
			if stream.HeadSHA != "" && stream.HeadSHA != sha {
				stream.HeadSHA = ""
				return runner.ErrIncompleteBazelBEP
			}
			stream.HeadSHA = sha
		}
		if id := event.ID.Summary; id != nil && event.Summary != nil {
			if stream.Command == "test" && event.Aborted == nil && event.Summary.OverallStatus == "FAILED_TO_BUILD" {
				stream.recordBuildFailure(*id)
			}
			if key, valid := id.normalized(); valid {
				test := tests[key]
				status := event.Summary.OverallStatus
				if status == "" {
					status = "NO_STATUS"
				}
				if test.summary == "" {
					test.summary = status
				} else if test.summary != status && !slices.Contains(test.otherSummaries, status) {
					test.otherSummaries = append(test.otherSummaries, status)
					stream.ConflictingTestSummaries = true
				}
				tests[key] = test
			}
		}
		if id := event.ID.Result; id != nil && event.Result != nil && event.Result.ExecutionInfo.ExitCode >= 128 {
			if key, valid := id.normalized(); valid {
				test := tests[key]
				test.signal = max(test.signal, event.Result.ExecutionInfo.ExitCode)
				tests[key] = test
			}
		}
		if event.Finished != nil {
			buildFailure = event.Finished.ExitCode.Name == "BUILD_FAILURE"
		}
		// Bazel omits success when false. Require the actual completion payload,
		// not an aspect, a failed action, or the ID of an unfinished target.
		if id := event.ID.Completed; id != nil && id.Aspect == "" && event.Aborted == nil && event.Completed != nil {
			key := id.recorderKey()
			success := event.Completed.Success
			if prior, seen := completions[key]; seen && prior != success {
				stream.ConflictingBuildCompletions = true
			}
			completions[key] = success
			if success {
				return nil
			}
			stream.recordBuildFailure(*id)
			label := strings.TrimPrefix(id.Label, "@@")
			if runner.ValidBazelLabel(label) {
				if failedBuilds == nil {
					failedBuilds = map[string]FailedTarget{}
				}
				target := bazelFailedBuild(label, event.Completed.FailureDetail)
				// A different configuration's known failure cannot erase infrastructure.
				if prior, seen := failedBuilds[label]; !seen || prior.knownFailure() {
					failedBuilds[label] = target
				}
			}
		}
		return nil
	})
	if err != nil {
		return stream, err
	}
	stream.Command, stream.ExitCode, stream.Complete = run.Command, run.ExitCode, run.Complete
	stream.BuildFailed = run.ExitCode == 1 && buildFailure
	if stream.ConflictingBuildCompletions {
		return stream, fmt.Errorf("%w: conflicting completions for a configured target", runner.ErrIncompleteBazelBEP)
	}
	if !run.Complete {
		err = runner.ErrIncompleteBazelBEP
	}
	file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true}
	if stream.ConflictingTestSummaries && run.Command == "test" && (run.Complete || run.ExitCode == 3 || stream.BuildFailed) {
		file.Infrastructure = "the Bazel stream has conflicting summaries for a configured test"
	}
	stream.tests = tests
	if stream.BuildFailed && (run.Command == "build" || run.Command == "test") {
		for _, target := range failedBuilds {
			file.Targets = append(file.Targets, target)
		}
	}
	// A compile error can determine the invocation's exit code even when a test also failed.
	if run.Command == "test" && (run.ExitCode == 3 || stream.BuildFailed) {
		file.Targets = appendBazelFailedTests(file.Targets, tests)
	}
	if len(file.Targets) == 0 && file.Infrastructure == "" {
		return stream, err
	}
	slices.SortFunc(file.Targets, func(a, b FailedTarget) int {
		if byLabel := strings.Compare(a.Label, b.Label); byLabel != 0 {
			return byLabel
		}
		if byStatus := strings.Compare(a.Status, b.Status); byStatus != 0 {
			return byStatus
		}
		return cmp.Compare(b.Exit, a.Exit)
	})
	file.Targets = slices.CompactFunc(file.Targets, func(a, b FailedTarget) bool {
		return a.Label == b.Label && a.Status == b.Status
	})
	stream.File = file
	return stream, err
}

func appendBazelFailedTests(targets []FailedTarget, tests map[configuredBazelTarget]bazelTestEvidence) []FailedTarget {
	byLabel := map[string]FailedTarget{}
	for id, test := range tests {
		if len(test.otherSummaries) != 0 {
			before := len(targets)
			for _, status := range append([]string{test.summary}, test.otherSummaries...) {
				switch status {
				case "FAILED", "TIMEOUT", "FLAKY":
					targets = append(targets, FailedTarget{Label: id.Label, Status: status, Exit: test.signal})
				}
			}
			if len(targets) == before && test.signal != 0 {
				targets = append(targets, FailedTarget{Label: id.Label, Status: "FAILED", Exit: test.signal})
			}
			continue
		}
		// Neither an absent configuration nor an incomplete summary proves recovery.
		if id.Configuration.ID != "" && test.summary == "PASSED" {
			continue
		}
		status := test.summary
		switch status {
		case "FAILED", "FLAKY", "TIMEOUT":
		default:
			if test.signal == 0 {
				continue
			}
			status = "FAILED"
		}
		// Only fold configurations after deciding whether each signal was cleared.
		target := byLabel[id.Label]
		if target.Status == "" || status < target.Status {
			target.Label, target.Status = id.Label, status
		}
		target.Exit = max(target.Exit, test.signal)
		byLabel[id.Label] = target
	}
	for _, target := range byLabel {
		targets = append(targets, target)
	}
	return targets
}

func bazelFailedBuild(label string, detail json.RawMessage) FailedTarget {
	target := FailedTarget{Label: label, Status: "FAILED_TO_BUILD"}
	// The FailureDetail object has a message and exactly one category object.
	var fields map[string]json.RawMessage
	if json.Unmarshal(detail, &fields) != nil {
		return target
	}
	var message string
	if raw := fields["message"]; raw != nil {
		if json.Unmarshal(raw, &message) != nil {
			return target
		}
		delete(fields, "message")
	}
	if len(fields) != 1 {
		return target
	}
	for category, raw := range fields {
		var class struct {
			Code          string
			SpawnExitCode int32
		}
		if category == "" || json.Unmarshal(raw, &class) != nil {
			return target
		}
		target.Class = category
		if class.Code != "" {
			target.Class += "." + class.Code
		}
		target.Exit = class.SpawnExitCode
		target.Infrastructure = InfrastructureBuildFailureClass(target.Class)
		if target.Class == ownBuildFailureClass && target.Exit <= 0 {
			// NON_ZERO_EXIT without a nonzero status does not prove a failed action.
			target.Class = ""
		}
	}
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	line = strings.TrimSpace(line)
	const maxLogBytes = 500
	if len(line) > maxLogBytes {
		n := maxLogBytes
		for !utf8.RuneStart(line[n]) {
			n--
		}
		line = line[:n]
	}
	target.Log = line
	if len(line) != len(message) {
		target.Log = strings.Clone(line)
	}
	return target
}
