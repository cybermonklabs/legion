package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// previousBuildPin is the file the two-build tests' previous build is pinned by, relative to the
// root of the checkout.
const previousBuildPin = "packages/envoy/scripts/dispatch-previous-build-commit.txt"

// A target marks itself incomplete in its test annotations: Bazel's test result has only pass and
// fail, so the result travels beside the exit status. Each *.part file a test writes into
// TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR, Bazel's test-setup.sh joins into the test's
// test.outputs_manifest/ANNOTATIONS, which the TestResult's testActionOutput names
// annotationsOutput (Bazel 8.9.0's TestFileNameConstants). A line of it that starts with
// incompleteMarker marks the target incomplete, the rest of the line its reason.
const (
	annotationsOutput = "test.outputs_manifest__ANNOTATIONS"
	incompleteMarker  = "INCOMPLETE:"
)

// statusIncomplete is run's status where no group's command or collection failed and a target
// marked itself incomplete: neither a failure (1) nor a pass (0).
const statusIncomplete = 3

// incompleteTarget is a target that marked itself incomplete in a group, with its reason.
type incompleteTarget struct {
	configuration, label, reason string
}

func runRun(args []string, stdout, stderr io.Writer) (status int) {
	flags := flag.NewFlagSet("bazel-shards run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "the shard plan the changes job wrote")
	job := flags.String("job", "", "shard, browser or lint: the matrix the entry is in")
	name := flags.String("entry", "", "the entry's name in the plan")
	keep := flags.String("keep", "", "the directory each invocation's build events, execution log and test logs go to")
	results := flags.String("results", "", "the job's packed results artifact directory")
	cache := flags.String("cache", "", "the job's packed cache artifact directory")
	diskCache := flags.String("disk-cache", "", "the local disk cache to collect after each invocation")
	audit := flags.Bool("audit", false, "clean before each required group and disable all result-cache reads after configuration flags")
	local := flags.Bool("local", false, "a local run: it takes a local plan alone and no --disk-cache, and each invocation's origin records the plan's head and its base or no-base fact and no GitHub run, which the uploader refuses")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command each group runs")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *planPath == "" || *name == "" || *keep == "" || *results == "" || *cache == "" || !jobs[*job] {
		fmt.Fprintf(stderr, "bazel-shards run: takes --plan, --job (shard, browser or lint), --entry, --keep, --results and --cache, and no argument\n%s", usage)
		return 2
	}
	if *local && *diskCache != "" {
		fmt.Fprintf(stderr, "bazel-shards run: --local takes no --disk-cache: the uploader refuses a local origin, so a local run collects no cache payload\n%s", usage)
		return 2
	}
	p, err := readPlan(fromWorkingDirectory(*planPath))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
		return 1
	}
	if *local && !p.Local {
		fmt.Fprintf(stderr, "bazel-shards run: --local takes a local plan, one plan wrote with no --event-name, and %s is a plan of CI\n", *planPath)
		return 1
	}
	e, ok := p.entry(*job, *name)
	if !ok {
		fmt.Fprintf(stderr, "bazel-shards run: the plan holds no %s entry %s\n", *job, *name)
		return 1
	}
	absRoot, err := filepath.Abs(*root)
	if err == nil && p.TwoBuildsPrevious != nil {
		pin := p.TwoBuildsPrevious.Commit + "\n" + p.TwoBuildsPrevious.SHA256 + "\n"
		err = os.WriteFile(filepath.Join(absRoot, filepath.FromSlash(previousBuildPin)), []byte(pin), 0o644)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
		return 1
	}
	planDir, err := filepath.Abs(filepath.Dir(fromWorkingDirectory(*planPath)))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
		return 1
	}
	keepDir := fromWorkingDirectory(*keep)
	resultsDir, cacheDir := fromWorkingDirectory(*results), fromWorkingDirectory(*cache)
	diskCacheDir := *diskCache
	if diskCacheDir != "" {
		diskCacheDir = fromWorkingDirectory(diskCacheDir)
	}
	env := commandEnvironment(p)
	// A local run takes nothing from the GitHub environment, and its origin names no GitHub run. It
	// has no disk cache to collect, so bep.Bundle writes its cache directories with invocation-id.txt
	// alone, and its results whole, as a CI run's.
	origin := bep.Origin{HeadSHA: p.Head, Job: *job + "-" + e.Entry, Architecture: e.Architecture}
	if origin.Architecture == "x86-64" {
		origin.Architecture = "x64"
	}
	var scope bep.CacheScope
	if *local {
		origin.Local = localOrigin(p)
	} else {
		origin.Repository, origin.Event = os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_EVENT_NAME")
		origin.RunID, _ = strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
		origin.Attempt, _ = strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
		scope = bep.CacheScopeOf(origin.Event, os.Getenv("GITHUB_REF"))
	}
	if *job == "shard" {
		// Child diagnostics and live samples share stderr, never command-machine stdout.
		stderr = &runnerLogWriter{out: stderr}
		ticker := time.NewTicker(runnerSampleInterval)
		stop, ready := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		sample := func() error {
			err := sampleRunnerResources(absRoot, stderr)
			if err != nil {
				_, writeErr := fmt.Fprintf(stderr, "::error::bazel-shards run: runner resources: %v\n", err)
				return errors.Join(err, writeErr)
			}
			return nil
		}
		go func() { done <- runnerSamples(stop, ticker.C, sample, ready) }()
		<-ready
		defer func() {
			close(stop)
			ticker.Stop()
			if err := <-done; err != nil {
				fmt.Fprintf(stderr, "::error::bazel-shards run: runner resource sampling failed: %v\n", err)
				status = 1
			}
		}()
	}
	var failed []string
	var incomplete []incompleteTarget
	for _, g := range e.Groups {
		before := len(failed)
		token := g.Configuration + "-0000"
		// One command a group, so the command ordinal of each invocation token is 0000.
		dir, err := filepath.Abs(filepath.Join(keepDir, token))
		if err == nil {
			// Bazel 8.9.0 creates neither output file's directory.
			err = os.MkdirAll(dir, 0o755)
		}
		if err != nil {
			fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
			return 1
		}
		labels := filepath.Join(planDir, filepath.FromSlash(g.LabelsFile))
		if *audit {
			// Clean synchronously in the same output base as this group's command. Plain
			// clean clears action state and outputs, but keeps fetched repositories.
			cleanArgs := append(append([]string{}, g.StartupFlags...), "clean")
			fmt.Fprintf(stdout, "bazel-shards: %s: %s %s\n", g.Configuration, *bazel, strings.Join(cleanArgs, " "))
			clean := exec.Command(*bazel, cleanArgs...)
			clean.Dir, clean.Env, clean.Stdout, clean.Stderr = absRoot, env, stdout, stderr
			if err := clean.Run(); err != nil {
				fmt.Fprintf(stderr, "::error::bazel-shards run: clean before %s: %v\n", g.Configuration, err)
				failed = append(failed, g.Configuration+" (audit clean failed)")
				continue
			}
		}
		command := groupCommand(g, *audit, absRoot, labels, dir)
		fmt.Fprintf(stdout, "bazel-shards: %s, %d labels: %s %s\n", g.Configuration, g.Count, *bazel, strings.Join(command, " "))
		cmd := exec.Command(*bazel, command...)
		cmd.Dir = absRoot
		cmd.Env = env
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
				return 1
			}
			failed = append(failed, fmt.Sprintf("%s (exit %d)", g.Configuration, exit.ExitCode()))
		}
		// Collect before the next configuration can replace Bazel's output files. A failed
		// test still has a complete invocation, which a CI run's uploader must read.
		invocation := origin
		invocation.Invocation, invocation.Command = token, g.Command
		m, err := bep.Bundle(bep.BundleInput{
			BEP: filepath.Join(dir, "bep.json"), ExecLog: filepath.Join(dir, "execution-log.binpb.zst"),
			DiskCache: diskCacheDir,
			Scope:     scope,
			Results:   filepath.Join(resultsDir, token),
			Cache:     filepath.Join(cacheDir, token),
			Origin:    invocation,
		})
		if m != nil {
			// The results are whole, a failed command's too, even where the cache collection
			// failed: read the markers of every target of the group.
			found, markerErr := incompleteTargets(g.Configuration, filepath.Join(resultsDir, token), m)
			err = errors.Join(err, markerErr)
			for _, t := range found {
				fmt.Fprintf(stdout, "bazel-shards: %s: %s is incomplete: %s\n", t.configuration, t.label, t.reason)
			}
			incomplete = append(incomplete, found...)
		}
		if err != nil {
			fmt.Fprintf(stderr, "::error::bazel-shards run: collect %s: %v\n", g.Configuration, err)
			if len(failed) == before {
				failed = append(failed, g.Configuration+" (collection failed)")
			} else {
				failed[len(failed)-1] += " (collection failed)"
			}
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(stderr, "::error::bazel-shards run: %s %s: the Bazel command of %d of its %d configuration groups failed: %s\n",
			*job, e.Entry, len(failed), len(e.Groups), strings.Join(failed, ", "))
		return 1
	}
	if len(incomplete) > 0 {
		fmt.Fprintf(stdout, "bazel-shards: %s %s: none of its %d configuration groups failed, and %d of its targets are incomplete, so it did not pass\n",
			*job, e.Entry, len(e.Groups), len(incomplete))
		return statusIncomplete
	}
	fmt.Fprintf(stdout, "bazel-shards: %s %s: each of its %d configuration groups passed\n", *job, e.Entry, len(e.Groups))
	return 0
}

