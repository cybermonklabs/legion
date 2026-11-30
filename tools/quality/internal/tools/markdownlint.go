package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

type markdownlintTool struct{}

// markdownlintVersion is the markdownlint-cli2 of tools/quality/npm/package.json.
const markdownlintVersion = "0.24.2"

// markdownlintConfig is markdownlint's configuration, which the report reads from the base.
const markdownlintConfig = ".markdownlint.jsonc"

// NewMarkdownlint reports the changed Markdown files using the base's rules in an isolated tree.
func NewMarkdownlint() run.Tool { return markdownlintTool{} }

func (markdownlintTool) Name() string       { return census.Markdownlint }
func (markdownlintTool) Triggers() []string { return nil }
func (markdownlintTool) Configs() []string  { return []string{markdownlintConfig} }
func (markdownlintTool) Plan(_ context.Context, _ run.Env, _, _ []string, whole bool) (run.Plan, error) {
	return run.Plan{Pin: markdownlintVersion, Whole: whole}, nil
}

func (markdownlintTool) Run(ctx context.Context, env run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	npm, err := NpmTools(ctx, env)
	if err != nil {
		return run.Result{}, err
	}
	root, report, err := markdownlintTree(env, side, npm)
	if err != nil {
		return run.Result{}, err
	}
	args := make([]string, 1, len(side.Files)+1)
	args[0] = filepath.Join(npm, "node_modules", "markdownlint-cli2", "markdownlint-cli2-bin.mjs")
	for _, path := range side.Files {
		args = append(args, ":"+path)
	}
	out, err := command(ctx, root, nil, "bun", args...)
	if err != nil {
		return run.Result{}, err
	}
	if out.Exit != 0 && out.Exit != 1 {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("markdownlint exited %d: %s", out.Exit, proc.LastLines(string(out.Stderr), 20))}
	}
	data, err := os.ReadFile(report)
	if err != nil {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("markdownlint output: %v", err)}
	}
	result, err := markdownlintParse(out, data, root)
	result.Inputs = len(side.Files)
	return result, err
}

// markdownlintTree copies only the selected files and base rules. The CLI discovers configuration
// beside its inputs even when passed --config, so running it in either source tree is not safe.
func markdownlintTree(env run.Env, side run.Side, npm string) (string, string, error) {
	root := filepath.Join(env.Temp, "markdownlint-"+side.Name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", "", err
	}
	for _, path := range side.Files {
		data, err := os.ReadFile(filepath.Join(side.Root, filepath.FromSlash(path)))
		if err != nil {
			return "", "", &run.Unreadable{Reason: fmt.Sprintf("markdownlint input %s: %v", path, err)}
		}
		dst := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return "", "", err
		}
	}
	configPath, err := env.Config(markdownlintConfig)
	if err != nil {
		return "", "", err
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		return "", "", &run.Unreadable{Reason: fmt.Sprintf("markdownlint configuration: %v", err)}
	}
	if err := os.WriteFile(filepath.Join(root, markdownlintConfig), config, 0o644); err != nil {
		return "", "", err
	}
	report := filepath.Join(env.Temp, "markdownlint-"+side.Name+".json")
	cli := struct {
		OutputFormatters [][]any  `json:"outputFormatters"`
		ModulePaths      []string `json:"modulePaths"`
		NoProgress       bool     `json:"noProgress"`
	}{OutputFormatters: [][]any{{"markdownlint-cli2-formatter-json", map[string]string{"name": report}}}, ModulePaths: []string{filepath.Join(npm, "node_modules")}, NoProgress: true}
	data, err := json.Marshal(cli)
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(root, ".markdownlint-cli2.jsonc"), data, 0o644); err != nil {
		return "", "", err
	}
	return root, report, nil
}

var markdownlintBanner = regexp.MustCompile(`(?m)^markdownlint-cli2 v([^\s]+)`)

func markdownlintParse(out output, data []byte, root string) (run.Result, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("markdownlint exited %d: %s", out.Exit, proc.LastLines(string(out.Stderr), 20))}
	}
	version := markdownlintBanner.FindSubmatch(out.Stdout)
	if len(version) != 2 {
		return run.Result{}, &run.Unreadable{Reason: "markdownlint output has no version banner"}
	}
	var items []struct {
		FileName        string   `json:"fileName"`
		LineNumber      int      `json:"lineNumber"`
		RuleNames       []string `json:"ruleNames"`
		RuleDescription string   `json:"ruleDescription"`
		ErrorDetail     string   `json:"errorDetail"`
	}
	if err := json.Unmarshal(data, &items); err != nil {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("markdownlint JSON: %v", err)}
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return run.Result{}, &run.Unreadable{Reason: "markdownlint JSON is null, not a findings array"}
	}
	result := run.Result{Version: string(version[1])}
	for _, item := range items {
		if item.FileName == "" || item.LineNumber < 1 || len(item.RuleNames) == 0 || item.RuleNames[0] == "" || item.RuleDescription == "" {
			return run.Result{}, &run.Unreadable{Reason: "markdownlint JSON has an incomplete finding"}
		}
		path := item.FileName
		if filepath.IsAbs(path) {
			var err error
			path, err = filepath.Rel(root, path)
			if err != nil {
				return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("markdownlint path: %v", err)}
			}
		}
		message := item.RuleDescription
		if item.ErrorDetail != "" {
			message += ": " + item.ErrorDetail
		}
		result.Findings = append(result.Findings, diag.Finding{Tool: census.Markdownlint, Rule: item.RuleNames[0], Path: filepath.ToSlash(path), Line: item.LineNumber, Message: message})
	}
	return result, nil
}
