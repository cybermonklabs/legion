package envoyload

import (
	"context"
	"encoding/base64"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/testexec"
)

// linkerFlag is a test build flag the code at the head declares: a package-level string variable
// whose name ends in Build, which `go build -ldflags "-X <path>=<value>"` sets, and the path -X
// names it by.
type linkerFlag struct{ name, path string }

// headLinkerFlags is each test build flag of the packages program links, read from the code of the
// module at moduleDir: its main package cmd/<program> and every package of the module it imports,
// directly or not, as the default build context selects their files.
func headLinkerFlags(t *testing.T, moduleDir, modulePath, program string) []linkerFlag {
	t.Helper()
	var flags []linkerFlag
	seen := map[string]bool{}
	var visit func(importPath string)
	visit = func(importPath string) {
		if seen[importPath] {
			return
		}
		seen[importPath] = true
		rel, _ := strings.CutPrefix(importPath, modulePath)
		dir := filepath.Join(moduleDir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		pkg, err := build.Default.ImportDir(dir, 0)
		if err != nil {
			t.Fatalf("reading %s: %v", importPath, err)
		}
		fset := token.NewFileSet()
		for _, name := range pkg.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			flags = append(flags, fileLinkerFlags(f, importPath)...)
		}
		for _, imported := range pkg.Imports {
			if imported == modulePath || strings.HasPrefix(imported, modulePath+"/") {
				visit(imported)
			}
		}
	}
	visit(path.Join(modulePath, "cmd", program))
	slices.SortFunc(flags, func(a, b linkerFlag) int { return strings.Compare(a.path, b.path) })
	return flags
}

// fileLinkerFlags is each variable of f that -X sets and whose name ends in Build: a
// package-level string, declared without a value or with a string literal.
func fileLinkerFlags(f *ast.File, importPath string) []linkerFlag {
	pkg := importPath
	if f.Name.Name == "main" {
		pkg = "main"
	}
	var flags []linkerFlag
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, s := range gd.Specs {
			spec := s.(*ast.ValueSpec)
			typed := spec.Type != nil
			if ident, ok := spec.Type.(*ast.Ident); typed && (!ok || ident.Name != "string") {
				continue
			}
			for i, id := range spec.Names {
				if !strings.HasSuffix(id.Name, "Build") || id.Name == "Build" {
					continue
				}
				if !typed {
					if len(spec.Values) <= i {
						continue
					}
					if lit, ok := spec.Values[i].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
						continue
					}
				}
				flags = append(flags, linkerFlag{name: id.Name, path: pkg + "." + id.Name})
			}
		}
	}
	return flags
}

