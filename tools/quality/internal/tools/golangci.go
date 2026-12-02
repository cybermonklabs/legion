package tools

import (
	"bytes"
	"context"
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

// GolangciVersion is the golangci-lint release the report installs and runs on both sides.
const GolangciVersion = "v2.15.0"

// golangciPackage is the command go install builds at GolangciVersion.
const golangciPackage = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint"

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
// a Go file to its package directory, a go.mod or go.sum to its whole module (the module's
// directory and "/..."), and a go.work or go.work.sum to every module that go.work uses. A
// side's modules are that side's go.mod files whose class is go-module; a file in none of them
// is a file the tool cannot read.
func (golangciTool) Plan(ctx context.Context, env run.Env, base, head []string, _ bool) (run.Plan, error) {
	units := map[string]bool{}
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
			if err := golangciPlanFile(ctx, env, side.name, side.rev, modules, file, classes[file], units); err != nil {
				return run.Plan{}, err
			}
		}
	}
	return run.Plan{Pin: strings.TrimPrefix(GolangciVersion, "v"), Units: slices.Sorted(maps.Keys(units))}, nil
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
// class there is class.
func golangciPlanFile(ctx context.Context, env run.Env, side, rev string, modules map[string]bool, file, class string, units map[string]bool) error {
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
	if class == "go-module" {
		units[golangciWhole(module)] = true
	} else {
		units[path.Dir(file)] = true
	}
	return nil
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
// set to GoWork (a go.work's absolute path, or "off").
type golangciCall struct {
	Module   string
	Patterns []string
	GoWork   string
}

// golangciCalls groups the units of a plan that exist on side into candidate calls in module
// path order. A package directory exists when it holds a Go file, regardless of build tags, and a
// module exists when golangciModules lists it at that side's commit. A module runs in its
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

// Run drops explicit packages that Go says the default build tags exclude entirely, and
// reports changed files those tags leave out as unread. If any calls remain, it installs
// golangci-lint once into env.Cache and runs those calls with the base's configuration. Inputs
// counts the patterns it passed, a whole module counting one.
func (golangciTool) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	calls, err := golangciCalls(ctx, env, side, plan.Units)
	if err != nil {
		return run.Result{}, err
	}
	calls, unread, err := golangciFilterCalls(ctx, side.Root, side.Files, calls)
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

// golangciListFormat asks go list for only the fields the filter needs. The JSON stream keeps
// tabs and newlines in package errors from being mistaken for record or field separators.
const golangciListFormat = "-json=Dir,IgnoredGoFiles,Error"

// golangciReadGoList records excluded packages and ignored files by absolute path. It trusts
// Go's build-constraints error rather than file lists, which can be incomplete if Go cannot
// parse a constraint. Packages with other errors must reach golangci-lint.
func golangciReadGoList(out []byte, ignored, excluded map[string]bool) error {
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			Dir            string
			IgnoredGoFiles []string
			Error          struct{ Err string }
		}
		if err := dec.Decode(&pkg); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if pkg.Dir == "" {
			continue
		}
		if dir, ok := strings.CutPrefix(pkg.Error.Err, "build constraints exclude all Go files in "); ok && dir == pkg.Dir {
			excluded[pkg.Dir] = true
			continue
		}
		for _, name := range pkg.IgnoredGoFiles {
			ignored[filepath.Join(pkg.Dir, name)] = true
		}
	}
}

