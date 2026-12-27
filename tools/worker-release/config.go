package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"golang.org/x/mod/modfile"
	"gopkg.in/yaml.v3"
)

const (
	directory = ".github/workflows/"
	release   = directory + "release.yaml"
	ordered   = directory + "release-ordered.yaml"
	worker    = directory + "worker-image.yaml"
	listener  = directory + "release-envoy-listener.yaml"
	infra     = directory + "release-envoy-infra.yaml"
)

type mapping = map[string]any

// The native archive uses the complete workspace, even for modules dropped
// from the image. Track the manifests, not unrelated source in those modules.
func archiveModules(data []byte) (map[string]bool, error) {
	work, err := modfile.ParseWork("go.work", data, nil)
	if err != nil {
		return nil, err
	}
	files := make(map[string]bool, 2*len(work.Use))
	for _, module := range work.Use {
		dir := path.Clean(module.Path)
		if path.IsAbs(dir) || dir == ".." || strings.HasPrefix(dir, "../") {
			return nil, fmt.Errorf("archive module outside checkout: %q", dir)
		}
		files[path.Join(dir, "go.mod")] = true
		files[path.Join(dir, "go.sum")] = true
	}
	return files, nil
}

var packageJobs = []string{"pi_envoy_build", "pi_legion_build", "claude_envoy_build"}
var releaseHelper = regexp.MustCompile(`\.github/scripts/[\w.-]+\.sh\b`)

func packagePaths(data []byte) ([]string, error) {
	var workflow struct {
		Env  map[string]string
		Jobs map[string]struct {
			Steps []struct{ Uses, Run string }
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		return nil, err
	}
	// A policy change can invalidate a version that is already being built,
	// but does not by itself require another image after a completed release.
	paths := []string{
		"packages/daemon/.changes/unreleased/",
		".github/scripts/release-plan.sh",
		".github/scripts/release-bump.sh",
		".github/scripts/ci-tools.sh",
		".github/scripts/repo-paths.sh",
		".github/actions/install-changie/",
		"scripts/daemon-contract.sh",
		"packages/daemon/.changie.yaml",
		"bunfig.toml", ".npmrc",
	}
	for _, job := range packageJobs {
		for _, step := range workflow.Jobs[job].Steps {
			if action, ok := strings.CutPrefix(step.Uses, "./"); ok {
				paths = append(paths, action+"/")
			}
			paths = append(paths, releaseHelper.FindAllString(step.Run, -1)...)
		}
	}
	for _, prefix := range []string{"PI_LEGION", "PI_ENVOY", "CLAUDE_ENVOY"} {
		args := strings.Fields(workflow.Env[prefix+"_VERSION_ARGS"])
		at := slices.Index(args, "--")
		if at < 0 || at == len(args)-1 {
			return nil, fmt.Errorf("missing %s package paths", prefix)
		}
		for _, p := range args[at+1:] {
			if !literal.MatchString(p) || strings.Contains(p, "*") {
				return nil, fmt.Errorf("unsupported package path %q", p)
			}
			paths = append(paths, p)
		}
	}
	return paths, nil
}

var declarations = map[string][]string{
	"MODULE.bazel":                     {"bun_toolchain", "bun", "bun_install", "codegraph_cli_deps"},
	"bazel/ci_tools.bzl":               {"ci_tools_row"},
	"bazel/images/BUILD.bazel":         {"worker_notice_sources"},
	"bazel/images/images.MODULE.bazel": {"worker_notice_sources"},
}

func configInput(name string, codex, publishing bool) func(string) ([]byte, error) {
	switch name {
	case codexTools:
		if codex {
			return codexIntegrity
		}
		return nil
	case release, ordered, ".github/ci-tools.yaml", ".github/go-release-targets.json":
	default:
		if declarations[name] == nil {
			return nil
		}
	}
	return func(ref string) ([]byte, error) {
		data, err := blob(ref, name)
		if err != nil {
			return nil, err
		}
		return projectConfig(name, data, publishing)
	}
}

func projectConfig(name string, data []byte, publishing bool) ([]byte, error) {
	switch name {
	case release, ordered:
		var wf struct {
			Env  map[string]string
			Jobs mapping
		}
		if err := yaml.Unmarshal(data, &wf); err != nil {
			return nil, err
		}
		if name == release {
			return json.Marshal(wf.Jobs["release"])
		}
		inputs := []any{wf.Jobs["plan_legion"], wf.Jobs["legion_build"], wf.Jobs["worker_image"],
			wf.Env["LEGION_VERSION_ARGS"], wf.Env["PI_ENVOY_VERSION_ARGS"], wf.Env["PI_LEGION_VERSION_ARGS"]}
		if publishing {
			inputs = append(inputs, wf.Env["CLAUDE_ENVOY_VERSION_ARGS"])
			for _, job := range packageJobs {
				inputs = append(inputs, wf.Jobs[job])
			}
		}
		return json.Marshal(inputs)
	case ".github/go-release-targets.json":
		var targets struct{ Legion []string }
		if err := json.Unmarshal(data, &targets); err != nil || len(targets.Legion) == 0 {
			return nil, fmt.Errorf("invalid Legion release targets")
		}
		return json.Marshal(targets.Legion)
	case ".github/ci-tools.yaml":
		return toolPins(data, publishing)
	}
	return noticeDeclarations(name, data)
}

func toolPins(data []byte, publishing bool) ([]byte, error) {
	var manifest struct{ Tools []map[string]string }
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	pins := map[string][]string{}
	for _, row := range manifest.Tools {
		tool := row["name"]
		packageTool := tool == "changie" || tool == "bun-linux-x64-baseline"
		if tool != "bazel" && tool != "bazelisk" && tool != "bun-linux-x64" && !(publishing && packageTool) {
			continue
		}
		if pins[tool] != nil {
			return nil, fmt.Errorf("duplicate %s", tool)
		}
		pins[tool] = []string{row["version"], row["digest"]}
		if tool == "bun-linux-x64" || tool == "bun-linux-x64-baseline" {
			pins[tool] = append(pins[tool], row["npm_package"], row["npm_member"])
		}
		if tool == "changie" {
			pins[tool] = append(pins[tool], row["primary_digest"], row["primary_member"])
		}
	}
	if pins["bazel"] == nil || pins["bazelisk"] == nil || pins["bun-linux-x64"] == nil ||
		publishing && (pins["bun-linux-x64-baseline"] == nil || len(pins["changie"]) == 0 ||
			pins["changie"][0] == "" || pins["changie"][1] == "") {
		return nil, fmt.Errorf("missing release tool pin")
	}
	return json.Marshal(pins)
}

func noticeDeclarations(name string, data []byte) ([]byte, error) {
	names := declarations[name]
	file, err := build.ParseDefault(name, data)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, stmt := range file.Stmt {
		var symbol string
		switch s := stmt.(type) {
		case *build.CallExpr:
			symbol = file.Rule(s).Name()
		case *build.DefStmt:
			symbol = s.Name
		case *build.AssignExpr:
			symbol = build.FormatString(s.LHS)
		}
		if slices.Contains(names, symbol) {
			out.WriteString(build.FormatString(stmt))
			out.WriteByte('\n')
		}
	}
	if out.Len() == 0 {
		return nil, fmt.Errorf("missing worker notice declarations")
	}
	return out.Bytes(), nil
}

var version = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var integrity = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)

