package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// tscTriggers select tsc, dependency-cruiser and Knip beside their classes: a change to what
// decides how the tree resolves and compiles.
var tscTriggers = []string{"package.json", "bun.lock", "tsconfig*.json"}

// tscExcluded holds each tracked tsconfig*.json that is not a program of the report, with the
// reason. packages/dispatch/tsconfig.json is no entry: it is a solution, which the report reads as
// one and checks nothing of (tscConfig).
var tscExcluded = map[string]string{
	"docs/site/tsconfig.json":                                                   "it includes .astro/types.d.ts, which `astro sync` writes in the docs job, so the program does not compile from the tree alone",
	"packages/dispatch/tsconfig.base.json":                                      "it holds the options the package's programs extend and no file list, so read alone its default include opens the whole package as one program",
	"tools/moves/internal/transform/testdata/specifiers/tsconfig.json":          "it is a fixture of legion-carry's specifier pass, whose imports name missing and ambiguous files on purpose, so it is no program",
	"tools/moves/internal/transform/testdata/specifiers/suffixes/tsconfig.json": "it is a fixture of legion-carry's specifier pass, whose imports name missing and ambiguous files on purpose, so it is no program",
}

// tscFlags are on the command line, so a tsconfig cannot turn them off. --strict changes no count
// while every program is strict, and keeps a head tsconfig that sets "strict": false from turning
// the other three flags' findings into fixed ones.
var tscFlags = []string{
	"--noEmit", "--pretty", "false", "--incremental", "false",
	"--strict", "--noUncheckedIndexedAccess", "--exactOptionalPropertyTypes", "--noImplicitOverride",
}

// tscCompositeFlags are tscFlags without `--incremental false`, which tsc refuses for a composite
// program (TS6379): a composite program is incremental, so its check writes its .tsbuildinfo,
// which Run's clean deletes (tscSteps).
var tscCompositeFlags = func() []string {
	i := slices.Index(tscFlags, "--incremental")
	return slices.Delete(slices.Clone(tscFlags), i, i+2)
}()

// tscParallel is how many tsc processes run at once.
const tscParallel = 4

// tscCleanTimeout bounds Run's last clean, which runs under a context the side's deadline does not
// end, so that a side the deadline cut short still deletes what its build and checks wrote, and
// which therefore needs a bound of its own. `tsc -b --clean` deletes files and compiles nothing,
// which takes seconds, so one minute is ample.
const tscCleanTimeout = time.Minute

var (
	// tscLockEntry is the root bun.lock's top-level typescript package: `"typescript":
	// ["typescript@5.9.3", ...]`. A nested copy is keyed `"<dependent>/typescript"`.
	tscLockEntry = regexp.MustCompile(`(?m)^\s*"typescript":\s*\["typescript@([^"]+)"`)
	// tscFileLine is a diagnostic of one file: `PATH(LINE,COL): error TSNNNN: MESSAGE`.
	tscFileLine = regexp.MustCompile(`^(.+)\((\d+),(\d+)\): (?:error|warning|message) (TS\d+): (.*)$`)
	// tscGlobalLine is a diagnostic of no file: `error TSNNNN: MESSAGE`.
	tscGlobalLine = regexp.MustCompile(`^(?:error|warning|message) (TS\d+): (.*)$`)
)

