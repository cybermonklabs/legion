package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// ShellCheckImage is the copy of the actionlint image that .github/ci-images.yaml pins, which
// holds ShellCheck 0.11.0 for linux/amd64 and linux/arm64. The report runs it when docker is on
// PATH, so CI runs the one ShellCheck that the lint job's error gate runs.
const ShellCheckImage = "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"

// shellcheckVersion is the version ShellCheckImage holds, which `shellcheck --version` must print.
const shellcheckVersion = "0.11.0"

// The limits of ShellCheck's container. ShellCheck runs on one core; its largest file in this
// repository took 4.0 GB alone, and one process over all 528 shell files took 18.6 GB, so 8g
// holds a change of many files and stops one that would take the runner's memory, as a FAILED
// row that says why.
const (
	shellcheckCPUs   = "1"
	shellcheckMemory = "8g"
)

// shellcheckTool is ShellCheck over the changed shell files of each side, at every severity.
type shellcheckTool struct{}

// NewShellCheck returns the ShellCheck adapter.
func NewShellCheck() run.Tool { return shellcheckTool{} }

func (shellcheckTool) Name() string       { return census.ShellCheck }
func (shellcheckTool) Pin() string        { return shellcheckVersion }
func (shellcheckTool) Classes() []string  { return []string{"shell"} }
func (shellcheckTool) Triggers() []string { return nil }
func (shellcheckTool) Configs() []string  { return nil }

// Plan has no units: ShellCheck reads each side's changed files alone.
func (shellcheckTool) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{}, nil
}

// Run runs ShellCheck over the side's files, in ShellCheckImage when docker is on PATH, else the
// shellcheck on PATH. Inputs is the file count.
func (shellcheckTool) Run(ctx context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	root, err := filepath.Abs(side.Root)
	if err != nil {
		return run.Result{}, err
	}
	docker := onPath("docker")
	name, args := shellcheckCommand(root, docker, []string{"--version"})
	out, err := command(ctx, root, nil, name, args...)
	if err != nil {
		return run.Result{}, err
	}
	if out.Exit != 0 {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("shellcheck --version exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	version, err := shellcheckVersionOf(out.Stdout)
	if err != nil {
		return run.Result{}, err
	}
	name, args = shellcheckCommand(root, docker, shellcheckArgs(side.Files))
	out, err = command(ctx, root, nil, name, args...)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := shellcheckParse(out)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

// shellcheckArgs are ShellCheck's arguments over files: no .shellcheckrc, every severity, JSON,
// and each path after -- as one argument, which no shell expands.
func shellcheckArgs(files []string) []string {
	return append([]string{"--norc", "--severity=style", "--format=json1", "--"}, files...)
}

// shellcheckCommand is the program and arguments that run ShellCheck with args in the tree root:
// ShellCheckImage with root mounted as its working directory when docker is true, else the
// shellcheck on PATH.
func shellcheckCommand(root string, docker bool, args []string) (string, []string) {
	if !docker {
		return "shellcheck", args
	}
	return "docker", append([]string{
		"run", "--rm", "--cpus", shellcheckCPUs, "--memory", shellcheckMemory, "--mount", DockerMount(root, "/repo"), "-w", "/repo",
		"--entrypoint", "shellcheck", ShellCheckImage,
	}, args...)
}

// shellcheckParse turns ShellCheck's json1 output into findings. An exit other than 0 (no
// finding) or 1 (findings) and an output that does not parse are each a run that could not read
// its input.
func shellcheckParse(out output) ([]diag.Finding, error) {
	switch out.Exit {
	case 0, 1:
	case 137:
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck exited 137, killed, as at its container's memory limit of %s: %s", shellcheckMemory, lastLines(out.Stderr, 20))}
	default:
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var parsed struct {
		Comments *[]struct {
			File    string `json:"file"`
			Line    int    `json:"line"`
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(out.Stdout, &parsed); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's json1 output does not parse: %v", err)}
	}
	if parsed.Comments == nil {
		return nil, &run.Unreadable{Reason: "shellcheck's json1 output holds no comments list"}
	}
	findings := make([]diag.Finding, 0, len(*parsed.Comments))
	for _, c := range *parsed.Comments {
		findings = append(findings, diag.Finding{
			Tool:    census.ShellCheck,
			Rule:    fmt.Sprintf("SC%d", c.Code),
			Path:    c.File,
			Line:    c.Line,
			Message: c.Message,
		})
	}
	return findings, nil
}

// shellcheckVersionOf reads the version of `shellcheck --version`'s "version:" line.
func shellcheckVersionOf(stdout []byte) (string, error) {
	for _, line := range strings.Split(string(stdout), "\n") {
		if version, ok := strings.CutPrefix(line, "version:"); ok {
			return strings.TrimSpace(version), nil
		}
	}
	return "", &run.Unreadable{Reason: fmt.Sprintf("shellcheck --version printed no version line: %s", lastLines(stdout, 20))}
}
