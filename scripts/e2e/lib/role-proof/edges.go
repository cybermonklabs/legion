//go:build ignore

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

type edge struct {
	Kind    string `json:"kind"`
	From    end    `json:"from"`
	To      end    `json:"to"`
	Spec    string `json:"spec"`
	Line    int    `json:"line"`
	Via     string `json:"via,omitempty"`
	Scope   string `json:"scope"`
	Changed bool   `json:"changed"`
	Status  string `json:"status"`
	Problem string `json:"problem,omitempty"`
}

type end struct {
	Path      string  `json:"path"`
	Component *string `json:"component"`
}

const (
	scopeRepo     = "repository"
	scopeStd      = "standard_library"
	scopeModule   = "go_module"
	scopePackage  = "npm_package"
	scopeBuiltin  = "runtime_builtin"
	scopeCgo      = "cgo"
	scopeUnknown  = "unresolved"
	statusSame    = "same_component"
	statusDecl    = "declared"
	statusUndecl  = "undeclared"
	statusExt     = "outside_the_model"
	statusUnres   = "unresolved"
	statusUnowned = "unowned_end"
)

func (r *runner) goEdges(present []string) []edge {
	type pending struct {
		e      edge
		module module
	}
	var waiting []pending
	wanted := map[module]map[string]bool{}
	var edges []edge
	for _, file := range present {
		if path.Ext(file) != ".go" {
			continue
		}
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			edges = append(edges, unresolvedEdge("go", file, "", 0, fmt.Sprintf("cannot read the file: %v", err)))
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, src, parser.ImportsOnly)
		if err != nil {
			edges = append(edges, unresolvedEdge("go", file, "", 0, fmt.Sprintf("cannot parse its imports: %v", err)))
			continue
		}
		before := r.baseGoImports(file)
		mod, inModule := r.moduleOf(path.Dir(file))
		if !inModule {
			mod = module{dir: "."}
		}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			line := fset.Position(spec.Pos()).Line
			switch {
			case err != nil:
				edges = append(edges, unresolvedEdge("go", file, spec.Path.Value, line, "the import path is no Go string"))
			case importPath == "C":
				edges = append(edges, edge{Kind: "go", From: end{Path: file}, To: end{Path: "C"}, Spec: importPath, Line: line, Scope: scopeCgo, Changed: !before["C"]})
			default:
				waiting = append(waiting, pending{e: edge{Kind: "go", From: end{Path: file}, Spec: importPath, Line: line, Changed: !before[importPath]}, module: mod})
				if wanted[mod] == nil {
					wanted[mod] = map[string]bool{}
				}
				wanted[mod][importPath] = true
			}
		}
	}
	listed := map[module]map[string]listedPackage{}
	modules := make([]module, 0, len(wanted))
	for mod := range wanted {
		modules = append(modules, mod)
	}
	slices.SortFunc(modules, func(a, b module) int { return strings.Compare(a.dir, b.dir) })
	for _, mod := range modules {
		listed[mod] = r.goList(mod, slices.Sorted(maps.Keys(wanted[mod])))
	}
	for _, w := range waiting {
		e := w.e
		pkg, ok := listed[w.module][e.Spec]
		switch {
		case !ok:
			e.To, e.Scope, e.Problem = end{Path: e.Spec}, scopeUnknown, fmt.Sprintf("go list in %s gave no answer for it (logs/%s)", w.module.dir, r.logName("go-list-", w.module, "err"))
		case pkg.Error != nil && pkg.Dir == "":
			problem := strings.Join(strings.Fields(strings.ReplaceAll(pkg.Error.Err, r.headTree, "<head>")), " ")
			e.To, e.Scope, e.Problem = end{Path: e.Spec}, scopeUnknown, fmt.Sprintf("go list in %s: %s", w.module.dir, problem)
		case pkg.Standard:
			e.To, e.Scope = end{Path: e.Spec}, scopeStd
		default:
			rel, err := filepath.Rel(r.headTree, pkg.Dir)
			if err == nil && !strings.HasPrefix(rel, "..") {
				e.To, e.Scope = end{Path: filepath.ToSlash(rel)}, scopeRepo
			} else {
				modulePath := e.Spec
				if pkg.Module != nil {
					modulePath = pkg.Module.Path
				}
				e.To, e.Scope = end{Path: modulePath}, scopeModule
			}
		}
		edges = append(edges, e)
	}
	return edges
}

