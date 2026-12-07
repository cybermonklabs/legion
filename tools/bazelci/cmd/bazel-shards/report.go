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
	"strconv"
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

// skipSuite is one report: the configuration whose groups' Go test logs it reads, which of their
// packages it counts, and the packages it hands the counter.
type skipSuite struct {
	// name is the job that ran this report before the shard plan.
	name string

	configuration string

	// counts says whether the report counts the package at dir, relative to packages/envoy.
	counts func(dir string) bool

	// patterns are the packages the counter reads; nil hands it each counted package that has a
	// log, as ./<dir>, and makes a report with no such log print database_skips=NONE.
	patterns []string
}

// skipSuites are the two reports: envoy-go's over its legs' broker, broker command and hold-record
// packages, and envoy-go-race-api's over the Dispatch API its race legs ran.
var skipSuites = []skipSuite{
	{name: "envoy-go", configuration: "arm64-envoy", counts: brokerPackage},
	{name: "envoy-go-race-api", configuration: "arm64-race-3000", counts: dispatchAPIPackage, patterns: []string{"./internal/dispatch/api/"}},
}

// brokerPackage is a package envoy-go's report counted before the shard plan: internal/cipher and
// every package under it, cmd/cipherd and internal/holdrecord, the default table of
// database-skips.sh.
func brokerPackage(dir string) bool {
	return dir == "internal/cipher" || strings.HasPrefix(dir, "internal/cipher/") || dir == "cmd/cipherd" || dir == "internal/holdrecord"
}

// dispatchAPIPackage is the package envoy-go-race-api's report counts.
func dispatchAPIPackage(dir string) bool { return dir == "internal/dispatch/api" }

// skipReport is what each report reads.
type skipReport struct {
	// plan is the plan whose groups the reports owe: this run's, or, in a replacement of a unit
	// but changes, the replaced run's (--replaces-plan), whose whole work the replacement's
	// family of runs holds between them.
	plan *shardPlan

	file *configurations.File

	// event and run are the run's event and mode, as --event-name, --dispatch-mode and
	// --requested-job give them; event is "" where the caller names none.
	event string
	run   runMode

	// family says the reports read a replacement's family of runs (readFamily).
	family bool

	// runs are the runs whose results the reports read: this run first, then, in a family, the
	// replaced run and each other validated replacement of it (--source).
	runs []*resultsRun

	// root is the checkout's absolute path, and module the import path of packages/envoy.
	root, module string

	// env is the environment of every program the reports run, and goCommand the go they run.
	env       []string
	goCommand string

	stdout, stderr io.Writer

	// first is the origin of the first invocation read: each other must be of its repository and,
	// outside a family, of its run.
	first *bep.Origin
}