// tsc is the TypeScript compiler of the head's node_modules, run over each program the change
// reaches with the flags of tscFlags, or tscCompositeFlags for a composite program, after one
// build of the programs the composite ones reference (tscSteps).
type tsc struct {
	mu        sync.Mutex
	planned   map[tscConfigRoot]map[string]tscConfig
	expected  map[tscConfigRoot][]string
	selection run.Plan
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
// that a solution, which holds no file, is not listed. Run reuses these configurations for the
// same compiler and root before its first clean or build changes that root. The plan is the
// union. A changed file that no program's list holds is one tsc never reads: the plan names it in
// Unread, for a PARTIAL row.
func (t *tsc) Plan(ctx context.Context, env run.Env, base, head []string, whole bool) (run.Plan, error) {
	t.mu.Lock()
	t.planned = nil
	t.expected = nil
	t.selection = run.Plan{}
	t.mu.Unlock()
	planned := make(map[tscConfigRoot]map[string]tscConfig)
	expected := make(map[tscConfigRoot][]string)
	compiler := tscCompiler(env)
	lock, err := os.ReadFile(filepath.Join(env.HeadRoot, "bun.lock"))
	if err != nil {
		return run.Plan{}, &run.Unreadable{Reason: fmt.Sprintf("the head's root bun.lock, which pins tsc: %v", err)}
	}
	pin, err := tscLockVersion(lock)
	if err != nil {
		return run.Plan{}, err
	}
	var units, unread []string
	for _, side := range []struct {
		name  string
		root  string
		files []string
	}{{"base", env.BaseRoot, base}, {"head", env.HeadRoot, head}} {
		if side.root == "" {
			if !whole && len(side.files) > 0 {
				return run.Plan{}, &run.Unreadable{Reason: "no base worktree: tsc lists the base side's programs in it"}
			}
			continue
		}
		programs, err := tscPrograms(ctx, side.root)
		if err != nil {
			return run.Plan{}, err
		}
		expected[tscConfigRoot{compiler, side.root}] = programs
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
		configs, err := tscConfigs(ctx, compiler, side.root, programs)
		if err != nil {
			return run.Plan{}, err
		}
		planned[tscConfigRoot{compiler, side.root}] = configs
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
	plan := run.Plan{Pin: pin, Units: units, Whole: whole, Unread: slices.Compact(unread)}
	t.mu.Lock()
	t.planned = planned
	t.expected = expected
	t.selection = plan
	t.selection.Units = slices.Clone(plan.Units)
	t.selection.Unread = slices.Clone(plan.Unread)
	t.mu.Unlock()
	return plan, nil
}

// Run type-checks each program of the plan tracked on this side, in the side's root, with the
// head's tsc, as tscSteps orders it: a clean of the programs' outputs, one build of what the
// composite programs reference, each program's check, then the clean of what the build and the
// checks wrote. The first clean deletes the outputs an earlier build left in the root, as a
// developer's own checkout may hold them, so the build reads no output an earlier run left:
// `tsc -b` reads a program as up to date from its root files, its configuration and its
// references alone, so after a change to a file the program reads through a linked package it
// would keep the program's stale declarations, and the checks would read those. The build runs
// only where the first clean returned no error, and the checks only where both returned none. The
// last clean runs whatever the steps before it returned, under a context the side's deadline does
// not end (tscCleanTimeout), so a side tsc could not read, or one its deadline ended, leaves none
// of their output behind either. The first error of the first clean, the build and the checks is
// Run's; the last clean's is Run's only where they returned none. A side that holds none of the
// plan's programs, such as an empty base, reads nothing and installs nothing.
func (t *tsc) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	compiler := tscCompiler(env)
	programs, err := t.programs(compiler, side.Root, plan)
	if err != nil {
		return run.Result{}, err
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
	version, err := prepareJSToolVersion(ctx, side.Root, compiler)
	if err != nil {
		return run.Result{}, err
	}
	configs, err := t.configs(ctx, compiler, side.Root, programs)
	if err != nil {
		return run.Result{}, err
	}
	steps := tscStepsFor(programs, configs)
	found := make([][]tscDiagnostic, len(steps.Check))
	err = tscBuild(ctx, compiler, side.Root, true, steps.Clean)
	if err == nil {
		err = tscBuild(ctx, compiler, side.Root, false, steps.Build)
	}
	if err == nil {
		err = tscEach(steps.Check, func(i int, check tscCheck) error {
			out, err := command(ctx, side.Root, nil, "bun", append([]string{compiler, "-p", check.Program}, check.Flags...)...)
			if err != nil {
				return err
			}
			diagnostics, err := tscParse(out)
			if err != nil {
				// tscParse fails only with *run.Unreadable; the reason names the program.
				return &run.Unreadable{Reason: check.Program + ": " + err.Error()}
			}
			found[i] = diagnostics
			return nil
		})
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tscCleanTimeout)
	cleanErr := tscBuild(cleanCtx, compiler, side.Root, true, steps.Clean)
	cancel()
	if err == nil {
		err = cleanErr
	}
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: strings.TrimPrefix(version, "Version "), Inputs: len(steps.Check), Findings: tscUnique(found)}, nil
}

// programs intersects the plan's units with the side's tracked programs from the same successful
// Plan. A program absent in that commit is not input; one expected there must still be readable.
// Membership survives a Run, while configurations are consumed before the first tree mutation.
func (t *tsc) programs(compiler, root string, plan run.Plan) ([]string, error) {
	key := tscConfigRoot{compiler, root}
	t.mu.Lock()
	tracked, ok := t.expected[key]
	matches := ok && t.selection.Pin == plan.Pin && t.selection.Whole == plan.Whole &&
		slices.Equal(t.selection.Units, plan.Units) && slices.Equal(t.selection.Unread, plan.Unread)
	t.mu.Unlock()
	if !matches {
		return nil, &run.Unreadable{Reason: "tsc has no matching successful plan for " + root}
	}
	var programs []string
	for _, program := range plan.Units {
		if _, present := slices.BinarySearch(tracked, program); !present {
			continue
		}
		filePath := filepath.Join(root, filepath.FromSlash(program))
		info, err := os.Stat(filePath)
		if err != nil {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("expected tsc program %s: %v", program, err)}
		}
		if !info.Mode().IsRegular() {
			return nil, &run.Unreadable{Reason: "expected tsc program " + program + " is not a regular file"}
		}
		file, err := os.Open(filePath)
		if err != nil {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("expected tsc program %s: %v", program, err)}
		}
		if err := file.Close(); err != nil {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("expected tsc program %s: %v", program, err)}
		}
		programs = append(programs, program)
	}
	return programs, nil
}