// incompleteTargets reads the incomplete markers of the configuration's invocation that Bundle
// collected into results with the manifest m: each line that starts with incompleteMarker in each
// annotations report a TestResult names, whatever the result's status, once for each target and
// reason. A result that names no annotations has no marker. An annotations report it cannot read,
// or whose copy is no file, is an error, and it reads the others.
func incompleteTargets(configuration, results string, m *bep.Manifest) ([]incompleteTarget, error) {
	var found []incompleteTarget
	var errs []error
	for _, rr := range m.Results {
		for _, rep := range rr.Reports {
			if rep.Reference.Name != annotationsOutput {
				continue
			}
			if rep.SymlinkTarget != "" || len(rep.Members) > 0 {
				errs = append(errs, fmt.Errorf("%s: the copy %s of its annotations is no file", rr.Result.Label, rep.Path))
				continue
			}
			data, err := os.ReadFile(filepath.Join(results, filepath.FromSlash(rep.Path)))
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: its annotations: %w", rr.Result.Label, err))
				continue
			}
			for line := range bytes.Lines(data) {
				reason, ok := bytes.CutPrefix(bytes.TrimSuffix(line, []byte{'\n'}), []byte(incompleteMarker))
				if !ok {
					continue
				}
				t := incompleteTarget{configuration: configuration, label: rr.Result.Label, reason: string(bytes.TrimSpace(reason))}
				if !slices.Contains(found, t) {
					found = append(found, t)
				}
			}
		}
	}
	return found, errors.Join(errs...)
}

