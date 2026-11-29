package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// knipPin is the Knip of tools/quality/npm/package.json.
const knipPin = "6.49.0"

// knipConfig is Knip's configuration, read from the base.
const knipConfig = "knip.jsonc"

// knip is Knip, run over the workspaces of the side's root: unused files, exports, types and
// dependencies.
type knip struct{}

// NewKnip returns the adapter of Knip.
func NewKnip() run.Tool { return knip{} }

func (knip) Name() string       { return census.Knip }
func (knip) Pin() string        { return knipPin }
func (knip) Classes() []string  { return tscClasses }
func (knip) Triggers() []string { return tscTriggers }
func (knip) Configs() []string  { return []string{knipConfig} }

// Plan reads the whole tree on both sides, since a change anywhere can leave a file or an export
// unused.
func (knip) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Whole: true}, nil
}

// Run runs Knip in the side's root with the base's configuration. Its inputs are the side's
// tracked typescript and javascript files. A side with no package.json, such as an empty base,
// has no project for Knip and installs nothing.
func (k knip) Run(ctx context.Context, env run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	if !jsPackageAt(side.Root) {
		return run.Result{Version: k.Pin()}, nil
	}
	if err := PrepareJS(ctx, side.Root); err != nil {
		return run.Result{}, err
	}
	npm, err := NpmTools(ctx, env)
	if err != nil {
		return run.Result{}, err
	}
	bin := filepath.Join(npm, "node_modules", "knip", "bin", "knip.js")
	version, err := prepareJSToolVersion(ctx, side.Root, bin)
	if err != nil {
		return run.Result{}, err
	}
	out, err := command(ctx, side.Root, nil, "bun", bin, "--config", env.Config(knipConfig), "--reporter", "json", "--no-progress")
	if err != nil {
		return run.Result{}, err
	}
	findings, err := knipParse(out)
	if err != nil {
		return run.Result{}, err
	}
	inputs, err := knipInputs(ctx, side.Root)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: inputs, Findings: findings}, nil
}

// knipItem is one entry of a category list of Knip's JSON reporter.
type knipItem struct {
	Namespace string `json:"namespace"` // the enum, class or namespace of a member
	Name      string `json:"name"`
	Line      int    `json:"line"`
}

// knipParse reads Knip's JSON reporter. Exit 0 or 1 is a result; 2 (a configuration or run error)
// and any other exit are not. Each item of each non-empty category list of each issue is a
// finding: the category is its rule, the issue's file its path, and the item's name (a member's
// with its parent, `Enum.Member`; a group of duplicates' names joined) its message and anchor.
func knipParse(out output) ([]diag.Finding, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("knip exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var doc struct {
		Issues []map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(out.Stdout, &doc); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("knip's output does not parse as JSON: %v", err)}
	}
	var findings []diag.Finding
	for _, issue := range doc.Issues {
		var file string
		if err := json.Unmarshal(issue["file"], &file); err != nil || file == "" {
			return nil, &run.Unreadable{Reason: "knip reported an issue with no file"}
		}
		categories := make([]string, 0, len(issue))
		for category := range issue {
			// owners lists the CODEOWNERS of the file, not issues.
			if category != "file" && category != "owners" {
				categories = append(categories, category)
			}
		}
		sort.Strings(categories)
		for _, category := range categories {
			var items []json.RawMessage
			if err := json.Unmarshal(issue[category], &items); err != nil {
				return nil, &run.Unreadable{Reason: fmt.Sprintf("knip's %s of %s is not a list: %v", category, file, err)}
			}
			for _, raw := range items {
				name, line, err := knipName(raw)
				if err != nil {
					return nil, &run.Unreadable{Reason: fmt.Sprintf("knip's %s of %s: %v", category, file, err)}
				}
				findings = append(findings, diag.Finding{Tool: census.Knip, Rule: category, Path: file, Line: line, Message: name, Anchor: name})
			}
		}
	}
	return findings, nil
}

// knipName is one item's name and line: an object, or a list of objects (a group of duplicate
// exports), whose names are joined and whose first line is the line.
func knipName(raw json.RawMessage) (string, int, error) {
	var group []knipItem
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		if err := json.Unmarshal(raw, &group); err != nil {
			return "", 0, err
		}
	} else {
		var one knipItem
		if err := json.Unmarshal(raw, &one); err != nil {
			return "", 0, err
		}
		group = []knipItem{one}
	}
	if len(group) == 0 {
		return "", 0, fmt.Errorf("an empty group")
	}
	names := make([]string, len(group))
	for i, item := range group {
		names[i] = item.Name
		if item.Namespace != "" {
			names[i] = item.Namespace + "." + item.Name
		}
		if names[i] == "" {
			return "", 0, fmt.Errorf("an item with no name: %s", raw)
		}
	}
	return strings.Join(names, ", "), group[0].Line, nil
}

// knipInputs counts the tracked typescript and javascript files of the tree at root.
func knipInputs(ctx context.Context, root string) (int, error) {
	out, err := command(ctx, root, nil, "git", "ls-files", "-z", "--", ":(attr:quality-class=typescript)", ":(attr:quality-class=javascript)")
	if err != nil {
		return 0, err
	}
	if out.Exit != 0 {
		return 0, fmt.Errorf("git ls-files of the typescript and javascript classes in %s exited %d: %s", root, out.Exit, lastLines(out.Stderr, 20))
	}
	return bytes.Count(out.Stdout, []byte{0}), nil
}
