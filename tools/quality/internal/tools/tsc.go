package tools

import (
	"cmp"
	"context"
	"fmt"
	"os"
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

// tscTriggers select tsc, dependency-cruiser and Knip beside their classes: a change to what
// decides how the tree resolves and compiles.
var tscTriggers = []string{"package.json", "bun.lock", "tsconfig*.json"}

// tscExcluded holds each tracked tsconfig*.json that is not a program of the report, with the
// reason.
var tscExcluded = map[string]string{
	"docs/site/tsconfig.json":             "it includes .astro/types.d.ts, which `astro sync` writes in the docs job, so the program does not compile from the tree alone",
	"packages/proof-editor/tsconfig.json": "it opens the upstream sources, which do not type-check; packages/proof-editor/tsconfig.check.json is that package's program",
}

// tscFlags are on the command line, so a tsconfig cannot turn them off. --strict changes no count
// while every program is strict, and keeps a head tsconfig that sets "strict": false from turning
// the other three flags' findings into fixed ones. --noErrorTruncation prints each type whole: by
// default tsc cuts a long type at a fixed length, so where the type names a module by its path,
// which holds the side's root, the two sides' cuts fall at other characters after the root, and
// one finding would read as new and fixed although tscUnroot writes each root alike.
var tscFlags = []string{
	"--noEmit", "--pretty", "false", "--incremental", "false", "--noErrorTruncation",
	"--strict", "--noUncheckedIndexedAccess", "--exactOptionalPropertyTypes", "--noImplicitOverride",
}

// tscParallel is how many tsc processes run at once.
const tscParallel = 4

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
// reaches with the flags of tscFlags.
type tsc struct{}

// NewTsc returns the adapter of tsc.
func NewTsc() run.Tool { return tsc{} }

func (tsc) Name() string       { return census.Tsc }
func (tsc) Triggers() []string { return tscTriggers }
func (tsc) Configs() []string  { return nil }

// Plan reads the pin, the version the head's root bun.lock resolves for typescript, then picks
// the programs: with whole, every program of either side; else, on each side, the programs whose
// file list (tsc --listFilesOnly) holds a changed file of that side. The plan is the union. A
// changed file that no program's list holds is one tsc never reads: the plan names it in Unread,
// for a PARTIAL row.
func (tsc) Plan(ctx context.Context, env run.Env, base, head []string, whole bool) (run.Plan, error) {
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
		lists, err := tscListFiles(ctx, tscCompiler(env), side.root, programs)
		if err != nil {
			return run.Plan{}, err
		}
		real, err := filepath.EvalSymlinks(side.root)
		if err != nil {
			return run.Plan{}, err
		}
		unread = append(unread, tscUnlisted(lists, real, side.files)...)
		units = tscUnion(units, tscSelect(lists, real, side.files))
	}
	slices.Sort(unread)
	return run.Plan{Pin: pin, Units: units, Whole: whole, Unread: slices.Compact(unread)}, nil
}

// Run type-checks each program of the plan that exists on this side, in the side's root, with the
// head's tsc. A side that holds none of them, such as an empty base, reads nothing and installs
// nothing. In each message the base's root and the head's read as tscRootToken (tscUnroot).
func (tsc) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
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
	found := make([][]tscDiagnostic, len(programs))
	err = tscEach(programs, func(i int, program string) error {
		out, err := command(ctx, side.Root, nil, "bun", append([]string{compiler, "-p", program}, tscFlags...)...)
		if err != nil {
			return err
		}
		diagnostics, err := tscParse(out)
		if err != nil {
			// tscParse fails only with *run.Unreadable; the reason names the program.
			return &run.Unreadable{Reason: program + ": " + err.Error()}
		}
		found[i] = diagnostics
		return nil
	})
	if err != nil {
		return run.Result{}, err
	}
	if err := tscUnroot(found, env.BaseRoot, env.HeadRoot); err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: strings.TrimPrefix(version, "Version "), Inputs: len(programs), Findings: tscUnique(found)}, nil
}

// tscDiagnostic is one diagnostic tsc printed, with the column its finding does not keep.
type tscDiagnostic struct {
	diag.Finding
	Column int
}

// tscRootToken stands for a root in a message. A message that names a type by its module's
// absolute path, as `import("/home/runner/work/legion/legion/packages/a/src/x").X`, holds a root:
// the base worktree's or the head checkout's for a module of the side tsc ran in, and the head's
// on either side for a file of the head's compiler (tscCompiler), which both sides run. A
// finding's Key holds its message, so with a root in it the same finding reads as new on the head
// and fixed on the base.
const tscRootToken = "<root>/"

// tscUnroot replaces, in each diagnostic's message, each form tsc prints of each root, the root as
// given and its filepath.EvalSymlinks form, each followed by a slash, with tscRootToken. An empty
// root, the base of a run with no base worktree, is skipped. The longer forms are tried first, so
// where one form starts with another the longer is replaced whole.
func tscUnroot(perProgram [][]tscDiagnostic, roots ...string) error {
	var forms []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		forms = append(forms, filepath.ToSlash(root)+"/", filepath.ToSlash(real)+"/")
	}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, tscRootToken)
	}
	unroot := strings.NewReplacer(pairs...)
	for _, diagnostics := range perProgram {
		for i := range diagnostics {
			diagnostics[i].Message = unroot.Replace(diagnostics[i].Message)
		}
	}
	return nil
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

// tscListFiles runs `tsc -p <program> --listFilesOnly` in root for each program and returns each
// program's files as tsc prints them: absolute paths.
func tscListFiles(ctx context.Context, compiler, root string, programs []string) (map[string][]string, error) {
	lists := make([][]string, len(programs))
	err := tscEach(programs, func(i int, program string) error {
		out, err := command(ctx, root, nil, "bun", compiler, "-p", program, "--listFilesOnly")
		if err != nil {
			return err
		}
		if out.Exit != 0 {
			return &run.Unreadable{Reason: fmt.Sprintf("tsc -p %s --listFilesOnly exited %d: %s", program, out.Exit, lastLines(append(out.Stdout, out.Stderr...), 20))}
		}
		files, err := tscListParse(out.Stdout)
		if err != nil {
			return &run.Unreadable{Reason: fmt.Sprintf("tsc -p %s --listFilesOnly: %v", program, err)}
		}
		lists[i] = files
		return nil
	})
	if err != nil {
		return nil, err
	}
	byProgram := make(map[string][]string, len(programs))
	for i, p := range programs {
		byProgram[p] = lists[i]
	}
	return byProgram, nil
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

// tscEach calls fn for each program, tscParallel at a time, and returns the first error in the
// order of programs.
func tscEach(programs []string, fn func(i int, program string) error) error {
	errs := make([]error, len(programs))
	slots := make(chan struct{}, tscParallel)
	var wg sync.WaitGroup
	for i, p := range programs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = fn(i, p)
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
