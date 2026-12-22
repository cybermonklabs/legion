package mergebot

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	BazelBEPArtifact = "bazel-bep"
	BazelBEPFile     = "bep.json"
	BazelOOMFile     = "oom-kills.json"
	BazelBEPMaxBytes = 512 << 20
	BazelBuildStep   = "Build and test"
)

var ErrIncompleteBazelBEP = errors.New("Bazel event stream is incomplete")

type BazelRun struct {
	Command   string
	ExitCode  int
	Summaries map[string]string
}

type bazelBEPFrame struct {
	Started *struct {
		UUID    string
		Command string
	}
	Finished *struct {
		ExitCode *struct {
			Code int
			Name string
		}
	}
	LastMessage bool
}

func (f *bazelBEPFrame) frame() *bazelBEPFrame { return f }

type BazelInvocation struct {
	ID       string
	Command  string
	ExitCode int
	Complete bool
}

type BazelCommandLine struct {
	Label    string `json:"commandLineLabel"`
	Sections []struct {
		Label   string `json:"sectionLabel"`
		Options struct {
			Options []struct {
				Name  string `json:"optionName"`
				Value string `json:"optionValue"`
			} `json:"option"`
		} `json:"optionList"`
	} `json:"sections"`
}

type bazelCommandLineEvent struct {
	bazelBEPFrame
	CommandLine *BazelCommandLine `json:"structuredCommandLine"`
}

// ReadBazelBEPCommandLines lets callers describe an aborted invocation without treating it as complete.
func ReadBazelBEPCommandLines(r io.Reader, visit func(*BazelCommandLine) error) (BazelInvocation, error) {
	return scanBazelBEP[bazelCommandLineEvent](r, func(event *bazelCommandLineEvent) error {
		if event.CommandLine == nil {
			return nil
		}
		return visit(event.CommandLine)
	})
}

type bazelTestEvent struct {
	bazelBEPFrame
	ID struct {
		Summary *struct{ Label string } `json:"testSummary"`
	}
	Summary *bazelTestSummary `json:"testSummary"`
}

type bazelTestSummary struct{ OverallStatus string }

func (s *bazelTestSummary) record(id *struct{ Label string }, summaries map[string]string) {
	if s == nil || id == nil {
		return
	}
	label := strings.TrimPrefix(id.Label, "@@")
	if _, valid := bazelLabelPackage(label); valid {
		// An additional configuration's pass cannot erase an observed failure.
		if prior, seen := summaries[label]; !seen || prior == "PASSED" {
			summaries[label] = s.OverallStatus
		}
	}
}

// ReadBazelBEP reads one invocation without keeping its command-line, output paths or other events.
func ReadBazelBEP(r io.Reader) (BazelRun, error) {
	summaries := map[string]string{}
	run, err := scanBazelBEP[bazelTestEvent](r, func(event *bazelTestEvent) error {
		event.Summary.record(event.ID.Summary, summaries)
		return nil
	})
	if err != nil {
		return BazelRun{}, err
	}
	if !run.Complete {
		return BazelRun{}, ErrIncompleteBazelBEP
	}
	return BazelRun{Command: run.Command, ExitCode: run.ExitCode, Summaries: summaries}, nil
}

// Decode the frame and each caller's projection together so large events need not be copied or parsed twice.
func scanBazelBEP[T any, P interface {
	*T
	frame() *bazelBEPFrame
}](r io.Reader, visit func(P) error) (BazelInvocation, error) {
	stream := &io.LimitedReader{R: r, N: BazelBEPMaxBytes + 1}
	scan := bufio.NewScanner(stream)
	scan.Buffer(nil, 8<<20)
	var out BazelInvocation
	var finished, ended bool
	for scan.Scan() {
		var payload T
		if ended || json.Unmarshal(scan.Bytes(), &payload) != nil {
			return BazelInvocation{}, fmt.Errorf("%w: invalid event or data after lastMessage", ErrIncompleteBazelBEP)
		}
		event := P(&payload)
		frame := event.frame()
		if frame.Started != nil {
			if out.Command != "" || frame.Started.Command == "" {
				return BazelInvocation{}, fmt.Errorf("%w: invalid invocation start", ErrIncompleteBazelBEP)
			}
			out.ID, out.Command = frame.Started.UUID, frame.Started.Command
		}
		if frame.Finished != nil {
			code := frame.Finished.ExitCode
			if finished || code == nil || code.Name == "" {
				return BazelInvocation{}, fmt.Errorf("%w: invalid invocation finish", ErrIncompleteBazelBEP)
			}
			if (code.Name == "SUCCESS") != (code.Code == 0) {
				return BazelInvocation{}, fmt.Errorf("%w: contradictory exit code", ErrIncompleteBazelBEP)
			}
			finished, out.ExitCode = true, code.Code
		}
		if err := visit(event); err != nil {
			return BazelInvocation{}, err
		}
		ended = frame.LastMessage
	}
	if err := scan.Err(); err != nil {
		return BazelInvocation{}, fmt.Errorf("%w: %v", ErrIncompleteBazelBEP, err)
	}
	if stream.N == 0 {
		return BazelInvocation{}, ErrIncompleteBazelBEP
	}
	out.Complete = out.Command != "" && finished && ended
	return out, nil
}

type bazelFailedTargetEvent struct {
	bazelBEPFrame
	ID struct {
		Summary   *struct{ Label string }         `json:"testSummary"`
		Result    *struct{ Label string }         `json:"testResult"`
		Completed *struct{ Label, Aspect string } `json:"targetCompleted"`
	}
	Summary *bazelTestSummary `json:"testSummary"`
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
	run, err := scanBazelBEP[bazelFailedTargetEvent](r, func(event *bazelFailedTargetEvent) error {
		event.Summary.record(event.ID.Summary, summaries)
		if event.Result != nil && event.ID.Result != nil && event.Result.ExecutionInfo.ExitCode >= 128 {
			label := strings.TrimPrefix(event.ID.Result.Label, "@@")
			if _, valid := bazelLabelPackage(label); valid {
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
			if _, valid := bazelLabelPackage(label); valid {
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
		return nil, ErrIncompleteBazelBEP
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
				delete(testSignals, label)
			}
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

func bazelLabelPackage(label string) (string, bool) {
	local, ok := strings.CutPrefix(label, "//")
	pkg, target, split := strings.Cut(local, ":")
	return pkg, ok && split && target != "" && (pkg == "" || (pkg != "." && !strings.HasPrefix(pkg, "../") && !strings.HasPrefix(pkg, "/") && path.Clean(pkg) == pkg))
}
