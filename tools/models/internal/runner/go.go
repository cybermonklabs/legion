package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

var (
	goVersion  = regexp.MustCompile(`(?m)^go\s+(\S+)`)
	literalRun = regexp.MustCompile(`^\^(?:(` + manifest.Ident + `)|\((` + manifest.Ident + `(?:\|` + manifest.Ident + `)*)\))\$$`)
)

func (s *session) goTests(ctx context.Context, m manifest.Model, exe, warm string, depth manifest.Depth, fuzz bool, tasks faultTasks) error {
	type result struct {
		row    report.Row
		events []string
		output string
		used   report.Usage
		err    error
	}
	groups := make([][]int, 0)
	fuzzGroup := -1
	for i, test := range m.GoTests {
		if fuzz && !selection.FuzzApplies(test, depth.Fuzz) || !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
			continue
		}
		if !fuzz {
			groups = append(groups, []int{i})
			continue
		}
		if fuzzGroup < 0 {
			fuzzGroup = len(groups)
			groups = append(groups, nil)
		}
		groups[fuzzGroup] = append(groups[fuzzGroup], i)
	}
	results := make([]result, len(m.GoTests))
	queue := make(chan []int, len(groups))
	for _, group := range groups {
		queue <- group
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(len(groups), max(1, s.options.Jobs)) {
		workers.Go(func() {
			for group := range queue {
				for _, i := range group {
					if err := interruptErr(ctx); err != nil {
						results[i].err = err
						continue
					}
					local := *s
					local.lane = nil
					local.results = report.Run{}
					var output bytes.Buffer
					local.Stdout = &output
					type checked struct {
						row report.Row
						err error
					}
					got, used := measure(ctx, func(ctx context.Context) checked {
						row, err := local.checkGo(ctx, m, m.GoTests[i], exe, depth, fuzz)
						return checked{row, err}
					})
					results[i] = result{got.row, local.results.GoEvents, output.String(), used, got.err}
				}
			}
		})
	}
	workers.Wait()
	var interrupted error
	for i, test := range m.GoTests {
		result := results[i]
		if result.err != nil {
			interrupted = cmp.Or(interrupted, result.err)
			continue
		}
		if result.row.Model == "" {
			continue
		}
		row := result.row
		s.output(result.output)
		s.goEvents(result.events)
		used := result.used
		used.Go = row.Go
		s.time(row.Model, row.Stage, row.Bounds, row.Elapsed, used)
		for _, prop := range m.Properties {
			if prop.GoTest == test.Name {
				row.Property = prop.Name
				s.record(row)
				if !fuzz {
					for _, f := range m.Faults {
						if f.Violates == prop.Name {
							baseline := row
							tasks[f.Name] = func(ctx context.Context) []faultCheck {
								return oneCheck(ctx, func(ctx context.Context) []report.Row { return s.goFault(ctx, m, f, test, exe, warm, depth, baseline) })
							}
						}
					}
				}
			}
		}
	}
	return interrupted
}

func (s *session) checkGo(ctx context.Context, m manifest.Model, test manifest.GoTest, exe string, depth manifest.Depth, fuzzStage bool) (report.Row, error) {
	row := report.Row{Model: m.ID, Stage: "go-tests"}
	pattern, fuzz := test.Run, ""
	if fuzzStage {
		pattern, fuzz = "^"+test.Fuzz+"$", depth.Fuzz
		row.Stage = "fuzz"
	}
	seeds, cases := strings.Join(depth.Seeds, ","), depth.Cases.String()
	row.Seed, row.Bounds = seeds, "run="+pattern
	if cases != "" {
		row.Bounds += " cases=" + cases
	}
	if fuzz != "" {
		row.Bounds += " fuzztime=" + fuzz
	}
	module, err := manifest.ReadSource(filepath.Join(s.Root, test.Module, "go.mod"))
	if err != nil {
		return report.Row{}, err
	}
	row.Backend = "Go (no version in go.mod)"
	if found := goVersion.FindSubmatch(module); found != nil {
		row.Backend = "Go " + string(found[1])
	}
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Verdict, row.Seed = noResult(detail), ""
		return row, nil
	}
	if test.Postgres && s.env["LEGION_TEST_PG_DSN"] == "" && s.env["DISPATCH_TEST_DATABASE_URL"] == "" {
		row.Verdict = noResult("PostgreSQL test requires LEGION_TEST_PG_DSN")
		return row, nil
	}
	if m.Kind == "lean" && exe == "" {
		row.Verdict = noResult("Lean build did not pass")
		return row, nil
	}
	var run prebuilt
	if !fuzzStage && test.Binary != "" && s.env[test.Binary] != "" {
		if run, err = s.prebuilt(test.Binary); err != nil {
			row.Verdict = noResult(err.Error())
			return row, nil
		}
	}
	tree, err := s.tree(ctx, m, treeOptions{test: &test})
	if err != nil {
		if interrupted := interruptErr(ctx); interrupted != nil {
			return report.Row{}, interrupted
		}
		if limitDetail(ctx, "") != "" {
			row.Seed = ""
		}
		row.Verdict = noResult(limitDetail(ctx, manifest.OneLine(err.Error())))
		return row, nil
	}
	defer os.RemoveAll(tree)
	return s.goInTree(ctx, m, test, exe, tree, depth, row, pattern, fuzz, run)
}

