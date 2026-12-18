package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// GolangciVersion is the golangci-lint release the report installs and runs on both sides. The
// module golangciModuleDir builds it from requires this release, and an install refuses that
// module where it requires another.
const GolangciVersion = "v2.15.0"

const golangciModule = "github.com/golangci/golangci-lint/v2"

// golangciPackage is the command the report installs at GolangciVersion.
const golangciPackage = golangciModule + "/cmd/golangci-lint"

// golangciModuleDir is the module, under the head's root, that golangci-lint is built from: its
// go.mod and go.sum hold the release and every module the command links.
const golangciModuleDir = "tools/pinned/golangci-lint"

// golangciConfig is golangci-lint's configuration, which the report reads from the base.
const golangciConfig = ".golangci.yml"

// golangciTool is golangci-lint over the packages of each Go module that a change reaches.
type golangciTool struct{}

// NewGolangci returns the golangci-lint adapter.
func NewGolangci() run.Tool { return golangciTool{} }

func (golangciTool) Name() string       { return census.Golangci }
func (golangciTool) Triggers() []string { return nil }
func (golangciTool) Configs() []string  { return []string{golangciConfig} }

// Plan maps each changed file of either side to what golangci-lint reads, as a repository path:
// a Go file to its package directory; a go.mod or go.sum to its whole module (the module's
// directory and "/...") where the change moved what the module builds against, and to nothing
// where it did not (golangciBuildListChanged); and a go.work or go.work.sum to every module that
// go.work uses. A side's modules are that side's go.mod files whose class is go-module; a file in
// none of them is a file the tool cannot read.
func (golangciTool) Plan(ctx context.Context, env run.Env, base, head []string, _ bool) (run.Plan, error) {
	units := map[string]bool{}
	settled := map[string]bool{}
	for _, side := range []struct {
		name, rev string
		files     []string
	}{{"base", env.Base, base}, {"head", env.Head, head}} {
		if len(side.files) == 0 {
			continue
		}
		modules, err := golangciModules(ctx, env, side.name, side.rev)
		if err != nil {
			return run.Plan{}, err
		}
		classes, err := env.Classes(side.name, side.files)
		if err != nil {
			return run.Plan{}, err
		}
		for _, file := range side.files {
			if err := golangciPlanFile(ctx, env, side.name, side.rev, modules, file, classes[file], units, settled); err != nil {
				return run.Plan{}, err
			}
		}
	}
	plan := run.Plan{Pin: strings.TrimPrefix(GolangciVersion, "v"), Units: slices.Sorted(maps.Keys(units))}
	for _, file := range slices.Sorted(maps.Keys(settled)) {
		// A file another file's unit reads is no settled file: the tool reads it after all.
		if !settled[file] || golangciReads(file, plan.Units) {
			continue
		}
		plan.Settled = append(plan.Settled, file)
	}
	return plan, nil
}

// golangciReads reports whether any unit holds the file: the unit of its own package, or the
// whole module it is in.
func golangciReads(file string, units []string) bool {
	dir := path.Dir(file)
	for _, unit := range units {
		if unit == dir {
			return true
		}
		if module, whole := strings.CutSuffix(unit, "/..."); whole && (dir == module || strings.HasPrefix(dir, module+"/")) {
			return true
		}
	}
	return false
}

// golangciModules lists the module directories of the commit rev: the directory of each go.mod
// whose class at side is go-module, every go.mod classed in one batch.
func golangciModules(ctx context.Context, env run.Env, side, rev string) (map[string]bool, error) {
	out, err := gitx.Run(ctx, env.Repo, nil, "ls-tree", "-r", "-z", "--name-only", rev)
	if err != nil {
		return nil, err
	}
	var goMods []string
	for _, p := range strings.Split(string(out), "\x00") {
		if path.Base(p) == "go.mod" {
			goMods = append(goMods, p)
		}
	}
	classes, err := env.Classes(side, goMods)
	if err != nil {
		return nil, err
	}
	modules := map[string]bool{}
	for _, p := range goMods {
		if classes[p] == "go-module" {
			modules[path.Dir(p)] = true
		}
	}
	return modules, nil
}

