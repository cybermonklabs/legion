package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// previousBuildPin is the file the two-build tests' previous build is pinned by, relative to the
// root of the checkout.
const previousBuildPin = "packages/envoy/scripts/dispatch-previous-build-commit.txt"

func runRun(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "the shard plan the changes job wrote")
	job := flags.String("job", "", "shard, browser or lint: the matrix the entry is in")
	name := flags.String("entry", "", "the entry's name in the plan")
	keep := flags.String("keep", "", "the directory each invocation's build events, execution log and test logs go to")
	audit := flags.Bool("audit", false, "the daily audit mode: --config=audit after --config=ci")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command each group runs")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *planPath == "" || *name == "" || *keep == "" || !jobs[*job] {
		fmt.Fprintf(stderr, "bazel-shards run: takes --plan, --job (shard, browser or lint), --entry and --keep, and no argument\n%s", usage)
		return 2
	}
	p, err := readPlan(fromWorkingDirectory(*planPath))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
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
	env := append(os.Environ(), "CI_BASE_SHA="+p.CIBaseSHA, "REGISTRY_MODE="+p.RegistryMode, "REGISTRY_HEAD_SHA="+p.Head)
	var failed []string
	for _, g := range e.Groups {
		// One command a group, so the command ordinal of each invocation token is 0000.
		dir, err := filepath.Abs(filepath.Join(keepDir, g.Configuration+"-0000"))
		if err == nil {
			// Bazel 8.9.0 creates neither output file's directory.
			err = os.MkdirAll(dir, 0o755)
		}
		if err != nil {
			fmt.Fprintf(stderr, "bazel-shards run: %v\n", err)
			return 1
		}
		labels := filepath.Join(planDir, filepath.FromSlash(g.LabelsFile))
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
		// After a failure too: the logs of the tests that failed are the ones a reader wants.
		if err := keepTestLogs(filepath.Join(dir, "bep.json"), filepath.Join(dir, "testlogs")); err != nil {
			fmt.Fprintf(stderr, "::warning::bazel-shards run: the test logs of %s were not all kept: %v\n", g.Configuration, err)
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(stderr, "::error::bazel-shards run: %s %s: the Bazel command of %d of its %d configuration groups failed: %s\n",
			*job, e.Entry, len(failed), len(e.Groups), strings.Join(failed, ", "))
		return 1
	}
	fmt.Fprintf(stdout, "bazel-shards: %s %s: each of its %d configuration groups passed\n", *job, e.Entry, len(e.Groups))
	return 0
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
	if audit {
		args = append(args, "--config=audit")
	}
	args = append(args, g.Flags...)
	if g.RunUnder != "" {
		// A second --run_under replaces .bazelrc's, so the wrapper runs after the one that puts a
		// target's tools first on PATH.
		args = append(args, "--run_under=//bazel/tools:with_tools "+filepath.Join(root, filepath.FromSlash(g.RunUnder)))
	}
	if g.Command == "test" {
		args = append(args, "--nozip_undeclared_test_outputs")
	}
	return append(args,
		"--build_event_json_file="+filepath.Join(dir, "bep.json"),
		"--execution_log_compact_file="+filepath.Join(dir, "execution-log.binpb.zst"),
		"--target_pattern_file="+labels)
}

// keepTestLogs copies, for each test result the build events name, the testlogs directory that
// holds its test.log (test.xml, the test's undeclared outputs and its other logs beside it) under
// dest, at the path it has below Bazel's testlogs directory, so the path keeps the configuration.
// A build-only invocation, or one that ended before it wrote build events, keeps nothing.
func keepTestLogs(events, dest string) error {
	raw, err := os.ReadFile(events)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var problems []error
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event struct {
			ID struct {
				TestResult *json.RawMessage `json:"testResult"`
			} `json:"id"`
			TestResult struct {
				TestActionOutput []struct {
					Name string `json:"name"`
					URI  string `json:"uri"`
				} `json:"testActionOutput"`
			} `json:"testResult"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			problems = append(problems, fmt.Errorf("%s: %v", events, err))
			continue
		}
		if event.ID.TestResult == nil {
			continue
		}
		for _, output := range event.TestResult.TestActionOutput {
			if output.Name != "test.log" {
				continue
			}
			u, err := url.Parse(output.URI)
			if err != nil || u.Scheme != "file" {
				// A log Bazel did not download names no file here.
				continue
			}
			dir := filepath.Dir(u.Path)
			_, relative, found := strings.Cut(filepath.ToSlash(dir), "/testlogs/")
			if !found {
				problems = append(problems, fmt.Errorf("%s is under no testlogs directory", u.Path))
				continue
			}
			if err := copyTree(dir, filepath.Join(dest, filepath.FromSlash(relative))); err != nil {
				problems = append(problems, err)
			}
		}
	}
	return errors.Join(problems...)
}

// copyTree copies the files under src to dst, following symbolic links, as `cp -RL` does.
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()|0o200)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	children, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := copyTree(filepath.Join(src, child.Name()), filepath.Join(dst, child.Name())); err != nil {
			return err
		}
	}
	return nil
}
