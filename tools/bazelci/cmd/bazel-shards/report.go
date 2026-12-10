package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/configurations"
	"github.com/sjawhar/legion/tools/bazelci/github"
)

// skipCounter is the one database skip counter of the envoy module, from the root of the checkout:
// report-skips hands it each report's go test -json events with --report.
const skipCounter = "packages/envoy/scripts/database-skips.sh"

// envoyModule is the directory of the module whose packages the reports count.
const envoyModule = "packages/envoy"

// goTestKind is the kind a TargetConfigured event gives a go_test target.
const goTestKind = "go_test rule"

// requestRecord is the job's record of its bucket requests, which a results artifact holds at its
// root beside its invocations' directories.
const requestRecord = "s3-requests.jsonl"

// skipSuite is one report: the database_skips value of the configuration whose groups' Go test
// logs it reads, which of their packages it counts, and the packages it hands the counter.
type skipSuite struct {
	// report is the value of database_skips that names this report, one of
	// configurations.DatabaseSkipReports.
	report string

	// counts says whether the report counts the package at dir, relative to packages/envoy.
	counts func(dir string) bool

	// patterns are the packages the counter reads; nil hands it each counted package that has a
	// log, as ./<dir>, and makes a report with no such log print database_skips=NONE.
	patterns []string
}

// skipSuites are the two reports: broker over the broker, broker command and hold-record
// packages, and dispatch-api over the Dispatch API.
var skipSuites = []skipSuite{
	{report: configurations.BrokerSkips, counts: brokerPackage},
	{report: configurations.DispatchAPISkips, counts: dispatchAPIPackage, patterns: []string{"./internal/dispatch/api/"}},
}

// brokerPackage is a package the broker report counts: internal/cipher and every package under
// it, cmd/cipherd and internal/holdrecord, the default table of database-skips.sh.
func brokerPackage(dir string) bool {
	return dir == "internal/cipher" || strings.HasPrefix(dir, "internal/cipher/") || dir == "cmd/cipherd" || dir == "internal/holdrecord"
}

// dispatchAPIPackage is the package the dispatch-api report counts.
func dispatchAPIPackage(dir string) bool { return dir == "internal/dispatch/api" }

// skipReport is what each report reads.
type skipReport struct {
	plan *shardPlan

	file *configurations.File

	// artifacts is the newest attempt's results artifact of each job, by its job token.
	artifacts map[string]resultsArtifact

	// root is the checkout's absolute path, and module the import path of packages/envoy.
	root, module string

	// env is the environment of every program the reports run, and goCommand the go they run.
	env       []string
	goCommand string

	stdout, stderr io.Writer

	// run is the origin of the first invocation read: each other must be of the same run.
	run *bep.Origin
}

// resultsArtifact is one downloaded results artifact: its directory and its attempt.
type resultsArtifact struct {
	dir     string
	attempt int
}

// placedGroup is a group of the plan and the shard entry that runs it.
type placedGroup struct {
	entry string
	group group
}