// golangciPlanFile adds to units what golangci-lint reads for one changed file of side, whose
// class there is class, and to settled a go.mod or go.sum whose change moves nothing it reads.
func golangciPlanFile(ctx context.Context, env run.Env, side, rev string, modules map[string]bool, file, class string, units, settled map[string]bool) error {
	switch path.Base(file) {
	case "go.work", "go.work.sum":
		work := path.Join(path.Dir(file), "go.work")
		uses, err := golangciWorkUsesAt(ctx, env, rev, work)
		if err != nil {
			return err
		}
		for _, use := range uses {
			module := use
			if !path.IsAbs(use) {
				module = path.Join(path.Dir(work), use)
			}
			if !modules[module] {
				return &run.Unreadable{Reason: fmt.Sprintf("%s uses %s, which is no Go module of class go-module on the %s side", work, use, side)}
			}
			units[golangciWhole(module)] = true
		}
		return nil
	}
	module, ok := golangciModuleOf(path.Dir(file), func(dir string) bool { return modules[dir] })
	if !ok {
		return &run.Unreadable{Reason: fmt.Sprintf("%s is in no Go module on the %s side, and golangci-lint reads Go by package inside a module", file, side)}
	}
	if class != "go-module" {
		units[path.Dir(file)] = true
		return nil
	}
	// A go.mod or go.sum that leaves the module's build list as it was, such as a comment, a
	// reordering or a tool directive, changes no package's analysis, so it reads no package; one
	// that moves what the module builds against reads the whole module, both sides of it.
	changed, err := golangciBuildListChanged(ctx, env, module, file)
	if err != nil {
		return err
	}
	if changed {
		units[golangciWhole(module)] = true
	} else {
		settled[file] = true
	}
	return nil
}

// golangciBuildListChanged reports whether the change moved the build list of the module that the
// changed go.mod or go.sum file belongs to: its go directive, its toolchain, and its requirements,
// replacements, exclusions and retractions as `go mod edit -json` reads them, each side's go.mod
// read from its own commit. A go.sum is read through its module's go.mod, which names what the
// sums are for: a sum of a module the build list does not name changes no analysis. A side whose
// commit holds no go.mod for the module, which a change that adds or deletes one leaves, counts
// as a move.
func golangciBuildListChanged(ctx context.Context, env run.Env, module, file string) (bool, error) {
	goMod := path.Join(module, "go.mod")
	sides := [2]string{}
	for i, rev := range [2]string{env.Base, env.Head} {
		blobs, err := gitx.Blobs(ctx, env.Repo, rev, []string{goMod})
		if err != nil {
			return false, err
		}
		content, ok := blobs[goMod]
		if !ok {
			return true, nil
		}
		if sides[i], err = golangciBuildList(ctx, env, content); err != nil {
			return false, fmt.Errorf("%s at %s, for the changed %s: %w", goMod, rev, file, err)
		}
	}
	return sides[0] != sides[1], nil
}

// golangciBuildList is what the go.mod content builds against, as one string: the JSON of
// `go mod edit -json` less its comments and its line order, which the go command writes in a fixed
// shape, so two sides' strings differ only where the module builds against something else.
func golangciBuildList(ctx context.Context, env run.Env, content []byte) (string, error) {
	copied, err := os.CreateTemp(env.Temp, "golangci-go.mod-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.Remove(copied.Name()); err != nil {
			log.Printf("quality: remove temporary module file %s: %v", copied.Name(), err)
		}
	}()
	_, err = copied.Write(content)
	if closeErr := copied.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	out, err := command(ctx, filepath.Dir(copied.Name()), []string{"GOWORK=off", "GOFLAGS=" + golangciGoFlags}, "go", "mod", "edit", "-json", copied.Name())
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go mod edit -json exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var parsed struct {
		Go, Toolchain string
		Require       []struct {
			Path, Version string
			Indirect      bool
		}
		Exclude, Retract []struct{ Path, Version, Low, High string }
		Replace          []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out.Stdout, &parsed); err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go mod edit -json printed no JSON: %v", err)}
	}
	list, err := json.Marshal(parsed)
	if err != nil {
		return "", err
	}
	return string(list), nil
}