type listedPackage struct {
	ImportPath string
	Dir        string
	Standard   bool
	Imports    []string
	Module     *struct{ Path string }
	Error      *struct{ Err string }
}

func (r *runner) goList(mod module, importPaths []string) map[string]listedPackage {
	args := append([]string{"list", "-e", "-find", "-json=ImportPath,Dir,Standard,Module,Error"}, importPaths...)
	stdout := r.runGo(mod, "go-list-", nil, args)
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(stdout))
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); err != nil {
			if !errors.Is(err, io.EOF) {
				r.finding("dependency", "go list in %s wrote output that is no JSON stream (logs/%s): %v", mod.dir, r.logName("go-list-", mod, "out"), err)
			}
			break
		}
		listed[pkg.ImportPath] = pkg
	}
	return listed
}

func (r *runner) runGo(mod module, prefix string, env, args []string) []byte {
	stdout, _ := r.runLogged(mod, prefix, append([]string{r.goWork(mod)}, env...), "go", args)
	return stdout
}

func (r *runner) goWork(mod module) string {
	if r.tree.workUses[mod.dir] || (mod.path == "" && r.tree.hasWork) {
		return "GOWORK=" + filepath.Join(r.headTree, "go.work")
	}
	return "GOWORK=off"
}

type goRun struct {
	mod            module
	build          goBuild
	step, problem  string
	env, args      []string
	done           chan struct{}
	stdout, stderr []byte
	exit           int
}

func (r *runner) runAhead(runs []*goRun, workers int) func() {
	ctx, cancel := context.WithCancel(context.Background())
	for _, run := range runs {
		run.done = make(chan struct{})
	}
	var next atomic.Int64
	var running sync.WaitGroup
	for range min(workers, len(runs)) {
		running.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(runs)) && ctx.Err() == nil; i = next.Add(1) - 1 {
				run := runs[i]
				cmd := r.command(ctx, run.mod, run.env, "go", run.args)
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
				run.stdout, run.stderr, run.exit = execute(cmd)
				close(run.done)
			}
		})
	}
	stop := func() {
		cancel()
		running.Wait()
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer signal.Stop(signals)
		select {
		case <-ctx.Done():
		case <-signals:
			stop()
			os.Exit(2)
		}
	}()
	return stop
}

func (r *runner) output(run *goRun) ([]byte, int) {
	if run.done == nil {
		return r.runLogged(run.mod, run.build.logPrefix(run.step), run.env, "go", run.args)
	}
	<-run.done
	stdout, stderr := run.stdout, run.stderr
	run.stdout, run.stderr = nil, nil
	r.writeRun(run.mod, run.build.logPrefix(run.step), run.env, "go", run.args, stdout, stderr, run.exit)
	return stdout, run.exit
}

func (r *runner) runLogged(mod module, prefix string, env []string, name string, args []string) ([]byte, int) {
	stdout, stderr, exit := execute(r.command(context.Background(), mod, env, name, args))
	r.writeRun(mod, prefix, env, name, args, stdout, stderr, exit)
	return stdout, exit
}

func (r *runner) writeRun(mod module, prefix string, env []string, name string, args []string, stdout, stderr []byte, exit int) {
	shown := strings.ReplaceAll(fmt.Sprintf("cd %s && %s %s %s\n", mod.dir, strings.Join(env, " "), name, strings.Join(args, " ")), r.headTree, r.treeMark)
	r.writeLog(r.logName(prefix, mod, "args"), []byte(shown))
	r.writeLog(r.logName(prefix, mod, "out"), stdout)
	r.writeLog(r.logName(prefix, mod, "err"), stderr)
	r.writeLog(r.logName(prefix, mod, "exit"), []byte(strconv.Itoa(exit)+"\n"))
}

