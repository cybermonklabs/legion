package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

var goVersion = regexp.MustCompile(`(?m)^go\s+(\S+)`)
var literalRun = regexp.MustCompile(`^\^(?:(` + manifest.Ident + `)|\((` + manifest.Ident + `(?:\|` + manifest.Ident + `)*)\))\$$`)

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
	shared := map[[3]string]int{}
	for i, test := range m.GoTests {
		if fuzz && !selection.FuzzApplies(test, depth.Fuzz) || !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
			continue
		}
		if !fuzz {
			if prebuilt, err := s.declaredGoTest(m, test); err != nil || prebuilt != nil {
				groups = append(groups, []int{i})
				continue
			}
			key := [3]string{filepath.Clean(test.Module), filepath.Clean(test.Package), strings.Join(slices.Sorted(slices.Values(test.Tags)), ",")}
			group, ok := shared[key]
			if !ok {
				group = len(groups)
				shared[key] = group
				groups = append(groups, nil)
			}
			groups[group] = append(groups[group], i)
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
				var tree string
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
						row, err := local.checkGo(ctx, m, m.GoTests[i], exe, depth, fuzz, &tree)
						return checked{row, err}
					})
					results[i] = result{got.row, local.results.GoEvents, output.String(), used, got.err}
				}
				if tree != "" {
					os.RemoveAll(tree)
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

func (s *session) checkGo(ctx context.Context, m manifest.Model, test manifest.GoTest, exe string, depth manifest.Depth, fuzzStage bool, shared *string) (report.Row, error) {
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
	owner, err := manifest.ModuleDirectory(s.Root, test.Module)
	if err != nil {
		return report.Row{}, err
	}
	module, err := manifest.ReadSource(filepath.Join(s.Root, owner, "go.mod"))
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
	if !fuzzStage {
		prebuilt, err := s.declaredGoTest(m, test)
		if err != nil {
			row.Verdict = noResult(err.Error())
			return row, nil
		}
		if prebuilt != nil {
			return s.runDeclaredGoTest(ctx, m, test, exe, depth, row, prebuilt, prebuilt.Binary)
		}
	}
	tree := *shared
	if fuzzStage || tree == "" {
		var err error
		tree, err = s.tree(ctx, m, treeOptions{test: &test})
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
		if fuzzStage {
			defer os.RemoveAll(tree)
		} else {
			*shared = tree
		}
	}
	return s.goInTree(ctx, m, test, exe, tree, depth, row, pattern, fuzz)
}

type declaredGoTest struct {
	Model      string            `json:"model"`
	Module     string            `json:"module"`
	Package    string            `json:"package"`
	ImportPath string            `json:"import_path"`
	Binary     string            `json:"binary"`
	Test2JSON  string            `json:"test2json"`
	Faults     map[string]string `json:"faults"`
	Tags       []string          `json:"tags"`
	expected   []string
}

const goTestDeclarationKey = "MODELS_GO_TEST_BINARY"

func (s *session) declaredGoTest(m manifest.Model, test manifest.GoTest) (*declaredGoTest, error) {
	raw := s.env[goTestDeclarationKey]
	if raw == "" {
		return nil, nil
	}
	var declared declaredGoTest
	if err := json.Unmarshal([]byte(raw), &declared); err != nil {
		return nil, fmt.Errorf("%s: %w", goTestDeclarationKey, err)
	}
	if declared.Faults != nil {
		if err := declared.faultsError(s.unfiltered); err != nil {
			return nil, err
		}
	}
	if m.Lean.Cgo || test.Fuzz != "" {
		return nil, nil
	}
	match := literalRun.FindStringSubmatch(test.Run)
	if match == nil {
		return nil, nil
	}
	if declared.Model == "" || declared.Module == "" || declared.Package == "" || declared.ImportPath == "" {
		return nil, fmt.Errorf("%s must name a model, module, package and import path", goTestDeclarationKey)
	}
	if declared.Model != m.ID || !declared.builtFor(test) ||
		!slices.Equal(slices.Sorted(slices.Values(declared.Tags)), slices.Sorted(slices.Values(test.Tags))) {
		return nil, nil
	}
	root := s.env["TEST_SRCDIR"]
	if !filepath.IsAbs(root) || !filepath.IsLocal(declared.Binary) || !filepath.IsLocal(declared.Test2JSON) {
		return nil, fmt.Errorf("%s must name a test executable and test2json relative to the absolute TEST_SRCDIR", goTestDeclarationKey)
	}
	declared.Binary = filepath.Join(root, declared.Binary)
	declared.Test2JSON = filepath.Join(root, declared.Test2JSON)
	for name, path := range declared.Faults {
		declared.Faults[name] = filepath.Join(root, path)
	}
	declared.expected = strings.Split(match[1]+match[2], "|")
	return &declared, nil
}

func (d *declaredGoTest) faultsError(m manifest.Model) error {
	if d.Model != m.ID || !slices.ContainsFunc(m.GoTests, d.builtFor) {
		return fmt.Errorf("%s declares the model %q, the module %q and the package %q, which name no Go test of %s, so none of the executables its faults object maps would run", goTestDeclarationKey, d.Model, d.Module, d.Package, m.ID)
	}
	executables := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(d.Faults)) {
		if !d.checksFault(m, name) {
			return fmt.Errorf("%s maps the fault %q, but %s has no such fault on a property that a Go test of the package %s checks", goTestDeclarationKey, name, m.ID, d.Package)
		}
		if !filepath.IsLocal(d.Faults[name]) {
			return fmt.Errorf("%s must name the test executable of the fault %q relative to the absolute TEST_SRCDIR", goTestDeclarationKey, name)
		}
		executable := filepath.Clean(d.Faults[name])
		if other, taken := executables[executable]; taken {
			return fmt.Errorf("%s maps the faults %q and %q to one test executable, %q, which is built from the patch of one of them at most", goTestDeclarationKey, other, name, executable)
		}
		executables[executable] = name
	}
	for _, f := range m.Faults {
		if _, mapped := d.Faults[f.Name]; !mapped && d.checksFault(m, f.Name) {
			return fmt.Errorf("%s has a faults object that leaves out the fault %q, on a property that a Go test of the package %s checks, so that fault would build its patched tree within the step's deadline", goTestDeclarationKey, f.Name, d.Package)
		}
	}
	return nil
}