// golangciWhole is the unit of a whole module: its directory and "/...".
func golangciWhole(module string) string { return module + "/..." }

// golangciModuleOf returns the longest of dir and its parents that isModule holds.
func golangciModuleOf(dir string, isModule func(dir string) bool) (string, bool) {
	for {
		if isModule(dir) {
			return dir, true
		}
		if dir == "." {
			return "", false
		}
		dir = path.Dir(dir)
	}
}

// golangciWorkUsesAt returns the use paths of the go.work work at the commit rev, as written.
func golangciWorkUsesAt(ctx context.Context, env run.Env, rev, work string) ([]string, error) {
	blobs, err := gitx.Blobs(ctx, env.Repo, rev, []string{work})
	if err != nil {
		return nil, err
	}
	content, ok := blobs[work]
	if !ok {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("the commit %s holds no file %s", rev, work)}
	}
	copied, err := os.CreateTemp(env.Temp, "golangci-go.work-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.Remove(copied.Name()); err != nil {
			log.Printf("quality: remove temporary workspace %s: %v", copied.Name(), err)
		}
	}()
	_, err = copied.Write(content)
	if closeErr := copied.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	uses, err := golangciWorkUses(ctx, copied.Name())
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", work, rev, err)
	}
	for i, use := range uses {
		uses[i] = filepath.ToSlash(use)
	}
	return uses, nil
}

// golangciWorkUses returns the use paths of the go.work file work, as written, through go work
// edit -json, which parses it as the go command does.
func golangciWorkUses(ctx context.Context, work string) ([]string, error) {
	out, err := command(ctx, filepath.Dir(work), nil, "go", "work", "edit", "-json", work)
	if err != nil {
		return nil, err
	}
	if out.Exit != 0 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("go work edit -json %s exited %d: %s", work, out.Exit, lastLines(out.Stderr, 20))}
	}
	var parsed struct{ Use []struct{ DiskPath string } }
	if err := json.Unmarshal(out.Stdout, &parsed); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("go work edit -json %s printed no JSON: %v", work, err)}
	}
	uses := make([]string, 0, len(parsed.Use))
	for _, use := range parsed.Use {
		uses = append(uses, use.DiskPath)
	}
	return uses, nil
}

// golangciCall is one golangci-lint run: in the directory of Module, over Patterns, with GOWORK
// set to GoWork (a go.work's absolute path, or "off"). golangciInventory starts go list and
// golangciRunCall starts golangci-lint through its run, so the two read the call's packages in
// one environment.
type golangciCall struct {
	Module   string
	Patterns []string
	GoWork   string
}

// golangciGoFlags is the GOFLAGS of every go list and golangci-lint run, in place of the caller's.
// -trimpath takes each package's directory out of the keys of the Go build actions that load it,
// so a build cache filled over one checkout serves the report's trees at other paths. Over
// packages/envoy, at an identical copy of the tree that filled both caches, golangci-lint took
// 44 s with it against 651 s with both caches empty (8 cores), and 339 s without it against
// 1283 s (4 cores). It changed no finding.
const golangciGoFlags = "-trimpath"

// run runs name with args in the directory of the call's module under the tree root, with GOWORK
// set to GoWork and GOFLAGS set to golangciGoFlags, and returns what command returns. It resolves
// no symbolic link of root: each caller passes the tree it reads paths against.
func (call golangciCall) run(ctx context.Context, root, name string, args ...string) (output, error) {
	return command(ctx, filepath.Join(root, filepath.FromSlash(call.Module)), []string{"GOWORK=" + call.GoWork, "GOFLAGS=" + golangciGoFlags}, name, args...)
}