func runReportSkips(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards report-skips", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "the shard plan the changes job wrote")
	configs := flags.String("configurations", "", "the configuration file the plan was made from (.github/ci/configurations.json)")
	workflow := flags.String("workflow", "", "the workflow file whose shard timeout bounds each shard configuration (.github/workflows/ci.yaml)")
	results := flags.String("results", "", "the directory the shard jobs' results artifacts were downloaded into: each in a directory of its name, or the one artifact that matched extracted into it")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *planPath == "" || *configs == "" || *workflow == "" || *results == "" {
		fmt.Fprintf(stderr, "bazel-shards report-skips: takes --plan, --configurations, --workflow and --results, and no argument\n%s", usage)
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*configs), fromWorkingDirectory(*workflow))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards report-skips: %v\n", err)
		return 2
	}
	r := &skipReport{file: file, stdout: stdout, stderr: stderr}
	r.plan, err = readPlan(fromWorkingDirectory(*planPath))
	if err == nil {
		r.artifacts, err = newestAttempts(fromWorkingDirectory(*results))
	}
	if err == nil {
		r.root, err = filepath.Abs(*root)
	}
	if err == nil {
		r.module, err = modulePath(filepath.Join(r.root, envoyModule, "go.mod"))
	}
	if err == nil {
		r.env, r.goCommand, err = toolEnvironment()
	}
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards report-skips: %v\n", err)
		return 1
	}
	failed := 0
	for _, s := range skipSuites {
		i := slices.IndexFunc(file.Configurations, func(c configurations.Configuration) bool { return c.DatabaseSkips == s.report })
		if i < 0 {
			fmt.Fprintf(stderr, "::error::bazel-shards report-skips: %s: no configuration of %s declares \"database_skips\": %q, so the report has no Go test log to read\n", s.report, *configs, s.report)
			failed++
			continue
		}
		c := file.Configurations[i]
		if err := r.report(s, c); err != nil {
			fmt.Fprintf(stderr, "::error::bazel-shards report-skips: %s (%s): %v\n", s.report, c.Name, err)
			failed++
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// report runs one report over the groups of c, the configuration whose database_skips names it,
// and answers why it failed: nil for a report the counter passed, a held-back suite, and a suite
// whose group did not pass.
func (r *skipReport) report(s skipSuite, c configurations.Configuration) error {
	var placed []placedGroup
	for _, e := range r.plan.Shard {
		for _, g := range e.Groups {
			if g.Configuration == c.Name {
				placed = append(placed, placedGroup{entry: e.Entry, group: g})
			}
		}
	}
	if len(placed) == 0 {
		return r.heldBack(s, c)
	}
	work, err := os.MkdirTemp("", "report-skips-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	eventsPath := filepath.Join(work, "events.jsonl")
	events, err := os.Create(eventsPath)
	if err != nil {
		return err
	}
	defer events.Close()
	var failed []string
	counted := map[string]bool{}
	logs := 0
	for _, pg := range placed {
		a, err := r.read(pg)
		if err != nil {
			return err
		}
		finished := a.Stream.Finished
		if finished == nil || !a.Stream.LastMessage {
			return fmt.Errorf("%s: its build events end before Bazel's last message, so whether the group passed is unknown", a.Dir)
		}
		if !finished.OverallSuccess {
			failed = append(failed, fmt.Sprintf("%s (exit %d, %s)", pg.entry, finished.ExitCode, finished.ExitName))
		}
		if len(failed) > 0 {
			continue
		}
		n, err := r.convert(s, pg, a, events, work, counted)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Dir, err)
		}
		logs += n
	}
	if err := events.Close(); err != nil {
		return err
	}
	if len(failed) > 0 {
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): the group of %s did not pass, so this report counts nothing: the shard job's own failure is the verdict, as a failed leg's was before the shard plan\n",
			s.report, c.Name, strings.Join(failed, ", "))
		return nil
	}
	patterns := s.patterns
	if patterns == nil {
		for _, dir := range slices.Sorted(maps.Keys(counted)) {
			patterns = append(patterns, "./"+dir)
		}
	}
	if logs == 0 {
		if s.patterns != nil {
			return fmt.Errorf("its %d groups hold no Go test log of %s", len(placed), strings.Join(s.patterns, " "))
		}
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): its %d groups hold no Go test of a package this report counts\n", s.report, c.Name, len(placed))
		fmt.Fprintln(r.stdout, "database_skips=NONE")
		return nil
	}
	args := append([]string{"--report", eventsPath}, patterns...)
	fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): %d test logs of %d groups: %s %s\n", s.report, c.Name, logs, len(placed), skipCounter, strings.Join(args, " "))
	cmd := exec.Command(filepath.Join(r.root, filepath.FromSlash(skipCounter)), args...)
	cmd.Dir = r.root
	cmd.Env = r.env
	cmd.Stdout = r.stdout
	cmd.Stderr = r.stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("%s refused the count (exit %d)", skipCounter, exit.ExitCode())
		}
		return err
	}
	return nil
}

// heldBack answers for a report whose configuration c no shard group of the plan runs. The plan
// leaves a configuration out only where a pull request holds back each of its pattern sets (one
// whose query gives no target fails the plan), so the suite is held back, and ran no test, only
// where the configuration file holds each of c's sets back. c is a shard configuration, since
// configurations.Read refuses database_skips on any other.
func (r *skipReport) heldBack(s skipSuite, c configurations.Configuration) error {
	for _, set := range c.PatternSets {
		job, _, _ := strings.Cut(set.From, "/")
		if r.file.HeldBackSuites[job] == "" {
			return fmt.Errorf("the plan runs no group of it, and no lane holds back its pattern set from %s, so the plan does not show it held back", set.From)
		}
	}
	fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): held back in this run, so it ran no test and has no skip to count\n", s.report, c.Name)
	return nil
}

