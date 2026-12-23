package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

var tscTriggers = []string{"package.json", "bun.lock", "tsconfig*.json"}

var tscExcluded = map[string]string{
	"docs/site/tsconfig.json":                                                   "it includes .astro/types.d.ts, which `astro sync` writes and git does not track, so the program does not compile from the tree alone",
	"packages/dispatch/tsconfig.base.json":                                      "it holds the options the package's programs extend and no file list, so read alone its default include opens the whole package as one program",
	"tools/moves/internal/transform/testdata/specifiers/tsconfig.json":          "it is a fixture of legion-carry's specifier pass, whose imports name missing and ambiguous files on purpose, so it is no program",
	"tools/moves/internal/transform/testdata/specifiers/suffixes/tsconfig.json": "it is a fixture of legion-carry's specifier pass, whose imports name missing and ambiguous files on purpose, so it is no program",
}

var tscFlags = []string{
	"--noEmit", "--pretty", "false", "--incremental", "false", "--noErrorTruncation",
	"--strict", "--noUncheckedIndexedAccess", "--exactOptionalPropertyTypes", "--noImplicitOverride",
}

var tscCompositeFlags = func() []string {
	i := slices.Index(tscFlags, "--incremental")
	return slices.Delete(slices.Clone(tscFlags), i, i+2)
}()

const tscParallel = 4

const tscCleanTimeout = run.CleanupAfterContext

var (
	tscLockEntry  = regexp.MustCompile(`(?m)^\s*"typescript":\s*\["typescript@([^"]+)"`)
	tscFileLine   = regexp.MustCompile(`^(.+)\((\d+),(\d+)\): (?:error|warning|message) (TS\d+): (.*)$`)
	tscGlobalLine = regexp.MustCompile(`^(?:error|warning|message) (TS\d+): (.*)$`)
)

type tsc struct {
	discovery [2]tscDiscovery
}

type tscDiscovery struct {
	root, compiler string
	configs        map[string]tscConfig
}

// NewTsc returns the adapter of tsc.
func NewTsc() run.Tool { return &tsc{} }

func (*tsc) Name() string       { return census.Tsc }
func (*tsc) Triggers() []string { return tscTriggers }
func (*tsc) Configs() []string  { return nil }

// Plan reads the pin, the version the head's root bun.lock resolves for typescript, then picks
// the programs: with whole, every program of either side (Run reads which are solutions, and
// checks none of those); else, on each side, the programs whose file list (tsc --listFilesOnly)
// holds a changed file of that side, and each program that references one of them, directly or
// not (tscReferrers). Each program's configuration (tsc --showConfig) is read before any list, so
// that a solution, which holds no file, is not listed, and is kept for Run (tscDiscovery). The
// plan is the union. A changed file that no program's list holds is one tsc never reads: the plan
// names it in Unread, for a PARTIAL row.
func (t *tsc) Plan(ctx context.Context, env run.Env, base, head []string, whole bool) (run.Plan, error) {
	t.discovery = [2]tscDiscovery{}
	var discovery [2]tscDiscovery
	lock, err := os.ReadFile(filepath.Join(env.HeadRoot, "bun.lock"))
	if err != nil {
		return run.Plan{}, &run.Unreadable{Reason: fmt.Sprintf("the head's root bun.lock, which pins tsc: %v", err)}
	}
	pin, err := tscLockVersion(lock)
	if err != nil {
		return run.Plan{}, err
	}
	var units, unread []string
	for i, side := range []struct {
		name  string
		root  string
		files []string
	}{{"base", env.BaseRoot, base}, {"head", env.HeadRoot, head}} {
		if !whole && len(side.files) == 0 {
			continue
		}
		if side.root == "" {
			if !whole {
				return run.Plan{}, &run.Unreadable{Reason: "no base worktree: tsc lists the base side's programs in it"}
			}
			continue
		}
		programs, err := tscPrograms(ctx, side.root)
		if err != nil {
			return run.Plan{}, err
		}
		if whole {
			units = tscUnion(units, programs)
		}
		if len(side.files) == 0 {
			continue
		}
		if err := PrepareJS(ctx, env.HeadRoot); err != nil {
			return run.Plan{}, err
		}
		if err := PrepareJS(ctx, side.root); err != nil {
			return run.Plan{}, err
		}
		compiler := tscCompiler(env)
		configs, err := tscConfigs(ctx, compiler, side.root, programs)
		if err != nil {
			return run.Plan{}, err
		}
		discovery[i] = tscDiscovery{root: side.root, compiler: compiler, configs: configs}
		lists, err := tscListFiles(ctx, compiler, side.root, tscChecked(programs, configs))
		if err != nil {
			return run.Plan{}, err
		}
		real, err := filepath.EvalSymlinks(side.root)
		if err != nil {
			return run.Plan{}, err
		}
		unread = append(unread, tscUnlisted(lists, real, side.files)...)
		units = tscUnion(units, tscReferrers(configs, tscSelect(lists, real, side.files)))
	}
	slices.Sort(unread)
	t.discovery = discovery
	return run.Plan{Pin: pin, Units: units, Whole: whole, Unread: slices.Compact(unread)}, nil
}