// golangciCalls groups the units of a plan that exist on side by the module that holds each
// there, in the order of the modules' paths. A package directory exists on a side when it holds
// a Go file there, and a module when golangciModules lists it at that side's commit; whether the
// default build tags load a package there is golangciInventory's to say. A module runs in its
// go.work's workspace when the nearest go.work above it uses it, and with GOWORK=off otherwise,
// so no workspace that leaves it out decides its packages.
func golangciCalls(ctx context.Context, env run.Env, side run.Side, units []string) ([]golangciCall, error) {
	rev := env.Head
	if side.Name == "base" {
		rev = env.Base
	}
	modules, err := golangciModules(ctx, env, side.Name, rev)
	if err != nil {
		return nil, err
	}
	isModule := func(dir string) bool { return modules[dir] }
	patterns := map[string]map[string]bool{}
	add := func(module, pattern string) {
		if patterns[module] == nil {
			patterns[module] = map[string]bool{}
		}
		patterns[module][pattern] = true
	}
	for _, unit := range units {
		if module, ok := strings.CutSuffix(unit, "/..."); ok {
			if isModule(module) {
				add(module, "./...")
			}
			continue
		}
		hasGo, err := golangciHoldsGo(filepath.Join(side.Root, filepath.FromSlash(unit)))
		if err != nil {
			return nil, err
		}
		if !hasGo {
			continue
		}
		module, ok := golangciModuleOf(unit, isModule)
		if !ok {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("%s is in no Go module on the %s side, and golangci-lint reads Go by package inside a module", unit, side.Name)}
		}
		add(module, golangciPattern(module, unit))
	}
	var calls []golangciCall
	for _, module := range slices.Sorted(maps.Keys(patterns)) {
		list := slices.Sorted(maps.Keys(patterns[module]))
		if patterns[module]["./..."] {
			list = []string{"./..."}
		}
		gowork, err := golangciGoWork(ctx, side.Root, module)
		if err != nil {
			return nil, err
		}
		calls = append(calls, golangciCall{Module: module, Patterns: list, GoWork: gowork})
	}
	return calls, nil
}

// golangciHoldsGo reports whether the directory dir holds a Go file.
func golangciHoldsGo(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".go") {
			return true, nil
		}
	}
	return false, nil
}

// golangciPattern is the package pattern of the directory dir of module, relative to the module.
func golangciPattern(module, dir string) string {
	if dir == module {
		return "."
	}
	if module == "." {
		return "./" + dir
	}
	return "./" + strings.TrimPrefix(dir, module+"/")
}

// golangciGoWork returns the GOWORK that module runs under in the tree root: the nearest go.work
// at or above the module's directory when its use lines list the module, else "off".
func golangciGoWork(ctx context.Context, root, module string) (string, error) {
	moduleDir := filepath.Join(root, filepath.FromSlash(module))
	for dir := module; ; dir = path.Dir(dir) {
		work := filepath.Join(root, filepath.FromSlash(dir), "go.work")
		if info, err := os.Stat(work); err == nil && info.Mode().IsRegular() {
			uses, err := golangciWorkUses(ctx, work)
			if err != nil {
				return "", err
			}
			for _, use := range uses {
				listed := use
				if !filepath.IsAbs(use) {
					listed = filepath.Join(filepath.Dir(work), use)
				}
				if filepath.Clean(listed) == moduleDir {
					return work, nil
				}
			}
			return "off", nil
		}
		if dir == "." {
			return "off", nil
		}
	}
}