// resultsRun is one run's downloaded results artifacts.
type resultsRun struct {
	// id is the run's id: a --source's own, and for this run the one its first invocation names (0
	// until it is read).
	id int64

	// own says the run is this one.
	own bool

	// event is the event each of its invocations must name in a family: merge_group for the
	// replaced run and workflow_dispatch for each replacement; "" outside a family.
	event string

	// artifacts is the newest attempt's results artifact of each job, by its job token.
	artifacts map[string]resultsArtifact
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

// source is the invocation of one owed group that one run holds complete.
type source struct {
	run      *resultsRun
	artifact *bep.Artifact
}

// familyRun is one --source: a run of a replacement's family and the directory its shard jobs'
// results artifacts were downloaded into.
type familyRun struct {
	id  int64
	dir string
}

func runReportSkips(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards report-skips", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "the shard plan the changes job wrote")
	configs := flags.String("configurations", "", "the configuration file the plan was made from (.github/ci/configurations.json)")
	results := flags.String("results", "", "the directory the shard jobs' results artifacts were downloaded into: each in a directory of its name, or the one artifact that matched extracted into it")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	eventName := flags.String("event-name", "", "the run's GitHub event, as plan takes it; a workflow_dispatch takes --dispatch-mode too")
	dispatchMode := flags.String("dispatch-mode", "", "a workflow_dispatch's normalized mode, as plan takes it: all, request, release, replacement, deep or refused")
	requestedJob := flags.String("requested-job", "", "the job a dispatch names: the source job of a request, the lost unit of a replacement")
	replacesPlan := flags.String("replaces-plan", "", "a replacement's replaced run's shard plan, with its label files beside it: the groups the reports owe")
	replacesRun := flags.Int64("replaces-run", 0, "a replacement's replaced run, which one --source names")
	var sources []familyRun
	flags.Func("source", "<run id>=<dir>: a run of a replacement's family but this one, the replaced run or another validated replacement of it, and the directory its shard jobs' results artifacts were downloaded into, apart from every other run's; once for each run", func(value string) error {
		id, dir, ok := strings.Cut(value, "=")
		n, err := strconv.ParseInt(id, 10, 64)
		if !ok || err != nil || n <= 0 || strconv.FormatInt(n, 10) != id || dir == "" {
			return fmt.Errorf("%q is not <run id>=<dir>", value)
		}
		if slices.ContainsFunc(sources, func(s familyRun) bool { return s.id == n }) {
			return fmt.Errorf("run %d is named twice", n)
		}
		sources = append(sources, familyRun{id: n, dir: dir})
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *planPath == "" || *configs == "" || *results == "" {
		fmt.Fprintf(stderr, "bazel-shards report-skips: takes --plan, --configurations and --results, and no argument\n%s", usage)
		return 2
	}
	run, err := readReportMode(*eventName, *dispatchMode, *requestedJob, *replacesPlan, *replacesRun, sources)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards report-skips: %v\n%s", err, usage)
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*configs))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards report-skips: %v\n", err)
		return 2
	}
	r := &skipReport{file: file, event: *eventName, run: run, family: *replacesPlan != "", stdout: stdout, stderr: stderr}
	own := &resultsRun{own: true}
	r.runs = []*resultsRun{own}
	r.plan, err = readPlan(fromWorkingDirectory(*planPath))
	if err == nil {
		own.artifacts, err = newestAttempts(fromWorkingDirectory(*results))
	}
	if err == nil && r.family {
		err = r.readFamily(*replacesPlan, *replacesRun, sources)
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
		if err := r.report(s); err != nil {
			fmt.Fprintf(stderr, "::error::bazel-shards report-skips: %s (%s): %v\n", s.name, s.configuration, err)
			failed++
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// readReportMode checks the run's flags as plan's readRunMode checks its own, the release
// comparison's previous build aside, which no report reads: --dispatch-mode is required on a
// workflow_dispatch and refused on any other event or none, and --requested-job is required by a
// request and a replacement and refused beside all and release. A replacement of a unit but
// changes takes --replaces-plan, --replaces-run and the --source of that run, and every other run
// refuses all three: a replacement of changes plans the whole work again in its own run.
func readReportMode(event, mode, job, replacesPlan string, replacesRun int64, sources []familyRun) (runMode, error) {
	family := replacesPlan != "" || replacesRun != 0 || len(sources) > 0
	if event != "workflow_dispatch" {
		if mode != "" || job != "" || family {
			return runMode{}, fmt.Errorf("--dispatch-mode, --requested-job, --replaces-plan, --replaces-run and --source describe a workflow_dispatch, and the event is %q", event)
		}
		return runMode{}, nil
	}
	switch mode {
	case "all", "release":
		if job != "" {
			return runMode{}, fmt.Errorf("a dispatch of %s names no job, and --requested-job is %q", mode, job)
		}
	case "request":
		if job == "" {
			return runMode{}, fmt.Errorf("a request takes its source job as --requested-job")
		}
	case "replacement":
		if !replacementUnit(job) {
			return runMode{}, fmt.Errorf("a replacement takes its lost unit as --requested-job: shard:<entry>, browser:<entry>, lint:<entry>, browser-report, priority-conflicts or changes, not %q", job)
		}
		if job != "changes" {
			if replacesPlan == "" || replacesRun <= 0 || !slices.ContainsFunc(sources, func(s familyRun) bool { return s.id == replacesRun }) {
				return runMode{}, fmt.Errorf("a replacement of %s reads the work its replaced run owes: it takes that run's plan as --replaces-plan, its id as --replaces-run and its results as --source %d=<dir>", job, replacesRun)
			}
			return runMode{dispatch: true, mode: mode, job: job}, nil
		}
	case "deep", "refused":
	default:
		return runMode{}, fmt.Errorf("a workflow_dispatch takes --dispatch-mode all, request, release, replacement, deep or refused, not %q", mode)
	}
	if family {
		return runMode{}, fmt.Errorf("--replaces-plan, --replaces-run and --source are a replacement's of a unit but changes, and this dispatch is of mode %s, job %q", mode, job)
	}
	return runMode{dispatch: true, mode: mode, job: job}, nil
}

// readFamily reads a replacement's family of runs (Decision 36): the replaced run, and every
// validated replacement of it, this run among them, each at the replaced run's head. The workflow
// takes a run as a replacement only after it validates that run's own record, head and
// replaces-run, and downloads each run's results apart. The reports then owe the replaced run's
// plan, whose whole work the family holds between its runs. This run's own plan must be the replay
// of it that the planner makes for this run's unit (replayOf), and its results must hold no shard
// job that plan does not run. Each --source is read as its own run, the replaced run's invocations
// of a merge_group and every other's of a workflow_dispatch; validate holds each invocation to its
// run, so a download that holds another run's artifacts, another run's download among them, is
// refused.
func (r *skipReport) readFamily(replacesPlan string, replacesRun int64, sources []familyRun) error {
	replaced, err := readPlan(fromWorkingDirectory(replacesPlan))
	if err != nil {
		return fmt.Errorf("the replaced run's plan: %v", err)
	}
	if err := replayOf(r.plan, replaced, r.run.job); err != nil {
		return err
	}
	own := r.runs[0]
	own.event = "workflow_dispatch"
	for _, job := range slices.Sorted(maps.Keys(own.artifacts)) {
		if !slices.ContainsFunc(r.plan.Shard, func(e entry) bool { return "shard-"+e.Entry == job }) {
			return fmt.Errorf("this run's results hold a results artifact of %s, and its plan, the replacement of %s, runs no such job", job, r.run.job)
		}
	}
	for _, s := range sources {
		artifacts, err := newestAttempts(fromWorkingDirectory(s.dir))
		if err != nil {
			return fmt.Errorf("run %d: %w", s.id, err)
		}
		event := "workflow_dispatch"
		if s.id == replacesRun {
			event = "merge_group"
		}
		r.runs = append(r.runs, &resultsRun{id: s.id, event: event, artifacts: artifacts})
	}
	r.plan = replaced
	return nil
}

// replayOf refuses a replacement's plan that is not the replay of the replaced run's plan
// that plan.go's replay makes for the unit: of the replaced plan's head, base and registry mode,
// holding the one entry a <job>:<entry> unit names exactly as the replaced run had it (its runner,
// and each group's configuration, command, flags and labels) and no other entry, and no entry for
// browser-report and priority-conflicts. A replacement that split its entry anew, or ran other
// work, is not a source of the replaced run's work.
func replayOf(own, replaced *shardPlan, unit string) error {
	if own.Head != replaced.Head || own.CIBaseSHA != replaced.CIBaseSHA || own.RegistryMode != replaced.RegistryMode {
		return fmt.Errorf("this run's plan is of head %s, base %s and registry mode %s, and the replaced run's is of %s, %s and %s",
			own.Head, own.CIBaseSHA, own.RegistryMode, replaced.Head, replaced.CIBaseSHA, replaced.RegistryMode)
	}
	job, name, matrix := strings.Cut(unit, ":")
	for _, m := range []struct {
		job       string
		own, want []entry
	}{{"shard", own.Shard, nil}, {"browser", own.Browser, nil}, {"lint", own.Lint, nil}} {
		if matrix && m.job == job {
			e, ok := replaced.entry(job, name)
			if !ok {
				return fmt.Errorf("the replaced run's plan holds no %s entry %s, which this run replaces", job, name)
			}
			m.want = []entry{e}
		}
		if !slices.EqualFunc(m.own, m.want, sameWork) {
			return fmt.Errorf("this run's plan runs %s entries %s, and the replay of the replaced run's plan for %s runs %s: a replacement runs the lost entry alone, as the replaced run had it",
				m.job, entryNames(m.own), unit, entryNames(m.want))
		}
	}
	return nil
}

// sameWork says whether two entries run the same work on the same runner: their names,
// architectures, runners and groups, each group's configuration, command, flags, wrapper and
// labels, whatever their label files are called.
func sameWork(a, b entry) bool {
	return a.Entry == b.Entry && a.Architecture == b.Architecture && a.RunsOn == b.RunsOn &&
		slices.EqualFunc(a.Groups, b.Groups, func(x, y group) bool {
			return x.Configuration == y.Configuration && x.Command == y.Command && x.RunUnder == y.RunUnder &&
				slices.Equal(x.StartupFlags, y.StartupFlags) && slices.Equal(x.Flags, y.Flags) && slices.Equal(x.Labels, y.Labels)
		})
}

// entryNames is the entries' names, as a refusal names them: [a b], or [] for none.
func entryNames(entries []entry) string {
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Entry)
	}
	return "[" + strings.Join(names, " ") + "]"
}

// report runs one report, and answers why it failed: nil for a report the counter passed, a
// configuration the run's plan leaves out where it ran nothing (absent), and, outside a family, a
// suite whose group did not pass. In a family each owed group is read from every run that holds
// it complete, the newest first: the newest is the source a later read takes, and every older
// complete one is counted too, so no newer run hides a test failure or a skip the counter refuses.
func (r *skipReport) report(s skipSuite) error {
	var placed []placedGroup
	for _, e := range r.plan.Shard {
		for _, g := range e.Groups {
			if g.Configuration == s.configuration {
				placed = append(placed, placedGroup{entry: e.Entry, group: g})
			}
		}
	}
	if len(placed) == 0 {
		return r.absent(s)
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
		found, err := r.sources(pg)
		if err != nil {
			return err
		}
		for _, src := range found {
			if finished := src.artifact.Stream.Finished; !finished.OverallSuccess {
				where := pg.entry
				if r.family {
					where = fmt.Sprintf("%s in run %d", pg.entry, src.run.id)
				}
				failed = append(failed, fmt.Sprintf("%s (exit %d, %s)", where, finished.ExitCode, finished.ExitName))
			}
		}
		if len(failed) > 0 {
			continue
		}
		if r.family {
			fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): %s from run %d, the newest of %d runs that hold it complete\n",
				s.name, s.configuration, pg.entry, found[0].run.id, len(found))
		}
		for _, src := range found {
			n, err := r.convert(s, pg, src.artifact, events, work, counted)
			if err != nil {
				return fmt.Errorf("%s: %w", src.artifact.Dir, err)
			}
			logs += n
		}
	}
	if err := events.Close(); err != nil {
		return err
	}
	if len(failed) > 0 {
		if r.family {
			return fmt.Errorf("the group of %s did not pass, and no later run's source clears a test failure", strings.Join(failed, ", "))
		}
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): the group of %s did not pass, so this report counts nothing: the shard job's own failure is the verdict, as a failed leg's was before the shard plan\n",
			s.name, s.configuration, strings.Join(failed, ", "))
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
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): its %d groups hold no Go test of a package this report counts\n", s.name, s.configuration, len(placed))
		fmt.Fprintln(r.stdout, "database_skips=NONE")
		return nil
	}
	args := append([]string{"--report", eventsPath}, patterns...)
	fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): %d test logs of %d groups: %s %s\n", s.name, s.configuration, logs, len(placed), skipCounter, strings.Join(args, " "))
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

