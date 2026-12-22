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

// ReadBazelBEP reads one invocation without keeping its command-line, output paths or other events.
func ReadBazelBEP(r io.Reader) (BazelRun, error) {
	stream := &io.LimitedReader{R: r, N: BazelBEPMaxBytes + 1}
	scan := bufio.NewScanner(stream)
	scan.Buffer(nil, 8<<20)
	out := BazelRun{Summaries: map[string]string{}}
	var finished, ended bool
	for scan.Scan() {
		var event struct {
			ID struct {
				Summary *struct{ Label string } `json:"testSummary"`
			}
			Started  *struct{ Command string }
			Finished *struct {
				ExitCode *struct {
					Code int
					Name string
				}
			}
			Summary     *struct{ OverallStatus string } `json:"testSummary"`
			LastMessage bool
		}
		if ended || json.Unmarshal(scan.Bytes(), &event) != nil {
			return BazelRun{}, fmt.Errorf("%w: invalid event or data after lastMessage", ErrIncompleteBazelBEP)
		}
		if event.Started != nil {
			if out.Command != "" || event.Started.Command == "" {
				return BazelRun{}, fmt.Errorf("%w: invalid invocation start", ErrIncompleteBazelBEP)
			}
			out.Command = event.Started.Command
		}
		if event.Finished != nil {
			if finished || event.Finished.ExitCode == nil || event.Finished.ExitCode.Name == "" {
				return BazelRun{}, fmt.Errorf("%w: invalid invocation finish", ErrIncompleteBazelBEP)
			}
			if code := event.Finished.ExitCode; (code.Name == "SUCCESS") != (code.Code == 0) {
				return BazelRun{}, fmt.Errorf("%w: contradictory exit code", ErrIncompleteBazelBEP)
			}
			finished, out.ExitCode = true, event.Finished.ExitCode.Code
		}
		if event.Summary != nil && event.ID.Summary != nil {
			label := strings.TrimPrefix(event.ID.Summary.Label, "@@")
			_, valid := bazelLabelPackage(label)
			if valid {
				// An additional configuration's pass cannot erase an observed failure.
				if prior, seen := out.Summaries[label]; !seen || prior == "PASSED" {
					out.Summaries[label] = event.Summary.OverallStatus
				}
			}
		}
		ended = event.LastMessage
	}
	if err := scan.Err(); err != nil {
		return BazelRun{}, fmt.Errorf("%w: %v", ErrIncompleteBazelBEP, err)
	}
	if stream.N == 0 || out.Command == "" || !finished || !ended {
		return BazelRun{}, ErrIncompleteBazelBEP
	}
	return out, nil
}

// FailedTargetsFromBEP records failed tests for the operator. Without their input files, a
// matching label cannot identify whether a member's change broke the test.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	run, err := ReadBazelBEP(r)
	if err != nil {
		return nil, err
	}
	if run.Command != "test" || run.ExitCode != 3 {
		return nil, nil
	}
	file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true}
	for label, status := range run.Summaries {
		switch status {
		case "FAILED", "FLAKY", "TIMEOUT":
			file.Targets = append(file.Targets, FailedTarget{Label: label, Status: status})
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
