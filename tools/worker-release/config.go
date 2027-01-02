package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"golang.org/x/mod/modfile"
	"gopkg.in/yaml.v3"
)

const (
	directory   = ".github/workflows/"
	release     = directory + "release.yaml"
	planning    = directory + "release-plan-reserve.yaml"
	backfill    = directory + "dispatch-grant-backfill.yaml"
	versionArgs = ".github/release-version-args.json"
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

var packageJobs = []string{
	"pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build",
	"codex_envoy_build", "pi_cipher_build", "claude_code_cipher_build", "codex_cipher_build",
	"claude_code_dispatch_build", "codex_dispatch_build",
}
var releaseHelper = regexp.MustCompile(`\.github/scripts/[\w.-]+\.sh\b`)

type versionProfile struct {
	NPM             []string `json:"npm"`
	PatchPaths      []string `json:"patch_paths"`
	Paths           []string `json:"paths"`
	ContentDecision bool     `json:"content_decision"`
	PreBuild        string   `json:"pre_build"`
}

// The worker image carries the three Pi versions. Claude and Codex have
// their own packages, but a change to their plan also fences an older writer.
type releaseProfiles struct {
	Legion     versionProfile `json:"legion"`
	PiLegion   versionProfile `json:"pi_legion"`
	PiEnvoy    versionProfile `json:"pi_envoy"`
	Claude     versionProfile `json:"claude_envoy"`
	PiDispatch versionProfile `json:"pi_dispatch"`
}

type sharedReleaseProfiles struct {
	releaseProfiles
	LegionEnvoy        versionProfile `json:"legion_envoy"`
	Codex              versionProfile `json:"codex_envoy"`
	PiCipher           versionProfile `json:"pi_cipher"`
	ClaudeCodeCipher   versionProfile `json:"claude_code_cipher"`
	CodexCipher        versionProfile `json:"codex_cipher"`
	ClaudeCodeDispatch versionProfile `json:"claude_code_dispatch"`
	CodexDispatch      versionProfile `json:"codex_dispatch"`
}

//go:embed release-args.jq
var releaseArgs string

//go:embed release-workflow.yq
var normalizeWorkflow string

//go:embed release-workflow.jq
var decodeWorkflow string

func readProfiles(data []byte, workerProjection bool) (sharedReleaseProfiles, error) {
	var profiles sharedReleaseProfiles
	if !json.Valid(data) {
		return profiles, fmt.Errorf("invalid JSON in %s", versionArgs)
	}
	// Never run a filter from the revision under review. Only its manifest
	// goes to the same decoder the release workflow uses for each family.
	cmd := exec.Command("jq", "-sec", "--argjson", "report_incompatible", "true",
		"--argjson", "worker_projection", strconv.FormatBool(workerProjection), releaseArgs)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		failure := fmt.Errorf("cannot decode %s: %w", versionArgs, err)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 42 {
			return profiles, failure
		}
		return profiles, projectionReadError{failure}
	}
	if err := json.Unmarshal(out, &profiles); err != nil {
		return profiles, projectionReadError{fmt.Errorf("read decoded %s: %w", versionArgs, err)}
	}
	return profiles, nil
}

type publicationPaths struct {
	files     []string
	pathspecs [][]string
}

func packagePaths(ref string, data, policy []byte) (*publicationPaths, error) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct{ Uses, Run string }
		}
	}
	parse := exec.Command("yq", "eval-all", "-e", "-o=json", normalizeWorkflow, "-")
	parse.Stdin = bytes.NewReader(data)
	parse.Stderr = os.Stderr
	normalized, err := parse.Output()
	if err != nil {
		return nil, fmt.Errorf("cannot parse %s: %w", release, err)
	}
	decode := exec.Command("jq", "-sec", decodeWorkflow)
	decode.Stdin = bytes.NewReader(normalized)
	typed, err := decode.Output()
	if err != nil {
		return nil, fmt.Errorf("invalid jobs or steps in %s: %w", release, err)
	}
	if err := json.Unmarshal(typed, &workflow); err != nil {
		return nil, err
	}
	profiles, err := readProfiles(policy, false)
	if err != nil {
		return nil, err
	}
	// A policy change can invalidate a version that is already being built,
	// but does not by itself require another image after a completed release.
	paths := []string{
		"packages/daemon/.changes/unreleased/",
		planning,
		"tools/worker-release/release-args.jq",
		"tools/worker-release/release-workflow.jq",
		"tools/worker-release/release-workflow.yq",
		".github/scripts/release-plan.sh",
		".github/scripts/release-version-args.jq",
		".github/scripts/release-resolve-version.sh",
		".github/scripts/release-pack-decision.sh",
		".github/scripts/release-bump.sh",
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
	var specs [][]string
	for _, entry := range []struct {
		profile     versionProfile
		workerInput bool
	}{
		{profiles.Legion, false},
		{profiles.PiLegion, true},
		{profiles.PiEnvoy, true},
		{profiles.Claude, true},
		{profiles.LegionEnvoy, false},
		{profiles.PiDispatch, true},
		{profiles.Codex, false},
		{profiles.PiCipher, false},
		{profiles.ClaudeCodeCipher, false},
		{profiles.CodexCipher, false},
		{profiles.ClaudeCodeDispatch, false},
		{profiles.CodexDispatch, false},
	} {
		profile := entry.profile
		if profile.PreBuild != "" {
			paths = append(paths, profile.PreBuild)
		}
		simple := !slices.ContainsFunc(profile.Paths, func(p string) bool {
			return !literal.MatchString(p) || strings.Contains(p, "*")
		})
		if !simple {
			// Parse the family's pathspec even when its input tree is unchanged.
			args := []string{"diff-tree", "--no-commit-id", "-r", ref, ref, "--"}
			if _, err := git(append(args, profile.Paths...)...); err != nil {
				return nil, fmt.Errorf("invalid pathspec in %s: %w", versionArgs, err)
			}
		}
		if !entry.workerInput {
			continue
		}
		if simple {
			paths = append(paths, profile.Paths...)
		} else {
			specs = append(specs, profile.Paths)
		}
	}
	return &publicationPaths{files: paths, pathspecs: specs}, nil
}

