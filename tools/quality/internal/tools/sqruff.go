package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// SqruffVersion is the sqruff release the report runs, which `sqruff --version` must print.
const SqruffVersion = "0.44.0"

// SqruffImage is the CI package's copy of sqruff 0.44.0's official image
// (ghcr.io/quarylabs/sqruff:v0.44.0, for linux/amd64 and linux/arm64), by digest: the row of
// .github/ci-images.yaml that copies it.
const SqruffImage = "ghcr.io/cybermonklabs/legion/ci@sha256:15cd95b80257f7561f3382c8d08333de5992ec99ddfb0d079f51e630bfef3639"

// sqruffConfig is sqruff's configuration file, which the report reads from the base.
const sqruffConfig = ".sqruff"

// sqruff lints the files of the sql class, each one alone.
type sqruff struct {
	image string // what docker runs when docker is on PATH
}

// NewSqruff is the sqruff adapter: SqruffImage through docker when docker is on PATH, else the
// sqruff on PATH.
func NewSqruff() run.Tool { return sqruff{image: SqruffImage} }

func (sqruff) Name() string       { return census.Sqruff }
func (sqruff) Triggers() []string { return nil }
func (sqruff) Configs() []string  { return []string{sqruffConfig} }

// Plan has no units: sqruff reads each changed file alone, so a side reads only its own files.
func (sqruff) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Pin: SqruffVersion}, nil
}

// Run lints the side's files under its root with the base's .sqruff.
func (s sqruff) Run(ctx context.Context, env run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	configPath, err := env.Config(sqruffConfig)
	if err != nil {
		return run.Result{}, err
	}
	config, err := filepath.Abs(configPath)
	if err != nil {
		return run.Result{}, err
	}
	// Checked before docker mounts its directory: docker makes a missing source as root.
	if _, err := os.Stat(config); err != nil {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("sqruff's configuration %s: %v", sqruffConfig, err)}
	}
	docker := onPath("docker")

	name, args := sqruffVersionCommand(docker, s.image)
	out, err := command(ctx, side.Root, nil, name, args...)
	if err != nil {
		return run.Result{}, err
	}
	version, err := sqruffVersion(out)
	if err != nil {
		return run.Result{}, err
	}

	name, args = sqruffCommand(docker, s.image, side.Root, config, side.Files)
	out, err = command(ctx, side.Root, nil, name, args...)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := sqruffParse(out, side.Files)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

// sqruffCommand is the program and arguments that lint files, repository-relative paths under the
// absolute directory root, with the absolute configuration file config: image through docker, with
// root mounted at /repo and config's directory at /cfg, when docker is set; else sqruff itself,
// run in root. The paths follow `--`, so sqruff reads each one as a path, whatever its characters.
func sqruffCommand(docker bool, image, root, config string, files []string) (string, []string) {
	if !docker {
		return "sqruff", sqruffLintArgs(config, files)
	}
	args := []string{"run", "--rm", "--mount", DockerMount(root, "/repo"), "--mount", DockerMount(filepath.Dir(config), "/cfg"), "-w", "/repo", image}
	return "docker", append(args, sqruffLintArgs("/cfg/"+filepath.Base(config), files)...)
}

// sqruffLintArgs is sqruff's own arguments. --ignore-local-config keeps it from reading a
// configuration file it finds in the tree, and --parsing-errors makes it report what it cannot
// parse: without it, sqruff lints an unparsable statement as clean.
func sqruffLintArgs(config string, files []string) []string {
	args := []string{"--ignore-local-config", "--config", config, "lint", "--parsing-errors", "--format", "json", "--"}
	return append(args, files...)
}

// sqruffVersionCommand is the program and arguments that print sqruff's version.
func sqruffVersionCommand(docker bool, image string) (string, []string) {
	if !docker {
		return "sqruff", []string{"--version"}
	}
	return "docker", []string{"run", "--rm", image, "--version"}
}

// sqruffVersion reads the version that `sqruff --version` printed: "sqruff 0.44.0".
func sqruffVersion(out output) (string, error) {
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("sqruff --version exited %d: %s", out.Exit, proc.LastLines(string(out.Stderr), 20))}
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out.Stdout)), "sqruff "), nil
}

// sqruffDiagnostic is one entry of sqruff's JSON output.
type sqruffDiagnostic struct {
	Range struct {
		Start struct {
			Line int `json:"line"` // 1-based
		} `json:"start"`
	} `json:"range"`
	Message string  `json:"message"`
	Code    *string `json:"code"`
}

// sqruffUnreadCodes are the codes sqruff 0.44.0 gives a diagnostic that no lint rule made
// (crates/lib-core/src/errors.rs): LXR, a lexer's error, and TMP, a templater's. A parse error,
// "Unparsable section" or an unmatched bracket, has no code at all. Each is SQL sqruff did not
// read, and leaves the rest of the statement or the file unlinted.
var sqruffUnreadCodes = map[string]bool{"LXR": true, "TMP": true}

// sqruffParse turns what `sqruff lint --format json` printed over files into findings. Its output
// is one JSON object from each path to that file's diagnostics. Exit 0 (no finding) or 1 (a
// finding) is a result; any other exit, an output that does not parse, a file of files that is not
// a key of the output, and a diagnostic that no rule made are each *run.Unreadable.
func sqruffParse(out output, files []string) ([]diag.Finding, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("sqruff exited %d: %s", out.Exit, proc.LastLines(string(out.Stderr), 20))}
	}
	var byPath map[string][]sqruffDiagnostic
	if err := json.Unmarshal(out.Stdout, &byPath); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("sqruff's output does not parse as JSON (%v): %s", err, proc.LastLines(string(out.Stderr), 20))}
	}
	var missing []string
	for _, f := range files {
		if _, ok := byPath[f]; !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return nil, &run.Unreadable{Reason: "left out of sqruff's output: " + strings.Join(missing, ", ")}
	}

	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var findings []diag.Finding
	var unread []string
	for _, p := range paths {
		for _, d := range byPath[p] {
			if d.Code == nil || sqruffUnreadCodes[*d.Code] {
				unread = append(unread, fmt.Sprintf("%s:%d %s", p, d.Range.Start.Line, d.Message))
				continue
			}
			findings = append(findings, diag.Finding{Tool: census.Sqruff, Rule: *d.Code, Path: p, Line: d.Range.Start.Line, Message: d.Message})
		}
	}
	if len(unread) > 0 {
		return nil, &run.Unreadable{Reason: "sqruff could not read: " + strings.Join(unread, "; ")}
	}
	return findings, nil
}
