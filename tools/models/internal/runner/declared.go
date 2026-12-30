package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// DeclaredKey names the variable through which a Bazel test hands a Lean model's run the binaries
// and verdicts the build graph made, so the run compiles nothing and runs no lake.
const DeclaredKey = "MODELS_DECLARED"

// Declared is MODELS_DECLARED: each path is relative to TEST_SRCDIR.
type Declared struct {
	Model        string                    `json:"model"`
	GoTests      map[string]DeclaredBinary `json:"go_tests,omitempty"`
	GoFaults     map[string]DeclaredBinary `json:"go_faults,omitempty"`
	LeanVerdicts []string                  `json:"lean_verdicts,omitempty"`
	Test2JSON    string                    `json:"test2json,omitempty"`
}

// DeclaredBinary is a Go test binary of the model, and for a Go fault whose patch changes only
// files the test reads, those files: each patched copy by the path of the file it replaces. A
// fault's entry also names the manifest patch the build applied to make it and the Go test of the
// manifest it was built from, so the runner can refuse an output built from another fault's patch
// or for another test: the binary itself carries no record of either.
type DeclaredBinary struct {
	Binary     string            `json:"binary"`
	ImportPath string            `json:"import_path,omitempty"`
	Patch      string            `json:"patch,omitempty"`
	Baseline   string            `json:"baseline,omitempty"`
	Files      map[string]string `json:"files,omitempty"`
}

const leanBazelBackend = "Lean build actions"

func (s *session) declaredFor(m manifest.Model) (*Declared, error) {
	raw := s.env[DeclaredKey]
	if raw == "" || m.Kind != "lean" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var d Declared
	if err := decoder.Decode(&d); err != nil {
		return nil, fmt.Errorf("%s: %w", DeclaredKey, err)
	}
	if d.Model != m.ID {
		return nil, fmt.Errorf("%s declares model %q, not %s", DeclaredKey, d.Model, m.ID)
	}
	root := s.env["TEST_SRCDIR"]
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("%s needs the absolute TEST_SRCDIR its paths are relative to", DeclaredKey)
	}
	resolve := func(path string) (string, error) {
		if !filepath.IsLocal(path) {
			return "", fmt.Errorf("%s path %q is not below TEST_SRCDIR", DeclaredKey, path)
		}
		return filepath.Join(root, path), nil
	}
	var err error
	resolveBinary := func(b DeclaredBinary) DeclaredBinary {
		var e error
		b.Binary, e = resolve(b.Binary)
		err = errors.Join(err, e)
		files := map[string]string{}
		for path, copy := range b.Files {
			files[filepath.Clean(path)], e = resolve(copy)
			err = errors.Join(err, e)
		}
		b.Files = files
		return b
	}
	for name, b := range d.GoTests {
		d.GoTests[name] = resolveBinary(b)
	}
	for name, b := range d.GoFaults {
		d.GoFaults[name] = resolveBinary(b)
	}
	for i, path := range d.LeanVerdicts {
		var e error
		d.LeanVerdicts[i], e = resolve(path)
		err = errors.Join(err, e)
	}
	if d.Test2JSON != "" {
		var e error
		d.Test2JSON, e = resolve(d.Test2JSON)
		err = errors.Join(err, e)
	}
	return &d, err
}

type leanVerdicts struct {
	library verdict.LakeLibrary
	faults  map[string][]verdict.LakeFault
}

