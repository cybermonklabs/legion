package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The subcommand failed-inputs writes the failed-target file of one entry of ci.yaml's shard,
// browser or lint job: each target the entry's configuration groups failed, and the repository
// files it reads. The job's step "Write each failed target and the files it reads" runs it once
// `bazel-shards run` has failed, and the job uploads the file alone, as the artifact
// bazel-failed-<the job's id> (`job.check_run_id`, the job's id in the run's jobs list, as
// .github/scripts/bun_test_reports.py names its artifacts),
// for the merge bot's cause reader: mergebot.FindCause, in
// packages/envoy/internal/dispatch/mergebot/cause.go, whose FailedTargetsFile documents each field
// this writes and the artifact's name.
//
// It reads the entry's groups off the shard plan, and each group's build events where
// `bazel-shards run` kept them (tools/bazelci/cmd/bazel-shards/run.go#runRun: <keep>/<token>,
// the token the group's configuration and the command ordinal 0000). The files a failed target
// reads are the walk of graph.go (Graph.Files) over
// `bazel query 'deps(set(<the group's failed targets>))' --output=streamed_jsonproto`, run in the
// checkout; each symlink those files cross and the file it ends at, and each file under a
// directory among them; the group's run_under wrapper; and the files of each target the job names
// with --also-reads, the runner of every group (bazel-shards, the wrapper .bazelrc runs each test
// under, setup-bazel and the configurations). The query takes the group's own startup flags, the
// options its command ran under; a server started with other flags, such as the one this program's
// own `bazel run` left, is restarted for it.

// failedTargetsVersion is the format's version, mergebot.FailedTargetsVersion.
const failedTargetsVersion = 1

// globalDirs are the directories each file under which reaches every failed target: the
// workflows, which set each job's flags, environment and services and are no input of any target.
var globalDirs = []string{".github/workflows"}

// failedTargetsFile is the file failed-inputs writes, in the JSON names of
// mergebot.FailedTargetsFile.
type failedTargetsFile struct {
	Version        int            `json:"version"`
	Complete       bool           `json:"complete"`
	Reason         string         `json:"reason,omitempty"`
	GlobalNames    []string       `json:"global_names"`
	GlobalSuffixes []string       `json:"global_suffixes"`
	GlobalDirs     []string       `json:"global_dirs"`
	Packages       []string       `json:"packages"`
	Targets        []failedTarget `json:"targets"`
}

type failedTarget struct {
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	Inputs          []string `json:"inputs"`
	FailedInputKeys []string `json:"failed_input_keys,omitempty"`
}

type failedOptions struct {
	plan, job, entry, keep, out, workspace, bazel string
	query, also                                   []string
}

func newFailedInputs(stdout, stderr io.Writer) *cobra.Command {
	o := &failedOptions{}
	cmd := &cobra.Command{
		Use:   "failed-inputs",
		Short: "Write each target a CI entry's configuration groups failed, and the files it reads, for the merge bot's cause reader",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.run(cmd.Context(), stdout, stderr)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.plan, "plan", "", "the shard plan the changes job wrote (bazel-shards plan)")
	f.StringVar(&o.job, "job", "", "shard, browser or lint: the matrix the entry is in")
	f.StringVar(&o.entry, "entry", "", "the entry's name in the plan")
	f.StringVar(&o.keep, "keep", "", "the directory bazel-shards run kept each group's build events in (its --keep)")
	f.StringVar(&o.out, "out", "", "the failed-target file to write")
	f.StringVar(&o.workspace, "workspace", defaultWorkspace(), "the checkout, where the query runs and whose packages and files are read (default: the one bazel run names, else .)")
	f.StringVar(&o.bazel, "bazel", "bazel", "the bazel command")
	f.StringArrayVar(&o.query, "query-flag", nil, "an option of the query (repeatable)")
	f.StringArrayVar(&o.also, "also-reads", nil, "a target whose files every failed target reads too: a part of the job's runner (repeatable)")
	return cmd
}

// defaultWorkspace is the checkout `bazel run` names, else the working directory.
func defaultWorkspace() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

// fromWorkingDirectory resolves a relative path against the directory `bazel run` was run in, or
// against the working directory.
func fromWorkingDirectory(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if dir := os.Getenv("BUILD_WORKING_DIRECTORY"); dir != "" {
		return filepath.Join(dir, p)
	}
	return p
}

