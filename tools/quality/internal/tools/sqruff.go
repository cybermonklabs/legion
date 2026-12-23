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
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// SqruffVersion is the sqruff release the report runs, which `sqruff --version` must print.
const SqruffVersion = "0.44.0"

// SqruffImage is the CI package's copy of sqruff 0.44.0's official image
// (ghcr.io/quarylabs/sqruff:v0.44.0, for linux/amd64 and linux/arm64), by digest: the row of
// .github/ci-images.yaml that copies it.
const SqruffImage = "ghcr.io/cybermonklabs/legion/ci@sha256:15cd95b80257f7561f3382c8d08333de5992ec99ddfb0d079f51e630bfef3639"

const sqruffConfig = ".sqruff"

type sqruff struct {
	image string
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
	if _, err := os.Stat(config); err != nil {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("sqruff's configuration %s: %v", sqruffConfig, err)}
	}
	docker := onPath("docker")

	out, err := adapterCommand(ctx, side.Root, docker, "sqruff", sqruffVersionCommand(docker, s.image)...)
	if err != nil {
		return run.Result{}, err
	}
	version, err := sqruffVersion(out)
	if err != nil {
		return run.Result{}, err
	}

	out, err = adapterCommand(ctx, side.Root, docker, "sqruff", sqruffCommand(docker, s.image, side.Root, config, side.Files)...)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := sqruffParse(out, side.Files)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

func sqruffCommand(docker bool, image, root, config string, files []string) []string {
	if !docker {
		return sqruffLintArgs(config, files)
	}
	args := []string{"--mount", DockerMount(root, "/repo"), "--mount", DockerMount(filepath.Dir(config), "/cfg"), "-w", "/repo", image}
	return append(args, sqruffLintArgs("/cfg/"+filepath.Base(config), files)...)
}

func sqruffLintArgs(config string, files []string) []string {
	args := []string{"--ignore-local-config", "--config", config, "lint", "--parsing-errors", "--format", "json", "--"}
	return append(args, files...)
}

func sqruffVersionCommand(docker bool, image string) []string {
	if !docker {
		return []string{"--version"}
	}
	return []string{image, "--version"}
}

func sqruffVersion(out output) (string, error) {
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("sqruff --version exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out.Stdout)), "sqruff "), nil
}

type sqruffDiagnostic struct {
	Range struct {
		Start struct {
			Line int `json:"line"`
		} `json:"start"`
	} `json:"range"`
	Message string  `json:"message"`
	Code    *string `json:"code"`
}

var sqruffUnreadCodes = map[string]bool{"LXR": true, "TMP": true}

func sqruffParse(out output, files []string) ([]diag.Finding, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("sqruff exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var byPath map[string][]sqruffDiagnostic
	if err := json.Unmarshal(out.Stdout, &byPath); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("sqruff's output does not parse as JSON (%v): %s", err, lastLines(out.Stderr, 20))}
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
