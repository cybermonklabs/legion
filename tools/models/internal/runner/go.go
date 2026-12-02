package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
	for _, test := range m.GoTests {
		if err := interruptErr(ctx); err != nil {
			return err
		}
		if fuzz && !selection.FuzzApplies(test, depth.Fuzz) || !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
			continue
		}
		type checked struct {
			row report.Row
			err error
		}
		result, used := measure(ctx, func(ctx context.Context) checked {
			row, err := s.checkGo(ctx, m, test, exe, depth, fuzz)
			return checked{row, err}
		})
		row, err := result.row, result.err
		if err := interruptErr(ctx); err != nil {
			return err
		}
		if err != nil {
			return err
		}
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
	return nil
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
	return s.goInTree(ctx, m, test, exe, tree, depth, row, pattern, fuzz)
}

func (s *session) goInTree(ctx context.Context, m manifest.Model, test manifest.GoTest, exe, tree string, depth manifest.Depth, row report.Row, pattern, fuzz string) (report.Row, error) {
	row.Elapsed, row.Go = nil, nil

	mod := filepath.Join(tree, test.Module)
	pkg := selection.GoPackage(test.Package)
	env := s.goEnv(m, tree, exe, depth)
	var outputs []checker.Output
	capture := func(args []string, timeout time.Duration, split bool) checker.Output {
		out := s.capture(ctx, checker.Command{Args: args, Dir: mod, Env: env, Timeout: timeout, SplitStderr: split})
		outputs = append(outputs, out)
		return out
	}
	noresult := func(out checker.Output, detail string, testStarted bool) (report.Row, error) {
		row.Verdict, row.Elapsed = verdict.Unavailable(out, detail), checker.Elapsed(outputs...)
		if !testStarted && out.Problem != "" && out.Problem == limitDetail(ctx, "") {
			row.Seed = ""
		}
		return row, nil
	}
	goArgs := func(subcommand string, args ...string) []string { return goCommand(test, subcommand, args...) }
	imported := capture(goArgs("list", "-f", "{{.ImportPath}}", pkg), 0, false)
	importPath := strings.TrimSpace(imported.Text)
	if imported.Incomplete() || imported.Code != 0 || importPath == "" || strings.Contains(importPath, "\n") {
		return noresult(imported, "go list did not report the package import path", false)
	}
	var expected []string
	if match := literalRun.FindStringSubmatch(pattern); match != nil {
		expected = strings.Split(match[1]+match[2], "|")
	} else {
		listing := capture(goTestCommand(test, "-list", pattern, pkg), 0, false)
		if listing.Incomplete() || listing.Code != 0 {
			return noresult(listing, "Go could not list selected tests", false)
		}
		for line := range manifest.Lines(listing.Text) {
			if manifest.IsIdent(line) {
				expected = append(expected, line)
			}
		}
	}
	argv := goTestCommand(test, "-json", "-run", pattern)
	timeout := checker.Timeout
	var corpus string
	var before []string
	if fuzz != "" {
		cache := capture([]string{"go", "env", "GOCACHE"}, 0, false)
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
		argv = append(argv, "-fuzz", pattern, "-fuzztime", fuzz, "-timeout=0")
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
	if err := interruptErr(ctx); err != nil {
		return report.Row{}, err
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

// goEnv is the environment of a model's Go test in its scratch tree at depth, the depth the
// session's options name: the session's own, with GOWORK off, the scratch paths of the depth's Go
// inputs, the Lean executable where there is one, and the depth's seeds and cases in place of any
// the caller set. Both the checks of run and the go test with which BuildGo fills the cache get it,
// so what they share is the depth's Go inputs, seeds and cases. The session's own environment and
// the executable differ: run's adds NO_COLOR, FORCE_COLOR and a Quint run's pinned tools
// (run.go:76-90), and run passes the Lean executable, where BuildGo starts from the caller's
// environment and passes none.
func (s *session) goEnv(m manifest.Model, tree, exe string, depth manifest.Depth) checker.Env {
	env := maps.Clone(s.env)
	env["GOWORK"] = "off"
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

// goCommand is a go command over a Go test entry, with its build tags.
func goCommand(test manifest.GoTest, subcommand string, args ...string) []string {
	return append(append([]string{"go", subcommand}, selection.GoTags(test.Tags)...), args...)
}

// goTestCommand is the go test command line of an entry, built here for every caller, so a flag
// added for one is in the other's build and both read the build cache entries the other filled.
// Each caller adds what it does with the binary: -list to list its tests, -json and -run to run
// them, and BuildGo -run '^$' to start it running none. Each check builds in a tree of its own, and
// without -trimpath go keys every compiled package of the tree on its directory
// (cmd/go/internal/work buildActionID), so no tree would reuse what another compiled, nor what
// BuildGo compiled.
func goTestCommand(test manifest.GoTest, args ...string) []string {
	return append(goCommand(test, "test", "-trimpath", "-count=1"), args...)
}

// goTime splits a go test command's time at the start event it prints once the test binary is
// built and linked and its run begins (cmd/go's runTestActor makes test2json's converter then):
// before it go built, after it the binary ran. Nil where there is no run to report: the command
// never started, printed no start event (as when the limit stopped it while it still built), or
// failed to build, which go reports with a start event of its own that no binary follows. Nil
// too for a start a clock step put outside the span the command was measured over.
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