// tscDiagnostic is one diagnostic tsc printed, with the column its finding does not keep.
type tscDiagnostic struct {
	diag.Finding
	Column int
}

// tscUnique is the findings of every program, each diagnostic once: two programs whose file lists
// hold one file both print its errors, and the same file, line, column, code and message is one
// error, not two.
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

// tscCompiler is the head's TypeScript compiler, which both sides run.
func tscCompiler(env run.Env) string {
	return filepath.Join(env.HeadRoot, "node_modules", "typescript", "lib", "tsc.js")
}

// tscLockVersion is the version a root bun.lock resolves for its top-level typescript package.
func tscLockVersion(lock []byte) (string, error) {
	m := tscLockEntry.FindSubmatch(lock)
	if m == nil {
		return "", &run.Unreadable{Reason: `the root bun.lock resolves no typescript: it holds no top-level "typescript": ["typescript@<version>", ...] entry`}
	}
	return string(m[1]), nil
}

// tscPrograms lists the programs of the tree at root: every tracked tsconfig*.json but those of
// tscExcluded, sorted.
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

// tscConfig is what the report reads of one program's configuration, from what
// `tsc --showConfig -p <program>` prints (tscConfigParse).
type tscConfig struct {
	// Composite is compilerOptions.composite, through every extends.
	Composite bool
	// References is each program it references, as a repository-relative config path.
	References []string
	// Solution is a config that names neither a file nor an include pattern, such as one of
	// `"files": []` that only references other programs. It holds no root file: its
	// --listFilesOnly prints nothing, which tscListParse refuses as a cut capture, and its check
	// reads nothing. tsc prints a program of its default include with the files that include
	// matches, so such a program is no solution.
	Solution bool
}

// tscConfigRoot identifies one root's configuration snapshot under the head's compiler.
// Plan replaces the snapshots on every call, and a root's Run consumes its snapshot before
// changing the tree, so neither another plan nor another run can reuse stale configurations.
type tscConfigRoot struct {
	compiler string
	root     string
}