const test2jsonVariable = "MODELS_TEST2JSON"

type prebuilt struct{ binary, test2json string }

func (s *session) prebuilt(variable string) (prebuilt, error) {
	binary, err := s.executable(variable)
	if err != nil {
		return prebuilt{}, err
	}
	run := prebuilt{binary: binary}
	if s.env[test2jsonVariable] != "" {
		if run.test2json, err = s.executable(test2jsonVariable); err != nil {
			return prebuilt{}, err
		}
	}
	return run, nil
}

func (s *session) executable(variable string) (string, error) {
	path := s.env[variable]
	if !filepath.IsAbs(path) {
		runfiles := cmp.Or(s.env["RUNFILES_DIR"], s.env["TEST_SRCDIR"])
		if runfiles == "" {
			return "", fmt.Errorf("%s is the relative path %q, and neither RUNFILES_DIR nor TEST_SRCDIR is set", variable, path)
		}
		abs, err := filepath.Abs(filepath.Join(runfiles, path))
		if err != nil {
			return "", fmt.Errorf("%s: %w", variable, err)
		}
		path = abs
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s names %q, which is not a regular executable file", variable, path)
	}
	return path, nil
}

func (run prebuilt) command(importPath, pattern string) []string {
	converter := []string{"go", "tool", "test2json"}
	if run.test2json != "" {
		converter = []string{run.test2json}
	}
	return append(converter, "-t", "-p", importPath, run.binary, "-test.v=test2json", "-test.run", pattern, "-test.count=1")
}

// A rules_go binary otherwise inherits the enclosing test's reporting, selection and timeout,
// and can change out of the scratch tree. Its XML wrapper would overwrite the enclosing report.
var bazelTestVariables = []string{
	"XML_OUTPUT_FILE", "GO_TEST_RUN_FROM_BAZEL", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE",
	"TESTBRIDGE_TEST_ONLY", "TESTBRIDGE_TEST_RUNNER_FAIL_FAST", "TEST_TIMEOUT",
}