// golangciGoListArgs adds the directories of changed Go files to each module's go list args
// when they hold a Go file and are not already explicit patterns. A nested module's packages
// never appear in its parent's args, even when the nested module has no call.
func golangciGoListArgs(root string, files []string, calls []golangciCall) (map[string][]string, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	args := make(map[string][]string, len(calls))
	seen := map[string]bool{}
	for _, call := range calls {
		args[call.Module] = append([]string{"list", "-e", golangciListFormat}, call.Patterns...)
		for _, pattern := range call.Patterns {
			if pattern != "./..." {
				seen[path.Join(call.Module, pattern)] = true
			}
		}
	}
	isModule := func(dir string) bool {
		if args[dir] != nil {
			return true
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod"))
		return err == nil && info.Mode().IsRegular()
	}
	for _, file := range files {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		dir := path.Dir(file)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		module, ok := golangciModuleOf(dir, isModule)
		if !ok || args[module] == nil {
			continue
		}
		hasGo, err := golangciHoldsGo(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		if hasGo {
			args[module] = append(args[module], golangciPattern(module, dir))
		}
	}
	return args, nil
}

// golangciFilterCalls lists packages once per module under the call's GOWORK and default build
// tags. It names changed packages to go list even when ./... skips them, without adding patterns
// to golangci-lint. It filters calls and their pattern slices in place, dropping explicit packages
// that those tags leave out entirely and calls that have no pattern left. It also returns the
// sorted changed Go files those tags leave out.
func golangciFilterCalls(ctx context.Context, root string, files []string, calls []golangciCall) ([]golangciCall, []string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, err
	}
	listArgs, err := golangciGoListArgs(real, files, calls)
	if err != nil {
		return nil, nil, err
	}
	ignored := map[string]bool{}
	excluded := map[string]bool{}
	for i, call := range calls {
		dir := filepath.Join(real, filepath.FromSlash(call.Module))
		out, err := command(ctx, dir, []string{"GOWORK=" + call.GoWork, "GOFLAGS="}, "go", listArgs[call.Module]...)
		if err != nil {
			return nil, nil, err
		}
		if out.Exit != 0 {
			return nil, nil, &run.Unreadable{Reason: fmt.Sprintf("go list in %s exited %d: %s", call.Module, out.Exit, lastLines(out.Stderr, 20))}
		}
		if err := golangciReadGoList(out.Stdout, ignored, excluded); err != nil {
			return nil, nil, &run.Unreadable{Reason: fmt.Sprintf("go list JSON in %s does not parse: %v", call.Module, err)}
		}
		calls[i].Patterns = slices.DeleteFunc(call.Patterns, func(pattern string) bool {
			return pattern != "./..." && excluded[filepath.Join(dir, filepath.FromSlash(pattern))]
		})
	}
	calls = slices.DeleteFunc(calls, func(call golangciCall) bool { return len(call.Patterns) == 0 })
	var unread []string
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		abs := filepath.Join(real, filepath.FromSlash(f))
		if ignored[abs] || excluded[filepath.Dir(abs)] {
			unread = append(unread, f)
		}
	}
	slices.Sort(unread)
	return calls, unread, nil
}

// golangciRunCall runs golangci-lint for one call and reads its JSON report.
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
	out, err := command(ctx, filepath.Join(root, filepath.FromSlash(call.Module)), []string{"GOWORK=" + call.GoWork}, bin, args...)
	if err != nil {
		return nil, err
	}
	var data []byte
	if out.Exit == 0 || out.Exit == 1 {
		if data, err = os.ReadFile(reportPath); err != nil {
			return nil, err
		}
	}
	return golangciParse(call.Module, out.Exit, data, out.Stderr)
}

// golangciParse turns what golangci-lint wrote in the directory of module into findings. It
// returns Unreadable for an exit other than 0 or 1, an invalid JSON report, a Report.Error
// even when there are also findings, a typecheck finding, or a file outside the module.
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
		Report struct {
			Error string
		}
	}
	if err := json.Unmarshal(report, &parsed); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint's JSON report in %s does not parse: %v", module, err)}
	}
	if parsed.Report.Error != "" {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("golangci-lint in %s: %s", module, parsed.Report.Error)}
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
		findings = append(findings, diag.Finding{Tool: census.Golangci, Rule: issue.FromLinter, Path: file, Line: issue.Pos.Line, Message: issue.Text})
	}
	if len(typecheck) > 0 {
		return nil, &run.Unreadable{Reason: "golangci-lint could not type-check its input: " + strings.Join(typecheck, "; ")}
	}
	return findings, nil
}

// golangciInstall returns golangci-lint at GolangciVersion from <env.Cache>/golangci-lint-<version>,
// and first installs it there with go install, outside any workspace and with no GOFLAGS, when
// that binary does not exist. The install builds into a directory of its own and renames it into
// place, so a binary there is always a whole one.
func golangciInstall(ctx context.Context, env run.Env) (string, error) {
	cache, err := filepath.Abs(env.Cache)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "golangci-lint-"+GolangciVersion)
	bin := filepath.Join(dir, "golangci-lint")
	if golangciIsFile(bin) {
		return bin, nil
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
	out, err := command(ctx, staging, []string{"GOBIN=" + staging, "GOWORK=off", "GOFLAGS="}, "go", "install", golangciPackage+"@"+GolangciVersion)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go install %s@%s exited %d: %s", golangciPackage, GolangciVersion, out.Exit, lastLines(out.Stderr, 20))}
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		// Another report installed the same version first.
		if golangciIsFile(bin) {
			return bin, nil
		}
		return "", err
	}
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