// Run type-checks each program of the plan that exists on this side, in the side's root, with the
// head's tsc, as tscSteps orders it from the programs' configurations (tsc.configs): a clean of
// the programs' outputs, one build of what the composite programs reference, each program's
// check, then the clean of what the build and the checks wrote. The first clean deletes the
// outputs an earlier build left in the root, as a developer's own checkout may hold them, so the
// build reads no output an earlier run left: `tsc -b` reads a program as up to date from its root
// files, its configuration and its references alone, so after a change to a file the program
// reads through a linked package it would keep the program's stale declarations, and the checks
// would read those. The build runs only where the first clean returned no error, and the checks
// only where both returned none. The last clean runs whatever the steps before it returned, under
// a context the side's deadline does not end (tscCleanTimeout), so a side tsc could not read, or
// one its deadline ended, leaves none of their output behind either. The first error of the first
// clean, the build and the checks is Run's; the last clean's is Run's only where they returned
// none. The same steps run sequentially in a filesystem twin, under the same side deadline and
// process limit, before same-input diagnostics are paired (tscRelocation.pair). Both final cleans
// share tscCleanTimeout. A side that holds none of the plan's programs, such as an empty base,
// reads nothing and installs nothing.
func (t *tsc) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (result run.Result, err error) {
	var programs []string
	for _, p := range plan.Units {
		if _, err := os.Stat(filepath.Join(side.Root, filepath.FromSlash(p))); err == nil {
			programs = append(programs, p)
		}
	}
	if len(programs) == 0 {
		return run.Result{Version: plan.Pin}, nil
	}
	if err := PrepareJS(ctx, env.HeadRoot); err != nil {
		return run.Result{}, err
	}
	if err := PrepareJS(ctx, side.Root); err != nil {
		return run.Result{}, err
	}
	compiler := tscCompiler(env)
	version, err := prepareJSToolVersion(ctx, side.Root, compiler)
	if err != nil {
		return run.Result{}, err
	}
	version = strings.TrimPrefix(version, "Version ")
	configs, err := t.configs(ctx, compiler, side.Root, programs)
	if err != nil {
		return run.Result{}, err
	}
	steps := tscStepsFor(programs, configs)
	if len(steps.Check) == 0 {
		return run.Result{Version: version}, nil
	}
	twin, snapshotErr := tscSnapshot(ctx, side.Root)
	roots := []string{side.Root}
	if twin != "" {
		roots = append(roots, twin)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tscCleanTimeout)
		defer cancel()
		cleanErr := tscEach(roots, func(_ int, root string) error {
			return tscBuild(cleanCtx, compiler, root, true, steps.Clean)
		})
		if twin != "" {
			out, removeErr := command(cleanCtx, filepath.Dir(twin), nil, "rm", "-rf", "--", twin)
			if removeErr == nil && out.Exit != 0 {
				removeErr = fmt.Errorf("remove tsc twin %s exited %d: %s", twin, out.Exit, lastLines(out.Stderr, 20))
			}
			if cleanErr == nil {
				cleanErr = removeErr
			}
		}
		if err == nil && cleanErr != nil {
			result, err = run.Result{}, cleanErr
		}
	}()
	if snapshotErr != nil && ctx.Err() != nil {
		return run.Result{}, snapshotErr
	}
	original, err := tscRunAt(ctx, compiler, side.Root, steps)
	if err != nil {
		return run.Result{}, err
	}
	if snapshotErr != nil {
		return run.Result{}, snapshotErr
	}
	counterfactual, err := tscRunAt(ctx, compiler, twin, steps)
	if err != nil {
		return run.Result{}, &run.Unreadable{Reason: fmt.Sprintf("tsc twin of %s: %v", side.Root, err)}
	}
	identity, err := tscIdentity(ctx, compiler, side.Root, twin)
	if err != nil {
		return run.Result{}, err
	}
	paired, err := identity.pair(steps.Check, original, counterfactual)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(steps.Check), Findings: tscUnique(paired)}, nil
}