func (s *session) goInTree(ctx context.Context, m manifest.Model, test manifest.GoTest, exe, tree string, depth manifest.Depth, row report.Row, pattern, fuzz string, run prebuilt) (report.Row, error) {
	row.Elapsed, row.Go = nil, nil

	mod := filepath.Join(tree, test.Module)
	pkg := selection.GoPackage(test.Package)
	env := s.goEnv(m, tree, exe, depth)
	workdir := mod
	if run.binary != "" {
		workdir = filepath.Join(mod, test.Package)
		for _, name := range bazelTestVariables {
			delete(env, name)
		}
		env["GO_TEST_WRAP"] = "0"
	}
	var outputs []checker.Output
	capture := func(dir string, args []string, timeout time.Duration, split bool) checker.Output {
		out := s.capture(ctx, checker.Command{Args: args, Dir: dir, Env: env, Timeout: timeout, SplitStderr: split})
		outputs = append(outputs, out)
		return out
	}
	noresult := func(out checker.Output, detail string, testStarted bool) (report.Row, error) {
		if out.Problem == checker.Interrupted {
			return report.Row{}, context.Canceled
		}
		row.Verdict, row.Elapsed = verdict.Unavailable(out, detail), checker.Elapsed(outputs...)
		if !testStarted && out.Problem != "" && out.Problem == limitDetail(ctx, "") {
			row.Seed = ""
		}
		return row, nil
	}
	var importPath string
	if run.binary == "" {
		imported := capture(mod, goCommand(test, "list", "-f", "{{.ImportPath}}", pkg), 0, true)
		importPath = strings.TrimSpace(imported.Text)
		if imported.Incomplete() || imported.Code != 0 || importPath == "" || strings.Contains(importPath, "\n") {
			return noresult(imported, "go list did not report the package import path", false)
		}
	} else {
		var err error
		if importPath, err = prebuiltImportPath(mod, test); err != nil {
			row.Verdict = noResult(manifest.OneLine(err.Error()))
			return row, nil
		}
	}
	var expected []string
	if match := literalRun.FindStringSubmatch(pattern); match != nil {
		expected = strings.Split(match[1]+match[2], "|")
	} else {
		args, split := []string{run.binary, "-test.list", pattern}, true
		if run.binary == "" {
			args, split = goTestCommand(test, "-list", pattern, pkg), false
		}
		listing := capture(workdir, args, 0, split)
		if listing.Incomplete() || listing.Code != 0 {
			return noresult(listing, "Go could not list selected tests", false)
		}
		for line := range manifest.Lines(listing.Text) {
			if manifest.IsIdent(line) {
				expected = append(expected, line)
			}
		}
	}
	var argv []string
	parallel := "-parallel"
	if run.binary == "" {
		argv = goTestCommand(test, "-json", "-run", pattern)
	} else {
		argv, parallel = run.command(importPath, pattern), "-test.parallel"
	}
	if fuzz == "" && test.Parallel > 0 {
		argv = append(argv, parallel, strconv.Itoa(test.Parallel))
	}
	timeout := checker.Timeout
	var corpus string
	var before []string
	if fuzz != "" {
		cache := capture(mod, []string{"go", "env", "GOCACHE"}, 0, false)
		dir := strings.TrimSpace(cache.Text)
		if cache.Incomplete() || cache.Code != 0 || !filepath.IsAbs(dir) {
			return noresult(cache, "go env did not report GOCACHE", false)
		}
		cacheCorpus := filepath.Join(dir, "fuzz", importPath, test.Fuzz)
		count, size, err := corpusSize(cacheCorpus)
		if err != nil {
			row.Verdict = noResult(manifest.OneLine(err.Error()))
			return row, nil
		}
		fmt.Fprintf(s.Stdout, "Go fuzz corpus: %s (%d entries, %d bytes)\n", cacheCorpus, count, size)
		argv = append(argv, "-fuzz", pattern, "-fuzztime", fuzz, "-timeout=0", "-parallel", strconv.Itoa(CPUs))
		env["GOMAXPROCS"] = strconv.Itoa(CPUs)
		extra, _ := time.ParseDuration(fuzz)
		timeout += extra
		corpus = filepath.Join(mod, test.Package, "testdata", "fuzz", test.Fuzz)
		before, err = fuzzInputs(corpus)
		if err != nil {
			row.Verdict = noResult(manifest.OneLine(err.Error()))
			return row, nil
		}
	}
	if run.binary == "" {
		argv = append(argv, pkg)
	}
	out := capture(workdir, argv, timeout, true)
	if out.Problem == checker.Interrupted {
		return report.Row{}, context.Canceled
	}
	row.Go = goTime(out)
	if run.binary != "" && row.Go != nil {
		row.Go.Build, row.Go.Run = 0, *out.Elapsed
	}
	if out.Incomplete() && limitDetail(ctx, "") != "" {
		return noresult(out, "", out.Elapsed != nil)
	}
	keepEvents := s.options.Report != "" && row.Fault == ""
	v, events := verdict.Go(out, expected, importPath, fuzz != "", keepEvents)
	if keepEvents {
		s.goEvents(events)
	}
	if fuzz != "" && v.Status != verdict.Pass {
		if err := saveFuzzInputs(&v, corpus, before, s.options.Report); err != nil {
			v.Detail += "; could not save failing fuzz inputs: " + manifest.OneLine(err.Error())
		}
	}
	row.Verdict, row.Elapsed = v, checker.Elapsed(outputs...)
	return row, nil
}

// A prebuilt binary skips go list, which loads the workspace's build list and so waits on Go's module
// cache; the binary needs only the import path that labels its events.
func prebuiltImportPath(mod string, test manifest.GoTest) (string, error) {
	name := path.Join(filepath.ToSlash(test.Module), "go.mod")
	data, err := manifest.ReadSource(filepath.Join(mod, "go.mod"))
	if err != nil {
		var read *fs.PathError
		if errors.As(err, &read) {
			err = read.Err
		}
		return "", fmt.Errorf("cannot read %s for the prebuilt binary's import path: %w", name, err)
	}
	module := goModulePath(string(data))
	if module == "" {
		return "", fmt.Errorf("%s has no module line to give the prebuilt binary's import path", name)
	}
	return path.Join(module, filepath.ToSlash(test.Package)), nil
}