var declarations = map[string][]string{
	"MODULE.bazel":                     {"bun_toolchain", "bun", "bun_install", "codegraph_cli_deps"},
	"bazel/ci_tools.bzl":               {"ci_tools_row"},
	"bazel/images/BUILD.bazel":         {"worker_notice_sources"},
	"bazel/images/images.MODULE.bazel": {"worker_notice_sources"},
}

const noticeBuild = "bazel/images/BUILD.bazel"

// A failed read cannot establish that a historical projection differs.
type projectionReadError struct{ error }

func (err projectionReadError) Unwrap() error { return err.error }

func projectionReadFailure(ref, name string, err error) error {
	failure := fmt.Errorf("read %s at %s: %w", name, ref, err)
	if name != release && name != versionArgs {
		return projectionReadError{workerInputError{failure}}
	}
	return projectionReadError{failure}
}

func projectionBlob(ref, name string) ([]byte, error) {
	data, err := blob(ref, name)
	if err != nil {
		return nil, projectionReadFailure(ref, name, err)
	}
	return data, nil
}

func configInput(name string, codex, publishing, comparedNotices bool) func(string) ([]byte, error) {
	switch name {
	case codexTools:
		if codex {
			return codexIntegrity
		}
		return nil
	case backfill:
		if !publishing {
			return nil
		}
	case release, versionArgs, ".github/ci-tools.yaml", ".github/go-release-targets.json", ".bazelrc":
	default:
		if declarations[name] == nil {
			return nil
		}
	}
	return func(ref string) ([]byte, error) {
		data, err := projectionBlob(ref, name)
		if err != nil {
			return nil, err
		}
		var ruleRepository string
		if name == "MODULE.bazel" || name == noticeBuild {
			ruleRepository, err = noticeRuleRepository(ref)
			if err != nil {
				return nil, err
			}
		}
		return projectConfig(name, data, publishing, comparedNotices, ruleRepository)
	}
}

func projectConfig(name string, data []byte, publishing, comparedNotices bool, ruleRepository string) ([]byte, error) {
	switch name {
	case versionArgs:
		profiles, err := readProfiles(data, !publishing)
		if err != nil {
			return nil, err
		}
		if !publishing {
			profiles.Claude = versionProfile{}
			return json.Marshal(profiles.releaseProfiles)
		}
		profiles.LegionEnvoy = versionProfile{}
		return json.Marshal(profiles)
	case release:
		var wf struct {
			Jobs mapping
		}
		if err := yaml.Unmarshal(data, &wf); err != nil {
			return nil, err
		}
		inputs := []any{wf.Jobs["legion_build"], wf.Jobs["worker_image"], wf.Jobs["image_source"]}
		if publishing {
			inputs = append(inputs, wf.Jobs["plan_and_reserve"])
			for _, job := range packageJobs {
				inputs = append(inputs, wf.Jobs[job])
			}
		}
		return json.Marshal(inputs)
	case backfill:
		var wf struct {
			On          mapping
			Env         mapping
			Permissions mapping
			Jobs        mapping
		}
		if err := yaml.Unmarshal(data, &wf); err != nil {
			return nil, err
		}
		return json.Marshal([]any{wf.On["workflow_call"], wf.Env, wf.Permissions,
			wf.Jobs["plan_releases"], wf.Jobs["reserve_releases"]})
	case ".github/go-release-targets.json":
		var targets struct{ Legion []string }
		if err := json.Unmarshal(data, &targets); err != nil || len(targets.Legion) == 0 {
			return nil, workerInputError{fmt.Errorf("invalid Legion release targets")}
		}
		return json.Marshal(targets.Legion)
	case ".github/ci-tools.yaml":
		return toolPins(data, publishing, comparedNotices)
	case ".bazelrc":
		return noticeBazelRC(data), nil
	}
	value, err := noticeDeclarations(name, data, ruleRepository)
	if err != nil {
		return nil, workerInputError{err}
	}
	return value, nil
}