func (d *declaredGoTest) checksFault(m manifest.Model, name string) bool {
	i := slices.IndexFunc(m.Faults, func(f manifest.Fault) bool { return f.Name == name })
	return i >= 0 && slices.ContainsFunc(m.Properties, func(p manifest.Property) bool {
		return p.Name == m.Faults[i].Violates && slices.ContainsFunc(m.GoTests, func(test manifest.GoTest) bool {
			return test.Name == p.GoTest && d.builtFor(test)
		})
	})
}

func (d *declaredGoTest) builtFor(test manifest.GoTest) bool {
	return test.Module == d.Module && filepath.Clean(test.Package) == filepath.Clean(d.Package)
}

func (s *session) runDeclaredGoTest(ctx context.Context, m manifest.Model, test manifest.GoTest, exe string, depth manifest.Depth, row report.Row, declared *declaredGoTest, binary string) (report.Row, error) {
	env := s.goEnv(m, s.Root, exe, depth)
	argv := []string{declared.Test2JSON, "-t", "-p", declared.ImportPath}
	runner := env["LEGION_MODELS_GO_EXEC"]
	delete(env, "LEGION_MODELS_GO_EXEC")
	if runner != "" && row.Fault == "" {
		root := env["TEST_SRCDIR"]
		if !filepath.IsAbs(root) || !filepath.IsLocal(runner) {
			row.Verdict = noResult("Go case wrapper must be relative to the absolute Bazel runfiles root")
			return row, nil
		}
		delete(env, "LEGION_GO_CASE_ADAPTER")
		row.Cases = filepath.Join(s.work, m.ID+"."+test.Name+".xml")
		env["XML_OUTPUT_FILE"] = row.Cases
		env["TEST_UNDECLARED_OUTPUTS_DIR"] = filepath.Join(env["TEST_UNDECLARED_OUTPUTS_DIR"], m.ID+"."+test.Name)
		argv = append(argv, filepath.Join(root, runner))
	}
	argv = append(argv, binary, "-test.v=test2json", "-test.count=1", "-test.paniconexit0", "-test.run="+test.Run)
	if test.Parallel > 0 {
		argv = append(argv, "-test.parallel="+strconv.Itoa(test.Parallel))
	}
	env["GO_TEST_WRAP"] = "0"
	delete(env, "GO_TEST_RUN_FROM_BAZEL")
	delete(env, "TESTBRIDGE_TEST_ONLY")
	delete(env, "TESTBRIDGE_TEST_RUNNER_FAIL_FAST")
	delete(env, "TEST_TOTAL_SHARDS")
	out := s.capture(ctx, checker.Command{
		Args: argv, Dir: filepath.Join(s.Root, test.Module, test.Package), Env: env, SplitStderr: true,
	})
	if out.Problem == checker.Interrupted {
		return report.Row{}, context.Canceled
	}
	if limitBeforeStart(ctx, out) {
		row.Seed = ""
	}
	row.Elapsed = out.Elapsed
	if out.Elapsed != nil && !out.Incomplete() {
		row.Go = &report.GoTime{Run: *out.Elapsed}
	}
	var events []string
	row.Verdict, events = verdict.Go(out, declared.expected, declared.ImportPath, false, s.options.Report != "" && row.Fault == "")
	s.goEvents(events)
	return row, nil
}