func (o *failedOptions) run(ctx context.Context, stdout, stderr io.Writer) error {
	if o.plan == "" || o.job == "" || o.entry == "" || o.keep == "" || o.out == "" {
		return usageError{errors.New("--plan, --job, --entry, --keep and --out are needed")}
	}
	groups, planErr := planGroups(fromWorkingDirectory(o.plan), o.job, o.entry)
	workspace, err := filepath.Abs(fromWorkingDirectory(o.workspace))
	if err != nil {
		return err
	}
	var file failedTargetsFile
	if planErr != nil {
		file = failedTargetsFile{Version: failedTargetsVersion, Reason: planErr.Error()}
	} else {
		file = jobFailedTargets(workspace, fromWorkingDirectory(o.keep), groups, o.also, func(startup, labels []string) (*Graph, error) {
			return queryGraph(ctx, o.bazel, startup, o.query, workspace, labels, stderr)
		})
	}
	out := fromWorkingDirectory(o.out)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
		return err
	}
	state := "complete"
	if !file.Complete {
		state = "not complete: " + file.Reason
	}
	fmt.Fprintf(stdout, "failed-inputs: %d failed target(s) in %d configuration group(s) of %s %s, %s; wrote %s\n", len(file.Targets), len(groups), o.job, o.entry, state, out)
	return nil
}

func planGroups(path, job, entry string) ([]planGroup, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var plan planFile
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("the shard plan %s: %w", path, err)
	}
	entries, ok := map[string][]planEntry{"shard": plan.Shard, "browser": plan.Browser, "lint": plan.Lint}[job]
	if !ok {
		return nil, fmt.Errorf("%s is no matrix of the shard plan: shard, browser or lint", job)
	}
	for _, e := range entries {
		if e.Entry == entry {
			if len(e.Groups) == 0 {
				return nil, fmt.Errorf("the shard plan's %s entry %s holds no configuration group", job, entry)
			}
			return e.Groups, nil
		}
	}
	return nil, fmt.Errorf("the shard plan holds no %s entry %s", job, entry)
}

