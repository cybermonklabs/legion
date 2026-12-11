package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const statusIncomplete = 3
const annotationsOutput = "test.outputs_manifest__ANNOTATIONS"
const incompleteMarker = "INCOMPLETE:"

type selectionFlags struct {
	plan, entry, source, root, selection *string
	leg                                  *int
}

type invocationIdentity struct {
	Head          string `json:"head"`
	RunID         string `json:"run_id"`
	Attempt       string `json:"run_attempt"`
	Entry         string `json:"entry"`
	Configuration string `json:"configuration"`
}

func addSelectionFlags(flags *flag.FlagSet) selectionFlags {
	return selectionFlags{
		plan:      flags.String("plan", "", "immutable configured plan"),
		entry:     flags.String("entry", "", "dedicated entry name"),
		source:    flags.String("source", "", "source caller/unit, instead of entry"),
		leg:       flags.Int("leg", 1, "literal source leg, from 1"),
		root:      flags.String("root", defaultRoot(), "checkout root"),
		selection: flags.String("selection", "", "digest frozen by an earlier list call"),
	}
}

func selectedEntry(f selectionFlags) (*shardPlan, entry, string, error) {
	if *f.plan == "" || (*f.entry == "") == (*f.source == "") {
		return nil, entry{}, "", fmt.Errorf("takes --plan and exactly one of --entry or --source")
	}
	path := fromWorkingDirectory(*f.plan)
	p, err := readPlan(path)
	if err != nil {
		return nil, entry{}, "", err
	}
	head, err := gitOutput(*f.root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, entry{}, "", err
	}
	if err := p.checkIdentity(head, os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT")); err != nil {
		return nil, entry{}, "", err
	}
	if p.Event == "" && p.PlacementError != "" {
		return nil, entry{}, "", fmt.Errorf("local placement is incomplete: %s", p.PlacementError)
	}
	var chosen entry
	found := false
	for _, e := range p.Entries {
		if *f.entry != "" && e.Entry == *f.entry || *f.source != "" && e.Caller+"/"+e.Unit == *f.source && e.Leg == *f.leg {
			if found {
				return nil, entry{}, "", fmt.Errorf("source identifies more than one entry")
			}
			chosen, found = e, true
		}
	}
	if !found {
		return nil, entry{}, "", fmt.Errorf("configured plan holds no requested group %s%s leg %d", *f.entry, *f.source, *f.leg)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, entry{}, "", err
	}
	hash := sha256.Sum256(raw)
	digest := hex.EncodeToString(hash[:])
	if *f.selection != "" && *f.selection != digest {
		return nil, entry{}, "", fmt.Errorf("configured selection changed after list-only")
	}
	return p, chosen, digest, nil
}

func (p *shardPlan) checkIdentity(head, runID, attempt string) error {
	if head != p.Head {
		return fmt.Errorf("configured plan belongs to %s, checkout is %s", p.Head, head)
	}
	if p.Event != "" && (runID == "" || attempt == "" || p.RunID != runID || p.Attempt != attempt) {
		return fmt.Errorf("configured plan belongs to another run or attempt")
	}
	return nil
}

func runList(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards list", flag.ContinueOnError)
	flags.SetOutput(stderr)
	selection := addSelectionFlags(flags)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	p, e, digest, err := selectedEntry(selection)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_ = p
	labels := []string{}
	if e.Selected {
		for _, g := range e.Groups {
			labels = append(labels, g.Labels...)
		}
	}
	if err := json.NewEncoder(stdout).Encode(struct {
		Entry     string   `json:"entry"`
		Selected  bool     `json:"selected"`
		Labels    []string `json:"labels"`
		Selection string   `json:"selection"`
		Command   string   `json:"command"`
	}{e.Entry, e.Selected, labels, digest, e.Groups[0].Command}); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func runRun(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	selection := addSelectionFlags(flags)
	keep := flags.String("keep", "", "raw native evidence directory")
	bazel := flags.String("bazel", "bazel", "Bazel executable")
	reader := flags.String("verdict-reader", "", "existing bazel-cache native verdict executable")
	local := flags.Bool("local", false, "run a local plan with native evidence, never a CI plan")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *keep == "" || *reader == "" {
		fmt.Fprintln(stderr, "run requires --keep, --verdict-reader and no positional arguments")
		return 2
	}
	p, e, _, err := selectedEntry(selection)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return statusIncomplete
	}
	if *local && p.Event != "" || !*local && p.Event == "" {
		fmt.Fprintln(stderr, "local execution and plan identity disagree")
		return statusIncomplete
	}
	if !e.Selected {
		fmt.Fprintf(stdout, "%s: complete manifest requests no work for this entry\n", e.Entry)
		return 0
	}
	failed, incomplete := false, false
	for _, g := range e.Groups {
		if g.Execution != "bazel" {
			fmt.Fprintln(stderr, "native configured quality work has no executable graph invocation here")
			incomplete = true
			continue
		}
		dir := fromWorkingDirectory(*keep)
		if len(e.Groups) > 1 {
			dir = filepath.Join(dir, g.Configuration)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(stderr, err)
			incomplete = true
			continue
		}
		// Requested labels and source/run/head identity are written before the command starts.
		// A cancelled command can leave an incomplete invocation, never an earlier pass.
		if err := os.WriteFile(filepath.Join(dir, "targets.txt"), []byte(strings.Join(g.Labels, "\n")+"\n"), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			incomplete = true
			continue
		}
		identity, _ := json.Marshal(invocationIdentity{p.Head, p.RunID, p.Attempt, e.Entry, g.Configuration})
		if err := os.WriteFile(filepath.Join(dir, "invocation.json"), identity, 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			incomplete = true
			continue
		}
		reset := false
		for _, name := range []string{"bep.json", "execution-log.binpb.zst", "verdict.json"} {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				fmt.Fprintln(stderr, err)
				reset = true
			}
		}
		if reset {
			incomplete = true
			continue
		}
		labels := filepath.Join(filepath.Dir(fromWorkingDirectory(*selection.plan)), filepath.FromSlash(g.LabelsFile))
		command := groupCommand(g, *selection.root, labels, dir)
		fmt.Fprintf(stdout, "bazel-shards: %s: %s %s\n", g.Configuration, *bazel, strings.Join(command, " "))
		cmd := exec.Command(*bazel, command...)
		cmd.Dir = *selection.root
		cmd.Env = commandEnvironment(p)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(stderr, err)
			incomplete = true
		}
		state, err := nativeResult(*reader, g, filepath.Join(dir, "bep.json"), labels, dir)
		if err != nil {
			fmt.Fprintln(stderr, err)
		}
		failed = failed || state == 1
		incomplete = incomplete || state == statusIncomplete
	}
	if failed {
		return 1
	}
	if incomplete {
		return statusIncomplete
	}
	return 0
}