// read reads the invocation of one group of the plan: the directory bazel-shards run collected it
// into (<configuration>-0000) in the newest attempt's results artifact of the group's shard job,
// which bep.ReadArtifact validates, with the origin of the plan's head, that job, that attempt and
// that token, in the run of every other invocation read.
func (r *skipReport) read(pg placedGroup) (*bep.Artifact, error) {
	job := "shard-" + pg.entry
	token := pg.group.Configuration + "-0000"
	artifact, ok := r.artifacts[job]
	if !ok {
		return nil, fmt.Errorf("the plan gives %s a group of it, and no results artifact of that job (bazel-results-%s-<attempt>) was downloaded", job, job)
	}
	a, err := bep.ReadArtifact(filepath.Join(artifact.dir, token))
	if err != nil {
		return nil, fmt.Errorf("%s, the newest attempt's results of %s, holds no invocation %s the reader takes: %w", filepath.Base(artifact.dir), job, token, err)
	}
	o := a.Manifest.Origin
	if o.Job != job || o.Attempt != artifact.attempt || o.Invocation != token || o.HeadSHA != r.plan.Head || o.Command != pg.group.Command {
		return nil, fmt.Errorf("%s: its origin is job %s, attempt %d, invocation %s, head %s and command %s, where its artifact and the plan say job %s, attempt %d, invocation %s, head %s and command %s",
			a.Dir, o.Job, o.Attempt, o.Invocation, o.HeadSHA, o.Command, job, artifact.attempt, token, r.plan.Head, pg.group.Command)
	}
	if r.run == nil {
		r.run = &o
	} else if o.Repository != r.run.Repository || o.RunID != r.run.RunID {
		return nil, fmt.Errorf("%s: it is of run %d of %s, and %s of %s is of run %d of %s", a.Dir, o.RunID, o.Repository, r.run.Invocation, r.run.Job, r.run.RunID, r.run.Repository)
	}
	return a, nil
}

// convert writes the go test -json events of the group's logs that the report counts, as go tool
// test2json -p <import path> makes them, and marks each counted package; it answers how many logs
// it wrote. Of each label of a counted package that Bazel configured as a go_test, it takes the
// test.log of the last attempt of each run and shard, whether the test ran or the cache served it,
// as the manifest associates it with its TestResult.
func (r *skipReport) convert(s skipSuite, pg placedGroup, a *bep.Artifact, events *os.File, work string, counted map[string]bool) (int, error) {
	kinds := map[string]string{}
	for _, c := range a.Stream.Configured {
		if c.Aspect == "" {
			kinds[c.Label] = c.TargetKind
		}
	}
	type runShard struct {
		label      string
		run, shard int32
	}
	last := map[runShard]bep.TestResult{}
	for _, tr := range a.Stream.TestResults {
		k := runShard{label: tr.ID.Label, run: tr.ID.Run, shard: tr.ID.Shard}
		if seen, ok := last[k]; !ok || tr.ID.Attempt > seen.ID.Attempt {
			last[k] = tr
		}
	}
	byLabel := map[string][]bep.TestResult{}
	for k, tr := range last {
		byLabel[k.label] = append(byLabel[k.label], tr)
	}
	logs := 0
	for _, label := range pg.group.Labels {
		dir, ok := envoyPackage(label)
		if !ok || !s.counts(dir) {
			continue
		}
		kind, ok := kinds[label]
		if !ok {
			return logs, fmt.Errorf("its build events configure no %s, which the plan gives the group", label)
		}
		if kind != goTestKind {
			continue
		}
		results := byLabel[label]
		if len(results) == 0 {
			return logs, fmt.Errorf("its build events hold no TestResult of %s", label)
		}
		slices.SortFunc(results, func(x, y bep.TestResult) int {
			return cmp.Or(cmp.Compare(x.ID.Run, y.ID.Run), cmp.Compare(x.ID.Shard, y.ID.Shard))
		})
		for _, tr := range results {
			output := slices.IndexFunc(tr.Outputs, func(f bep.File) bool { return f.Name == "test.log" })
			if output < 0 {
				return logs, fmt.Errorf("%s (run %d, shard %d, attempt %d) names no test.log", label, tr.ID.Run, tr.ID.Shard, tr.ID.Attempt)
			}
			log, err := a.ReadReport(tr, output)
			if err != nil {
				return logs, err
			}
			if err := r.test2json(r.module+"/"+dir, log, events, work); err != nil {
				return logs, fmt.Errorf("%s: %w", label, err)
			}
			logs++
		}
		counted[dir] = true
	}
	return logs, nil
}

