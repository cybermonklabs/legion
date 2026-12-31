package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	BazelBEPArtifact = "bazel-bep"
	BazelBEPFile     = "bep.json"
	BazelOOMFile     = "oom-kills.json"
	BazelBEPMaxBytes = 512 << 20
	BazelBuildStep   = "Build and test"
)

var ErrIncompleteBazelBEP = errors.New("Bazel event stream is incomplete")

// BazelBEPFrame is the part of each event that describes the invocation's bounds.
type BazelBEPFrame struct {
	Started *struct {
		UUID            string
		Command         string
		StartTime       json.RawMessage
		StartTimeMillis json.RawMessage
	}
	Finished *struct {
		ExitCode *struct {
			Code int
			Name string
		}
	}
	LastMessage bool
}

func (f *BazelBEPFrame) frame() *BazelBEPFrame { return f }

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
	BazelBEPFrame
	CommandLine *BazelCommandLine `json:"structuredCommandLine"`
}

// ReadBazelBEPCommandLines lets callers describe an aborted invocation without treating it as complete.
func ReadBazelBEPCommandLines(r io.Reader, visit func(*BazelCommandLine) error) (BazelInvocation, error) {
	return ScanBazelBEP[bazelCommandLineEvent](r, func(event *bazelCommandLineEvent) error {
		if event.CommandLine == nil {
			return nil
		}
		return visit(event.CommandLine)
	})
}

type BazelTestSummary struct{ OverallStatus string }

// ScanBazelBEP decodes the frame and the caller's projection together, without reparsing events.
func ScanBazelBEP[T any, P interface {
	*T
	frame() *BazelBEPFrame
}](r io.Reader, visit func(P) error) (BazelInvocation, error) {
	stream := &io.LimitedReader{R: r, N: BazelBEPMaxBytes + 1}
	scan := bufio.NewScanner(stream)
	scan.Buffer(nil, 8<<20)
	var out BazelInvocation
	var finished, ended bool
	for scan.Scan() {
		var payload *T
		if ended || json.Unmarshal(scan.Bytes(), &payload) != nil || payload == nil {
			return BazelInvocation{}, fmt.Errorf("%w: invalid event or data after lastMessage", ErrIncompleteBazelBEP)
		}
		event := P(payload)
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

// ValidBazelLabel accepts only a target in the local repository.
func ValidBazelLabel(label string) bool {
	local, ok := strings.CutPrefix(label, "//")
	pkg, target, split := strings.Cut(local, ":")
	return ok && split && target != "" && (pkg == "" || (pkg != "." && !strings.HasPrefix(pkg, "../") && !strings.HasPrefix(pkg, "/") && path.Clean(pkg) == pkg))
}
