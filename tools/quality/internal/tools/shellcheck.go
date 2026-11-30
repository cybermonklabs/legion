package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// The limits of ShellCheck's container. ShellCheck runs on one core. One process holds the
// memory of every file it read, so the container runs one process for each file, as the lint
// job's error gate does; the largest shell files here still take gigabytes each
// (.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate), so the cap
// holds the largest file and stops one that would take the runner's memory, as a FAILED row that
// says why.
const (
	shellcheckCPUs   = "1"
	shellcheckMemory = "8g"
)

// shellcheckLoop is the program ShellCheck's container runs, with the severity and then the files
// as its arguments: one ShellCheck process for each file, each followed by a line {"status":N}
// that holds that process's exit status.
const shellcheckLoop = `s=$1; shift; for f; do shellcheck --norc --severity="$s" --format=json1 -- "$f"; printf '\n{"status":%d}\n' "$?"; done`

// shellcheckTool is ShellCheck over the changed shell files of each side, at every severity.
type shellcheckTool struct{}

// NewShellCheck returns the ShellCheck adapter.
func NewShellCheck() run.Tool { return shellcheckTool{} }

func (shellcheckTool) Name() string       { return census.ShellCheck }
func (shellcheckTool) Triggers() []string { return nil }
func (shellcheckTool) Configs() []string  { return nil }

// Plan has no units: ShellCheck reads each side's changed files alone.
func (shellcheckTool) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Pin: shellcheckVersion}, nil
}

// Run reads the version, then runs ShellCheck at style severity, every finding, over the side's
// files. Inputs is the file count. Execute holds the version to the plan's pin.
func (shellcheckTool) Run(ctx context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	root, err := filepath.Abs(side.Root)
	if err != nil {
		return run.Result{}, err
	}
	docker := onPath("docker")
	version, err := shellcheckVersionAt(ctx, root, docker)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := shellcheckRun(ctx, root, docker, side.Files, "style")
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

// ShellCheck runs ShellCheck over files, paths relative to root, at severity (error, warning, info
// or style), with no .shellcheckrc, one process for each file: ShellCheckImage in one container
// of shellcheckCPUs and shellcheckMemory when docker is on PATH, else the shellcheck on PATH, which
// it first holds to shellcheckVersion (the image is pinned by its digest). Its findings carry no
// anchor. A version off the pin, a file whose process exited other than 0 or 1 (137 named as the
// memory cap), and an output that does not parse or holds no comments list, are each
// *run.Unreadable that names the file. The replay of the lint job's error gate runs it.
func ShellCheck(ctx context.Context, root string, files []string, severity string) ([]diag.Finding, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	docker := onPath("docker")
	if !docker {
		version, err := shellcheckVersionAt(ctx, root, false)
		if err != nil {
			return nil, err
		}
		if version != shellcheckVersion {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("the shellcheck on PATH is %s, not the pin %s", version, shellcheckVersion)}
		}
	}
	return shellcheckRun(ctx, root, docker, files, severity)
}

// shellcheckVersionAt is the version `shellcheck --version` prints, run as shellcheckCommand runs
// it in root.
func shellcheckVersionAt(ctx context.Context, root string, docker bool) (string, error) {
	name, args := shellcheckCommand(root, docker, []string{"--version"})
	out, err := command(ctx, root, nil, name, args...)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("shellcheck --version exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return shellcheckVersionOf(out.Stdout)
}

// shellcheckRun runs ShellCheck over files at severity in root, one process for each file: one
// container of ShellCheckImage that runs shellcheckLoop when docker is true, else one shellcheck
// command for each file.
func shellcheckRun(ctx context.Context, root string, docker bool, files []string, severity string) ([]diag.Finding, error) {
	if docker {
		name, args := shellcheckEachCommand(root, severity, files)
		out, err := command(ctx, root, nil, name, args...)
		if err != nil {
			return nil, err
		}
		return shellcheckEachParse(out, files)
	}
	var findings []diag.Finding
	for _, f := range files {
		name, args := shellcheckCommand(root, false, shellcheckArgs(severity, []string{f}))
		out, err := command(ctx, root, nil, name, args...)
		if err != nil {
			return nil, err
		}
		found, err := shellcheckParse(out)
		if err != nil {
			return nil, ofFile(f, err)
		}
		findings = append(findings, found...)
	}
	return findings, nil
}

// shellcheckEachCommand is the docker command that runs shellcheckLoop over files at severity in
// a container of ShellCheckImage, root mounted as its working directory.
func shellcheckEachCommand(root, severity string, files []string) (string, []string) {
	return "docker", append([]string{
		"run", "--rm", "--cpus", shellcheckCPUs, "--memory", shellcheckMemory, "--mount", DockerMount(root, "/repo"), "-w", "/repo",
		"--entrypoint", "sh", ShellCheckImage, "-c", shellcheckLoop, "sh", severity,
	}, files...)
}

// shellcheckEachParse reads what shellcheckLoop printed for files: for each file in order, its
// json1 output (none when ShellCheck could not start on it) and then {"status":N}. Each file's
// output and status are read as shellcheckParse reads one process's; a file it refuses, a
// container that exited other than 0, and an answer for another count of files are each
// *run.Unreadable.
func shellcheckEachParse(out output, files []string) ([]diag.Finding, error) {
	if out.Exit != 0 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's container exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	dec := json.NewDecoder(bytes.NewReader(out.Stdout))
	var findings []diag.Finding
	var unread []string
	var stdout json.RawMessage
	done := 0
	for {
		var value json.RawMessage
		if err := dec.Decode(&value); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's output does not parse after %d of %d files: %v", done, len(files), err)}
		}
		var status struct {
			Status *int `json:"status"`
		}
		if json.Unmarshal(value, &status) != nil || status.Status == nil {
			stdout = value
			continue
		}
		if done == len(files) {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's container answered for more than the %d files it was given", len(files))}
		}
		found, err := shellcheckParse(output{Stdout: stdout, Stderr: out.Stderr, Exit: *status.Status})
		if err != nil {
			unread = append(unread, ofFile(files[done], err).Error())
		}
		findings = append(findings, found...)
		stdout = nil
		done++
	}
	if done != len(files) {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's container answered for %d of %d files: %s", done, len(files), lastLines(out.Stderr, 20))}
	}
	if len(unread) > 0 {
		return nil, &run.Unreadable{Reason: strings.Join(unread, "; ")}
	}
	return findings, nil
}

// ofFile names the file f in err, a *run.Unreadable of one ShellCheck process.
func ofFile(f string, err error) error {
	var unreadable *run.Unreadable
	if errors.As(err, &unreadable) {
		return &run.Unreadable{Reason: f + ": " + unreadable.Reason}
	}
	return fmt.Errorf("%s: %w", f, err)
}

// shellcheckArgs are ShellCheck's arguments over files at severity: no .shellcheckrc, JSON, and
// each path after -- as one argument, which no shell expands.
func shellcheckArgs(severity string, files []string) []string {
	return append([]string{"--norc", "--severity=" + severity, "--format=json1", "--"}, files...)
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