func (s *session) goInTree(ctx context.Context, m manifest.Model, test manifest.GoTest, exe, tree string, depth manifest.Depth, row report.Row, pattern, fuzz string) (report.Row, error) {
	row.Elapsed, row.Go = nil, nil

	mod := filepath.Join(tree, test.Module)
	pkg := selection.GoPackage(test.Package)
	env := s.goEnv(m, tree, exe, depth)
	runner := env["LEGION_MODELS_GO_EXEC"]
	delete(env, "LEGION_MODELS_GO_EXEC")
	if err := s.linkLeanBuild(ctx, m, exe, tree, mod, env); err != nil {
		if interrupted := interruptErr(ctx); interrupted != nil {
			return report.Row{}, interrupted
		}
		row.Verdict = noResult(err.Error())
		return row, nil
	}
	stamp, err := s.stampFlags(ctx)
	if err != nil {
		if interrupted := interruptErr(ctx); interrupted != nil {
			return report.Row{}, interrupted
		}
		row.Verdict = noResult(err.Error())
		return row, nil
	}
	var outputs []checker.Output
	capture := func(args []string, timeout time.Duration, split bool) checker.Output {
		out := s.capture(ctx, checker.Command{Args: args, Dir: mod, Env: env, Timeout: timeout, SplitStderr: split})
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
	goArgs := func(subcommand string, args ...string) []string { return goCommand(test, subcommand, args...) }
	imported := capture(goArgs("list", "-f", "{{.ImportPath}}", pkg), manifest.GoMetadataBound, true)
	importPath := strings.TrimSpace(imported.Text)
	if imported.Incomplete() || imported.Code != 0 || importPath == "" || strings.Contains(importPath, "\n") {
		return noresult(imported, "go list did not report the package import path", false)
	}
	var expected []string
	if match := manifest.LiteralGoRun.FindStringSubmatch(pattern); match != nil {
		expected = strings.Split(match[1]+match[2], "|")
	} else {
		listing := capture(goTestCommand(test, stamp, "-list", pattern, pkg), 0, false)
		if listing.Incomplete() || listing.Code != 0 {
			return noresult(listing, "Go could not list selected tests", false)
		}
		for line := range manifest.Lines(listing.Text) {
			if manifest.IsIdent(line) {
				expected = append(expected, line)
			}
		}
	}
	argv := goTestCommand(test, stamp, "-json", "-run", pattern)
	if runner != "" && fuzz == "" && row.Fault == "" {
		root := env["TEST_SRCDIR"]
		if !filepath.IsAbs(root) {
			row.Verdict = noResult("Go case wrapper has no absolute Bazel runfiles root")
			return row, nil
		}
		argv = append(argv, "-exec", strconv.Quote(filepath.Join(root, runner)))
	}
	if fuzz == "" && test.Parallel > 0 {
		argv = append(argv, "-parallel", strconv.Itoa(test.Parallel))
	}
	timeout := checker.Timeout
	var corpus string
	var before []string
	if fuzz != "" {
		cache := capture([]string{"go", "env", "GOCACHE"}, manifest.GoMetadataBound, false)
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
	out := capture(append(argv, pkg), timeout, true)
	if out.Problem == checker.Interrupted {
		return report.Row{}, context.Canceled
	}
	row.Go = goTime(out)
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

func goTestCommand(test manifest.GoTest, stamp []string, args ...string) []string {
	return slices.Concat(goCommand(test, "test", "-trimpath", "-count=1"), stamp, args)
}

const stampHelper = "packages/envoy/scripts/nats-server-stamp.sh"

func (s *session) stampFlags(ctx context.Context) ([]string, error) {
	helper := filepath.Join(s.Root, stampHelper)
	if !manifest.RegularFile(helper) {
		return nil, nil
	}
	out := s.capture(ctx, checker.Command{Args: []string{"bash", helper}, Dir: s.Root, Env: s.env, Timeout: manifest.GoMetadataBound, SplitStderr: true})
	if out.Incomplete() || out.Code != 0 {
		return nil, fmt.Errorf("%s: %s", stampHelper, cmp.Or(out.Problem, manifest.OneLine(out.Stderr), fmt.Sprintf("exit %d", out.Code)))
	}
	return strings.Split(strings.TrimSpace(out.Text), "\n"), nil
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
