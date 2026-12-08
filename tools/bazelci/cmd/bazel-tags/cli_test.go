package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const copyMarker = "BAZEL_TAGS_TEST_COPY"

// Copies run the real main or serve captured cquery JSON. They never run the test suite.
//
// Every go the tests and their copies start gets a build cache it can write. The ci configuration
// passes the job's GOCACHE to each test (.bazelrc), the sandbox mounts it read-only, and a go that
// cannot write its cache fails: under Bazel such a test's go builds into a cache of its own under
// TEST_TMPDIR, empty at the start.
func TestMain(m *testing.M) {
	if os.Getenv(copyMarker) != "" {
		switch filepath.Base(os.Args[0]) {
		case "bazel-tags":
			main()
		case "captured-cquery":
			os.Exit(serveCapturedQuery(os.Args[1:]))
		}
		fmt.Fprintln(os.Stderr, "unknown bazel-tags test copy")
		os.Exit(2)
	}
	if tmp := os.Getenv("TEST_TMPDIR"); tmp != "" && !writableDir(os.Getenv("GOCACHE")) {
		if err := os.Setenv("GOCACHE", filepath.Join(tmp, "gocache")); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// writableDir answers whether dir names a directory a file can be made in.
func writableDir(dir string) bool {
	if dir == "" {
		return false
	}
	probe, err := os.CreateTemp(dir, ".writable-")
	if err != nil {
		return false
	}
	probe.Close()
	return os.Remove(probe.Name()) == nil
}

func testCommands(t *testing.T) (cli, bazel string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli, bazel = filepath.Join(dir, "bazel-tags"), filepath.Join(dir, "captured-cquery")
	for _, name := range []string{cli, bazel} {
		if err := os.Symlink(self, name); err != nil {
			t.Fatal(err)
		}
	}
	return cli, bazel
}

func runCLI(t *testing.T, cli, root string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	// A copy started without TestMain would otherwise run this test and start more copies.
	if os.Getenv(copyMarker) != "" {
		t.Fatal("a bazel-tags test copy cannot start another test copy")
	}
	captures, err := filepath.Abs(filepath.Join("testdata", "cquery"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cli, args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), copyMarker+"=1", "BAZEL_TAGS_CQUERY_FIXTURES="+captures)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	t.Logf("%s %s\nexit %d\nstdout:\n%sstderr:\n%s", cli, strings.Join(args, " "), code, out.String(), errs.String())
	return out.String(), errs.String(), code
}

// This is the real command line, including default reads, the Bazel child, go work and go list.
// Only Bazel's expensive graph boundary uses captured output.
func TestTagsCLI(t *testing.T) {
	cli, bazel := testCommands(t)
	if built := os.Getenv("BAZEL_TAGS_CLI"); built != "" {
		cli = built
	}
	root := fixtureRepo(t, map[string]string{
		"go.work":                                  "go 1.27.3\n\nuse ./packages/envoy\n",
		".github/ci/configurations.json":           fixtureConfigurations,
		".github/workflows/ci.yaml":                fixtureWorkflow,
		"tools/bazelci/cmd/bazel-tags/hostgo.json": `{"entries":[]}`,
	})
	args := []string{"-root", root, "-bazel", bazel}
	if out, _, code := runCLI(t, cli, root, args...); code != 0 || out != "" {
		t.Fatalf("default configuration file: exit %d, uncovered files %q", code, out)
	}

	// Host Go covers an otherwise uncompiled tag, and -without exposes exactly that file.
	vet := darwinVet
	vet.TagsFrom, vet.Tags, vet.Cgo = "", [][]string{{"cachedrillneverbuilt"}}, "0"
	hostPath := filepath.Join(root, "tools/bazelci/cmd/bazel-tags/hostgo.json")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// An override, not the default workflow, supplies the bound for this invocation.
	savedWorkflow := filepath.Join(root, "saved-workflow.yaml")
	write(savedWorkflow, fixtureWorkflow)
	write(filepath.Join(root, ".github/workflows/ci.yaml"), "jobs:\n  shard:\n    timeout-minutes: 15\n")
	if out, errs, code := runCLI(t, cli, root, args...); code != 2 || out != "" || !strings.Contains(errs, "ends at 900 seconds") {
		t.Fatalf("default workflow bound: exit %d, output %q, stderr %q", code, out, errs)
	}
	if out, errs, code := runCLI(t, cli, root, append(slices.Clone(args), "-workflow", savedWorkflow)...); code != 0 || out != "" {
		t.Fatalf("workflow override: exit %d, output %q, stderr %q", code, out, errs)
	}
	write(filepath.Join(root, ".github/workflows/ci.yaml"), fixtureWorkflow)

	writeHostGo := func(entries []hostGoEntry) {
		t.Helper()
		raw, err := json.Marshal(struct {
			Entries []hostGoEntry `json:"entries"`
		}{entries})
		if err != nil {
			t.Fatal(err)
		}
		write(hostPath, string(raw))
	}
	writeHostGo([]hostGoEntry{vet})
	write(filepath.Join(root, drill), plainTag)
	if out, _, code := runCLI(t, cli, root, args...); code != 0 || out != "" {
		t.Fatalf("host-Go coverage: exit %d, uncovered files %q", code, out)
	}
	if out, _, code := runCLI(t, cli, root, append(slices.Clone(args), "-without", vetDarwin)...); code != 1 || out != drill+"\tcachedrillneverbuilt\n" {
		t.Fatalf("host-Go negative control: exit %d, uncovered files %q", code, out)
	}
	write(filepath.Join(root, drill), neverBuilt)
	if out, _, code := runCLI(t, cli, root, args...); code != 1 || out != drill+"\tcachedrillneverbuilt && !cachedrillneverbuilt\n" {
		t.Fatalf("genuinely uncompiled file: exit %d, uncovered files %q", code, out)
	}
	if err := os.Remove(filepath.Join(root, drill)); err != nil {
		t.Fatal(err)
	}

	vet.Target = "//packages/envoy:go_vet_nowhere"
	writeHostGo([]hostGoEntry{vet})
	if out, _, code := runCLI(t, cli, root, args...); code != 2 || out != "" {
		t.Fatalf("unrequested host-Go target: exit %d, output %q", code, out)
	}
	writeHostGo([]hostGoEntry{})

	// The saved input changes both compile flags and runner architecture.
	write(filepath.Join(root, runnerlogSource), "//go:build arm64 && e2e && race\n\npackage runnerlog\n")
	saved := filepath.Join(root, "saved-configurations.json")
	write(saved, strings.Replace(raceConfigurations, `"flags":`, `"startup_flags": ["--host_jvm_args=-Xmx1g"], "flags":`, 1))
	if out, _, code := runCLI(t, cli, root, append(slices.Clone(args), "-configurations", saved)...); code != 0 || out != "" {
		t.Fatalf("configuration override: exit %d, uncovered files %q", code, out)
	}
	if out, _, code := runCLI(t, cli, root, args...); code != 1 || !strings.HasPrefix(out, runnerlogSource+"\t") {
		t.Fatalf("default configuration cannot compile the saved input's file: exit %d, output %q", code, out)
	}
}

func serveCapturedQuery(args []string) int {
	verb := slices.Index(args, "cquery")
	if verb < 0 {
		fmt.Fprintln(os.Stderr, "expected a cquery command")
		return 2
	}
	for _, arg := range args[verb+1:] {
		if strings.HasPrefix(arg, "--host_jvm_args=") {
			fmt.Fprintln(os.Stderr, "a startup flag follows the command")
			return 2
		}
	}
	queryFile := ""
	for _, arg := range args[verb+1:] {
		if path, ok := strings.CutPrefix(arg, "--query_file="); ok {
			queryFile = path
		}
	}
	raw, err := os.ReadFile(queryFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	queries := runnerlogQueries
	if slices.Contains(args, "--config=race") && slices.Contains(args, "--config=e2e") {
		queries = raceQueries
	}
	name, ok := queries[strings.TrimSpace(string(raw))]
	if !ok {
		fmt.Fprintf(os.Stderr, "no captured query for %s", raw)
		return 2
	}
	raw, err = os.ReadFile(filepath.Join(os.Getenv("BAZEL_TAGS_CQUERY_FIXTURES"), name))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if _, err := os.Stdout.Write(raw); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}