// configs takes the successful configurations Plan read for this compiler and root, and reads
// any programs the plan did not discover on this side. Errors and Run's own reads are not kept.
func (t *tsc) configs(ctx context.Context, compiler, root string, programs []string) (map[string]tscConfig, error) {
	key := tscConfigRoot{compiler, root}
	t.mu.Lock()
	configs := t.planned[key]
	delete(t.planned, key)
	t.mu.Unlock()

	var missing []string
	for _, p := range programs {
		if _, ok := configs[p]; !ok {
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
	if configs == nil {
		return read, nil
	}
	for p, config := range read {
		configs[p] = config
	}
	return configs, nil
}

// tscConfigs runs `tsc --showConfig -p <program>` in root for each program and reads each
// configuration. The capture is a file (command): --showConfig prints a program's files, and a
// pipe would cut a long list.
func tscConfigs(ctx context.Context, compiler, root string, programs []string) (map[string]tscConfig, error) {
	return tscReadEach(ctx, compiler, root, programs, func(program string) []string {
		return []string{"--showConfig", "-p", program}
	}, tscConfigParse)
}

// tscConfigParse reads what `tsc --showConfig -p <program>` printed for the repository-relative
// program: one JSON object, whose compilerOptions hold the options of every extends, whose
// references each hold a path as the config writes it, relative to the config's directory, and
// whose files and include are left out when they hold nothing. A reference to a directory names
// the tsconfig.json in it, as tsc reads it. Output that is no such object, as a capture cut short
// is not, is refused.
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

// tscChecked returns, in their order, the programs tsc lists and checks: each but the solutions.
func tscChecked(programs []string, configs map[string]tscConfig) []string {
	var checked []string
	for _, p := range programs {
		if !configs[p].Solution {
			checked = append(checked, p)
		}
	}
	return checked
}

// tscListFiles runs `tsc -p <program> --listFilesOnly` in root for each program and returns each
// program's files as tsc prints them: absolute paths.
func tscListFiles(ctx context.Context, compiler, root string, programs []string) (map[string][]string, error) {
	return tscReadEach(ctx, compiler, root, programs, func(program string) []string {
		return []string{"-p", program, "--listFilesOnly"}
	}, func(_ string, stdout []byte) ([]string, error) { return tscListParse(stdout) })
}

// tscListParse reads a --listFilesOnly list. tsc prints each file as an absolute path on a line
// of its own, ending in a newline, and the list holds at least the program's default library; a
// capture cut short (as a pipe was, when Bun exited before it drained) ends inside a line, or
// holds no file, and is refused rather than read as a shorter list.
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

// tscSelect returns, sorted, each program whose list (absolute paths under root) holds one of the
// changed repository-relative files.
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

// tscReferrers returns, sorted, the selected programs and each program of configs that references
// one of them, directly or through other programs, but no solution. A composite program lists
// only its own root files, never the sources of a program it references, so a changed file selects
// its own program alone, and the change can still break the types of each program that reads it
// through a reference.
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

// tscUnlisted returns, sorted, each changed repository-relative file that no program's list
// (absolute paths under root) holds: a file tsc never reads.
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

// tscUnion is the sorted union of two program lists.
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

// tscEach calls fn for each item, tscParallel at a time, and returns the first error in the order
// of items.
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

// tscReadEach runs `tsc <args(program)>` in root for each program, through tscEach, and reads
// each capture with parse. An exit other than 0, or a capture parse refuses, makes the program
// unreadable, named with the command and, for an exit, with its last lines.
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

// tscSteps is what Run does on one side, read from each program's configuration: Build, then
// Check, between two cleans of Clean.
type tscSteps struct {
	// Build is each program that a composite program of Check references, which one `tsc -b
	// --noCheck` builds before any check: a check reads a referenced program through the
	// declarations its build writes, and reports TS6305 for each import of one that is not built.
	// Run reads no diagnostic of the build, only its exit, and every finding comes from a check,
	// so the build writes those declarations and checks no type. One process builds them all, so
	// no two compilers write one output.
	//
	// tsc prints a literal union in the order it created the union's types. A check creates them
	// in the order it checks the source, and `--noCheck` in the order the declaration emit asks
	// for them, so a program that reads an inferred export through these declarations can print
	// the union in another order than a check of the export's source. A finding is keyed by its
	// message, so a report whose base reads a program from source and whose head reads it through
	// these declarations, or the reverse, can count an untouched error that prints such a union as
	// one new and one fixed finding. Where both sides read it through these declarations, a change
	// that leaves the order of that program's declaration emit as it was leaves the error
	// unchanged (TestIntegrationTscUntouchedErrorThroughNoCheckDeclarationsIsUnchanged), as a
	// change that leaves the order of a check leaves a checked program's message.
	Build []string
	// Check is each program but the solutions, with the flags of its `tsc -p`.
	Check []tscCheck
	// Clean is each composite program built or checked, whose declarations and .tsbuildinfo files
	// `tsc -b --clean` deletes before the build, so that it reads none an earlier run left, and
	// after the checks: dependency-cruiser and Knip read the same worktree after tsc.
	Clean []string
}

// tscCheck is one program's check: `tsc -p <Program> <Flags>`.
type tscCheck struct {
	Program string
	Flags   []string
}

// tscStepsFor returns the steps of programs, whose configurations configs holds. A composite
// program is checked with tscCompositeFlags, and adds its references to Build and itself to
// Clean; any other program is checked with tscFlags, and adds nothing to either.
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

// tscBuild runs `tsc -b --noCheck <programs>` in root, or with clean `tsc -b --clean <programs>`,
// and with no program runs nothing. Run reads none of the build's output, so an exit of 0, 1 or 2
// is a build that ran, whatever it printed, such as a declaration-emit error. Any other exit (3, a
// project it could not read; 4, a reference cycle) is a build that could not run, named with its
// last lines.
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

// tscParse reads one program's tsc run. Exit 0, 1 and 2 are results; each diagnostic line is a
// finding, and each indented line after it continues its message. A diagnostic of TS2307 (a
// module not found) or of TS5000 to TS6999 (options and configuration) means the program was not
// read, as is any other exit, a line of no known form, or a failing exit with no diagnostic.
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

// tscCannotRead reports whether a diagnostic code means tsc could not read its program: TS2307,
// or a code from TS5000 to TS6999.
func tscCannotRead(code string) bool {
	n, err := strconv.Atoi(strings.TrimPrefix(code, "TS"))
	return err == nil && (n == 2307 || (n >= 5000 && n <= 6999))
}