// Run asks golangciInventory which package patterns of the plan's units on side the default
// build tags load, installs golangci-lint once into env.Cache and runs it over those patterns,
// for each module that holds one, with the base's configuration. Inputs is the count of package
// patterns it passed, a whole module counting one. A side left with no pattern installs and runs
// nothing and reads no input, at the plan's pin; the executor fails it when it holds changed
// files.
func (golangciTool) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	calls, err := golangciCalls(ctx, env, side, plan.Units)
	if err != nil {
		return run.Result{}, err
	}
	// A changed file the default build tags leave out is one golangci-lint never reads: the side
	// names it, for a PARTIAL row, and the packages those tags do load still lint.
	calls, unread, err := golangciInventory(ctx, side.Root, side.Files, calls)
	if err != nil {
		return run.Result{}, err
	}
	if len(calls) == 0 {
		return run.Result{Version: plan.Pin, Unread: unread}, nil
	}
	bin, err := golangciInstall(ctx, env)
	if err != nil {
		return run.Result{}, err
	}
	version, err := golangciVersionOf(ctx, bin)
	if err != nil {
		return run.Result{}, err
	}
	configPath, err := env.Config(golangciConfig)
	if err != nil {
		return run.Result{}, err
	}
	config, err := filepath.Abs(configPath)
	if err != nil {
		return run.Result{}, err
	}
	result := run.Result{Version: version, Unread: unread}
	for _, call := range calls {
		findings, err := golangciRunCall(ctx, env, bin, config, side.Root, call)
		if err != nil {
			return run.Result{}, err
		}
		result.Inputs += len(call.Patterns)
		result.Findings = append(result.Findings, findings...)
	}
	return result, nil
}

// golangciListFields are the fields golangciInventory reads of each package go list prints:
// where the package is and which patterns of the command line matched it, its Go files by what
// the build context does with each, and the errors of loading it and its dependencies.
const golangciListFields = "Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors"

// golangciListed is one package that `go list -e -json=<golangciListFields>` printed.
type golangciListed struct {
	Dir, ImportPath                              string
	Match                                        []string
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
	IgnoredGoFiles, InvalidGoFiles               []string
	Error                                        *golangciListError
	DepsErrors                                   []*golangciListError
}

// golangciListError is an error go list reports of a package: the position it names, which may
// be empty, and its text.
type golangciListError struct{ Pos, Err string }

func (e *golangciListError) String() string {
	if e.Pos == "" {
		return e.Err
	}
	return e.Pos + ": " + e.Err
}

// golangciExcluded reports whether the default build context loads nothing of the package p: its
// directory holds Go files, a build constraint leaves every one of them out, and go list says
// nothing else against it. golangci-lint exits 7 on such a package and reads no file of it. The
// error's text is compared whole, so an error go list words another way is the side's error,
// never a package left out.
func golangciExcluded(p golangciListed) bool {
	return len(p.GoFiles) == 0 && len(p.CgoFiles) == 0 && len(p.TestGoFiles) == 0 && len(p.XTestGoFiles) == 0 &&
		len(p.IgnoredGoFiles) > 0 && len(p.InvalidGoFiles) == 0 && len(p.DepsErrors) == 0 &&
		p.Error != nil && p.Error.Err == "build constraints exclude all Go files in "+p.Dir
}

// golangciInventory asks go list what the default build context loads of each call's patterns,
// and returns golangciInventoryOf its answers. go list runs through golangciCall's run, as
// golangci-lint does in golangciRunCall, so the two read the same packages under the same tags;
// its tree is root with its symbolic links resolved, the tree golangciInventoryOf reads go list's
// directories against. A call that holds a whole-module pattern lists the directories of
// golangciProbes too, for the files go list reports left out there. A probe is no pattern of the
// call: golangci-lint is never given one.
func golangciInventory(ctx context.Context, root string, files []string, calls []golangciCall) ([]golangciCall, []string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, err
	}
	probes := golangciProbes(files, calls)
	lists := make([][]byte, len(calls))
	for i, call := range calls {
		args := slices.Concat([]string{"list", "-e", "-json=" + golangciListFields}, call.Patterns, probes[call.Module])
		out, err := call.run(ctx, real, "go", args...)
		if err != nil {
			return nil, nil, err
		}
		if out.Exit != 0 {
			return nil, nil, &run.Unreadable{Reason: fmt.Sprintf("go list in %s exited %d: %s", call.Module, out.Exit, lastLines(out.Stderr, 20))}
		}
		lists[i] = out.Stdout
	}
	return golangciInventoryOf(real, files, calls, lists)
}