// commandEnvironment is the environment of each command of a group: the job's, with the plan's
// base as CI_BASE_SHA, or with CI_COMPARISON_KIND=none and no CI_BASE_SHA in a plan with no base,
// and the registry check's REGISTRY_MODE and REGISTRY_HEAD_SHA. Neither base variable the job
// itself holds reaches a command: a plan with no base never hands a command a base, and a plan
// with a base never the no-base fact.
func commandEnvironment(p *shardPlan) []string {
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "CI_BASE_SHA=") || strings.HasPrefix(variable, "CI_COMPARISON_KIND=")
	})
	if p.noBase() {
		env = append(env, "CI_COMPARISON_KIND="+comparisonNone)
	} else {
		env = append(env, "CI_BASE_SHA="+p.CIBaseSHA)
	}
	return append(env, "REGISTRY_MODE="+p.RegistryMode, "REGISTRY_HEAD_SHA="+p.Head)
}

// localOrigin is what a local run of the plan p records in place of a GitHub run: the plan's
// comparison, its base as kind commit, or the no-base fact as kind none, the facts each command's
// environment holds (commandEnvironment).
func localOrigin(p *shardPlan) *bep.LocalOrigin {
	if p.noBase() {
		return &bep.LocalOrigin{Comparison: bep.Comparison{Kind: comparisonNone}}
	}
	base := p.CIBaseSHA
	return &bep.LocalOrigin{Comparison: bep.Comparison{Kind: comparisonCommit, Commit: &base}}
}