func (r *runner) command(ctx context.Context, mod module, env []string, name string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = filepath.Join(r.headTree, filepath.FromSlash(mod.dir))
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

func execute(cmd *exec.Cmd) ([]byte, []byte, int) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			fmt.Fprintf(&stderr, "\nrole-proof-inventory: %s did not run: %v\n", cmd.Args[0], err)
			exit = -1
		} else {
			exit = exitErr.ExitCode()
		}
	}
	return stdout.Bytes(), stderr.Bytes(), exit
}

func (r *runner) logName(prefix string, mod module, kind string) string {
	slug := strings.NewReplacer("/", "-", ".", "_").Replace(mod.dir)
	if mod.dir == "." {
		slug = "root"
	}
	return r.logPrefix + prefix + slug + "." + kind
}

func unresolvedEdge(kind, from, spec string, line int, problem string) edge {
	return edge{Kind: kind, From: end{Path: from}, To: end{Path: spec}, Spec: spec, Line: line, Scope: scopeUnknown, Changed: true, Problem: problem}
}

func (r *runner) baseSource(file string) ([]byte, string, bool) {
	old, ok := r.basePaths[file]
	if !ok {
		return nil, "", false
	}
	src, err := os.ReadFile(filepath.Join(r.baseTree, filepath.FromSlash(old)))
	if err != nil {
		return nil, "", false
	}
	return src, old, true
}

func (r *runner) baseGoImports(file string) map[string]bool {
	imports := map[string]bool{}
	src, old, ok := r.baseSource(file)
	if !ok {
		return imports
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), old, src, parser.ImportsOnly)
	if err != nil {
		return imports
	}
	for _, spec := range parsed.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err == nil {
			imports[importPath] = true
		}
	}
	return imports
}

func (r *runner) judgeEdges(edges []edge) {
	for i := range edges {
		e := &edges[i]
		if owner, _, _ := r.head.owner(e.From.Path); owner != "" {
			e.From.Component = &owner
		}
		where := fmt.Sprintf("%s edge %s:%d -> %s", e.Kind, e.From.Path, e.Line, e.To.Path)
		if e.Spec != "" && e.Spec != e.To.Path {
			where += " (" + e.Spec + ")"
		}
		finding := ""
		switch e.Scope {
		case scopeUnknown:
			e.Status = statusUnres
			finding = "unresolved: " + e.Problem
		case scopeRepo:
			if owner, _, _ := r.head.owner(e.To.Path); owner != "" {
				e.To.Component = &owner
			}
			switch {
			case e.From.Component == nil || e.To.Component == nil:
				e.Status = statusUnowned
				finding = "an end no note of the head owns, so the edge cannot be judged"
			case *e.From.Component == *e.To.Component:
				e.Status = statusSame
			default:
				kind := r.head.kind(*e.From.Component, *e.To.Component)
				imports := e.Kind == "go" || e.Kind == "ts"
				switch {
				case kind == "build", kind == "runtime" && !imports:
					e.Status = statusDecl
				case kind == "runtime":
					e.Status = statusUndecl
					finding = fmt.Sprintf("%s imports %s's code, which its depends_on names only as runtime (an importing edge is build)", *e.From.Component, *e.To.Component)
				default:
					e.Status = statusUndecl
					finding = fmt.Sprintf("%s depends on %s, which its depends_on does not name", *e.From.Component, *e.To.Component)
				}
			}
		default:
			e.Status = statusExt
		}
		if e.Changed && finding != "" {
			r.finding("dependency", "%s: %s", where, finding)
		}
	}
}

func sortEdges(edges []edge) {
	slices.SortFunc(edges, func(a, b edge) int {
		for _, pair := range [][2]string{{a.Kind, b.Kind}, {a.From.Path, b.From.Path}} {
			if n := strings.Compare(pair[0], pair[1]); n != 0 {
				return n
			}
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		for _, pair := range [][2]string{{a.Spec, b.Spec}, {a.To.Path, b.To.Path}, {a.Via, b.Via}} {
			if n := strings.Compare(pair[0], pair[1]); n != 0 {
				return n
			}
		}
		return 0
	})
}
