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
// PATH.
const ShellCheckImage = "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"

// shellcheckVersion is the version ShellCheckImage holds, which `shellcheck --version` must print.
// The error gate, //.github/scripts:shellcheck_changed, holds its declared ShellCheck (the
// release .github/ci-tools.yaml's shellcheck row pins) to this line too, so CI runs one ShellCheck
// release in the report and in the gate.
const shellcheckVersion = "0.11.0"

// The limits of ShellCheck's container. ShellCheck runs on one core. One process holds the
// memory of every file it read, so the container runs one process for each file, as the error
// gate (.github/scripts/shellcheck-changed.sh) does; the largest shell files here still take
// gigabytes each, so the cap holds the largest file and stops one that would take the runner's
// memory, as a FAILED row that says why.
const (
	shellcheckCPUs   = "1"
	shellcheckMemory = "8g"
)

// shellcheckLoop is the program sh runs, in ShellCheck's container or on this machine, with the
// severity and then the files as its arguments: one ShellCheck process for each file, each
// followed by a line {"status":N} that holds that process's exit status.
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
	docker := onPath("docker")
	version, err := shellcheckVersionAt(ctx, side.Root, docker)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := shellcheckRun(ctx, side.Root, docker, side.Files, "style")
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

// ShellCheck runs ShellCheck over files, paths relative to root, at severity (error, warning, info
// or style), with no .shellcheckrc, one process for each file (shellcheckLoop): in one container
// of ShellCheckImage, of shellcheckCPUs and shellcheckMemory, when docker is on PATH, else with
// the shellcheck on PATH, which it first holds to shellcheckVersion (the image is pinned by its
// digest). Its findings carry no anchor. A version off the pin, a file whose process exited other
// than 0 or 1 (137 named as the memory cap), and an output that does not parse or holds no
// comments list, are each a *run.Unreadable; a failure of one file's process names that file. The
// replay of the error gate runs it.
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

// shellcheckVersionAt is the version `shellcheck --version` prints, run in root by adapterCommand
// with shellcheckCommand's arguments.
func shellcheckVersionAt(ctx context.Context, root string, docker bool) (string, error) {
	out, err := adapterCommand(ctx, root, docker, "shellcheck", shellcheckCommand(root, docker, "shellcheck", []string{"--version"})...)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("shellcheck --version exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return shellcheckVersionOf(out.Stdout)
}

// shellcheckRun runs shellcheckLoop over files at severity in root, as adapterCommand runs sh
// there with shellcheckCommand's arguments, and reads its output with shellcheckEachParse.
func shellcheckRun(ctx context.Context, root string, docker bool, files []string, severity string) ([]diag.Finding, error) {
	out, err := adapterCommand(ctx, root, docker, "sh", shellcheckCommand(root, docker, "sh", append([]string{"-c", shellcheckLoop, "sh", severity}, files...))...)
	if err != nil {
		return nil, err
	}
	return shellcheckEachParse(out, files)
}

// shellcheckEachParse reads what shellcheckLoop printed for files: for each file in order, its
// json1 output (none when ShellCheck could not start on it) and then {"status":N}. Each file's
// output and status are read as shellcheckParse reads one process's. A file it refuses (named),
// a loop that exited other than 0, and an answer for another count of files are each a
// *run.Unreadable.
func shellcheckEachParse(out output, files []string) ([]diag.Finding, error) {
	if out.Exit != 0 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's loop exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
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
			return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's loop answered for more than the %d files it was given", len(files))}
		}
		found, err := shellcheckParse(output{Stdout: stdout, Stderr: out.Stderr, Exit: *status.Status})
		if err != nil {
			unread = append(unread, files[done]+": "+err.Error())
		}
		findings = append(findings, found...)
		stdout = nil
		done++
	}
	if done != len(files) {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("shellcheck's loop answered for %d of %d files: %s", done, len(files), lastLines(out.Stderr, 20))}
	}
	if len(unread) > 0 {
		return nil, &run.Unreadable{Reason: strings.Join(unread, "; ")}
	}
	return findings, nil
}

// shellcheckCommand is the arguments adapterCommand runs program with in the tree root: with
// docker, the options, image and arguments of dockerRun's container of ShellCheckImage, program
// its entrypoint and root mounted as its working directory; else args for program on PATH.
func shellcheckCommand(root string, docker bool, program string, args []string) []string {
	if !docker {
		return args
	}
	return append([]string{
		"--cpus", shellcheckCPUs, "--memory", shellcheckMemory, "--mount", DockerMount(root, "/repo"), "-w", "/repo",
		"--entrypoint", program, ShellCheckImage,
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