// golangciInventoryOf reads lists[i], what `go list -e -json=<golangciListFields>` printed for
// calls[i] in the tree real, its symbolic links resolved. It returns the calls golangci-lint can
// load, each with the patterns golangciLoadable keeps, and, sorted, each changed Go file of files
// that a build constraint leaves out: a file the tool would never read.
func golangciInventoryOf(real string, files []string, calls []golangciCall, lists [][]byte) ([]golangciCall, []string, error) {
	ignored := map[string]bool{}
	var loadable []golangciCall
	for i, call := range calls {
		patterns, err := golangciLoadable(call, lists[i], ignored)
		if err != nil {
			return nil, nil, err
		}
		if len(patterns) > 0 {
			call.Patterns = patterns
			loadable = append(loadable, call)
		}
	}
	var unread []string
	for _, f := range files {
		if strings.HasSuffix(f, ".go") && ignored[filepath.Join(real, filepath.FromSlash(f))] {
			unread = append(unread, f)
		}
	}
	slices.Sort(unread)
	return loadable, unread, nil
}

// golangciProbes returns, for the module of each call that holds a whole-module pattern, the
// sorted pattern of each directory of that module that holds a changed Go file of files. A
// whole-module pattern matches no package whose every Go file a build constraint leaves out, so
// go list names those files only when it is asked for their directory. A file's module is the
// longest module of calls at or above it, which is its own: golangciCalls gives a call to the
// module of every directory that holds a Go file on the side. A directory the whole-module
// pattern skips at any depth below the module (testdata, or a name that starts with "_" or ".")
// is no probe: the pattern reads no package there, whatever its build constraints.
func golangciProbes(files []string, calls []golangciCall) map[string][]string {
	// Each module of calls, and whether its call holds the whole-module pattern.
	whole := map[string]bool{}
	for _, call := range calls {
		whole[call.Module] = slices.Contains(call.Patterns, "./...")
	}
	isModule := func(dir string) bool {
		_, ok := whole[dir]
		return ok
	}
	skipped := func(name string) bool {
		return name == "testdata" || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".")
	}
	probes := map[string][]string{}
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		module, ok := golangciModuleOf(path.Dir(f), isModule)
		if !ok || !whole[module] {
			continue
		}
		pattern := golangciPattern(module, path.Dir(f))
		// A pattern is "." or "./" and the directory's names below the module.
		if slices.ContainsFunc(strings.Split(pattern, "/")[1:], skipped) || slices.Contains(probes[module], pattern) {
			continue
		}
		probes[module] = append(probes[module], pattern)
	}
	for _, patterns := range probes {
		slices.Sort(patterns)
	}
	return probes
}

// golangciLoadable reads what `go list -e -json=<golangciListFields>` printed for the patterns
// and the probes of call, and returns the patterns of call that golangci-lint can load: each one
// go list matched to a package that is not golangciExcluded. It adds to ignored the absolute
// path of each Go file that a build constraint leaves out, of every package listed.
//
// Of a package that a pattern of call matched, any other error, and any error of a dependency,
// is a side that cannot be read. So is a directory pattern go list printed no package for, which
// a list cut short would leave; a whole-module pattern that matched no package is dropped, since
// it names nothing to read. A package only a probe matched decides nothing here: golangci-lint
// is never given it. A syntax or type error inside a file that go list still lists is none of go
// list's errors: the package stays, and golangci-lint fails on it.
func golangciLoadable(call golangciCall, list []byte, ignored map[string]bool) ([]string, error) {
	// The patterns of call that go list matched to a package, and those it matched to one
	// golangci-lint can load.
	listed, loadable := map[string]bool{}, map[string]bool{}
	dec := json.NewDecoder(bytes.NewReader(list))
	for {
		var p golangciListed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("go list's JSON in %s does not parse: %v", call.Module, err)}
		}
		for _, name := range p.IgnoredGoFiles {
			ignored[filepath.Join(p.Dir, name)] = true
		}
		patterns := slices.DeleteFunc(p.Match, func(m string) bool { return !slices.Contains(call.Patterns, m) })
		if len(patterns) == 0 {
			continue
		}
		excluded := golangciExcluded(p)
		if p.Error != nil && !excluded {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("go list could not load %s in %s: %s", p.ImportPath, call.Module, p.Error)}
		}
		if len(p.DepsErrors) > 0 {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("go list could not load a dependency of %s in %s: %s", p.ImportPath, call.Module, p.DepsErrors[0])}
		}
		for _, m := range patterns {
			listed[m] = true
			loadable[m] = loadable[m] || !excluded
		}
	}
	var keep []string
	for _, pattern := range call.Patterns {
		switch {
		case loadable[pattern]:
			keep = append(keep, pattern)
		case !listed[pattern] && pattern != "./...":
			return nil, &run.Unreadable{Reason: fmt.Sprintf("go list in %s printed no package for the pattern %s", call.Module, pattern)}
		}
	}
	return keep, nil
}