// goModulePath reads the module line as golang.org/x/mod/modfile.ModulePath does.
func goModulePath(gomod string) string {
	for line := range manifest.Lines(gomod) {
		line, _, _ = strings.Cut(line, "//")
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module")
		module := strings.TrimSpace(rest)
		if !ok || module == "" || module == rest {
			continue
		}
		if module[0] == '"' || module[0] == '`' {
			unquoted, err := strconv.Unquote(module)
			if err != nil {
				return ""
			}
			return unquoted
		}
		return module
	}
	return ""
}

func (s *session) goEnv(m manifest.Model, tree, exe string, depth manifest.Depth) checker.Env {
	env := maps.Clone(s.env)
	env["GOWORK"] = filepath.Join(tree, "go.work")
	env["MODELS_DEPTH"] = s.options.Depth
	env["LEGION_TEST_MODEL_TRACE_CACHE"] = filepath.Join(s.work, "traces")
	inputs := s.inputs(m, "go-test-data")
	for i, p := range inputs {
		inputs[i] = filepath.Join(tree, p)
	}
	env["LEGION_MODEL_INPUTS"] = strings.Join(inputs, "\n")
	if exe != "" {
		env[m.Lean.ExeEnv] = exe
	}
	delete(env, "LEGION_MODEL_SEEDS")
	delete(env, "LEGION_MODEL_CASES")
	if seeds := strings.Join(depth.Seeds, ","); seeds != "" {
		env["LEGION_MODEL_SEEDS"] = seeds
	}
	if cases := depth.Cases.String(); cases != "" {
		env["LEGION_MODEL_CASES"] = cases
	}
	return env
}

func goCommand(test manifest.GoTest, subcommand string, args ...string) []string {
	return append(append([]string{"go", subcommand}, selection.GoTags(test.Tags)...), args...)
}

func goTestCommand(test manifest.GoTest, args ...string) []string {
	return append(goCommand(test, "test", "-trimpath", "-count=1"), args...)
}

func goTime(out checker.Output) *report.GoTime {
	if out.Started.IsZero() || out.Elapsed == nil {
		return nil
	}
	var start time.Time
	for line := range strings.Lines(out.Text) {
		var event struct {
			Action      string
			Time        time.Time
			FailedBuild string
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if event.Action == "build-fail" || event.FailedBuild != "" {
			return nil
		}
		if start.IsZero() && event.Action == "start" && !event.Time.IsZero() {
			start = event.Time
		}
	}
	build := start.Sub(out.Started)
	if start.IsZero() || build < 0 || build > *out.Elapsed {
		return nil
	}
	return &report.GoTime{Build: build, Run: *out.Elapsed - build}
}

func corpusEntries(corpus string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(corpus)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return entries, err
}

func corpusSize(corpus string) (int, int64, error) {
	entries, err := corpusEntries(corpus)
	if err != nil {
		return 0, 0, err
	}
	var count int
	var size int64
	for _, entry := range entries {
		if info, err := os.Stat(filepath.Join(corpus, entry.Name())); err == nil && info.Mode().IsRegular() {
			count++
			size += info.Size()
		}
	}
	return count, size, nil
}

func fuzzInputs(directory string) ([]string, error) {
	entries, err := corpusEntries(directory)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func saveFuzzInputs(v *verdict.Verdict, corpus string, original []string, report string) error {
	after, err := fuzzInputs(corpus)
	if err != nil {
		return err
	}
	inputs := slices.DeleteFunc(after, func(name string) bool { return slices.Contains(original, name) })
	if len(inputs) == 0 {
		return nil
	}
	var parent string
	if report != "" {
		parent, err = filepath.Abs(filepath.Dir(report))
		if err != nil {
			return err
		}
		if real, err := filepath.EvalSymlinks(parent); err == nil {
			parent = real
		}
	}
	destination, err := os.MkdirTemp(parent, "legion-models-fuzz-")
	if err != nil {
		return err
	}
	for _, name := range inputs {
		in, err := os.Open(filepath.Join(corpus, name))
		if err != nil {
			return err
		}
		saved := filepath.Join(destination, name)
		err = copyFile(in, saved, 0o666)
		in.Close()
		if err != nil {
			return err
		}
		v.Detail += "; failing fuzz input: " + saved
	}
	return nil
}