func codexIntegrity(ref string) ([]byte, error) {
	pin, err := blob(ref, codexPin)
	if err != nil {
		return nil, err
	}
	first, _, _ := strings.Cut(string(pin), "\n")
	want, _, _ := strings.Cut(strings.Trim(first, " "), " ")
	if !version.MatchString(want) {
		return nil, fmt.Errorf("invalid Codex version")
	}
	tools, err := blob(ref, codexTools)
	if err != nil {
		return nil, err
	}
	// The installer scans quoted fields on physical lines, not a normalized
	// Starlark map. A duplicate match cannot supply a single usable integrity.
	var digest string
	active, found := false, false
	for line := range strings.SplitSeq(string(tools), "\n") {
		if strings.HasPrefix(line, ")") {
			active = false
		}
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == `name = "codex_linux_amd64",` {
			if found {
				return nil, fmt.Errorf("ambiguous Codex declaration")
			}
			active, found = true, true
		}
		if !active || !strings.HasPrefix(trimmed, "integrity = {") {
			continue
		}
		fields := strings.Split(line, `"`)
		for i := 1; i+2 < len(fields); i += 4 {
			if fields[i] == want && strings.TrimRight(fields[i+1], " \t") == ":" {
				if digest != "" || !integrity.MatchString(fields[i+2]) {
					return nil, fmt.Errorf("invalid or ambiguous Codex integrity for %s", want)
				}
				digest = fields[i+2]
			}
		}
	}
	if digest == "" {
		return nil, fmt.Errorf("missing Codex integrity for %s", want)
	}
	return []byte(digest), nil
}
