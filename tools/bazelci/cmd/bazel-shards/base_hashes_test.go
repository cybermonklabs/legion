package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestMain also serves as the Bazel and the bazel-diff of
// TestRunPlanHashesABaseThatPredatesTheJobsHomeRC: a wrapper script runs this binary with
// BAZEL_SHARDS_TEST_TOOL naming which one it is.
func TestMain(m *testing.M) {
	switch os.Getenv("BAZEL_SHARDS_TEST_TOOL") {
	case "bazel":
		os.Exit(rcReadingBazel(os.Args[1:]))
	case "bazel-diff":
		os.Exit(workspaceReadingBazelDiff(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// The commands that take build's options, so that an rc file's `build` lines apply to them
// (Bazel's command inheritance); `query`, `mod` and `version` take none.
var buildInheritingCommands = map[string]bool{
	"aquery": true, "build": true, "clean": true, "coverage": true, "cquery": true, "fetch": true, "info": true, "run": true, "test": true,
}

// rcReadingBazel starts a command as far as Bazel 8's rc files decide whether it starts: it reads
// the workspace's .bazelrc and $HOME/.bazelrc, takes the lines that apply to the command (common,
// always, the command and the commands it inherits from), and refuses a --config that no rc line
// defines, with Bazel's message and exit status. It logs each command, its directory and the count
// of option lines it took from the home rc to $STAND_IN_LOG.
func rcReadingBazel(args []string) int {
	command := ""
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			command = arg
			break
		}
	}
	applies := map[string]bool{"always": true, "common": true, command: true, "build": buildInheritingCommands[command]}
	defined := map[string]bool{}
	var configs []string
	homeOptions := 0
	home := filepath.Join(os.Getenv("HOME"), ".bazelrc")
	for _, rc := range []string{".bazelrc", home} {
		body, err := os.ReadFile(rc)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		for _, line := range strings.Split(string(body), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
				continue
			}
			if _, config, ok := strings.Cut(fields[0], ":"); ok {
				defined[config] = true
				continue
			}
			if !applies[fields[0]] {
				continue
			}
			if rc == home {
				homeOptions++
			}
			for _, field := range fields[1:] {
				if config, ok := strings.CutPrefix(field, "--config="); ok {
					configs = append(configs, config)
				}
			}
		}
	}
	for _, arg := range args {
		if config, ok := strings.CutPrefix(arg, "--config="); ok {
			configs = append(configs, config)
		}
	}
	directory, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := appendLine(os.Getenv("STAND_IN_LOG"), fmt.Sprintf("%s\t%s\t%d", directory, command, homeOptions)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	for _, config := range configs {
		if !defined[config] {
			fmt.Fprintf(os.Stderr, "ERROR: Config value '%s' is not defined in any .rc file\n", config)
			return 2
		}
	}
	if command == "info" {
		fmt.Println(filepath.Join(directory, "output-base"))
	}
	return 0
}

// workspaceReadingBazelDiff does to its workspace what can stop bazel-diff 81's generate-hashes
// there: it runs the Bazel commands bazel-diff runs (info, version, mod, query, info, in its order)
// through --bazelPath in --workspacePath, and fails as bazel-diff does when one fails. Its hashes
// are empty, and get-impacted-targets reports //p:a_test.
func workspaceReadingBazelDiff(args []string) int {
	flags := map[string]string{}
	for i := 1; i+1 < len(args); i++ {
		if strings.HasPrefix(args[i], "--") {
			flags[args[i]] = args[i+1]
		}
	}
	switch args[0] {
	case "generate-hashes":
		for _, command := range [][]string{{"info", "output_base"}, {"version"}, {"mod", "graph"}, {"query", "//...:all-targets"}, {"info", "workspace"}} {
			run := exec.Command(flags["--bazelPath"], command...)
			run.Dir = flags["--workspacePath"]
			run.Stdout, run.Stderr = io.Discard, os.Stderr
			if err := run.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "[Error] bazel %s failed: %v\n", command[0], err)
				return 1
			}
		}
		return writeOrFail(args[len(args)-1], "{}")
	case "get-impacted-targets":
		return writeOrFail(flags["--output"], "//p:a_test\n")
	}
	fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
	return 2
}

func writeOrFail(path, body string) int {
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(file, line); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// On a pull request the planner hashes the base commit in a worktree of it, under the job's
// ~/.bazelrc, which setup-bazel wrote for the head tree: home-rc.sh's lines, then the lines
// sandbox-rc.sh prints for CI's sandbox. A base from before those lines must still hash. Here the
// base's .bazelrc holds none of the head's lines, the head's is this checkout's, and the planner
// must plan from bazel-diff's impacted targets.
func TestRunPlanHashesABaseThatPredatesTheJobsHomeRC(t *testing.T) {
	headRC, err := os.ReadFile("../../../../.bazelrc")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RUNNER_TEMP", t.TempDir())
	if out, err := exec.Command("bash", "../../../../.github/actions/setup-bazel/home-rc.sh").CombinedOutput(); err != nil {
		t.Fatalf("home-rc.sh: %v\n%s", err, out)
	}
	sandboxRC, err := exec.Command("bash", "../../../../.github/actions/setup-bazel/sandbox-rc.sh").Output()
	if err != nil {
		t.Fatalf("sandbox-rc.sh: %v", err)
	}
	homeRCPath := filepath.Join(home, ".bazelrc")
	written, err := os.ReadFile(homeRCPath)
	if err != nil {
		t.Fatal(err)
	}
	homeRC := string(written) + string(sandboxRC)
	if err := os.WriteFile(homeRCPath, []byte(homeRC), 0o644); err != nil {
		t.Fatal(err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, tool := range []string{"bazel", "bazel-diff"} {
		wrapper := fmt.Sprintf("#!/bin/sh\nBAZEL_SHARDS_TEST_TOOL=%s exec '%s' \"$@\"\n", tool, executable)
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(bin, "bazel.log")
	t.Setenv("BAZEL_DIFF", filepath.Join(bin, "bazel-diff"))
	t.Setenv("STAND_IN_LOG", log)

	root, base, _ := plannedRepository(t,
		map[string]string{"MODULE.bazel": "module(name = \"planned\")\n", ".bazelversion": "8.0.0\n", ".bazelrc": "build:ci --verbose_failures\n"},
		map[string]string{".bazelrc": string(headRC), "p/BUILD.bazel": "\n"})
	p := runPlanWith(t, root, base, "pull_request", filepath.Join(bin, "bazel"), dependencies{})
	if got, want := selectedPopulation(p), map[string][]string{"example-1": {"//p:a_test"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selected population = %v, want %v", got, want)
	}

	// The base's own commands read the home rc's lines, as the job's do.
	wantOptions := 0
	for _, line := range strings.Split(homeRC, "\n") {
		if strings.HasPrefix(line, "common ") || strings.HasPrefix(line, "build ") {
			wantOptions++
		}
	}
	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
		if fields := strings.Split(line, "\t"); len(fields) == 3 && filepath.Base(fields[0]) == "base" && fields[1] == "info" && fields[2] == fmt.Sprint(wantOptions) {
			return
		}
	}
	t.Fatalf("no info in the base worktree read the home rc's %d option lines; the stand-in Bazel logged:\n%s", wantOptions, logged)
}