func (s *session) readLeanVerdicts(m manifest.Model) (leanVerdicts, error) {
	read := leanVerdicts{faults: map[string][]verdict.LakeFault{}}
	libraries := 0
	for _, path := range s.declared.LeanVerdicts {
		data, err := os.ReadFile(path)
		if err != nil {
			return read, err
		}
		var kind struct {
			Fault *string `json:"fault"`
		}
		if err := json.Unmarshal(data, &kind); err != nil {
			return read, fmt.Errorf("%s: %w", path, err)
		}
		if kind.Fault == nil {
			libraries++
			if err := json.Unmarshal(data, &read.library); err != nil {
				return read, fmt.Errorf("%s: %w", path, err)
			}
			continue
		}
		var f verdict.LakeFault
		if err := json.Unmarshal(data, &f); err != nil {
			return read, fmt.Errorf("%s: %w", path, err)
		}
		read.faults[f.Fault] = append(read.faults[f.Fault], f)
	}
	if libraries != 1 {
		return read, fmt.Errorf("%s holds %d Lean build verdicts of %s, want one", DeclaredKey, libraries, m.ID)
	}
	return read, s.bindLibrary(m, read.library)
}

func (s *session) bindLibrary(m manifest.Model, l verdict.LakeLibrary) error {
	switch {
	case l.Model != m.ID:
		return fmt.Errorf("the Lean build verdict is of model %q, not %s", l.Model, m.ID)
	case filepath.Clean(l.Package) != filepath.Clean(m.Dir):
		return fmt.Errorf("the Lean build verdict built %s, not the model's directory %s", l.Package, m.Dir)
	case l.Proofs != m.Lean.Proofs:
		return fmt.Errorf("the Lean build verdict read proofs %s, not %s", l.Proofs, m.Lean.Proofs)
	case filepath.Clean(l.AxiomsScript) != filepath.Clean(m.Lean.AxiomsScript):
		return fmt.Errorf("the Lean build verdict ran axioms script %q, not %q", l.AxiomsScript, m.Lean.AxiomsScript)
	case verdict.InputsDigest(l.Inputs) != l.InputsSHA256:
		return errors.New("the Lean build verdict's inputs do not give its inputs sha256")
	case !verdict.Known(l.Build.Status):
		return fmt.Errorf("the Lean build verdict holds the build status %q, which is no verdict status", l.Build.Status)
	case l.Build.Status != verdict.Pass:
		return fmt.Errorf("the Lean build verdict's whole build is %s, so no theorem row of it decides anything: %s", l.Build.Status, manifest.OneLine(l.Build.Detail))
	}
	rows := map[string]bool{}
	for _, t := range l.Theorems {
		if !verdict.Known(t.Build.Status) || !verdict.Known(t.Axioms.Status) {
			return fmt.Errorf("the Lean build verdict holds the statuses %q and %q of %s, which are no build and axioms verdict statuses", t.Build.Status, t.Axioms.Status, t.Theorem)
		}
		if rows[t.Theorem] {
			return fmt.Errorf("the Lean build verdict holds more than one row of %s, so it does not say which result is that theorem's", t.Theorem)
		}
		rows[t.Theorem] = true
	}
	expected, err := s.leanSources(m)
	if err != nil {
		return err
	}
	built := map[string]string{}
	for _, input := range l.Inputs {
		built[filepath.Clean(input.Path)] = input.SHA256
	}
	for _, input := range expected {
		switch sum, ok := built[input.Path]; {
		case !ok:
			return fmt.Errorf("the Lean build verdict did not build from %s", input.Path)
		case sum != input.SHA256:
			return fmt.Errorf("the Lean build verdict is stale: %s differs from the file it built", input.Path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(built)) {
		if !slices.ContainsFunc(expected, func(in verdict.LakeInput) bool { return in.Path == path }) {
			return fmt.Errorf("the Lean build verdict built from %s, which is no source of %s; a file the build reads from outside the package belongs in the manifest as a lean-source input", path, m.ID)
		}
	}
	if verdict.InputsDigest(expected) != l.InputsSHA256 {
		return errors.New("the Lean build verdict's inputs sha256 is not the digest of the model's own sources")
	}
	return nil
}

func (s *session) leanSources(m manifest.Model) ([]verdict.LakeInput, error) {
	var paths []string
	add := func(path string) error {
		return filepath.WalkDir(filepath.Join(s.Root, path), func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if manifest.SkippedInCopy(entry.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(s.Root, name)
			if err != nil {
				return err
			}
			paths = append(paths, rel)
			return nil
		})
	}
	for _, input := range s.inputs(m, "lean-source") {
		if err := add(input); err != nil {
			return nil, err
		}
	}
	if m.Lean.AxiomsScript != "" {
		if err := add(filepath.Clean(m.Lean.AxiomsScript)); err != nil {
			return nil, err
		}
	}
	if err := filepath.WalkDir(filepath.Join(s.Root, m.Dir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if manifest.SkippedInCopy(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".lean") && !strings.HasPrefix(name, "lakefile.") && name != "lean-toolchain" && name != "lake-manifest.json" {
			return nil
		}
		rel, err := filepath.Rel(s.Root, path)
		if err != nil {
			return err
		}
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, err
	}
	slices.Sort(paths)
	inputs := make([]verdict.LakeInput, 0, len(paths))
	for _, path := range slices.Compact(paths) {
		sum, err := verdict.FileSHA256(filepath.Join(s.Root, path))
		if err != nil {
			return nil, fmt.Errorf("the Lean build's source %s: %w", path, err)
		}
		inputs = append(inputs, verdict.LakeInput{Path: path, SHA256: sum})
	}
	return inputs, nil
}

func (s *session) declaredLean(ctx context.Context, model selection.Model, axioms bool, tasks faultTasks) error {
	m := model.Model
	read, err := s.readLeanVerdicts(m)
	if err != nil {
		for _, p := range m.Properties {
			if p.Theorem == "" {
				continue
			}
			for _, stage := range []string{"build", "axioms"} {
				if slices.Contains(model.Stages, stage) {
					s.record(report.Row{Model: m.ID, Property: p.Name, Stage: stage, Verdict: noResult(manifest.OneLine(err.Error())), Backend: leanBazelBackend})
				}
			}
		}
		return nil
	}
	l := read.library
	if slices.Contains(model.Stages, "build") {
		for _, p := range m.Properties {
			if p.Theorem != "" {
				s.record(report.Row{Model: m.ID, Property: p.Name, Stage: "build", Verdict: l.TheoremBuild(p.Theorem), Backend: leanBazelBackend})
			}
		}
	}
	if !axioms {
		return nil
	}
	listed := map[string]bool{}
	for _, p := range m.Properties {
		if p.Theorem == "" {
			continue
		}
		v := l.TheoremAxioms(p.Theorem)
		s.record(report.Row{Model: m.ID, Property: p.Name, Stage: "axioms", Verdict: v, Backend: leanBazelBackend})
		for _, f := range m.Faults {
			if f.Violates != p.Name {
				continue
			}
			listed[f.Name] = true
			tasks[f.Name] = func(ctx context.Context) []faultCheck {
				return unmetered(s.declaredLeanFault(m, p, f, l, read.faults[f.Name], v.Status == verdict.Pass))
			}
		}
	}
	lean := leanFaults(model)
	for _, name := range slices.Sorted(maps.Keys(read.faults)) {
		if listed[name] || lean[name] {
			continue
		}
		detail := "a Lean fault verdict for " + name + ", which the manifest does not list"
		if slices.ContainsFunc(m.Faults, func(f manifest.Fault) bool { return f.Name == name }) {
			detail = "a Lean fault verdict for " + name + ", which the manifest lists as a Go fault"
		}
		for _, f := range read.faults[name] {
			if !f.Caught() {
				detail = f.Uncaught() + "; " + detail
			}
		}
		s.record(report.Row{Model: m.ID, Fault: name, Stage: "axioms", Verdict: noResult(detail), Backend: leanBazelBackend})
	}
	for _, f := range m.Faults {
		if !lean[f.Name] || listed[f.Name] || len(read.faults[f.Name]) == 1 {
			continue
		}
		detail := fmt.Sprintf("%s holds %d verdicts of Lean fault %s, want one", DeclaredKey, len(read.faults[f.Name]), f.Name)
		s.record(report.Row{Model: m.ID, Fault: f.Name, Stage: "axioms", Verdict: noResult(detail), Backend: leanBazelBackend})
	}
	return nil
}

func leanFaults(model selection.Model) map[string]bool {
	properties := model.EveryProperty()
	lean := map[string]bool{}
	for _, f := range model.Faults {
		i := slices.IndexFunc(properties, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i >= 0 && properties[i].Theorem != "" {
			lean[f.Name] = true
		}
	}
	return lean
}

func (s *session) declaredLeanFault(m manifest.Model, p manifest.Property, f manifest.Fault, l verdict.LakeLibrary, verdicts []verdict.LakeFault, passed bool) report.Row {
	row := report.Row{Model: m.ID, Property: p.Name, Fault: f.Name, Stage: "axioms", Backend: leanBazelBackend, Bounds: "none"}
	if !passed {
		row.Verdict = noResult(unpatched)
		return row
	}
	if len(verdicts) != 1 {
		row.Verdict = noResult(fmt.Sprintf("%s holds %d verdicts of Lean fault %s, want one", DeclaredKey, len(verdicts), f.Name))
		return row
	}
	v := verdicts[0]
	sum, err := verdict.FileSHA256(filepath.Join(s.Root, f.Patch))
	switch {
	case err != nil:
		row.Verdict = noResult(manifest.OneLine(err.Error()))
	case v.Model != m.ID:
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s is of model %q", f.Name, v.Model))
	case filepath.Clean(v.Patch) != filepath.Clean(f.Patch) || v.PatchSHA256 != sum:
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s applied %s (sha256 %s), not the manifest's %s (sha256 %s)", f.Name, v.Patch, v.PatchSHA256, f.Patch, sum))
	case v.Violates != f.Violates || v.Theorem != p.Theorem:
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s checks %s (%s), not %s (%s)", f.Name, v.Violates, v.Theorem, f.Violates, p.Theorem))
	case v.InputsSHA256 != l.InputsSHA256:
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s patched other sources than the Lean build's", f.Name))
	case v.Stage != "build" && v.Stage != "axioms":
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s has no stage", f.Name))
	case !verdict.Known(v.Verdict.Status):
		row.Verdict = noResult(fmt.Sprintf("the verdict of Lean fault %s holds the status %q, which is no verdict status", f.Name, v.Verdict.Status))
	default:
		row.Stage, row.Verdict = v.Stage, v.Verdict
		if !v.Caught() {
			row.Verdict.Detail = v.Uncaught()
		}
	}
	return row
}

func (s *session) declaredBinary(m manifest.Model, test manifest.GoTest) (*declaredGoTest, error) {
	b, ok := s.declared.GoTests[test.Name]
	if !ok {
		return nil, fmt.Errorf("%s names no binary for Go test %s", DeclaredKey, test.Name)
	}
	if b.ImportPath == "" || s.declared.Test2JSON == "" {
		return nil, fmt.Errorf("%s must name the import path of Go test %s and test2json", DeclaredKey, test.Name)
	}
	declared := &declaredGoTest{Model: m.ID, Module: test.Module, Package: test.Package, ImportPath: b.ImportPath, Binary: b.Binary, Test2JSON: s.declared.Test2JSON}
	selectors, ok := declaredSelectors(test.Run)
	if !ok {
		return nil, fmt.Errorf("%s runs Go test %s by the pattern %s, which names no list of literal tests; the declared route requires a completed result for each test its pattern selects, so it runs only an anchored name, an anchored group of names, and the subtests of either", DeclaredKey, test.Name, test.Run)
	}
	declared.expected = selectors
	return declared, nil
}

// declaredSelectors is the tests a declared run must complete for pattern: one for an anchored
// name (`^TestA$`), one for each name of an anchored group (`^(TestA|TestB)$`), and the whole
// path of a subtest of either (`^TestA/zero$`). A pattern of any other shape has no such list:
// Go's own listing answers with the top-level tests that exist, so a selector that selects
// nothing, a subtest the binary does not hold or a name that is not in it, leaves a run that
// reports a pass for what it did run. The second result is false for such a pattern.
func declaredSelectors(pattern string) ([]string, bool) {
	body, ok := strings.CutPrefix(pattern, "^")
	if !ok {
		return nil, false
	}
	if body, ok = strings.CutSuffix(body, "$"); !ok {
		return nil, false
	}
	if inner, wrapped := strings.CutPrefix(body, "("); wrapped {
		if body, ok = strings.CutSuffix(inner, ")"); !ok {
			return nil, false
		}
	}
	var names []string
	for _, name := range strings.Split(body, "|") {
		for _, part := range strings.Split(name, "/") {
			if !manifest.IsIdent(part) {
				return nil, false
			}
		}
		names = append(names, name)
	}
	return names, true
}

func (s *session) declaredFuzz(ctx context.Context, m manifest.Model, test manifest.GoTest, depth manifest.Depth, row report.Row) (report.Row, error) {
	declared, err := s.declaredBinary(m, test)
	if err != nil {
		row.Verdict = noResult(err.Error())
		return row, nil
	}
	work, err := os.MkdirTemp(s.work, "fuzz-")
	if err != nil {
		return row, err
	}
	defer os.RemoveAll(work)
	pkg := filepath.Join(test.Module, test.Package)
	corpus := filepath.Join("testdata", "fuzz", test.Fuzz)
	dir := filepath.Join(work, "package")
	if err := overlay(filepath.Join(s.Root, pkg), dir, map[string]string{}, corpus); err != nil {
		row.Verdict = noResult(manifest.OneLine(err.Error()))
		return row, nil
	}
	before, err := fuzzInputs(filepath.Join(dir, corpus))
	if err != nil {
		row.Verdict = noResult(manifest.OneLine(err.Error()))
		return row, nil
	}
	env := s.goEnv(m, s.Root, "", depth)
	delete(env, "LEGION_MODELS_GO_EXEC")
	env["GOMAXPROCS"] = strconv.Itoa(CPUs)
	argv := []string{declared.Test2JSON, "-t", "-p", declared.ImportPath, declared.Binary, "-test.v=test2json", "-test.paniconexit0",
		"-test.run=^" + test.Fuzz + "$", "-test.fuzz=^" + test.Fuzz + "$", "-test.fuzztime=" + depth.Fuzz,
		"-test.fuzzcachedir=" + filepath.Join(work, "cache"), "-test.timeout=0", "-test.parallel=" + strconv.Itoa(CPUs)}
	timeout := checker.Timeout
	if extra, err := time.ParseDuration(depth.Fuzz); err == nil {
		timeout += extra
	}
	out := s.declaredCapture(ctx, argv, dir, env, timeout)
	if out.Problem == checker.Interrupted {
		return report.Row{}, context.Canceled
	}
	row.Elapsed, row.Bounds = out.Elapsed, row.Bounds+" uninstrumented"
	keep := s.options.Report != ""
	v, events := verdict.Go(out, []string{test.Fuzz}, declared.ImportPath, true, keep)
	if keep {
		s.goEvents(events)
	}
	if v.Status != verdict.Pass {
		if err := saveFuzzInputs(&v, filepath.Join(dir, corpus), before, s.options.Report); err != nil {
			v.Detail += "; could not save failing fuzz inputs: " + manifest.OneLine(err.Error())
		}
	}
	row.Verdict = v
	return row, nil
}

func (s *session) declaredCapture(ctx context.Context, argv []string, dir string, env checker.Env, timeout time.Duration) checker.Output {
	env["GO_TEST_WRAP"] = "0"
	for _, key := range []string{"GO_TEST_RUN_FROM_BAZEL", "TESTBRIDGE_TEST_ONLY", "TESTBRIDGE_TEST_RUNNER_FAIL_FAST", "TEST_TOTAL_SHARDS"} {
		delete(env, key)
	}
	return s.capture(ctx, checker.Command{Args: argv, Dir: dir, Env: env, SplitStderr: true, Timeout: timeout})
}

func (s *session) declaredGoFault(ctx context.Context, m manifest.Model, f manifest.Fault, test manifest.GoTest, depth manifest.Depth, row report.Row) []report.Row {
	row.Fault, row.Elapsed, row.Go = f.Name, nil, nil
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Seed = ""
		return faultError(row, detail)
	}
	if row.Verdict.Status != verdict.Pass {
		return faultError(row, unpatched)
	}
	b, ok := s.declared.GoFaults[f.Name]
	switch {
	case !ok:
		return faultError(row, fmt.Sprintf("%s names no binary for Go fault %s", DeclaredKey, f.Name))
	case filepath.Clean(b.Patch) != filepath.Clean(f.Patch):
		return faultError(row, fmt.Sprintf("the declared output of Go fault %s was built from %s, not the manifest's %s", f.Name, cmp.Or(b.Patch, "no patch"), f.Patch))
	case b.Baseline != test.Name:
		return faultError(row, fmt.Sprintf("the declared output of Go fault %s was built from the Go test %s, not %s, which this check runs", f.Name, cmp.Or(b.Baseline, "no test"), test.Name))
	}
	declared, err := s.declaredBinary(m, test)
	if err != nil {
		return faultError(row, err.Error())
	}
	declared.Binary = b.Binary
	tree := ""
	if len(b.Files) != 0 {
		work, err := os.MkdirTemp(s.work, "fault-")
		if err != nil {
			return faultError(row, err.Error())
		}
		defer os.RemoveAll(work)
		files := map[string]string{}
		for path, copy := range b.Files {
			rel := filepath.Clean(path)
			if !filepath.IsLocal(rel) {
				return faultError(row, fmt.Sprintf("Go fault %s patches %s, outside the checkout its test reads", f.Name, path))
			}
			files[rel] = copy
		}
		tree = filepath.Join(work, "checkout")
		if err := overlay(s.Root, tree, files, ""); err != nil {
			return faultError(row, err.Error())
		}
	}
	row, err = s.runDeclaredGoTest(ctx, m, test, "", depth, row, declared, declared.Binary, tree)
	if err != nil {
		return faultError(row, err.Error())
	}
	row.Verdict = verdict.Fault(row.Verdict)
	return []report.Row{row}
}

func overlay(src, dest string, patched map[string]string, kept string) error {
	var copied []string
	for rel := range patched {
		copied = append(copied, rel)
	}
	onPath := func(rel string) bool {
		if kept != "" && (rel == kept || strings.HasPrefix(kept, rel+string(filepath.Separator))) {
			return true
		}
		return slices.ContainsFunc(copied, func(p string) bool { return p == rel || strings.HasPrefix(p, rel+string(filepath.Separator)) })
	}
	var walk func(rel string) error
	walk = func(rel string) error {
		if err := os.MkdirAll(filepath.Join(dest, rel), 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(filepath.Join(src, rel))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			child := filepath.Join(rel, entry.Name())
			from, to := filepath.Join(src, child), filepath.Join(dest, child)
			switch {
			case kept != "" && child == kept:
				if err := copyDir(from, to); err != nil {
					return err
				}
			case patched[child] != "":
			case entry.IsDir() && onPath(child):
				if err := walk(child); err != nil {
					return err
				}
			default:
				if err := os.Symlink(from, to); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return err
	}
	for rel, copy := range patched {
		data, err := os.ReadFile(copy)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dest, rel)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dest, rel), data, 0o644); err != nil {
			return err
		}
	}
	if kept != "" {
		return os.MkdirAll(filepath.Join(dest, kept), 0o755)
	}
	return nil
}

func copyDir(src, dest string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(dest, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dest, rel), data, 0o644)
	})
}
