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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

// failedTargetsVersion is the version of mergebot.FailedTargetsFile this writer writes.
const failedTargetsVersion = 1

// failedTargetsFile is mergebot.FailedTargetsFile, field for field: the bot's cause reader holds
// the format and documents each field. The writer leaves out failed_input_keys, which only the
// bot's identical-input retry reads, against a record of main that nothing publishes yet.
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
	Label  string   `json:"label"`
	Status string   `json:"status"`
	Inputs []string `json:"inputs"`
}

type failedOptions struct {
	leg, part, out, workspace, bazel string
	startup, query, also             []string
	// loadBudget is how long the writer asks for each failed target's loads alone (queryGraph).
	loadBudget time.Duration
}

func defaultWorkspace() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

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
	if o.leg == "" || o.part == "" || o.out == "" {
		return usageError{errors.New("--leg, --part and --out are needed")}
	}
	workspace, err := filepath.Abs(fromWorkingDirectory(o.workspace))
	if err != nil {
		return err
	}
	leg := fromWorkingDirectory(o.leg)
	file, noFailure := legFailedTargets(workspace, leg, fromWorkingDirectory(o.part), o.also, func(labels []string) (*Graph, error) {
		return queryGraph(ctx, o.bazel, o.startup, o.query, workspace, labels, stderr, o.loadBudget)
	})
	if noFailure {
		fmt.Fprintln(stdout, "failed-targets: the leg has no failed targets")
		return nil
	}
	out := fromWorkingDirectory(o.out)
	if err := writeEvidence(out, file); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "failed-targets: %d failed target(s), complete=%t; wrote %s\n", len(file.Targets), file.Complete, out)
	return nil
}

func readPart(p string) ([]string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("part: %w", err)
	}
	var labels []string
	for _, line := range strings.Split(string(data), "\n") {
		if label := strings.TrimSpace(line); label != "" {
			labels = append(labels, wholeLabel(label))
		}
	}
	return labels, nil
}

func streamForPart(s *bep.Stream, labels []string) *bep.Stream {
	selected := make(map[string]bool, len(labels))
	for _, label := range labels {
		selected[wholeLabel(label)] = true
	}
	result := *s
	result.TestSummaries = slices.DeleteFunc(slices.Clone(s.TestSummaries), func(v bep.TestSummary) bool { return !selected[wholeLabel(v.Label)] })
	result.TestResults = slices.DeleteFunc(slices.Clone(s.TestResults), func(v bep.TestResult) bool { return !selected[wholeLabel(v.ID.Label)] })
	result.Configured = slices.DeleteFunc(slices.Clone(s.Configured), func(v bep.Configured) bool { return !selected[wholeLabel(v.Label)] })
	result.Completed = slices.DeleteFunc(slices.Clone(s.Completed), func(v bep.Completed) bool { return !selected[wholeLabel(v.Label)] })
	return &result
}

func writeEvidence(out string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), out)
}