func toolPins(data []byte, publishing, comparedNotices bool) ([]byte, error) {
	var manifest struct{ Tools []map[string]string }
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	pins := map[string][]string{}
	for _, row := range manifest.Tools {
		tool := row["name"]
		if comparedNotices && (tool == "bazel" || tool == "bazelisk") {
			continue
		}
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
	if !comparedNotices && (pins["bazel"] == nil || pins["bazelisk"] == nil) || pins["bun-linux-x64"] == nil ||
		publishing && (pins["bun-linux-x64-baseline"] == nil || len(pins["changie"]) == 0 ||
			pins["changie"][0] == "" || pins["changie"][1] == "") {
		return nil, fmt.Errorf("missing release tool pin")
	}
	return json.Marshal(pins)
}

func noticeDeclarations(name string, data []byte, repository string) ([]byte, error) {
	names := declarations[name]
	file, err := build.ParseDefault(name, data)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, stmt := range file.Stmt {
		include := false
		var symbol string
		switch s := stmt.(type) {
		case *build.LoadStmt:
			if name == noticeBuild && strings.HasPrefix(s.Module.Value, "@"+repository+"//") {
				out.WriteString(build.FormatString(stmt))
				out.WriteByte('\n')
			}
		case *build.CallExpr:
			symbol = file.Rule(s).Name()
			if name == "MODULE.bazel" && repository != "" {
				rule := file.Rule(s)
				switch rule.Kind() {
				case "bazel_dep":
					apparentName := rule.AttrString("repo_name")
					if apparentName == "" {
						apparentName = rule.AttrString("name")
					}
					include = apparentName == repository
				case "archive_override", "git_override", "local_path_override", "single_version_override", "multiple_version_override":
					include = rule.AttrString("module_name") == repository
				}
			}
		case *build.DefStmt:
			symbol = s.Name
		case *build.AssignExpr:
			symbol = build.FormatString(s.LHS)
		}
		if include || slices.Contains(names, symbol) {
			out.WriteString(build.FormatString(stmt))
			out.WriteByte('\n')
		}
	}
	if out.Len() == 0 {
		return nil, fmt.Errorf("missing worker notice declarations")
	}
	return out.Bytes(), nil
}

func noticeRuleRepository(ref string) (string, error) {
	entries, err := git("ls-tree", "-r", "--full-tree", ref, "--", noticeBuild)
	if err != nil {
		return "", projectionReadFailure(ref, noticeBuild, err)
	}
	if len(entries) == 0 {
		return "", nil
	}
	data, err := projectionBlob(ref, noticeBuild)
	if err != nil {
		return "", err
	}
	file, err := build.ParseDefault(noticeBuild, data)
	if err != nil {
		return "", workerInputError{err}
	}
	target := file.RuleNamed("worker_notice_sources")
	if target == nil {
		return "", workerInputError{fmt.Errorf("missing worker notice target")}
	}
	for _, stmt := range file.Stmt {
		load, ok := stmt.(*build.LoadStmt)
		if !ok || !slices.ContainsFunc(load.To, func(name *build.Ident) bool { return name.Name == target.Kind() }) {
			continue
		}
		repo, _, _ := strings.Cut(load.Module.Value, "//")
		return strings.TrimPrefix(repo, "@"), nil
	}
	return "", workerInputError{fmt.Errorf("cannot locate the rule that builds the worker notice target")}
}

func noticeBazelRC(data []byte) []byte {
	var out bytes.Buffer
	for line := range strings.SplitSeq(strings.ReplaceAll(string(data), "\\\n", ""), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		command, config, _ := strings.Cut(fields[0], ":")
		switch command {
		case "startup", "import", "try-import", "common", "always", "build":
			// The notice action invokes build on Linux without a named config.
			if config == "" || config == "linux" {
				out.WriteString(strings.TrimSpace(line))
				out.WriteByte('\n')
			}
		}
	}
	return out.Bytes()
}

var version = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var integrity = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)

func codexIntegrity(ref string) ([]byte, error) {
	pin, err := projectionBlob(ref, codexPin)
	if err != nil {
		entries, listErr := git("ls-tree", "-r", "--full-tree", ref, "--", codexPin)
		if listErr != nil {
			return nil, projectionReadFailure(ref, codexPin, listErr)
		}
		if len(entries) == 0 {
			return nil, workerInputError{fmt.Errorf("missing Codex version")}
		}
		return nil, err
	}
	first, _, _ := strings.Cut(string(pin), "\n")
	want, _, _ := strings.Cut(strings.Trim(first, " "), " ")
	if !version.MatchString(want) {
		return nil, workerInputError{fmt.Errorf("invalid Codex version")}
	}
	tools, err := projectionBlob(ref, codexTools)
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
				return nil, workerInputError{fmt.Errorf("ambiguous Codex declaration")}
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
					return nil, workerInputError{fmt.Errorf("invalid or ambiguous Codex integrity for %s", want)}
				}
				digest = fields[i+2]
			}
		}
	}
	if digest == "" {
		return nil, workerInputError{fmt.Errorf("missing Codex integrity for %s", want)}
	}
	return []byte(digest), nil
}