// absent answers for a report whose configuration no group of the owed plan runs. A request, the
// release comparison and a deep or refused dispatch plan only what they name, so a configuration
// they leave out ran no test in the run and has no skip to count. A pull request's plan, and a plan
// whose event the caller does not name, leave one out only where a pull request holds it back
// (heldBack). Every other plan is a whole one, a replacement's replaced merge group's among them:
// it leaves out no configuration whose query gives a target, and a query that gives none fails the
// plan, so a configuration it leaves out is missing evidence.
func (r *skipReport) absent(s skipSuite) error {
	switch {
	case r.run.dispatch && r.run.mode == "request":
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): the request of %s plans no group of it, so it ran no test in this run and has no skip to count\n", s.name, s.configuration, r.run.job)
		return nil
	case r.run.dispatch && slices.Contains([]string{"release", "deep", "refused"}, r.run.mode):
		fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): a dispatch of mode %s plans no group of it, so it ran no test in this run and has no skip to count\n", s.name, s.configuration, r.run.mode)
		return nil
	case r.family:
		return fmt.Errorf("the replaced run's plan runs no group of it, and a merge group's plan leaves out no configuration that gives a target")
	case r.event == "" || r.event == "pull_request":
		return r.heldBack(s)
	}
	return fmt.Errorf("the plan runs no group of it, and the plan of a %s run leaves out no configuration that gives a target", r.describe())
}