func (t *tsc) configs(ctx context.Context, compiler, root string, programs []string) (map[string]tscConfig, error) {
	var planned map[string]tscConfig
	for _, d := range t.discovery {
		if d.root == root && d.compiler == compiler {
			planned = d.configs
			break
		}
	}
	configs := make(map[string]tscConfig, len(programs))
	var missing []string
	for _, p := range programs {
		if c, ok := planned[p]; ok {
			configs[p] = c
		} else {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return configs, nil
	}
	read, err := tscConfigs(ctx, compiler, root, missing)
	if err != nil {
		return nil, err
	}
	maps.Copy(configs, read)
	return configs, nil
}

type tscDiagnostic struct {
	diag.Finding
	Column int
}

func tscUnique(perProgram [][]tscDiagnostic) []diag.Finding {
	seen := map[string]bool{}
	var findings []diag.Finding
	for _, diagnostics := range perProgram {
		for _, d := range diagnostics {
			key := fmt.Sprintf("%s\x00%d\x00%d\x00%s\x00%s", d.Path, d.Line, d.Column, d.Rule, d.Message)
			if seen[key] {
				continue
			}
			seen[key] = true
			findings = append(findings, d.Finding)
		}
	}
	return findings
}

func tscCompiler(env run.Env) string {
	return filepath.Join(env.HeadRoot, "node_modules", "typescript", "lib", "tsc.js")
}

func tscLockVersion(lock []byte) (string, error) {
	m := tscLockEntry.FindSubmatch(lock)
	if m == nil {
		return "", &run.Unreadable{Reason: `the root bun.lock resolves no typescript: it holds no top-level "typescript": ["typescript@<version>", ...] entry`}
	}
	return string(m[1]), nil
}

func tscPrograms(ctx context.Context, root string) ([]string, error) {
	out, err := gitx.Run(ctx, root, nil, "ls-files", "-z", "--", ":(glob)**/tsconfig*.json")
	if err != nil {
		return nil, err
	}
	var programs []string
	for _, p := range strings.Split(string(out), "\x00") {
		if _, excluded := tscExcluded[p]; p != "" && !excluded {
			programs = append(programs, p)
		}
	}
	sort.Strings(programs)
	return programs, nil
}

type tscConfig struct {
	Composite  bool
	References []string
	Solution   bool
}

func tscConfigs(ctx context.Context, compiler, root string, programs []string) (map[string]tscConfig, error) {
	return tscReadEach(ctx, compiler, root, programs, func(program string) []string {
		return []string{"--showConfig", "-p", program}
	}, tscConfigParse)
}

func tscConfigParse(program string, stdout []byte) (tscConfig, error) {
	var shown struct {
		CompilerOptions *struct {
			Composite bool `json:"composite"`
		} `json:"compilerOptions"`
		References []struct {
			Path string `json:"path"`
		} `json:"references"`
		Files   []string `json:"files"`
		Include []string `json:"include"`
	}
	if err := json.Unmarshal(stdout, &shown); err != nil {
		return tscConfig{}, fmt.Errorf("it printed no JSON object (%d bytes): %v", len(stdout), err)
	}
	if shown.CompilerOptions == nil {
		return tscConfig{}, fmt.Errorf("it printed no compilerOptions (%d bytes)", len(stdout))
	}
	config := tscConfig{Composite: shown.CompilerOptions.Composite, Solution: len(shown.Files) == 0 && len(shown.Include) == 0}
	for _, r := range shown.References {
		ref := path.Join(path.Dir(program), r.Path)
		if !strings.HasSuffix(ref, ".json") {
			ref = path.Join(ref, "tsconfig.json")
		}
		config.References = append(config.References, ref)
	}
	return config, nil
}

func tscChecked(programs []string, configs map[string]tscConfig) []string {
	var checked []string
	for _, p := range programs {
		if !configs[p].Solution {
			checked = append(checked, p)
		}
	}
	return checked
}

func tscListFiles(ctx context.Context, compiler, root string, programs []string) (map[string][]string, error) {
	return tscReadEach(ctx, compiler, root, programs, func(program string) []string {
		return []string{"-p", program, "--listFilesOnly"}
	}, func(_ string, stdout []byte) ([]string, error) { return tscListParse(stdout) })
}

func tscListParse(stdout []byte) ([]string, error) {
	text := string(stdout)
	if text == "" || !strings.HasSuffix(text, "\n") {
		return nil, fmt.Errorf("the list does not end in a newline after a file (%d bytes): a cut capture", len(stdout))
	}
	files := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for _, f := range files {
		if !filepath.IsAbs(f) {
			return nil, fmt.Errorf("the list holds %q, not an absolute path", f)
		}
	}
	return files, nil
}

func tscSelect(lists map[string][]string, root string, changed []string) []string {
	want := make(map[string]bool, len(changed))
	for _, f := range changed {
		want[f] = true
	}
	var programs []string
	for program, files := range lists {
		for _, abs := range files {
			if rel, err := filepath.Rel(root, abs); err == nil && want[filepath.ToSlash(rel)] {
				programs = append(programs, program)
				break
			}
		}
	}
	sort.Strings(programs)
	return programs
}

func tscReferrers(configs map[string]tscConfig, selected []string) []string {
	reaches := make(map[string]bool, len(configs))
	for _, p := range selected {
		reaches[p] = true
	}
	for grew := true; grew; {
		grew = false
		for p, c := range configs {
			if !reaches[p] && slices.ContainsFunc(c.References, func(r string) bool { return reaches[r] }) {
				reaches[p], grew = true, true
			}
		}
	}
	var programs []string
	for p := range reaches {
		if !configs[p].Solution {
			programs = append(programs, p)
		}
	}
	sort.Strings(programs)
	return programs
}

func tscUnlisted(lists map[string][]string, root string, changed []string) []string {
	listed := map[string]bool{}
	for _, files := range lists {
		for _, abs := range files {
			if rel, err := filepath.Rel(root, abs); err == nil {
				listed[filepath.ToSlash(rel)] = true
			}
		}
	}
	var unlisted []string
	for _, f := range changed {
		if !listed[f] {
			unlisted = append(unlisted, f)
		}
	}
	sort.Strings(unlisted)
	return unlisted
}

func tscUnion(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var all []string
	for _, p := range append(append([]string(nil), a...), b...) {
		if !seen[p] {
			seen[p] = true
			all = append(all, p)
		}
	}
	sort.Strings(all)
	return all
}

func tscEach[T any](items []T, fn func(i int, item T) error) error {
	errs := make([]error, len(items))
	slots := make(chan struct{}, tscParallel)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = fn(i, item)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func tscReadEach[T any](ctx context.Context, compiler, root string, programs []string, args func(program string) []string, parse func(program string, stdout []byte) (T, error)) (map[string]T, error) {
	read := make([]T, len(programs))
	err := tscEach(programs, func(i int, program string) error {
		argv := args(program)
		out, err := command(ctx, root, nil, "bun", append([]string{compiler}, argv...)...)
		if err != nil {
			return err
		}
		shown := strings.Join(argv, " ")
		if out.Exit != 0 {
			return &run.Unreadable{Reason: fmt.Sprintf("tsc %s exited %d: %s", shown, out.Exit, lastLines(append(out.Stdout, out.Stderr...), 20))}
		}
		value, err := parse(program, out.Stdout)
		if err != nil {
			return &run.Unreadable{Reason: fmt.Sprintf("tsc %s: %v", shown, err)}
		}
		read[i] = value
		return nil
	})
	if err != nil {
		return nil, err
	}
	byProgram := make(map[string]T, len(programs))
	for i, p := range programs {
		byProgram[p] = read[i]
	}
	return byProgram, nil
}

type tscSteps struct {
	Build []string
	Check []tscCheck
	Clean []string
}

type tscCheck struct {
	Program string
	Flags   []string
}

func tscStepsFor(programs []string, configs map[string]tscConfig) tscSteps {
	var steps tscSteps
	var references, composite []string
	for _, p := range tscChecked(programs, configs) {
		c := configs[p]
		if !c.Composite {
			steps.Check = append(steps.Check, tscCheck{Program: p, Flags: tscFlags})
			continue
		}
		steps.Check = append(steps.Check, tscCheck{Program: p, Flags: tscCompositeFlags})
		references = append(references, c.References...)
		composite = append(composite, p)
	}
	steps.Build = tscUnion(nil, references)
	steps.Clean = tscUnion(steps.Build, composite)
	return steps
}

func tscBuild(ctx context.Context, compiler, root string, clean bool, programs []string) error {
	if len(programs) == 0 {
		return nil
	}
	args := []string{compiler, "-b"}
	if clean {
		args = append(args, "--clean")
	} else {
		args = append(args, "--noCheck")
	}
	args = append(args, programs...)
	out, err := command(ctx, root, nil, "bun", args...)
	if err != nil {
		return err
	}
	if out.Exit < 0 || out.Exit > 2 {
		return &run.Unreadable{Reason: fmt.Sprintf("tsc %s exited %d: %s", strings.Join(args[1:], " "), out.Exit, lastLines(append(out.Stdout, out.Stderr...), 20))}
	}
	return nil
}

func tscParse(out output) ([]tscDiagnostic, error) {
	if out.Exit < 0 || out.Exit > 2 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("tsc exited %d: %s", out.Exit, lastLines(append(out.Stdout, out.Stderr...), 20))}
	}
	var findings []tscDiagnostic
	for _, line := range strings.Split(string(out.Stdout), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.TrimSpace(line) == "":
			continue
		case line[0] == ' ' || line[0] == '\t':
			if len(findings) == 0 {
				return nil, &run.Unreadable{Reason: fmt.Sprintf("tsc printed a continuation line before any diagnostic: %q", line)}
			}
			findings[len(findings)-1].Message += " " + strings.TrimSpace(line)
			continue
		}
		if m := tscFileLine.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[2])
			col, _ := strconv.Atoi(m[3])
			findings = append(findings, tscDiagnostic{Finding: diag.Finding{Tool: census.Tsc, Rule: m[4], Path: filepath.ToSlash(m[1]), Line: n, Message: m[5]}, Column: col})
		} else if m := tscGlobalLine.FindStringSubmatch(line); m != nil {
			findings = append(findings, tscDiagnostic{Finding: diag.Finding{Tool: census.Tsc, Rule: m[1], Message: m[2]}})
		} else {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("tsc printed a line of no known form: %q", line)}
		}
	}
	for _, f := range findings {
		if tscCannotRead(f.Rule) {
			where := ""
			if f.Path != "" {
				where = fmt.Sprintf("%s(%d): ", f.Path, f.Line)
			}
			return nil, &run.Unreadable{Reason: fmt.Sprintf("%s%s %s", where, f.Rule, f.Message)}
		}
	}
	if out.Exit != 0 && len(findings) == 0 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("tsc exited %d and printed no diagnostic: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return findings, nil
}

func tscCannotRead(code string) bool {
	n, err := strconv.Atoi(strings.TrimPrefix(code, "TS"))
	return err == nil && (n == 2307 || (n >= 5000 && n <= 6999))
}