func jobFailedTargets(root, keep string, groups []planGroup, also []string, query func(startup, labels []string) (*Graph, error)) failedTargetsFile {
	var why []string
	type kept struct {
		group           planGroup
		stream          *bep.Stream
		workspaceStatus workspaceStatusOption
	}
	var read []kept
	var deleted []string
	deletedFrom, packagesKnown := "", true
	for _, g := range groups {
		// One Bazel command a group, so its invocation token is the configuration and the
		// command ordinal 0000 (tools/bazelci/cmd/bazel-shards/run.go#runRun).
		events := filepath.Join(keep, g.Configuration+"-0000", "bep.json")
		if _, err := os.Stat(events); err != nil {
			why = append(why, fmt.Sprintf("group %s kept no build events: %v", g.Configuration, err))
			packagesKnown = false
			continue
		}
		metadata, err := readEventMetadata(events)
		if err != nil {
			why = append(why, fmt.Sprintf("group %s: the build events do not read: %v", g.Configuration, err))
			packagesKnown = false
			continue
		}
		if len(metadata.unposted) > 0 {
			shown := metadata.unposted[:min(len(metadata.unposted), 3)]
			why = append(why, fmt.Sprintf("group %s: the build events announce %d events they never post, %s among them", g.Configuration, len(metadata.unposted), strings.Join(shown, ", ")))
		}
		d := metadata.deleted
		slices.Sort(d)
		switch {
		case metadata.optionsErr != nil:
			why = append(why, fmt.Sprintf("group %s: the deleted packages of the build events do not read: %v", g.Configuration, metadata.optionsErr))
			packagesKnown = false
		case deletedFrom == "":
			deleted, deletedFrom = d, g.Configuration
		case !slices.Equal(deleted, d):
			why = append(why, fmt.Sprintf("groups %s and %s delete different packages", deletedFrom, g.Configuration))
			packagesKnown = false
		}
		s, err := bep.ReadFile(events)
		if err != nil {
			why = append(why, fmt.Sprintf("group %s: the build events do not read: %v", g.Configuration, err))
			continue
		}
		result, err := bep.ReadGroupResult(filepath.Dir(events))
		if err != nil {
			why = append(why, fmt.Sprintf("group %s: the execution result does not read: %v", g.Configuration, err))
		} else {
			if !result.BundleOK {
				why = append(why, fmt.Sprintf("group %s: invocation collection failed", g.Configuration))
			}
			if s.Finished != nil && result.ExitCode != int(s.Finished.ExitCode) {
				why = append(why, fmt.Sprintf("group %s: Bazel exit %d differs from BuildFinished exit %d", g.Configuration, result.ExitCode, s.Finished.ExitCode))
			}
		}
		read = append(read, kept{group: g, stream: s, workspaceStatus: metadata.workspaceStatus})
	}
	var packages []string
	if packagesKnown && deletedFrom != "" {
		var err error
		if packages, err = workspacePackages(root, deleted); err != nil {
			why = append(why, fmt.Sprintf("the workspace's packages do not read: %v", err))
			packages = nil
		}
	}
	file := failedTargetsFile{Version: failedTargetsVersion, GlobalNames: globalNames, GlobalSuffixes: globalSuffixes, GlobalDirs: globalDirs, Packages: packages}
	r := newResolver(root)
	for _, k := range read {
		statusCommand, err := workspaceStatusCommand(k.group, k.workspaceStatus)
		if err != nil {
			why = append(why, fmt.Sprintf("group %s: %v", k.group.Configuration, err))
		}
		groupAlso := also
		if statusCommand != "" {
			dir, name := path.Split(statusCommand)
			groupAlso = append(slices.Clip(also), "//"+strings.TrimSuffix(dir, "/")+":"+name+".inputs")
		}
		targets, reason := failedTargets(k.stream, groupAlso, func(labels []string) (*Graph, error) {
			return query(k.group.StartupFlags, labels)
		})
		if reason != "" {
			why = append(why, fmt.Sprintf("group %s: %s", k.group.Configuration, reason))
		}
		if len(targets) > 0 {
			log := keptExecutionLog(keep, k.group.Configuration)
			for i := range targets {
				targets[i].FailedInputKeys = failedInputKeys(k.stream, log, targets[i].Label)
			}
		}
		for _, t := range targets {
			if t.Inputs != nil {
				inputs := slices.Clip(t.Inputs)
				if k.group.RunUnder != "" {
					inputs = append(inputs, path.Clean(k.group.RunUnder))
				}
				if statusCommand != "" {
					inputs = append(inputs, statusCommand)
				}
				resolved, err := r.inputs(inputs)
				if err != nil {
					why = append(why, fmt.Sprintf("group %s: %s: %v", k.group.Configuration, t.Label, err))
				}
				t.Inputs = resolved
			}
			file.Targets = append(file.Targets, t)
		}
	}
	file.Complete, file.Reason = len(why) == 0, strings.Join(why, "; ")
	return file
}

func workspaceStatusCommand(group planGroup, canonical workspaceStatusOption) (string, error) {
	command := canonical.value
	if !canonical.present {
		for _, flags := range [][]string{group.StartupFlags, group.Flags} {
			for i := 0; i < len(flags); i++ {
				name, value, joined := strings.Cut(flags[i], "=")
				if name != "--workspace_status_command" {
					continue
				}
				if !joined {
					i++
					if i == len(flags) {
						return "", errors.New("--workspace_status_command names no command")
					}
					value = flags[i]
				}
				command = value
			}
		}
	}
	if command == "" {
		return "", nil
	}
	command = path.Clean(command)
	if len(strings.Fields(command)) != 1 || path.IsAbs(command) || command == ".." || strings.HasPrefix(command, "../") {
		return "", fmt.Errorf("workspace status command %q is not one repository script path with declared .inputs", command)
	}
	return command, nil
}

type workspaceStatusOption struct {
	value   string
	present bool
}

type eventMetadata struct {
	unposted        []string
	deleted         []string
	optionsErr      error
	workspaceStatus workspaceStatusOption
}