// describe names the run's event and mode, as a refusal names them.
func (r *skipReport) describe() string {
	if r.run.dispatch {
		return fmt.Sprintf("%s (mode %s)", r.event, r.run.mode)
	}
	return r.event
}

// heldBack answers for a report whose configuration no shard group of a pull request's plan runs.
// That plan leaves a configuration out only where a pull request holds back each of its pattern
// sets (one whose query gives no target fails the plan), so the suite is held back, and ran no
// test, only where the configuration file names it as a shard configuration and holds each of its
// sets back.
func (r *skipReport) heldBack(s skipSuite) error {
	i := slices.IndexFunc(r.file.Configurations, func(c configurations.Configuration) bool { return c.Name == s.configuration })
	if i < 0 {
		return fmt.Errorf("the plan runs no group of it, and the configuration file names no configuration %s", s.configuration)
	}
	c := r.file.Configurations[i]
	if c.Job != "shard" {
		return fmt.Errorf("the configuration file runs %s in the %s job, and this report reads the shard jobs' results", c.Name, c.Job)
	}
	for _, set := range c.PatternSets {
		job, _, _ := strings.Cut(set.From, "/")
		if r.file.HeldBackSuites[job] == "" {
			return fmt.Errorf("the plan runs no group of it, and no lane holds back its pattern set from %s, so the plan does not show it held back", set.From)
		}
	}
	fmt.Fprintf(r.stdout, "bazel-shards report-skips: %s (%s): held back in this run, so it ran no test and has no skip to count\n", s.name, s.configuration)
	return nil
}

