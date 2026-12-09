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
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// checkSpec is generated from configured native attributes, not from an ambient
// checkout or the CI event. Every file it names is in this test's runfiles.
type checkSpec struct {
	Schema     int               `json:"schema"`
	Check      string            `json:"check"`
	Projection string            `json:"projection"`
	Tool       string            `json:"tool"`
	Resolution string            `json:"resolution"`
	Platform   string            `json:"platform"`
	Files      map[string]string `json:"files"`
	Policy     []string          `json:"policy"`
	Fixtures   string            `json:"fixtures"`
}

func runfile(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	for _, dir := range []string{os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"), os.Args[0] + ".runfiles"} {
		if dir != "" {
			candidate := filepath.Join(dir, path)
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	return path
}

func check(args []string) (status int, err error) {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	specPath := flags.String("spec", "", "Configured native check specification")
	result := flags.String("result", "", "Native action output, written only after a successful check")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if *specPath == "" || flags.NArg() != 0 {
		return 2, errors.New("check requires --spec FILE")
	}
	if *result != "" {
		defer func() {
			if status == 0 && err == nil {
				err = writeJSON(*result, map[string]any{"schema": schema, "status": status})
			}
		}()
	}
	var spec checkSpec
	if err := readJSON(runfile(*specPath), &spec); err != nil {
		return 2, err
	}
	if spec.Schema != schema || (spec.Check != "census" && spec.Check != "census_policy" && spec.Check != "shellcheck") || spec.Platform != runtime.GOOS+"-"+runtime.GOARCH || spec.Tool == "" {
		return 2, errors.New("invalid check specification or execution platform")
	}
	// No caller secrets, shell settings, transport credentials or PATH suffix reach
	// a checker. Go supplies all filesystem and process operations the adapter needs.
	scratch, err := os.MkdirTemp("", "lint-check-")
	if err != nil {
		return 2, err
	}
	defer os.RemoveAll(scratch)
	if err := os.Mkdir(filepath.Join(scratch, "home"), 0700); err != nil {
		return 2, err
	}
	tool, err := filepath.Abs(runfile(spec.Tool))
	if err != nil {
		return 2, err
	}
	env := []string{"PATH=" + filepath.Dir(tool), "HOME=" + filepath.Join(scratch, "home"), "TMPDIR=" + scratch, "LANG=C", "LC_ALL=C", "NO_COLOR=1"}
	if spec.Resolution == "" {
		return 2, errors.New("missing declared tool resolution")
	}
	var resolution struct {
		Version     string `json:"version"`
		Platform    string `json:"platform"`
		Executables map[string]struct {
			SHA256 string `json:"sha256"`
		} `json:"executables"`
	}
	if err := readJSON(runfile(spec.Resolution), &resolution); err != nil {
		return 2, err
	}
	role := "conftest"
	if spec.Check == "shellcheck" {
		role = "shellcheck"
	}
	toolDigest, err := fileDigest(tool)
	if err != nil {
		return 2, err
	}
	if resolution.Platform != spec.Platform || resolution.Version == "" || resolution.Executables[role].SHA256 != toolDigest {
		return 2, fmt.Errorf("%s executable, version or platform does not match declared resolution", role)
	}
	if spec.Check != "census_policy" {
		for path, source := range spec.Files {
			if !relative(path) {
				return 2, fmt.Errorf("invalid imported input path %q", path)
			}
			data, err := os.ReadFile(runfile(source))
			if err != nil {
				return 2, fmt.Errorf("preparation input %q: %w", path, err)
			}
			if path == "preparation-error.json" {
				return 2, fmt.Errorf("preparation error: %s", bytes.TrimSpace(data))
			}
			if err := writeFile(filepath.Join(scratch, path), data, 0644); err != nil {
				return 2, err
			}
		}
		if !relative(spec.Projection) {
			return 2, errors.New("missing declared projection")
		}
	}
	if spec.Check == "shellcheck" {
		return runShellcheck(filepath.Join(scratch, spec.Projection), scratch, tool, env)
	}
	policyDir := filepath.Join(scratch, "policy")
	if len(spec.Policy) == 0 || spec.Fixtures == "" {
		return 2, errors.New("missing census policy or fixtures")
	}
	for _, path := range spec.Policy {
		data, err := os.ReadFile(runfile(path))
		if err != nil {
			return 2, err
		}
		if err := writeFile(filepath.Join(policyDir, filepath.Base(path)), data, 0644); err != nil {
			return 2, err
		}
	}
	fixtures, err := filepath.Abs(runfile(spec.Fixtures))
	if err != nil {
		return 2, err
	}
	verify := commandStatus(tool, []string{"verify", "--policy", "policy", "--data", fixtures}, scratch, env, os.Stdout, os.Stderr)
	if spec.Check == "census_policy" {
		return verify, nil
	}
	var census censusInput
	if err := readJSON(filepath.Join(scratch, spec.Projection), &census); err != nil {
		return 2, err
	}
	if census.Schema != schema || !census.Comparison.valid() {
		return 2, errors.New("invalid census projection schema or comparison")
	}
	var markdown censusMarkdownFacts
	if census.ClassTable != nil {
		markdown = censusMarkdown([]byte(*census.ClassTable))
	}
	if err := writeJSON(filepath.Join(scratch, "census-markdown.json"), map[string]any{"census_markdown": markdown}); err != nil {
		return 2, err
	}
	tested := commandStatus(tool, []string{"test", "--parser", "json", "--policy", "policy", "--data", "census-markdown.json", spec.Projection}, scratch, env, os.Stdout, os.Stderr)
	return max(verify, tested), nil
}

func commandStatus(tool string, args []string, dir string, env []string, stdout, stderr io.Writer) int {
	cmd := exec.Command(tool, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, stdout, stderr
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() >= 0 {
		return exited.ExitCode()
	}
	fmt.Fprintf(stderr, "%s: no process status was recorded: %v\n", tool, err)
	return 2
}

// shellcheck is also exposed for the small fixture harness. Native checks call it
// with files already copied from their declared runfiles, never from a checkout.
func shellcheck(args []string) (int, error) {
	flags := flag.NewFlagSet("shellcheck", flag.ContinueOnError)
	projection := flags.String("projection", "", "Prepared shellcheck.json")
	root := flags.String("inputs", "", "Prepared input root")
	tool := flags.String("tool", "", "Resolved ShellCheck executable")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if *projection == "" || *root == "" || *tool == "" || flags.NArg() != 0 {
		return 2, errors.New("shellcheck requires --projection, --inputs and --tool")
	}
	executable, err := filepath.Abs(*tool)
	if err != nil {
		return 2, err
	}
	// The small fixture harness supplies a recording executable by path.
	// Production actions use check's configured resolution and clean environment.
	return runShellcheck(*projection, *root, executable, []string{"PATH=" + filepath.Dir(executable), "LANG=C", "LC_ALL=C"})
}

func runShellcheck(projection, inputs, tool string, env []string) (int, error) {
	var facts shellInput
	if err := readJSON(projection, &facts); err != nil {
		return 2, fmt.Errorf("preparation error: %w", err)
	}
	if facts.Schema != schema || !objectID(facts.Head) || !facts.Comparison.valid() || (facts.Scope != "full" && facts.Scope != "changed") || facts.Membership == nil || facts.Selected == nil || facts.SweepReason == nil || facts.BaseAttributes == nil || len(facts.PinRecords) == 0 || facts.Definitions == nil {
		return 2, errors.New("preparation error: malformed ShellCheck projection")
	}
	switch facts.Event {
	case "local", "workflow_call":
		if facts.Comparison.Kind == "none" && (facts.Scope != "changed" || len(facts.Selected) != 0 || len(facts.SweepReason) != 0) {
			return 2, errors.New("preparation error: absent comparison cannot select a broader scan")
		}
	case "pull_request", "merge_group":
		if facts.Comparison.Kind != "commit" {
			return 2, errors.New("preparation error: CI comparison S is absent")
		}
	case "schedule", "workflow_dispatch":
		if facts.Scope != "full" {
			return 2, errors.New("preparation error: full event has changed scope")
		}
	default:
		return 2, errors.New("preparation error: unknown ShellCheck event")
	}
	if facts.Scope == "changed" && facts.Comparison.Kind == "none" {
		return 2, errors.New("ShellCheck missing-base incomplete: changed-file scope requires comparison S. No checker ran")
	}
	if len(facts.Membership) == 0 {
		return 2, errors.New("UNKNOWN: the shell class lists no tracked file")
	}
	membership := make(map[string]bool, len(facts.Membership))
	for _, path := range facts.Membership {
		if membership[path] || path == "" {
			return 2, errors.New("preparation error: duplicate or empty shell membership")
		}
		membership[path] = true
	}
	work, err := os.MkdirTemp("", "shellcheck-files-")
	if err != nil {
		return 2, err
	}
	defer os.RemoveAll(work)
	type selectedFile struct {
		name string
		size int
	}
	files := make([]selectedFile, 0, len(facts.Selected))
	seen := map[string]bool{}
	for _, e := range facts.Selected {
		if !membership[e.Path] || seen[e.Path] || !relative(e.File) || e.Path == "" || filepath.IsAbs(e.Path) || filepath.Clean(e.Path) != e.Path || strings.HasPrefix(e.Path, "../") {
			return 2, fmt.Errorf("preparation error: invalid selected shell file %q", e.Path)
		}
		seen[e.Path] = true
		content := e.File
		if e.Link != nil {
			content = e.ContentFile
			if !relative(content) {
				return 2, fmt.Errorf("preparation error: missing committed symlink target for %q", e.Path)
			}
		}
		data, err := os.ReadFile(filepath.Join(inputs, content))
		if err != nil {
			return 2, fmt.Errorf("unreadable selected file %q: %w", e.Path, err)
		}
		if err := writeFile(filepath.Join(work, e.Path), data, 0644); err != nil {
			return 2, err
		}
		files = append(files, selectedFile{e.Path, len(data)})
	}
	if facts.Scope == "full" && len(seen) != len(membership) {
		return 2, errors.New("preparation error: full scope omitted shell membership")
	}
	fmt.Printf("ShellCheck reads %d shell-class file(s), scope=%s\n", len(files), facts.Scope)
	statuses := make([]int, len(files))
	for i := range statuses {
		statuses[i] = -1
	}
	// Output from one process stays together. Processes still have independent exact
	// statuses, including signals and failures to start (an absent status counts as 2).
	var output sync.Mutex
	run := func(i int) {
		var stdout, stderr bytes.Buffer
		statuses[i] = commandStatus(tool, []string{"--norc", "--severity=error", "--format=gcc", "--", files[i].name}, work, env, &stdout, &stderr)
		output.Lock()
		_, _ = os.Stdout.Write(stdout.Bytes())
		_, _ = os.Stderr.Write(stderr.Bytes())
		output.Unlock()
	}
	for i, file := range files {
		if file.size >= 409600 {
			run(i)
		}
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range shellSlots() {
		workers.Go(func() {
			for i := range jobs {
				run(i)
			}
		})
	}
	for i, file := range files {
		if file.size < 409600 {
			jobs <- i
		}
	}
	close(jobs)
	workers.Wait()
	highest := 0
	for i, status := range statuses {
		if status < 0 {
			fmt.Fprintf(os.Stderr, "%q: no ShellCheck status was recorded\n", files[i].name)
			status = 2
		}
		if status > 1 {
			fmt.Fprintf(os.Stderr, "ShellCheck exited %d on %s\n", status, files[i].name)
		}
		highest = max(highest, status)
	}
	fmt.Printf("check-shellcheck: ShellCheck read %d file(s), and the highest status it exited with is %d\n", len(files), highest)
	return highest, nil
}

func shellSlots() int {
	// Linux exposes available memory here. Other hosts use one slot rather than a
	// GNU-only command or an unbounded CPU count. Every >=400 KiB input runs solo.
	slots := 1
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "MemAvailable:" {
				kb, _ := strconv.ParseUint(fields[1], 10, 64)
				slots = max(1, int(kb/(4*1024*1024)))
			}
		}
	}
	// Respect cgroup limits, not the host's MemAvailable, inside a container.
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		if data, err := os.ReadFile(path); err == nil {
			if limit, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil {
				slots = min(slots, max(1, int(limit/(4*1024*1024*1024))))
			}
		}
	}
	return min(slots, runtime.GOMAXPROCS(0))
}
