package mergebot

import (
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

type bazelFailedTargetEvent struct {
	runner.BazelBEPFrame
	ID struct {
		Summary   *configuredBazelTest            `json:"testSummary"`
		Result    *configuredBazelTest            `json:"testResult"`
		Completed *struct{ Label, Aspect string } `json:"targetCompleted"`
	}
	Summary *runner.BazelTestSummary `json:"testSummary"`
	Result  *struct {
		ExecutionInfo struct{ ExitCode int32 }
	} `json:"testResult"`
	Completed *struct {
		Success       bool
		FailureDetail json.RawMessage
	}
	Aborted       *struct{}
	BuildMetadata json.RawMessage
}

type configuredBazelTest struct {
	Label         string
	Configuration struct{ ID string }
}

func (id configuredBazelTest) normalized() (configuredBazelTest, bool) {
	id.Label = strings.TrimPrefix(id.Label, "@@")
	return id, runner.ValidBazelLabel(id.Label)
}

type bazelTestEvidence struct {
	summary string
	signal  int32
}

// FailedTargetsFromBEP keeps labels for failed tests or failed target builds.
// Without source inputs, the labels cannot name a member or clear the group.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	stream, err := ReadBazelFailureStream(r)
	return stream.File, err
}

// BazelFailureStream describes one invocation. A complete event stream can
// still report an interrupted command or a failure without target labels.
type BazelFailureStream struct {
	Command  string
	HeadSHA  string
	Started  time.Time
	ExitCode int
	File     *FailedTargetsFile
}

// ReadBazelFailureStream collects the invocation and its diagnostics in one pass.
func ReadBazelFailureStream(r io.Reader) (BazelFailureStream, error) {
	var stream BazelFailureStream
	tests := map[configuredBazelTest]bazelTestEvidence{}
	var failedBuilds map[string]FailedTarget
	var buildFailure bool
	run, err := runner.ScanBazelBEP[bazelFailedTargetEvent](r, func(event *bazelFailedTargetEvent) error {
		if start := event.Started; start != nil {
			if json.Unmarshal(start.StartTime, &stream.Started) != nil || stream.Started.IsZero() {
				millis, err := strconv.ParseInt(strings.Trim(string(start.StartTimeMillis), `"`), 10, 64)
				if err == nil && millis > 0 {
					stream.Started = time.UnixMilli(millis)
				}
			}
		}
		if event.BuildMetadata != nil {
			var data struct{ Metadata map[string]string }
			if json.Unmarshal(event.BuildMetadata, &data) == nil && data.Metadata["COMMIT_SHA"] != "" {
				stream.HeadSHA = data.Metadata["COMMIT_SHA"]
			}
		}
		if id := event.ID.Summary; id != nil && event.Summary != nil {
			if key, valid := id.normalized(); valid {
				test := tests[key]
				if test.summary == "" || test.summary == "PASSED" {
					test.summary = event.Summary.OverallStatus
					tests[key] = test
				}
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
		if id := event.ID.Completed; id != nil && id.Aspect == "" && event.Aborted == nil && event.Completed != nil && !event.Completed.Success {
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
		return BazelFailureStream{}, err
	}
	if !run.Complete {
		return BazelFailureStream{}, runner.ErrIncompleteBazelBEP
	}
	stream.Command, stream.ExitCode = run.Command, run.ExitCode
	file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true}
	failedToBuild := run.ExitCode == 1 && buildFailure
	if failedToBuild && (run.Command == "build" || run.Command == "test") {
		for _, target := range failedBuilds {
			file.Targets = append(file.Targets, target)
		}
	}
	// A compile error can determine the invocation's exit code even when a test also failed.
	if run.Command == "test" && (run.ExitCode == 3 || failedToBuild) {
		file.Targets = appendBazelFailedTests(file.Targets, tests)
	}
	if len(file.Targets) == 0 {
		return stream, nil
	}
	slices.SortFunc(file.Targets, func(a, b FailedTarget) int {
		if byLabel := strings.Compare(a.Label, b.Label); byLabel != 0 {
			return byLabel
		}
		return strings.Compare(a.Status, b.Status)
	})
	stream.File = file
	return stream, nil
}

func appendBazelFailedTests(targets []FailedTarget, tests map[configuredBazelTest]bazelTestEvidence) []FailedTarget {
	byLabel := map[string]FailedTarget{}
	for id, test := range tests {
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