// sources reads the invocation of one owed group of the plan in each run that holds its shard
// job's results: the directory bazel-shards run collected it into (<configuration>-0000) in that
// run's newest attempt's results artifact of the job, which bep.ReadArtifact validates, with the
// origin of the plan's head, that job, that attempt, that token and that command, in the
// repository of every other invocation read. It answers the runs that hold it complete, the newest
// (the highest run id) first.
//
// Outside a family the one run must hold it, of the run of every other invocation read, with build
// events that reach Bazel's last message. In a family each run's invocations must be of that run
// and its event, and configure every label of the group the replaced run's plan gives it, so a
// run's download that holds another run's artifact, or an entry split anew, is refused. A run that
// holds no artifact of the job holds no source of it, and one whose artifact lacks the invocation,
// or whose build events end before Bazel's last message or on its interruption, holds it
// incomplete: neither is evidence, and a group that no run holds complete is missing.
func (r *skipReport) sources(pg placedGroup) ([]source, error) {
	job := "shard-" + pg.entry
	token := pg.group.Configuration + "-0000"
	var found []source
	var incomplete []string
	for _, run := range r.runs {
		artifact, ok := run.artifacts[job]
		if !ok {
			continue
		}
		dir := filepath.Join(artifact.dir, token)
		if r.family {
			if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
				incomplete = append(incomplete, fmt.Sprintf("%s holds no invocation %s", filepath.Base(artifact.dir), token))
				continue
			}
		}
		a, err := bep.ReadArtifact(dir)
		if err != nil {
			return nil, fmt.Errorf("%s, the newest attempt's results of %s, holds no invocation %s the reader takes: %w", filepath.Base(artifact.dir), job, token, err)
		}
		if err := r.validate(run, pg, artifact, a); err != nil {
			return nil, err
		}
		finished := a.Stream.Finished
		switch {
		case finished == nil || !a.Stream.LastMessage:
			if !r.family {
				return nil, fmt.Errorf("%s: its build events end before Bazel's last message, so whether the group passed is unknown", a.Dir)
			}
			incomplete = append(incomplete, fmt.Sprintf("run %d's build events end before Bazel's last message", run.id))
			continue
		case r.family && finished.ExitName == "INTERRUPTED":
			incomplete = append(incomplete, fmt.Sprintf("run %d's Bazel was interrupted (exit %d)", run.id, finished.ExitCode))
			continue
		}
		found = append(found, source{run: run, artifact: a})
	}
	if len(found) == 0 {
		if !r.family {
			return nil, fmt.Errorf("the plan gives %s a group of it, and no results artifact of that job (bazel-results-%s-<attempt>) was downloaded", job, job)
		}
		why := "no run of them downloaded a results artifact of the job"
		if len(incomplete) > 0 {
			why = strings.Join(incomplete, "; ")
		}
		return nil, fmt.Errorf("the replaced run's plan gives %s a group of it, and no run of the replacement's family holds its invocation %s complete: %s", job, token, why)
	}
	slices.SortFunc(found, func(x, y source) int { return cmp.Compare(y.run.id, x.run.id) })
	return found, nil
}