// The build-event protocol posts every announced child, as an aborted event where it did not
// happen. Unreadable canonical options do not make the stream's known failed targets disappear.
func readEventMetadata(p string) (eventMetadata, error) {
	var metadata eventMetadata
	f, err := os.Open(p)
	if err != nil {
		return metadata, err
	}
	defer f.Close()
	posted := map[string]bool{}
	var announced []string
	foundCanonical := false
	in := bufio.NewReader(f)
	for n := 0; ; n++ {
		line, err := in.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e struct {
				ID       json.RawMessage   `json:"id"`
				Children []json.RawMessage `json:"children"`
				Line     *struct {
					Label    string `json:"commandLineLabel"`
					Sections []struct {
						Label   string `json:"sectionLabel"`
						Options struct {
							Option []struct {
								Name  string `json:"optionName"`
								Value string `json:"optionValue"`
							} `json:"option"`
						} `json:"optionList"`
					} `json:"sections"`
				} `json:"structuredCommandLine"`
				Aborted *struct {
					Reason string `json:"reason"`
				} `json:"aborted"`
			}
			if jerr := json.Unmarshal(line, &e); jerr != nil {
				var typeErr *json.UnmarshalTypeError
				if !errors.As(jerr, &typeErr) || !(strings.HasPrefix(typeErr.Field, "structuredCommandLine") || strings.HasPrefix(typeErr.Field, "aborted")) {
					return metadata, fmt.Errorf("event %d: %w", n, jerr)
				}
				if metadata.optionsErr == nil {
					metadata.optionsErr = jerr
				}
			}
			id, jerr := canonicalID(e.ID)
			if jerr != nil {
				return metadata, fmt.Errorf("event %d: %w", n, jerr)
			}
			posted[id] = true
			for _, c := range e.Children {
				child, jerr := canonicalID(c)
				if jerr != nil {
					return metadata, fmt.Errorf("event %d: a child: %w", n, jerr)
				}
				announced = append(announced, child)
			}
			switch {
			case metadata.optionsErr != nil:
			case e.Aborted != nil && e.Aborted.Reason != "SKIPPED":
				metadata.optionsErr = fmt.Errorf("a build event was aborted (%s)", e.Aborted.Reason)
			case e.Line != nil && e.Line.Label == "canonical":
				if foundCanonical {
					metadata.optionsErr = errors.New("the build events hold a second canonical command line")
					break
				}
				foundCanonical = true
				for _, section := range e.Line.Sections {
					if section.Label != "command options" {
						continue
					}
					for _, option := range section.Options.Option {
						switch option.Name {
						case "workspace_status_command":
							metadata.workspaceStatus = workspaceStatusOption{value: option.Value, present: true}
						case "deleted_packages":
							for _, pkg := range strings.Split(option.Value, ",") {
								if pkg == "" {
									continue
								}
								pkg = mainLabel(pkg)
								if !strings.HasPrefix(pkg, "@") {
									metadata.deleted = append(metadata.deleted, strings.TrimPrefix(pkg, "//"))
								}
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return metadata, err
		}
	}
	for _, a := range announced {
		if !posted[a] {
			metadata.unposted = append(metadata.unposted, a)
			posted[a] = true
		}
	}
	if metadata.optionsErr == nil && !foundCanonical {
		metadata.optionsErr = errors.New("the build events hold no canonical command line")
	}
	if metadata.optionsErr != nil {
		metadata.deleted = nil
	}
	return metadata, nil
}

// canonicalID writes an event's id as JSON with its keys sorted, so a child and the event that
// posts it compare equal whatever order each writes its keys in.
func canonicalID(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	data, err := json.Marshal(v)
	return string(data), err
}

// resolveInputs returns the inputs, each read in the checkout at root, with every file they read
// that a change can touch: each symlink an input's path crosses, the file the path ends at, and each
// file under an input that is a directory. A symlink that leaves the checkout, to an absolute path
// or above root, and a path that resolves to nothing, are errors: no repository file names what
// they read.
func resolveInputs(root string, inputs []string) ([]string, error) {
	return newResolver(root).inputs(inputs)
}

type resolver struct {
	root                string
	paths               map[string]resolution
	dirsForCurrentInput map[string]bool
}

type resolution struct {
	files []string
	err   error
}

func newResolver(root string) *resolver {
	return &resolver{root: root, paths: map[string]resolution{}}
}

func (r *resolver) inputs(inputs []string) ([]string, error) {
	all := slices.Clone(inputs)
	var errs []string
	for _, p := range inputs {
		res, ok := r.paths[p]
		if !ok {
			r.dirsForCurrentInput = map[string]bool{}
			res.files, res.err = r.path(p)
			r.paths[p] = res
		}
		all = append(all, res.files...)
		if res.err != nil {
			errs = append(errs, res.err.Error())
		}
	}
	slices.Sort(all)
	all = slices.Compact(all)
	if len(errs) > 0 {
		return all, errors.New(strings.Join(errs, "; "))
	}
	return all, nil
}

func (r *resolver) path(rel string) ([]string, error) {
	var found []string
	done := ""
	rest := strings.Split(path.Clean(rel), "/")
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if done == "" {
				return found, fmt.Errorf("%s leaves the checkout", rel)
			}
			if done = path.Dir(done); done == "." {
				done = ""
			}
			continue
		}
		next := path.Join(done, part)
		info, err := os.Lstat(filepath.Join(r.root, filepath.FromSlash(next)))
		if err != nil {
			return found, fmt.Errorf("%s does not resolve: %w", rel, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			done = next
			continue
		}
		if links++; links > 40 {
			return found, fmt.Errorf("%s crosses more than 40 symlinks", rel)
		}
		found = append(found, next)
		target, err := os.Readlink(filepath.Join(r.root, filepath.FromSlash(next)))
		if err != nil {
			return found, fmt.Errorf("%s: the symlink %s does not read: %w", rel, next, err)
		}
		if filepath.IsAbs(target) {
			return found, fmt.Errorf("%s: the symlink %s leaves the checkout, to %s", rel, next, target)
		}
		// The target is relative to the directory the link is in, which done is.
		rest = append(strings.Split(filepath.ToSlash(target), "/"), rest...)
	}
	info, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(done)))
	if err != nil {
		return found, fmt.Errorf("%s does not resolve: %w", rel, err)
	}
	if !info.IsDir() {
		return append(found, done), nil
	}
	files, err := r.dir(done)
	if err != nil {
		return append(found, files...), fmt.Errorf("%s: %w", rel, err)
	}
	return append(found, files...), nil
}

func (r *resolver) dir(dir string) ([]string, error) {
	if r.dirsForCurrentInput[dir] {
		return nil, nil
	}
	r.dirsForCurrentInput[dir] = true
	var files []string
	err := filepath.WalkDir(filepath.Join(r.root, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			linked, err := r.path(rel)
			files = append(files, linked...)
			return err
		case d.IsDir():
			if rel != dir && r.dirsForCurrentInput[rel] {
				return filepath.SkipDir
			}
			r.dirsForCurrentInput[rel] = true
			return nil
		default:
			files = append(files, rel)
			return nil
		}
	})
	return files, err
}