// test2json appends the go test -json events of one test.log, of the package importPath, to
// events.
func (r *skipReport) test2json(importPath string, log []byte, events *os.File, work string) error {
	var stderr bytes.Buffer
	cmd := exec.Command(r.goCommand, "tool", "test2json", "-p", importPath)
	cmd.Dir = work
	cmd.Env = r.env
	cmd.Stdin = bytes.NewReader(log)
	cmd.Stdout = events
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go tool test2json -p %s: %v: %s", importPath, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// envoyPackage is the directory, relative to packages/envoy, of the package of a label of the main
// repository under it.
func envoyPackage(label string) (string, bool) {
	rest, ok := strings.CutPrefix(label, "//"+envoyModule+"/")
	if !ok {
		return "", false
	}
	dir, _, ok := strings.Cut(rest, ":")
	return dir, ok
}

// newestAttempts reads the directory the shard jobs' results artifacts were downloaded into, and
// answers the newest attempt's artifact of each job: a re-run of a run's failed jobs uploads theirs
// under the next attempt's number, and a job it did not re-run keeps its last one. Where more than
// one artifact matched, the download put each in a directory of its name,
// bazel-results-<job>-<attempt>, which gives its job and attempt. Where exactly one matched, the
// download extracted it into the directory itself (oneArtifact). A directory that does not exist
// holds none.
func newestAttempts(dir string) (map[string]resultsArtifact, error) {
	found, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]resultsArtifact{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(found, func(d fs.DirEntry) bool { return strings.HasPrefix(d.Name(), github.ResultsPrefix) }) {
		return oneArtifact(dir, found)
	}
	newest := map[string]resultsArtifact{}
	for _, d := range found {
		m, ok := github.ParseMember(github.Artifact{Name: d.Name()}, github.ResultsPrefix)
		if !ok || !d.IsDir() {
			return nil, fmt.Errorf("%s holds %s, which is no results artifact's directory (bazel-results-<job>-<attempt>)", dir, d.Name())
		}
		if have, seen := newest[m.Job]; !seen || m.Attempt > have.attempt {
			newest[m.Job] = resultsArtifact{dir: filepath.Join(dir, d.Name()), attempt: m.Attempt}
		}
	}
	return newest, nil
}

// oneArtifact reads dir, whose entries found name no results artifact, as the one results artifact
// that actions/download-artifact extracts into its path, with no directory of its name, where
// exactly one artifact matches
// (.github/ci-notes/dispatch-browser.md#why-every-legs-blob-report-is-downloaded-without-merge-multiple-and-the-two-layouts-it-lands-in).
// The artifact's job and attempt are then on disk only in the origins of its invocations: each
// directory beside the job's request record holds one, in its manifest.json. Every such origin must
// name one repository, run, job and attempt, which stand for the artifact's name. This reads the
// origins alone: read validates each invocation a report takes with bep.ReadArtifact, and holds
// its origin to that job and attempt. A directory with no invocation holds no artifact.
func oneArtifact(dir string, found []fs.DirEntry) (map[string]resultsArtifact, error) {
	var first bep.Origin
	firstName := ""
	for _, d := range found {
		name := d.Name()
		if !d.IsDir() {
			if name == requestRecord {
				continue
			}
			return nil, fmt.Errorf("%s holds %s, which is neither an invocation's directory nor the job's %s", dir, name, requestRecord)
		}
		data, err := os.ReadFile(filepath.Join(dir, name, "manifest.json"))
		if err != nil {
			return nil, fmt.Errorf("%s: cannot discover the single artifact's job and attempt from invocation %s: %w", dir, name, err)
		}
		var m struct {
			SchemaVersion int        `json:"schema_version"`
			Origin        bep.Origin `json:"origin"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("%s/%s/manifest.json: %w", dir, name, err)
		}
		if m.SchemaVersion != bep.SchemaVersion {
			return nil, fmt.Errorf("%s/%s/manifest.json: schema version %d, and this reader reads %d", dir, name, m.SchemaVersion, bep.SchemaVersion)
		}
		o := m.Origin
		if o.Repository == "" || o.RunID <= 0 || o.Job == "" || o.Attempt < 1 {
			return nil, fmt.Errorf("%s/%s/manifest.json: its origin cannot identify a job attempt: repository %q, run %d, job %q, attempt %d", dir, name, o.Repository, o.RunID, o.Job, o.Attempt)
		}
		if firstName == "" {
			first, firstName = o, name
		} else if o.Repository != first.Repository || o.RunID != first.RunID || o.Job != first.Job || o.Attempt != first.Attempt {
			return nil, fmt.Errorf("%s: its invocation origins disagree: %s is of job %s, attempt %d, run %d of %s, and %s of job %s, attempt %d, run %d of %s",
				dir, firstName, first.Job, first.Attempt, first.RunID, first.Repository, name, o.Job, o.Attempt, o.RunID, o.Repository)
		}
	}
	if firstName == "" {
		return map[string]resultsArtifact{}, nil
	}
	return map[string]resultsArtifact{first.Job: {dir: dir, attempt: first.Attempt}}, nil
}

// toolEnvironment is the environment of the programs report-skips runs, and the go it runs. It
// resolves the runfiles paths of the binary's env (bazel/tools/defs.bzl) as
// //bazel/tools:with_tools resolves a test's: the directory of each executable LEGION_TOOL_PATH
// names goes first on PATH, and each variable LEGION_TOOL_DIRS names becomes the directory that
// holds the file it names. Under bazel run that is the go of the Go SDK Bazel fetched, which then
// also runs the counter's go list, and GOROOT, which names that SDK's root file, becomes the SDK's
// root: a go whose GOROOT is the runfiles path itself finds no GOROOT. A variable that with_tools
// already made an absolute directory, as under bazel test, keeps its value. A runfiles path that
// the runfiles do not hold fails, so no other go runs in its place. With neither LEGION_TOOL_PATH
// nor LEGION_TOOL_DIRS it is the process's own environment and the go on its PATH.
func toolEnvironment() ([]string, string, error) {
	env, goCommand := os.Environ(), "go"
	tools := strings.Fields(os.Getenv("LEGION_TOOL_PATH"))
	dirs := strings.Fields(os.Getenv("LEGION_TOOL_DIRS"))
	if len(tools) == 0 && len(dirs) == 0 {
		return env, goCommand, nil
	}
	runfiles := cmp.Or(os.Getenv("TEST_SRCDIR"), os.Getenv("RUNFILES_DIR"))
	if runfiles == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, "", err
		}
		runfiles = executable + ".runfiles"
	}
	// resolve is the file of the runfiles path rel, and an error where the runfiles do not hold it.
	resolve := func(rel string) (string, error) {
		file := filepath.Join(runfiles, filepath.FromSlash(rel))
		_, err := os.Stat(file)
		return file, err
	}
	if len(tools) > 0 {
		var first []string
		for _, tool := range tools {
			path, err := resolve(tool)
			if err != nil {
				return nil, "", fmt.Errorf("LEGION_TOOL_PATH names %s, which the runfiles %s do not hold: %w", tool, runfiles, err)
			}
			if filepath.Base(path) == "go" {
				goCommand = path
			}
			first = append(first, filepath.Dir(path))
		}
		if path := os.Getenv("PATH"); path != "" {
			first = append(first, path)
		}
		env = append(env, "PATH="+strings.Join(first, string(os.PathListSeparator)))
	}
	for _, variable := range dirs {
		value := os.Getenv(variable)
		if value == "" {
			return nil, "", fmt.Errorf("LEGION_TOOL_DIRS names %s, which holds no runfiles path", variable)
		}
		if filepath.IsAbs(value) {
			if info, err := os.Stat(value); err != nil || !info.IsDir() {
				return nil, "", fmt.Errorf("LEGION_TOOL_DIRS names %s, whose absolute value %s is no directory", variable, value)
			}
			continue
		}
		file, err := resolve(value)
		if err != nil {
			return nil, "", fmt.Errorf("LEGION_TOOL_DIRS names %s, whose runfiles path %s the runfiles %s do not hold: %w", variable, value, runfiles, err)
		}
		env = append(env, variable+"="+filepath.Dir(file))
	}
	return env, goCommand, nil
}

// modulePath is the module path the module line of go.mod declares: the second word of its first
// line whose first word is module.
func modulePath(goMod string) (string, error) {
	raw, err := os.ReadFile(goMod)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], "\"`"), nil
		}
	}
	return "", fmt.Errorf("%s declares no module", goMod)
}