// golangciRunCall runs golangci-lint for one call through golangciCall's run, in the tree root,
// as golangciInventory ran go list for the call's packages, and reads its JSON report.
func golangciRunCall(ctx context.Context, env run.Env, bin, config, root string, call golangciCall) ([]diag.Finding, error) {
	report, err := os.CreateTemp(env.Temp, "golangci-lint-*.json")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.Remove(report.Name()); err != nil {
			log.Printf("quality: remove temporary linter report %s: %v", report.Name(), err)
		}
	}()
	if err := report.Close(); err != nil {
		return nil, err
	}
	reportPath, err := filepath.Abs(report.Name())
	if err != nil {
		return nil, err
	}
	args := append([]string{"run", "--config", config, "--output.json.path", reportPath, "--output.text.path", "stderr"}, call.Patterns...)
	out, err := call.run(ctx, root, bin, args...)
	if err != nil {
		return nil, err
	}
	var data []byte
	if out.Exit == 0 || out.Exit == 1 {
		if data, err = os.ReadFile(reportPath); err != nil {
			return nil, err
		}
	}
	findings, err := golangciParse(call.Module, out.Exit, data, out.Stderr)
	if err != nil {
		return nil, err
	}
	return findings, golangciIdentify(root, findings)
}

// golangciParse turns what golangci-lint wrote in the directory of module into findings. An exit
// other than 0 (no finding) or 1 (findings), a report that does not parse, a finding of the
// linter typecheck (a package it could not load) and a file outside the module are each a run
// that could not read its input.
func golangciParse(module string, exit int, report, stderr []byte) ([]diag.Finding, error) {
	if exit != 0 && exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint exited %d in %s: %s", exit, module, lastLines(stderr, 20))}
	}
	var parsed struct {
		Issues *[]struct {
			FromLinter string
			Text       string
			Pos        struct {
				Filename string
				Line     int
			}
		}
	}
	if err := json.Unmarshal(report, &parsed); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint's JSON report in %s does not parse: %v", module, err)}
	}
	if parsed.Issues == nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint's JSON report in %s holds no Issues list", module)}
	}
	var findings []diag.Finding
	var typecheck []string
	for _, issue := range *parsed.Issues {
		name := path.Clean(filepath.ToSlash(issue.Pos.Filename))
		if filepath.IsAbs(issue.Pos.Filename) || name == ".." || strings.HasPrefix(name, "../") {
			return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint in %s named the file %s, which is outside the module", module, issue.Pos.Filename)}
		}
		file := path.Join(module, name)
		if issue.FromLinter == "typecheck" {
			typecheck = append(typecheck, fmt.Sprintf("%s:%d: %s", file, issue.Pos.Line, strings.TrimSpace(issue.Text)))
			continue
		}
		findings = append(findings, golangciFinding(issue.FromLinter, file, issue.Pos.Line, issue.Text))
	}
	if len(typecheck) > 0 {
		return nil, &run.Unreadable{Reason: "golangci-lint could not type-check its input: " + strings.Join(typecheck, "; ")}
	}
	return findings, nil
}