// failedTargets returns a leg's failed targets and any diagnostics that leave its results
// incomplete. Each failed target reads its own graph's files and the files of each target of also.
//
// A target failed where its test summary is FAILED, TIMEOUT, REMOTE_FAILURE or FAILED_TO_BUILD,
// or where it completed with no success and no abort (it failed to build; FAILED_TO_BUILD). A
// complete leg has a start, a finish and the last stream event, every configured target completed,
// and every test has a summary with its own result. Only a target skipped as incompatible needs
// none. The exit name and code must agree with those results, and the inputs of each failed
// target and each target of also must read.
func failedTargets(s *bep.Stream, also []string, query func([]string) (*Graph, error)) ([]failedTarget, string) {
	var targets []failedTarget
	status := map[string]string{}
	var why []string
	type testKey struct{ label, configuration string }
	type targetKey struct{ label, aspect string }
	summaries := map[testKey]string{}
	completed := map[targetKey][]bep.Completed{}
	failedTest := false
	if s.Started == nil {
		why = append(why, "the build events hold no BuildStarted")
	} else if s.Started.Command != "test" && s.Started.Command != "build" {
		why = append(why, fmt.Sprintf("Bazel ran %s, not test or build", s.Started.Command))
	}
	if !s.LastMessage {
		why = append(why, "the build events end before the last stream event")
	}
	for _, t := range s.TestSummaries {
		label := mainLabel(t.Label)
		key := testKey{label, t.Configuration}
		if _, duplicate := summaries[key]; duplicate {
			why = append(why, fmt.Sprintf("%s has a second test summary in configuration %s", label, t.Configuration))
		}
		summaries[key] = t.OverallStatus
		switch t.OverallStatus {
		case "PASSED", "FLAKY":
		case "FAILED", "TIMEOUT", "REMOTE_FAILURE", "FAILED_TO_BUILD":
			status[label] = t.OverallStatus
			failedTest = true
		default:
			why = append(why, fmt.Sprintf("%s has no result of its own (%s)", label, t.OverallStatus))
		}
	}
	for _, c := range s.Completed {
		label := mainLabel(c.Label)
		key := targetKey{label, c.Aspect}
		completed[key] = append(completed[key], c)
		switch {
		case c.Aborted != nil && c.Aborted.Reason == "SKIPPED":
		case c.Aborted != nil:
			why = append(why, fmt.Sprintf("%s did not complete (%s)", label, c.Aborted.Reason))
		case !c.Success:
			summary := summaries[testKey{label, c.Configuration}]
			if c.Aspect != "" || summary != "FAILED_TO_BUILD" && summary != "REMOTE_FAILURE" {
				why = append(why, fmt.Sprintf("%s failed to build", label))
			}
			if c.Aspect == "" {
				if _, ok := status[label]; !ok {
					status[label] = "FAILED_TO_BUILD"
				}
			}
		}
	}
	for _, c := range s.Configured {
		label := mainLabel(c.Label)
		results := completed[targetKey{label, c.Aspect}]
		if len(results) == 0 {
			why = append(why, fmt.Sprintf("%s did not complete", label))
		}
		isTest := c.TestSize != "" && c.TestSize != "UNKNOWN" || strings.HasSuffix(c.TargetKind, "_test rule")
		if s.Started != nil && s.Started.Command == "test" && c.Aspect == "" && isTest {
			for _, result := range results {
				if result.Success && summaries[testKey{label, result.Configuration}] == "" {
					why = append(why, fmt.Sprintf("%s has no test summary in configuration %s", label, result.Configuration))
				}
			}
		}
	}
	for _, r := range s.TestResults {
		if summaries[testKey{mainLabel(r.ID.Label), r.ID.Configuration}] == "" {
			why = append(why, fmt.Sprintf("%s has no test summary in configuration %s", r.ID.Label, r.ID.Configuration))
		}
	}
	switch {
	case s.Finished == nil:
		why = append(why, "the build events end before BuildFinished, so Bazel did not finish the command")
	case s.Finished.ExitName == "SUCCESS":
		if s.Finished.ExitCode != 0 || len(status) != 0 {
			why = append(why, "Bazel ended SUCCESS with a failed target or a nonzero exit code")
		}
	case s.Finished.ExitName == "TESTS_FAILED":
		if s.Finished.ExitCode != 3 {
			why = append(why, fmt.Sprintf("Bazel ended TESTS_FAILED with exit code %d, not 3", s.Finished.ExitCode))
		}
		if !failedTest {
			why = append(why, "Bazel ended TESTS_FAILED and the build events name no failed test")
		}
	default:
		why = append(why, fmt.Sprintf("Bazel ended %s, which stops the command before every target it asked for has a result", s.Finished.ExitName))
	}
	labels := slices.Sorted(maps.Keys(status))
	if len(labels) > 0 {
		g, err := query(append(slices.Clip(labels), also...))
		if err != nil {
			why = append(why, fmt.Sprintf("the query of the failed targets' graph failed: %v", err))
			g = nil
		} else if g == nil {
			why = append(why, "the query of the failed targets' graph returned no graph")
		}
		var repositoryInputs map[string]int32
		for _, a := range also {
			if g == nil {
				break
			}
			model, carrier, err := g.repositoryInputs(wholeLabel(a))
			if err != nil {
				why = append(why, err.Error())
			} else if carrier {
				if repositoryInputs != nil {
					why = append(why, "the query holds more than one repository-input carrier")
				} else {
					repositoryInputs = model
				}
			}
		}
		var shared []string
		for _, a := range also {
			if g == nil {
				break
			}
			if i, ok := g.byLabel[wholeLabel(a)]; ok && slices.Contains(g.nodes[i].tags, repositoryInputsTag) {
				continue
			}
			files, err := g.files(wholeLabel(a), repositoryInputs)
			if err != nil {
				why = append(why, err.Error())
			}
			shared = append(shared, files...)
		}
		for _, l := range labels {
			t := failedTarget{Label: l, Status: status[l]}
			if g != nil {
				files, err := g.files(l, repositoryInputs)
				if err != nil {
					why = append(why, err.Error())
				} else {
					files = append(files, shared...)
					slices.Sort(files)
					t.Inputs = slices.Compact(files)
				}
			}
			targets = append(targets, t)
		}
	}
	return targets, strings.Join(why, "; ")
}