func commandEnvironment(p *shardPlan) []string {
	env := slices.DeleteFunc(os.Environ(), func(value string) bool {
		return strings.HasPrefix(value, "CI_BASE_SHA=") || strings.HasPrefix(value, "CI_COMPARISON_KIND=") || strings.HasPrefix(value, "REGISTRY_MODE=") || strings.HasPrefix(value, "REGISTRY_HEAD_SHA=")
	})
	if p.Comparison != nil {
		env = append(env, "CI_COMPARISON_KIND=none")
	} else {
		env = append(env, "CI_BASE_SHA="+p.CIBaseSHA)
	}
	return append(env, "REGISTRY_MODE="+p.RegistryMode, "REGISTRY_HEAD_SHA="+p.Head)
}

// groupCommand retains the native command, flag order, tool wrapper and raw evidence paths.
// There is deliberately no cache bundle, uploader, packed result, or disk-cache collection.
func groupCommand(g group, root, labels, dir string) []string {
	args := append(slices.Clone(g.StartupFlags), g.Command, "--config=ci")
	args = append(args, g.Flags...)
	if g.RunUnder != "" {
		cpu := filepath.Join(os.Getenv("RUNNER_TEMP"), "go-test-events/cpu")
		args = append(args, "--run_under="+filepath.Join(root, g.RunUnder)+" --bazel", "--test_env=GO_CPU_DIR="+cpu, "--test_env=GITHUB_JOB", "--test_env=GITHUB_ACTION", "--sandbox_writable_path="+cpu)
	}
	if g.Command == "test" {
		args = append(args, "--nozip_undeclared_test_outputs")
	}
	return append(args, "--build_event_json_file="+filepath.Join(dir, "bep.json"), "--execution_log_compact_file="+filepath.Join(dir, "execution-log.binpb.zst"), "--target_pattern_file="+labels)
}

// nativeResult ranks a real failure above incomplete evidence above pass. Success requires a
// terminal result for every requested label, including cache-served results of this invocation.
func nativeResult(reader string, g group, path, labels, dir string) (int, error) {
	command := exec.Command(reader, "verdict", "--command", g.Command, "--requested", labels, path)
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	raw, err := command.Output()
	if err != nil {
		return statusIncomplete, fmt.Errorf("native verdict reader: %w: %s", err, diagnostics.String())
	}
	var report struct {
		Outcome  string `json:"outcome"`
		Complete bool   `json:"complete"`
	}
	decodeErr := json.Unmarshal(raw, &report)
	writeErr := os.WriteFile(filepath.Join(dir, "verdict.json"), raw, 0o644)
	if decodeErr == nil && report.Outcome == "FAIL" {
		return 1, writeErr
	}
	if decodeErr != nil {
		return statusIncomplete, decodeErr
	}
	if writeErr != nil {
		return statusIncomplete, writeErr
	}
	if report.Outcome != "PASS" || !report.Complete {
		return statusIncomplete, nil
	}
	// INCOMPLETE annotations are supplemental native test outputs, not another verdict
	// interpreter. The existing reader above alone decides confirmed failure and pass.
	stream, err := bep.ReadFile(path)
	if err != nil {
		return statusIncomplete, err
	}
	for _, result := range stream.TestResults {
		for _, output := range result.Outputs {
			if output.Name != annotationsOutput {
				continue
			}
			var body []byte
			switch output.Kind {
			case bep.FileContents:
				body = output.Contents
			case bep.FileURI:
				uri, err := url.Parse(output.URI)
				if err != nil || uri.Scheme != "file" {
					return statusIncomplete, fmt.Errorf("unreadable annotations URI")
				}
				body, err = os.ReadFile(uri.Path)
				if err != nil {
					return statusIncomplete, err
				}
			default:
				return statusIncomplete, fmt.Errorf("unreadable annotations output")
			}
			for line := range bytes.Lines(body) {
				if bytes.HasPrefix(line, []byte(incompleteMarker)) {
					return statusIncomplete, nil
				}
			}
		}
	}
	return 0, nil
}