// renderedBuilds renders run, the run file at runFile with each build's flags and ldflags set as
// the map gives them by program, through the Job render, then reads the run file the Job stages
// back as its driver reads it, and answers the builds the driver builds.
func renderedBuilds(t *testing.T, runFile string, set map[string]func(build map[string]any)) []BuildSpec {
	t.Helper()
	data, err := os.ReadFile(runFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, b := range doc["builds"].([]any) {
		entry := b.(map[string]any)
		if change := set[entry["program"].(string)]; change != nil {
			change(entry)
		}
	}
	run, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	opts := jobTestOptions(string(run))
	opts.RunFile = "loadtest/envoyload/" + runFile
	staged, err := base64.StdEncoding.DecodeString(driverEnv(t, renderJobForTest(t, opts))["RUN_FILE_B64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatalf("the staged run file is refused: %v", err)
	}
	return eff.Builds
}

// builtLinkerFlags builds spec through GitBuild, whose checkout is this repository's packages as
// they are (a link to them, so the flags' paths are read from the code at the head), with every
// command but the build's own path reads stood in for, and answers the -X assignments the go build
// command carried, by path.
func builtLinkerFlags(t *testing.T, spec BuildSpec) map[string]string {
	t.Helper()
	packages, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var ldflags string
	built := false
	run := func(_ context.Context, dir string, args ...string) error {
		switch {
		case len(args) > 4 && args[1] == "worktree" && args[2] == "add":
			return os.Symlink(packages, filepath.Join(args[4], "packages"))
		case args[0] == "go":
			built = true
			if i := slices.Index(args, "-ldflags"); i >= 0 {
				ldflags = args[i+1]
			}
			return testexec.WriteFile(args[slices.Index(args, "-o")+1], []byte("binary"), 0o755)
		}
		return nil
	}
	out := filepath.Join(t.TempDir(), spec.Program)
	r, err := BuildProgram(context.Background(), spec, out, nil, GitBuild{Repo: t.TempDir(), WorkDir: t.TempDir(), Run: run}.Build)
	if err != nil {
		t.Fatal(err)
	}
	if r.Error != nil || !built {
		t.Fatalf("the build of %s did not run go build: %v", spec.Program, r.Error)
	}
	assigned := map[string]string{}
	fields := strings.Fields(ldflags)
	for i := 0; i < len(fields); i++ {
		if fields[i] != "-X" || i+1 == len(fields) {
			continue
		}
		at, value, ok := strings.Cut(fields[i+1], "=")
		if !ok {
			t.Fatalf("-X %s assigns nothing", fields[i+1])
		}
		assigned[at] = value
		i++
	}
	return assigned
}

func TestTheRenderedBuildPassesEachFlagOfTheRunFile(t *testing.T) {
	t.Parallel()
	const runFile = "runs/h-v-job-head.yaml"
	moduleDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	modFile, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	modulePath, _, _ := strings.Cut(strings.TrimPrefix(string(modFile), "module "), "\n")
	flags := map[string][]linkerFlag{}
	var all []string
	for _, program := range []string{"listener", "dispatch"} {
		flags[program] = headLinkerFlags(t, moduleDir, modulePath, program)
		for _, f := range flags[program] {
			all = append(all, f.path)
		}
	}
	// The flags the delivery change and the traffic change name their test builds by must still be
	// in the code at the head, at these paths; the rest of each list is whatever else the code
	// declares.
	for _, want := range []string{
		"main.roleKeepWindowBuild", "main.presenceIntervalBuild", modulePath + "/internal/metrics.maxWindowBuild",
		"main.censusPinnedTTLBuild", "main.consumerMaxDeliverBuild", "main.durableRetryDelayBuild", "main.floorPendingBoundBuild",
		modulePath + "/internal/dispatch/delivery.headWriteMaxDeliveriesBuild",
	} {
		if !slices.Contains(all, want) {
			t.Errorf("the code at the head declares no test build flag %s", want)
		}
	}
	value := func(f linkerFlag) string { return strconv.Itoa(len(f.path)) + "s" }

	t.Run("flags by name", func(t *testing.T) {
		t.Parallel()
		builds := renderedBuilds(t, runFile, map[string]func(map[string]any){
			"listener": func(b map[string]any) { b["flags"] = flagValues(flags["listener"], value) },
			"dispatch": func(b map[string]any) { b["flags"] = flagValues(flags["dispatch"], value) },
		})
		for _, spec := range builds {
			assigned := builtLinkerFlags(t, spec)
			for _, f := range flags[spec.Program] {
				if got, ok := assigned[f.path]; !ok || got != value(f) {
					t.Errorf("%s: the run file's flag %s=%s was built as -X %s=%q (set: %t)", spec.Program, f.name, value(f), f.path, got, ok)
				}
			}
			if extra := slices.DeleteFunc(slices.Collect(maps.Keys(assigned)), func(p string) bool {
				return slices.ContainsFunc(flags[spec.Program], func(f linkerFlag) bool { return f.path == p })
			}); len(extra) > 0 {
				t.Errorf("%s: -X of %v, which the run file did not name", spec.Program, extra)
			}
		}
	})

	t.Run("ldflags", func(t *testing.T) {
		t.Parallel()
		ldflags := func(program string) []any {
			var out []any
			for _, f := range flags[program] {
				out = append(out, "-X", f.path+"="+value(f))
			}
			return out
		}
		builds := renderedBuilds(t, runFile, map[string]func(map[string]any){
			"listener": func(b map[string]any) { b["ldflags"] = ldflags("listener") },
			"dispatch": func(b map[string]any) { b["ldflags"] = ldflags("dispatch") },
		})
		for _, spec := range builds {
			assigned := builtLinkerFlags(t, spec)
			for _, f := range flags[spec.Program] {
				if got := assigned[f.path]; got != value(f) {
					t.Errorf("%s: the run file's ldflags -X %s=%s were built as %q", spec.Program, f.path, value(f), got)
				}
			}
		}
	})
}

// flagValues is the run file's flags of each of flags, by name.
func flagValues(flags []linkerFlag, value func(linkerFlag) string) map[string]any {
	out := map[string]any{}
	for _, f := range flags {
		if _, taken := out[f.name]; taken {
			panic(fmt.Sprintf("two test build flags named %s", f.name))
		}
		out[f.name] = value(f)
	}
	return out
}
