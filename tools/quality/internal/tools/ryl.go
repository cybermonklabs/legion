package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

type rylTool struct{}

// rylVersion is the ryl of tools/quality/npm/package.json.
const rylVersion = "0.30.0"

// rylConfig is ryl's configuration, which the report reads from the base.
const rylConfig = ".ryl.toml"

// NewRyl reports the changed YAML files with the base's ryl configuration.
func NewRyl() run.Tool { return rylTool{} }

func (rylTool) Name() string       { return census.Ryl }
func (rylTool) Triggers() []string { return nil }
func (rylTool) Configs() []string  { return []string{rylConfig} }
func (rylTool) Plan(_ context.Context, _ run.Env, _, _ []string, whole bool) (run.Plan, error) {
	return run.Plan{Pin: rylVersion, Whole: whole}, nil
}

func (rylTool) Run(ctx context.Context, env run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	npm, err := NpmTools(ctx, env)
	if err != nil {
		return run.Result{}, err
	}
	bin := filepath.Join(npm, "node_modules", ".bin", "ryl")
	version, err := command(ctx, side.Root, nil, bin, "--version")
	if err != nil {
		return run.Result{}, err
	}
	text := strings.TrimSpace(string(version.Stdout))
	if version.Exit != 0 || !strings.HasPrefix(text, "ryl ") || len(strings.Fields(text)) != 2 {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("ryl version: exit %d, %q: %s", version.Exit, text, proc.LastLines(string(version.Stderr), 20))}
	}
	config, err := env.Config(rylConfig)
	if err != nil {
		return run.Result{}, err
	}
	args := []string{"check", "--no-cache", "-c", config, "-f", "parsable", "-o", "-", "--"}
	args = append(args, side.Files...)
	out, err := command(ctx, side.Root, nil, bin, args...)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := rylParse(out, side.Root)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: strings.TrimPrefix(text, "ryl "), Inputs: len(side.Files), Findings: findings}, nil
}

var rylLine = regexp.MustCompile(`^(.+):([0-9]+):([0-9]+): \[(warning|error)\] (.+) \(([^()]+)\)$`)

func rylParse(out output, root string) ([]diag.Finding, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("ryl exited %d: %s", out.Exit, proc.LastLines(string(out.Stderr), 20))}
	}
	for _, line := range strings.Split(string(out.Stderr), "\n") {
		if strings.HasPrefix(line, "error:") {
			return nil, &run.Unreadable{Reason: "ryl: " + line}
		}
	}
	var findings []diag.Finding
	for _, line := range strings.Split(strings.TrimRight(string(out.Stdout), "\r\n"), "\n") {
		if line == "" && len(out.Stdout) == 0 {
			break
		}
		parts := rylLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if len(parts) != 7 {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("ryl output is not parsable: %q", line)}
		}
		if parts[6] == "syntax" {
			return nil, &run.Unreadable{Reason: "ryl: " + line}
		}
		number, err := strconv.Atoi(parts[2])
		if err != nil || number < 1 {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("ryl output has an invalid line: %q", line)}
		}
		column, err := strconv.Atoi(parts[3])
		if err != nil || column < 1 {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("ryl output has an invalid column: %q", line)}
		}
		path := parts[1]
		if filepath.IsAbs(path) {
			path, err = filepath.Rel(root, path)
			if err != nil {
				return nil, &run.Unreadable{Reason: fmt.Sprintf("ryl path: %v", err)}
			}
		}
		findings = append(findings, diag.Finding{Tool: census.Ryl, Rule: parts[6], Path: filepath.ToSlash(path), Line: number, Message: parts[5]})
	}
	return findings, nil
}