// golangciInstall returns golangci-lint from
// <env.Cache>/golangci-lint-<version>-<goversion>-<module>, where <module> is the first 12 hex
// digits of the sha256 of the head's golangciModuleDir/go.mod, so a change to any module that
// file names installs anew. When that binary does not exist, it refuses a module whose
// golangci-lint release is not GolangciVersion and builds the command from that module, with
// GOWORK=off and no GOFLAGS, with the toolchain the module selects, whose version is <goversion>.
// The build reads the module's go.mod and go.sum and no list of versions from the module proxy:
// `go install <package>@<version>` loads the newest release's go.mod, and fails while that
// release is on the proxy and not yet in the checksum database.
// The install builds into a directory of its own and renames it into place, so a binary there
// is always a whole one.
// It logs whether it found or installed the binary, so a job's log shows whether an earlier
// step's binary was reused.
func golangciInstall(ctx context.Context, env run.Env) (string, error) {
	cache, err := filepath.Abs(env.Cache)
	if err != nil {
		return "", err
	}
	module, err := filepath.Abs(filepath.Join(env.HeadRoot, filepath.FromSlash(golangciModuleDir)))
	if err != nil {
		return "", err
	}
	modFile, err := os.ReadFile(filepath.Join(module, "go.mod"))
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("golangci-lint is built from %s, whose go.mod does not read: %v", golangciModuleDir, err)}
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(cache, "golangci-lint-install-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			log.Printf("quality: remove linter staging directory %s: %v", staging, err)
		}
	}()
	goEnv := []string{"GOWORK=off", "GOFLAGS="}
	out, err := command(ctx, module, goEnv, "go", "env", "GOVERSION")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go env GOVERSION exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	goVersion := strings.TrimSpace(string(out.Stdout))
	digest := sha256.Sum256(modFile)
	dir := filepath.Join(cache, fmt.Sprintf("golangci-lint-%s-%s-%x", GolangciVersion, goVersion, digest[:6]))
	bin := filepath.Join(dir, "golangci-lint")
	if golangciIsFile(bin) {
		log.Printf("quality: golangci-lint %s built with %s found at %s; installed none", GolangciVersion, goVersion, bin)
		return bin, nil
	}
	out, err = command(ctx, module, goEnv, "go", "list", "-m", "-f", "{{.Version}}", golangciModule)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go list -m %s in %s exited %d: %s", golangciModule, golangciModuleDir, out.Exit, lastLines(out.Stderr, 20))}
	}
	if pinned := strings.TrimSpace(string(out.Stdout)); pinned != GolangciVersion {
		return "", &run.Unreadable{Reason: fmt.Sprintf("%s builds golangci-lint %s, and GolangciVersion is %s: move the two together", golangciModuleDir, pinned, GolangciVersion)}
	}
	out, err = command(ctx, module, goEnv, "go", "build", "-o", filepath.Join(staging, "golangci-lint"), golangciPackage)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go build %s in %s exited %d: %s", golangciPackage, golangciModuleDir, out.Exit, lastLines(out.Stderr, 20))}
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		// Another report installed the same release with the same Go version first.
		if golangciIsFile(bin) {
			log.Printf("quality: golangci-lint %s built with %s lost the install race; using %s", GolangciVersion, goVersion, bin)
			return bin, nil
		}
		return "", err
	}
	log.Printf("quality: golangci-lint %s built with %s installed into %s", GolangciVersion, goVersion, dir)
	return bin, nil
}

// golangciIsFile reports whether p is a regular file.
func golangciIsFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// golangciVersionOf returns the version bin prints, without its v.
func golangciVersionOf(ctx context.Context, bin string) (string, error) {
	out, err := command(ctx, filepath.Dir(bin), nil, bin, "version", "--short")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("golangci-lint version --short exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out.Stdout)), "v"), nil
}