// legFailedTargets is the leg's failed-target file. Its global_suffixes is empty: a Starlark file
// is no global file of the bot's rule (mergebot.FailedTargetsFile) but an input of each target
// whose packages load it (queryGraph), and of every target where MODULE.bazel loads it
// (repositoryinputs.ModuleStarlark), so a change to one package's Starlark reaches that package's
// targets and no other's.
func legFailedTargets(root, leg, part string, also []string, query func([]string) (*Graph, error)) (failedTargetsFile, bool) {
	file := failedTargetsFile{Version: failedTargetsVersion, GlobalNames: repositoryinputs.GlobalNames, GlobalSuffixes: []string{}, GlobalDirs: []string{}}
	var why []string
	labels, err := readPart(part)
	if err != nil {
		why = append(why, err.Error())
	}
	events := filepath.Join(leg, "ordinary", "bep.json")
	metadata, metaErr := readEventMetadata(events)
	if metaErr != nil {
		why = append(why, fmt.Sprintf("the build events do not read: %v", metaErr))
	} else {
		if len(metadata.unposted) > 0 {
			shown := metadata.unposted[:min(len(metadata.unposted), 3)]
			why = append(why, fmt.Sprintf("the build events announce %d events they never post, %s among them", len(metadata.unposted), strings.Join(shown, ", ")))
		}
		if metadata.optionsErr != nil {
			why = append(why, fmt.Sprintf("the deleted packages or canonical options do not read: %v", metadata.optionsErr))
		} else {
			file.Packages, err = workspacePackages(root, metadata.deleted)
			if err != nil {
				why = append(why, fmt.Sprintf("the workspace's packages do not read: %v", err))
			}
		}
	}
	statusBytes, statusErr := os.ReadFile(filepath.Join(leg, "ordinary", "status"))
	status, parseErr := strconv.Atoi(strings.TrimSpace(string(statusBytes)))
	if statusErr != nil || parseErr != nil || status < 0 {
		why = append(why, fmt.Sprintf("ordinary status does not read: %v %v", statusErr, parseErr))
	}
	var stream *bep.Stream
	if metaErr == nil {
		stream, err = bep.ReadFile(events)
		if err != nil {
			why = append(why, fmt.Sprintf("the build events do not read: %v", err))
		}
	}
	if stream != nil && stream.Finished != nil && statusErr == nil && parseErr == nil && status != int(stream.Finished.ExitCode) {
		why = append(why, fmt.Sprintf("ordinary status %d differs from BuildFinished exit %d", status, stream.Finished.ExitCode))
	}
	if stream != nil {
		command, commandErr := workspaceStatusCommand(metadata.workspaceStatus)
		if commandErr != nil {
			why = append(why, commandErr.Error())
		}
		shared := slices.Clone(also)
		if command != "" {
			dir, name := path.Split(command)
			shared = append(shared, "//"+strings.TrimSuffix(dir, "/")+":"+name+".inputs")
		}
		var graph *Graph
		filtered := streamForPart(stream, labels)
		needsInputs := false
		for _, summary := range filtered.TestSummaries {
			needsInputs = needsInputs || summary.OverallStatus != "PASSED"
		}
		for _, completed := range filtered.Completed {
			needsInputs = needsInputs || completed.Aborted == nil && !completed.Success
		}
		var execution repositoryinputs.Execution
		if needsInputs {
			execution, err = repositoryinputs.ExecutedByCI(root)
			if err != nil {
				why = append(why, fmt.Sprintf("CI execution inputs do not read: %v", err))
			} else {
				shared = append(shared, execution.Tools...)
			}
		}
		for _, label := range labels {
			found := false
			for _, summary := range filtered.TestSummaries {
				found = found || wholeLabel(summary.Label) == label
			}
			for _, completed := range filtered.Completed {
				if wholeLabel(completed.Label) == label && (completed.Aborted != nil || !completed.Success) {
					found = true
				}
			}
			if !found {
				why = append(why, fmt.Sprintf("%s has no test summary or failed build", label))
			}
		}
		targets, reason := failedTargets(filtered, shared, func(labels []string) (*Graph, error) {
			var err error
			graph, err = query(labels)
			if err != nil && len(execution.Tools) > 0 {
				err = fmt.Errorf("%w; CI tools: %s", err, strings.Join(execution.Tools, ", "))
			}
			return graph, err
		})
		if reason != "" {
			why = append(why, reason)
		}
		if len(targets) == 0 && statusErr == nil && parseErr == nil && status == 0 && len(why) == 0 {
			return file, true
		}
		if graph != nil {
			module, err := repositoryinputs.ReadModule(root)
			if err != nil {
				why = append(why, fmt.Sprintf("MODULE.bazel does not read: %v", err))
			} else {
				why = append(why, graph.unmappedRepositoryInputs(targets, shared, module)...)
			}
		}
		resolver := newResolver(root)
		everyTarget := append(slices.Clone(execution.Files), execution.Data...)
		moduleStarlark, err := repositoryinputs.ModuleStarlark(root)
		if err != nil {
			why = append(why, fmt.Sprintf("the Starlark files MODULE.bazel loads do not read: %v", err))
		}
		everyTarget = append(everyTarget, moduleStarlark...)
		extraInputs, extraErr := resolver.inputs(everyTarget)
		for _, target := range targets {
			if target.Inputs != nil {
				inputs := slices.Clone(target.Inputs)
				if command != "" {
					inputs = append(inputs, command)
				}
				target.Inputs, err = resolver.inputs(inputs)
				if err != nil {
					why = append(why, fmt.Sprintf("%s: %v", target.Label, err))
				}
				target.Inputs = append(target.Inputs, extraInputs...)
				slices.Sort(target.Inputs)
				target.Inputs = slices.Compact(target.Inputs)
				if extraErr != nil {
					why = append(why, fmt.Sprintf("%s: %v", target.Label, extraErr))
				}
			}
			file.Targets = append(file.Targets, target)
		}
	}
	if len(file.Targets) == 0 && statusErr == nil && parseErr == nil && status != 0 {
		why = append(why, "ordinary status is nonzero with no failed target")
	}
	file.Complete, file.Reason = len(why) == 0, strings.Join(why, "; ")
	return file, false
}