// wholeLabel writes a main-repository label given in Bazel's short form, //a/b for //a/b:b, whole,
// as the graph holds it.
func wholeLabel(l string) string {
	l = mainLabel(l)
	if !strings.HasPrefix(l, "//") || strings.Contains(l, ":") || l == "//" {
		return l
	}
	return l + ":" + path.Base(l[2:])
}

func queryGraph(ctx context.Context, bazel string, startup, flags []string, workspace string, labels []string, stderr io.Writer) (*Graph, error) {
	set, err := querySet(labels)
	if err != nil {
		return nil, err
	}
	query := graphQuery{ctx: ctx, bazel: bazel, startup: startup, flags: flags, workspace: workspace, stderr: stderr}
	graph, err := query.read("deps(" + set + ")")
	if err != nil {
		return nil, err
	}
	hasRepositoryInputs := false
	for _, label := range labels {
		if i, ok := graph.byLabel[wholeLabel(label)]; ok && slices.Contains(graph.nodes[i].tags, repositoryInputsTag) {
			hasRepositoryInputs = true
			break
		}
	}
	if !hasRepositoryInputs {
		return graph, nil
	}
	graph.packageRepositories = map[int32][]string{}
	for _, label := range labels {
		i, ok := graph.byLabel[wholeLabel(label)]
		if !ok || slices.Contains(graph.nodes[i].tags, repositoryInputsTag) {
			continue
		}
		if _, read := graph.packageRepositories[i]; read {
			continue
		}
		root, err := querySet([]string{label})
		if err != nil {
			return nil, err
		}
		buildFiles, err := query.read("buildfiles(deps(" + root + "))")
		if err != nil {
			return nil, fmt.Errorf("the build files of %s do not read: %w", label, err)
		}
		if len(buildFiles.nodes) == 0 {
			return nil, fmt.Errorf("the build files of %s name no file", label)
		}
		var repositories []string
		for _, file := range buildFiles.nodes {
			if file.kind != kindSource {
				return nil, fmt.Errorf("the build files of %s include a non-file target %s", label, file.label)
			}
			if repository := externalRepository(file.label); repository != "" {
				repositories = append(repositories, repository)
			}
		}
		slices.Sort(repositories)
		graph.packageRepositories[i] = slices.Compact(repositories)
	}
	return graph, nil
}