// validate holds one run's invocation of the group to its provenance (sources says what each
// check is for), and learns this run's id from the first invocation of it read.
func (r *skipReport) validate(run *resultsRun, pg placedGroup, artifact resultsArtifact, a *bep.Artifact) error {
	job := "shard-" + pg.entry
	token := pg.group.Configuration + "-0000"
	o := a.Manifest.Origin
	if o.Job != job || o.Attempt != artifact.attempt || o.Invocation != token || o.HeadSHA != r.plan.Head || o.Command != pg.group.Command {
		return fmt.Errorf("%s: its origin is job %s, attempt %d, invocation %s, head %s and command %s, where its artifact and the plan say job %s, attempt %d, invocation %s, head %s and command %s",
			a.Dir, o.Job, o.Attempt, o.Invocation, o.HeadSHA, o.Command, job, artifact.attempt, token, r.plan.Head, pg.group.Command)
	}
	if r.first == nil {
		r.first = &o
	} else if o.Repository != r.first.Repository || !r.family && o.RunID != r.first.RunID {
		return fmt.Errorf("%s: it is of run %d of %s, and %s of %s is of run %d of %s", a.Dir, o.RunID, o.Repository, r.first.Invocation, r.first.Job, r.first.RunID, r.first.Repository)
	}
	if !r.family {
		return nil
	}
	if run.own && run.id == 0 {
		for _, other := range r.runs[1:] {
			if other.id == o.RunID {
				return fmt.Errorf("%s: this run's results are of run %d, which --source names as another run of the family", a.Dir, o.RunID)
			}
		}
		run.id = o.RunID
	}
	if o.RunID != run.id || o.Event != run.event {
		return fmt.Errorf("%s: it is of run %d, a %s run, and it was downloaded as the results of run %d, a %s run: a run's download holds its own artifacts alone", a.Dir, o.RunID, o.Event, run.id, run.event)
	}
	configured := map[string]bool{}
	for _, c := range a.Stream.Configured {
		if c.Aspect == "" {
			configured[c.Label] = true
		}
	}
	for _, label := range pg.group.Labels {
		if !configured[label] {
			return fmt.Errorf("%s: its build events configure no %s, which the replaced run's plan gives the group of %s: it is no run of that group", a.Dir, label, pg.entry)
		}
	}
	return nil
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

// toolEnvironment is the environment of the programs report-skips runs, and the go it runs: with
// the directory of each executable the binary's LEGION_TOOL_PATH names, a runfiles path
// (bazel/tools/defs.bzl), first on PATH, as //bazel/tools:with_tools puts a test's tools first.
// Under bazel run that is the go of the Go SDK Bazel fetched, which then also runs the counter's
// go list. With no LEGION_TOOL_PATH it is the process's own environment and the go on its PATH.
func toolEnvironment() ([]string, string, error) {
	env, goCommand := os.Environ(), "go"
	tools := strings.Fields(os.Getenv("LEGION_TOOL_PATH"))
	if len(tools) == 0 {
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
	var first []string
	for _, tool := range tools {
		path := filepath.Join(runfiles, filepath.FromSlash(tool))
		if _, err := os.Stat(path); err != nil {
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
	return append(env, "PATH="+strings.Join(first, string(os.PathListSeparator))), goCommand, nil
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
