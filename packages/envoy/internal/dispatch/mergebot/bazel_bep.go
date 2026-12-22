package mergebot

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

type bazelFailedTargetEvent struct {
	runner.BazelBEPFrame
	ID struct {
		Summary   *struct{ Label string }         `json:"testSummary"`
		Result    *struct{ Label string }         `json:"testResult"`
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
	Aborted *struct{}
}

// FailedTargetsFromBEP keeps labels for failed tests or failed target builds.
// Without source inputs, the labels cannot name a member or clear the group.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	summaries := map[string]string{}
	var failedBuilds map[string]FailedTarget
	var testSignals map[string]int32
	var buildFailure bool
	run, err := runner.ScanBazelBEP[bazelFailedTargetEvent](r, func(event *bazelFailedTargetEvent) error {
		event.Summary.Record(event.ID.Summary, summaries)
		if event.Result != nil && event.ID.Result != nil && event.Result.ExecutionInfo.ExitCode >= 128 {
			label := strings.TrimPrefix(event.ID.Result.Label, "@@")
			if runner.ValidBazelLabel(label) {
				if testSignals == nil {
					testSignals = make(map[string]int32)
				}
				testSignals[label] = event.Result.ExecutionInfo.ExitCode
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
		return nil, err
	}
	if !run.Complete {
		return nil, runner.ErrIncompleteBazelBEP
	}
	file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true}
	failedToBuild := run.ExitCode == 1 && buildFailure
	if failedToBuild && (run.Command == "build" || run.Command == "test") {
		for _, target := range failedBuilds {
			file.Targets = append(file.Targets, target)
		}
	}
	// A compile error can determine the invocation's exit code even when a test also failed.
	if run.Command == "test" && (run.ExitCode == 3 || failedToBuild) {
		for label, status := range summaries {
			switch status {
			case "FAILED", "FLAKY", "TIMEOUT":
				file.Targets = append(file.Targets, FailedTarget{Label: label, Status: status, Exit: testSignals[label]})
			}
			delete(testSignals, label)
		}
		// A signal can stop a test before Bazel writes its summary.
		for label, exit := range testSignals {
			file.Targets = append(file.Targets, FailedTarget{Label: label, Status: "FAILED", Exit: exit})
		}
	}
	if len(file.Targets) == 0 {
		return nil, nil
	}
	slices.SortFunc(file.Targets, func(a, b FailedTarget) int {
		if byLabel := strings.Compare(a.Label, b.Label); byLabel != 0 {
			return byLabel
		}
		return strings.Compare(a.Status, b.Status)
	})
	return file, nil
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