// jobs are the matrices of a plan, each the job of ci.yaml of that name.
var jobs = map[string]bool{"shard": true, "browser": true, "lint": true}

// entry is the entry of the job's matrix with that name.
func (p *shardPlan) entry(job, name string) (entry, bool) {
	list := map[string][]entry{"shard": p.Shard, "browser": p.Browser, "lint": p.Lint}[job]
	for _, e := range list {
		if e.Entry == name {
			return e, true
		}
	}
	return entry{}, false
}

// groupCommand is the arguments of the one Bazel command of a group, as the package doc gives it,
// with the build events and the compact execution log written into dir, so that no invocation's
// files replace another's.
func groupCommand(g group, audit bool, root, labels, dir string) []string {
	args := append([]string{}, g.StartupFlags...)
	args = append(args, g.Command, "--config=ci")
	// Configuration flags may explicitly enable a disk cache or cached test results.
	// Audit's final read-disabling options below must override all of them.
	args = append(args, g.Flags...)
	if g.RunUnder != "" {
		// A second --run_under replaces .bazelrc's, so the wrapper runs after the one that puts a
		// target's tools first on PATH.
		args = append(args, "--run_under=//bazel/tools:with_tools "+filepath.Join(root, filepath.FromSlash(g.RunUnder)))
	}
	if g.Command == "test" {
		args = append(args, "--nozip_undeclared_test_outputs")
	}
	if audit {
		args = append(args, "--config=audit", "--disk_cache=", "--noremote_accept_cached")
		if g.Command == "test" {
			args = append(args, "--nocache_test_results")
		}
	}
	return append(args,
		"--build_event_json_file="+filepath.Join(dir, "bep.json"),
		"--nobuild_event_json_file_path_conversion",
		"--execution_log_compact_file="+filepath.Join(dir, "execution-log.binpb.zst"),
		"--target_pattern_file="+labels)
}

// Sample more often than the live-log requirement's 30-second maximum interval.
const runnerSampleInterval = 15 * time.Second

type runnerLogWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *runnerLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(p)
}

// runnerSamples acknowledges the first live sample before required work starts. It keeps
// sampling after an error, retains that failure, and joins before its caller returns.
func runnerSamples(stop <-chan struct{}, ticks <-chan time.Time, sample func() error, ready chan<- struct{}) error {
	firstErr := sample()
	close(ready)
	for {
		select {
		case <-stop:
			return firstErr
		case _, ok := <-ticks:
			if !ok {
				return errors.Join(firstErr, errors.New("resource sample clock stopped before groups ended"))
			}
			select {
			case <-stop:
				return firstErr
			default:
			}
			if err := sample(); firstErr == nil {
				firstErr = err
			}
		}
	}
}

func sampleRunnerResources(root string, out io.Writer) error {
	memoryText, diskText := "unknown", "unknown"
	meminfo, memoryErr := os.ReadFile("/proc/meminfo")
	if memoryErr == nil {
		var kib uint64
		kib, memoryErr = availableMemoryKiB(meminfo)
		if memoryErr == nil {
			memoryText = strconv.FormatUint(kib, 10)
		}
	}
	var stat syscall.Statfs_t
	diskErr := syscall.Statfs(root, &stat)
	if diskErr == nil {
		diskText = strconv.FormatUint(stat.Bavail*uint64(stat.Bsize)/1024, 10)
	}
	_, writeErr := fmt.Fprintf(out, "bazel-shards: runner resources at %s memory_available_kib=%s disk_available_kib=%s path=%q\n",
		time.Now().UTC().Format(time.RFC3339Nano), memoryText, diskText, root)
	return errors.Join(memoryErr, diskErr, writeErr)
}

// MemAvailable counts memory the runner can give another process, including reclaimable cache.
// It is the same host-level quantity the existing disk_watch sampler reads, not a pod limit.
func availableMemoryKiB(data []byte) (uint64, error) {
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		if value, ok := bytes.CutPrefix(line, []byte("MemAvailable:")); ok {
			fields := strings.Fields(string(value))
			if len(fields) != 2 || fields[1] != "kB" {
				return 0, fmt.Errorf("invalid MemAvailable reading %q", value)
			}
			return strconv.ParseUint(fields[0], 10, 64)
		}
	}
	return 0, errors.New("/proc/meminfo has no MemAvailable reading")
}
