package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

type failedOptions struct {
	leg, part, out, workspace, bazel string
	startup, query, also             []string
	// loadBudget is how long the writer asks for each failed target's loads alone (queryGraph).
	loadBudget time.Duration
	// limit is the most bytes the file may hold with its newline (limited).
	limit int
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
	data, file, err := limited(file, o.limit)
	if err != nil {
		return err
	}
	out := fromWorkingDirectory(o.out)
	if err := writeEvidence(out, data); err != nil {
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

// legFailedTargets is the leg's failed-target file. Its global_suffixes is empty: a Starlark file
// is no global file of the bot's rule (cievidence.FailedTargetsFile) but an input of each target
// whose packages load it (queryGraph, which past its budget gives the targets left the union of
// their loads), and of every target where MODULE.bazel loads it (repositoryinputs.ModuleStarlark).
func legFailedTargets(root, leg, part string, also []string, query func([]string) (*Graph, error)) (cievidence.FailedTargetsFile, bool) {
	file := cievidence.FailedTargetsFile{Version: cievidence.FailedTargetsVersion, GlobalNames: repositoryinputs.GlobalNames, GlobalSuffixes: []string{}, GlobalDirs: []string{}}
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
	found := 0
	if stream != nil {
		// unread is set where an input every target reads does not read: no target's inputs are
		// then whole, and the file holds none of them (see the loop below).
		unread := false
		command, commandErr := workspaceStatusCommand(metadata.workspaceStatus)
		if commandErr != nil {
			why = append(why, commandErr.Error())
			unread = true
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
				unread = true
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
		found = len(targets)
		if len(targets) == 0 && statusErr == nil && parseErr == nil && status == 0 && len(why) == 0 {
			return file, true
		}
		if graph != nil {
			module, err := repositoryinputs.ReadModule(root)
			if err != nil {
				why = append(why, fmt.Sprintf("MODULE.bazel does not read: %v", err))
				unread = true
			} else if unmapped := graph.unmappedRepositoryInputs(targets, shared, module); len(unmapped) > 0 {
				why = append(why, unmapped...)
				unread = true
			}
		}
		resolver := newResolver(root)
		everyTarget := append(slices.Clone(execution.Files), execution.Data...)
		moduleStarlark, err := repositoryinputs.ModuleStarlark(root)
		if err != nil {
			why = append(why, fmt.Sprintf("the Starlark files MODULE.bazel loads do not read: %v", err))
			unread = true
		}
		everyTarget = append(everyTarget, moduleStarlark...)
		extraInputs, extraErr := resolver.inputs(everyTarget)
		if extraErr != nil {
			why = append(why, fmt.Sprintf("what CI executes and MODULE.bazel loads does not resolve: %v", extraErr))
			unread = true
		}
		// A target whose inputs are not whole would name a member alone where another member's
		// change reaches it through the file that did not read, and the bot would remove the
		// wrong member: the file holds only targets whose inputs read whole.
		left := 0
		for _, target := range targets {
			if unread || target.Inputs == nil {
				left++
				continue
			}
			inputs := slices.Clone(target.Inputs)
			if command != "" {
				inputs = append(inputs, command)
			}
			target.Inputs, err = resolver.inputs(inputs)
			if err != nil {
				why = append(why, fmt.Sprintf("%s: %v", target.Label, err))
				left++
				continue
			}
			target.Inputs = append(target.Inputs, extraInputs...)
			slices.Sort(target.Inputs)
			target.Inputs = slices.Compact(target.Inputs)
			file.Targets = append(file.Targets, target)
		}
		if left > 0 {
			why = append(why, fmt.Sprintf("%d of the leg's %d failed targets are left out, as the files they read do not read whole", left, len(targets)))
		}
	}
	if found == 0 && statusErr == nil && parseErr == nil && status != 0 {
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

// Bazel reports FLAKY as a successful exit, but the leg's verdict treats it as a failure.
func failedTargets(s *bep.Stream, also []string, query func([]string) (*Graph, error)) ([]cievidence.FailedTarget, string) {
	var targets []cievidence.FailedTarget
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
		// whole is false where a file every target reads did not read; each target's Inputs then
		// stays nil, an input list the writer could not read whole.
		whole := g != nil
		var repositoryInputs map[string]int32
		for _, a := range also {
			if g == nil {
				break
			}
			model, carrier, err := g.repositoryInputs(wholeLabel(a))
			if err != nil {
				why = append(why, err.Error())
				whole = false
			} else if carrier {
				if repositoryInputs != nil {
					why = append(why, "the query holds more than one repository-input carrier")
					whole = false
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
				whole = false
			}
			shared = append(shared, files...)
		}
		for _, l := range labels {
			t := cievidence.FailedTarget{Label: l, Status: status[l]}
			if g != nil {
				files, err := g.files(l, repositoryInputs)
				if err != nil {
					why = append(why, err.Error())
				} else if whole {
					files = append(files, shared...)
					slices.Sort(files)
					t.Inputs = slices.Compact(files)
				}
				if i, ok := g.byLabel[mainLabel(l)]; ok {
					if found := undeclaredState(g.nodes[i]); len(found) > 0 {
						why = append(why, fmt.Sprintf("%s can read a state no input shows (%s)", l, strings.Join(found, ", ")))
					}
				}
			}
			targets = append(targets, t)
		}
	}
	return targets, strings.Join(why, "; ")
}

// undeclaredState names what lets a failed test fail from a state no input shows, so its failure
// cannot show that a group whose members reach none of its inputs is not at fault: the tags
// no-sandbox and local, and the rule's local = True, run it outside Bazel's sandbox;
// requires-network lets it reach the network (bazel/go/services.bzl's SANDBOX_EXITS); and
// job-service=<service> gives it a server the job's tests share (its JOB_SERVICE_TAG).
func undeclaredState(n node) []string {
	var found []string
	if n.local {
		found = append(found, "local = True")
	}
	for _, tag := range n.tags {
		if tag == "no-sandbox" || tag == "local" || tag == "requires-network" || strings.HasPrefix(tag, "job-service=") {
			found = append(found, tag)
		}
	}
	return found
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