func workspaceStatusCommand(canonical workspaceStatusOption) (string, error) {
	command := canonical.value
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
	value string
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
							metadata.workspaceStatus = workspaceStatusOption{value: option.Value}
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

// Bazel reports FLAKY as a successful exit, but the leg's verdict treats it as a failure.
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
		case "PASSED":
		case "FLAKY", "FAILED", "TIMEOUT", "REMOTE_FAILURE", "FAILED_TO_BUILD":
			status[label] = t.OverallStatus
			if t.OverallStatus != "FLAKY" {
				failedTest = true
			}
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
		failed := false
		for _, result := range status {
			if result != "FLAKY" {
				failed = true
				break
			}
		}
		if s.Finished.ExitCode != 0 || failed {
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

// queryGraph reads the graph of the labels (`bazel query 'deps(...)'`) and, for each label but the
// repository-input carrier, what the packages of its closure load: `bazel query
// 'buildfiles(deps(<label>))'`, the BUILD files and the Starlark files they load, directly or
// through other Starlark files. A Starlark file reaches a target only through these loads, so a
// target's inputs hold its own and no other package's. Each label is asked alone while the
// queries have taken less than budget; past it the labels left are asked together, and each takes
// the union, which holds each one's own loads and some of the others'.
func queryGraph(ctx context.Context, bazel string, startup, flags []string, workspace string, labels []string, stderr io.Writer, budget time.Duration) (*Graph, error) {
	set, err := querySet(labels)
	if err != nil {
		return nil, err
	}
	query := graphQuery{ctx: ctx, bazel: bazel, startup: startup, flags: flags, workspace: workspace, stderr: stderr}
	graph, err := query.read("deps(" + set + ")")
	if err != nil {
		return nil, err
	}
	graph.packageRepositories = map[int32][]string{}
	graph.packageFiles = map[int32][]string{}
	var asked []string
	for _, label := range labels {
		i, ok := graph.byLabel[wholeLabel(label)]
		if !ok || slices.Contains(graph.nodes[i].tags, repositoryInputsTag) || slices.ContainsFunc(asked, func(l string) bool { return wholeLabel(l) == wholeLabel(label) }) {
			continue
		}
		asked = append(asked, label)
	}
	started := time.Now()
	for len(asked) > 0 {
		group := asked[:1]
		if time.Since(started) >= budget {
			group = asked
		}
		queried := time.Now()
		files, repositories, err := query.buildFiles(group)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stderr, "failed-targets: read the loads of %d target(s) in %s: %s\n", len(group), time.Since(queried).Round(10*time.Millisecond), strings.Join(group, " "))
		for _, label := range group {
			i := graph.byLabel[wholeLabel(label)]
			graph.packageFiles[i], graph.packageRepositories[i] = files, repositories
		}
		asked = asked[len(group):]
	}
	return graph, nil
}

// buildFiles asks `bazel query 'buildfiles(deps(<labels>))'`: the main repository's BUILD and
// Starlark files the packages of the labels' closure load, as workspace paths, and the external
// repositories whose files they load, each sorted.
func (q graphQuery) buildFiles(labels []string) ([]string, []string, error) {
	set, err := querySet(labels)
	if err != nil {
		return nil, nil, err
	}
	what := strings.Join(labels, ", ")
	graph, err := q.read("buildfiles(deps(" + set + "))")
	if err != nil {
		return nil, nil, fmt.Errorf("the build files of %s do not read: %w", what, err)
	}
	if len(graph.nodes) == 0 {
		return nil, nil, fmt.Errorf("the build files of %s name no file", what)
	}
	var files, repositories []string
	for _, file := range graph.nodes {
		if file.kind != kindSource {
			return nil, nil, fmt.Errorf("the build files of %s include a non-file target %s", what, file.label)
		}
		if repository := externalRepository(file.label); repository != "" {
			repositories = append(repositories, repository)
		} else if file.file != "" {
			files = append(files, file.file)
		}
	}
	slices.Sort(files)
	slices.Sort(repositories)
	return slices.Compact(files), slices.Compact(repositories), nil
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
