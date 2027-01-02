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

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
	"github.com/cybermonklabs/legion/tools/quality/internal/diag"
	"github.com/cybermonklabs/legion/tools/quality/internal/gitx"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
)

const GolangciVersion = "v2.15.0"

const golangciModule = "github.com/golangci/golangci-lint/v2"

const golangciPackage = golangciModule + "/cmd/golangci-lint"

const golangciConfig = ".golangci.yml"

type golangciTool struct{}

func NewGolangci() run.Tool { return golangciTool{} }

func (golangciTool) Name() string       { return census.Golangci }
func (golangciTool) Triggers() []string { return nil }
func (golangciTool) Configs() []string  { return []string{golangciConfig} }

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
	if modules["."] {
		for tree := range golangciTrees {
			modules[tree] = strings.Contains("\x00"+string(out), "\x00"+tree+"/")
		}
	}
	return modules, nil
}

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
		if module == "." {
			for tree := range golangciTrees {
				if modules[tree] {
					units[golangciWhole(tree)] = true
				}
			}
		}
	} else {
		units[path.Dir(file)] = true
	}
	return nil
}

func golangciWhole(module string) string { return module + "/..." }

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
	uses, err := golangciWorkUses(ctx, run.Work{Step: "go-work"}, copied.Name())
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", work, rev, err)
	}
	for i, use := range uses {
		uses[i] = filepath.ToSlash(use)
	}
	return uses, nil
}

func golangciWorkUses(ctx context.Context, w run.Work, work string) ([]string, error) {
	out, err := command(ctx, w, filepath.Dir(work), nil, "go", "work", "edit", "-json", work)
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

type golangciCall struct {
	Module   string
	Patterns []string
	Whole    bool
	GoWork   string
	Tags     string
}

// golangciTrees gives each directory of the root module that is linted in a process of its own, as if
// it were a module, and its build tags. One process over the whole module would hold every package's
// types at once, and Envoy alone is linted with its test hooks.
var golangciTrees = map[string]string{
	"dispatch":             "testhooks",
	"internal":             "testhooks",
	"packages/daemon":      "",
	"packages/envoy":       "testhooks",
	"packages/envoy/infra": "",
	"tools":                "",
}

// golangciOutside lists the packages of the call's module but those of the trees below it, which
// ./... would also match.
func golangciOutside(ctx context.Context, root string, call golangciCall) ([]string, error) {
	real, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(call.Module)))
	if err != nil {
		return nil, err
	}
	args := slices.Concat([]string{"list", "-e", "-find", "-f", "{{.Dir}}"}, call.tagArgs("-tags"), []string{"./..."})
	out, err := command(ctx, run.Work{Step: "go-list", Module: call.Module}, real, call.env(), "go", args...)
	if err != nil {
		return nil, err
	}
	if out.Exit != 0 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("go list in %s exited %d: %s", call.Module, out.Exit, lastLines(out.Stderr, 20))}
	}
	isTree := func(dir string) bool { _, ok := golangciTrees[dir]; return ok || dir == call.Module }
	var patterns []string
	for dir := range strings.Lines(string(out.Stdout)) {
		below, err := filepath.Rel(real, strings.TrimSuffix(dir, "\n"))
		if err != nil {
			return nil, err
		}
		unit := path.Join(call.Module, filepath.ToSlash(below))
		if tree, _ := golangciModuleOf(unit, isTree); tree == call.Module {
			patterns = append(patterns, golangciPattern(call.Module, unit))
		}
	}
	return patterns, nil
}

func (call golangciCall) env() []string { return []string{"GOWORK=" + call.GoWork, "GOFLAGS="} }

func (call golangciCall) run(ctx context.Context, step, root, name string, args ...string) (output, error) {
	return command(ctx, run.Work{Step: step, Module: call.Module}, filepath.Join(root, filepath.FromSlash(call.Module)), call.env(), name, args...)
}

func (call golangciCall) tagArgs(flag string) []string {
	if call.Tags == "" {
		return nil
	}
	return []string{flag, call.Tags}
}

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
		gowork, err := golangciGoWork(ctx, side.Root, module)
		if err != nil {
			return nil, err
		}
		call := golangciCall{Module: module, Patterns: slices.Sorted(maps.Keys(patterns[module])), GoWork: gowork, Tags: golangciTrees[module]}
		if patterns[module]["./..."] {
			call.Whole, call.Patterns = true, []string{"./..."}
			if modules["."] && slices.ContainsFunc(slices.Collect(maps.Keys(golangciTrees)), func(tree string) bool {
				return tree != module && (module == "." || strings.HasPrefix(tree, module+"/"))
			}) {
				if call.Patterns, err = golangciOutside(ctx, side.Root, call); err != nil {
					return nil, err
				}
			}
		}
		if len(call.Patterns) > 0 {
			calls = append(calls, call)
		}
	}
	return calls, nil
}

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

func golangciPattern(module, dir string) string {
	if dir == module {
		return "."
	}
	if module == "." {
		return "./" + dir
	}
	return "./" + strings.TrimPrefix(dir, module+"/")
}

