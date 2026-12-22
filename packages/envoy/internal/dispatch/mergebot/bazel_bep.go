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
)

const (
	BazelBEPArtifact = "bazel-bep"
	BazelBEPFile     = "bep.json"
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
		Completed *struct{ Label, Aspect string } `json:"targetCompleted"`
	}
	Summary   *bazelTestSummary `json:"testSummary"`
	Completed *struct{ Success bool }
	Aborted   *struct{}
}

// FailedTargetsFromBEP keeps labels for failed tests or failed target builds.
// Without source inputs, the labels cannot name a member or clear the group.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	summaries := map[string]string{}
	var failedBuilds map[string]struct{}
	var buildFailure bool
	run, err := scanBazelBEP[bazelFailedTargetEvent](r, func(event *bazelFailedTargetEvent) error {
		event.Summary.record(event.ID.Summary, summaries)
		if event.Finished != nil {
			buildFailure = event.Finished.ExitCode.Name == "BUILD_FAILURE"
		}
		// Bazel omits success when false. Require the actual completion payload,
		// not an aspect, a failed action, or the ID of an unfinished target.
		if id := event.ID.Completed; id != nil && id.Aspect == "" && event.Aborted == nil && event.Completed != nil && !event.Completed.Success {
			label := strings.TrimPrefix(id.Label, "@@")
			if _, valid := bazelLabelPackage(label); valid {
				if failedBuilds == nil {
					failedBuilds = map[string]struct{}{}
				}
				failedBuilds[label] = struct{}{}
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
	switch {
	case run.Command == "test" && run.ExitCode == 3:
		for label, status := range summaries {
			switch status {
			case "FAILED", "FLAKY", "TIMEOUT":
				file.Targets = append(file.Targets, FailedTarget{Label: label, Status: status})
			}
		}
	case (run.Command == "test" || run.Command == "build") && run.ExitCode == 1 && buildFailure:
		for label := range failedBuilds {
			file.Targets = append(file.Targets, FailedTarget{Label: label, Status: "FAILED_TO_BUILD"})
		}
	}
	if len(file.Targets) == 0 {
		return nil, nil
	}
	slices.SortFunc(file.Targets, func(a, b FailedTarget) int { return strings.Compare(a.Label, b.Label) })
	return file, nil
}

func bazelLabelPackage(label string) (string, bool) {
	local, ok := strings.CutPrefix(label, "//")
	pkg, target, split := strings.Cut(local, ":")
	return pkg, ok && split && target != "" && (pkg == "" || (pkg != "." && !strings.HasPrefix(pkg, "../") && !strings.HasPrefix(pkg, "/") && path.Clean(pkg) == pkg))
}