func querySet(labels []string) (string, error) {
	words := make([]string, len(labels))
	for i, label := range labels {
		quote := `"`
		if strings.Contains(label, quote) {
			quote = "'"
			if strings.Contains(label, quote) {
				return "", fmt.Errorf("the label %s holds both quote characters, which the query cannot quote", label)
			}
		}
		words[i] = quote + label + quote
	}
	return "set(" + strings.Join(words, " ") + ")", nil
}

type graphQuery struct {
	ctx            context.Context
	bazel          string
	startup, flags []string
	workspace      string
	stderr         io.Writer
}

func (q graphQuery) read(expression string) (*Graph, error) {
	args := append(slices.Clip(q.startup), "query")
	args = append(args, q.flags...)
	args = append(args, "--output=streamed_jsonproto", expression)
	cmd := exec.CommandContext(q.ctx, q.bazel, args...)
	cmd.Dir = q.workspace
	cmd.Stderr = q.stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	graph, readErr := ReadGraph(out)
	if readErr != nil {
		_, _ = io.Copy(io.Discard, out)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%s query: %w", q.bazel, err)
	}
	return graph, readErr
}

// workspacePackages lists the packages of the workspace at root: each directory, relative to root
// with "" for root itself, that holds a BUILD or BUILD.bazel file, but the deleted packages and
// the directories REPO.bazel's ignore_directories names by name everywhere (version control and
// node_modules). Its other entries hold no tracked file, so no change removes a file there.
// Directory symlinks are not followed: leaving out their packages makes the reader's reach wider,
// not narrower.
func workspacePackages(root string, deleted []string) ([]string, error) {
	var err error
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the workspace %s is not a directory", root)
	}
	var packages []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != root && (d.Name() == ".git" || d.Name() == ".jj" || d.Name() == "node_modules") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(p)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() != "BUILD" && d.Name() != "BUILD.bazel" {
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 && !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); rel == "." {
			rel = ""
		}
		if !slices.Contains(deleted, rel) {
			packages = append(packages, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(packages)
	return slices.Compact(packages), nil
}