func golangciGoWork(ctx context.Context, root, module string) (string, error) {
	moduleDir := filepath.Join(root, filepath.FromSlash(module))
	for dir := module; ; dir = path.Dir(dir) {
		work := filepath.Join(root, filepath.FromSlash(dir), "go.work")
		if info, err := os.Stat(work); err == nil && info.Mode().IsRegular() {
			uses, err := golangciWorkUses(ctx, run.Work{Step: "go-work", Module: module}, work)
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

func (golangciTool) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	calls, err := golangciCalls(ctx, env, side, plan.Units)
	if err != nil {
		return run.Result{}, err
	}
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

const golangciListFields = "Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors"

type golangciListed struct {
	Dir, ImportPath                              string
	Match                                        []string
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
	IgnoredGoFiles, InvalidGoFiles               []string
	Error                                        *golangciListError
	DepsErrors                                   []*golangciListError
}

type golangciListError struct{ Pos, Err string }

func (e *golangciListError) String() string {
	if e.Pos == "" {
		return e.Err
	}
	return e.Pos + ": " + e.Err
}

func golangciExcluded(p golangciListed) bool {
	return len(p.GoFiles) == 0 && len(p.CgoFiles) == 0 && len(p.TestGoFiles) == 0 && len(p.XTestGoFiles) == 0 &&
		len(p.IgnoredGoFiles) > 0 && len(p.InvalidGoFiles) == 0 && len(p.DepsErrors) == 0 &&
		p.Error != nil && p.Error.Err == "build constraints exclude all Go files in "+p.Dir
}

func golangciInventory(ctx context.Context, root string, files []string, calls []golangciCall) ([]golangciCall, []string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, err
	}
	probes := golangciProbes(files, calls)
	lists := make([][]byte, len(calls))
	for i, call := range calls {
		args := slices.Concat([]string{"list", "-e", "-json=" + golangciListFields}, call.tagArgs("-tags"), call.Patterns, probes[call.Module])
		out, err := call.run(ctx, "go-list", real, "go", args...)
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

func golangciProbes(files []string, calls []golangciCall) map[string][]string {
	whole := map[string]bool{}
	for _, call := range calls {
		whole[call.Module] = call.Whole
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

func golangciLoadable(call golangciCall, list []byte, ignored map[string]bool) ([]string, error) {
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
	args := slices.Concat([]string{"run", "--config", config, "--output.json.path", reportPath, "--output.text.path", "stderr"}, call.tagArgs("--build-tags"), call.Patterns)
	out, err := call.run(ctx, "lint", root, bin, args...)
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
		findings = append(findings, diag.Finding{Tool: census.Golangci, Rule: issue.FromLinter, Path: file, Line: issue.Pos.Line, Message: issue.Text})
	}
	if len(typecheck) > 0 {
		return nil, &run.Unreadable{Reason: "golangci-lint could not type-check its input: " + strings.Join(typecheck, "; ")}
	}
	return findings, nil
}

func golangciInstall(ctx context.Context, env run.Env) (string, error) {
	cache, err := filepath.Abs(env.Cache)
	if err != nil {
		return "", err
	}
	module, err := filepath.Abs(env.HeadRoot)
	if err != nil {
		return "", err
	}
	modFile, err := os.ReadFile(filepath.Join(module, "go.mod"))
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("golangci-lint is built from the root module, whose go.mod does not read: %v", err)}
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
	out, err := command(ctx, run.Work{Step: "go-env"}, module, goEnv, "go", "env", "GOVERSION")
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
	out, err = command(ctx, run.Work{Step: "go-list"}, module, goEnv, "go", "list", "-m", "-f", "{{.Version}}", golangciModule)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go list -m %s in the root module exited %d: %s", golangciModule, out.Exit, lastLines(out.Stderr, 20))}
	}
	if pinned := strings.TrimSpace(string(out.Stdout)); pinned != GolangciVersion {
		return "", &run.Unreadable{Reason: fmt.Sprintf("the root go.mod names golangci-lint %s, and GolangciVersion is %s: move the two together", pinned, GolangciVersion)}
	}
	out, err = command(ctx, run.Work{Step: "go-build"}, module, goEnv, "go", "build", "-o", filepath.Join(staging, "golangci-lint"), golangciPackage)
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("go build %s in the root module exited %d: %s", golangciPackage, out.Exit, lastLines(out.Stderr, 20))}
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		if golangciIsFile(bin) {
			log.Printf("quality: golangci-lint %s built with %s lost the install race; using %s", GolangciVersion, goVersion, bin)
			return bin, nil
		}
		return "", err
	}
	log.Printf("quality: golangci-lint %s built with %s installed into %s", GolangciVersion, goVersion, dir)
	return bin, nil
}

func golangciIsFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func golangciVersionOf(ctx context.Context, bin string) (string, error) {
	out, err := command(ctx, run.Work{Step: "version"}, filepath.Dir(bin), nil, bin, "version", "--short")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("golangci-lint version --short exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out.Stdout)), "v"), nil
}
