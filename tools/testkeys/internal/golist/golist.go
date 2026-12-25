// Package golist lists the packages of one Go test binary as the go command builds it, with the
// files that decide each package's summary.
package golist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
)

// Package is one package of a test binary. ID is the go command's name for it, which names a
// package compiled for the test, such as "p [p.test]", apart from the plain one; Path is the path
// it compiles under. GoFiles and Others (assembly, C, .syso) are absolute paths; Ignored are the
// names of the source files of Dir that the build leaves out; Embeds are slash paths from Dir. Imports
// maps each import path the package's files write to the ID of the package it names.
//
// Own says that the repository's checkout decides the package's files: it is neither in the
// standard library nor in the module cache, so its module has no version (a workspace module, or
// one a replace takes from a directory). The files of any other package are those of its Module: the
// path, version and checksum, with those of its replacement.
//
// Cgo says the package compiles other Go files with cgo than without: it is read as a cgo build
// compiles it, and its Others then also hold its cgo files with their C preambles. It is Unknown
// when its C code links a library outside its files other than the C library's own (-l, -L, a .a,
// .so or .o file, pkg-config) or, in an Own package, reads headers from another directory (-I).
// Unknown says why the package cannot be analysed as the binary compiles it.
type Package struct {
	ID        string
	Path      string
	Name      string
	Dir       string
	Std       bool
	Own       bool
	GoFiles   []string
	Ignored   []string
	Embeds    []string
	Others    []string
	Imports   map[string]string
	Module    string
	GoVersion string
	Cgo       bool
	Unknown   string
}

// Binary is the packages of one test binary, each after the packages it imports. Tests are the
// packages that hold the test functions: the package under test compiled with its _test.go files,
// and its external test package when it has one. Env holds the go command's settings the build
// depends on, Tags the build tags, Workspace the go, toolchain and godebug lines of the workspace
// file, and GODEBUG the binary's default GODEBUG, which the //go:debug lines of its main package and
// its module set.
type Binary struct {
	Packages  []*Package
	Tests     []*Package
	Env       map[string]string
	Tags      []string
	Workspace []string
	GODEBUG   string
}

// EnvNames are the go command settings that change what a test binary compiles to, the C
// compilers and flags of its cgo packages included.
var EnvNames = []string{"GOVERSION", "GOOS", "GOARCH", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOARM", "GO386", "GOWORK", "GOFLAGS",
	"CGO_ENABLED", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_FFLAGS", "CGO_LDFLAGS"}

const modCache = "GOMODCACHE"

type listed struct {
	ImportPath        string
	Name              string
	Dir               string
	Standard          bool
	ForTest           string
	GoFiles           []string
	IgnoredGoFiles    []string
	IgnoredOtherFiles []string
	CgoFiles          []string
	SFiles            []string
	CFiles            []string
	CXXFiles          []string
	HFiles            []string
	MFiles            []string
	FFiles            []string
	SysoFiles         []string
	SwigFiles         []string
	SwigCXXFiles      []string
	EmbedFiles        []string
	TestEmbedFiles    []string
	Imports           []string
	ImportMap         map[string]string
	Deps              []string
	DefaultGODEBUG    string
	Module            *struct {
		module
		GoVersion string
		Replace   *module
	}
	Error *struct{ Err string }
}

type module struct{ Path, Version, Sum string }

const fields = "ImportPath,Name,Dir,Standard,ForTest,GoFiles,IgnoredGoFiles,IgnoredOtherFiles,CgoFiles,SFiles,CFiles,CXXFiles,HFiles,MFiles,FFiles,SysoFiles,SwigFiles,SwigCXXFiles,EmbedFiles,TestEmbedFiles,Imports,ImportMap,Deps,DefaultGODEBUG,Module,Error"

// Load lists the test binary of the one package pattern names, run from dir. The analysis reads
// the files a build without cgo compiles, except for a package outside the standard library that a
// cgo build compiles from other files: that one is read as the cgo build lists it, and marked Cgo.
func Load(ctx context.Context, dir, pattern string, tags []string) (*Binary, error) {
	var env map[string]string
	var pure, withCgo []*listed
	var envErr, pureErr, cgoErr error
	var wg sync.WaitGroup
	wg.Go(func() { env, envErr = goEnv(ctx, dir) })
	wg.Go(func() { pure, pureErr = list(ctx, dir, pattern, tags, "0") })
	wg.Go(func() { withCgo, cgoErr = list(ctx, dir, pattern, tags, "1") })
	wg.Wait()
	if err := errors.Join(envErr, pureErr, cgoErr); err != nil {
		return nil, err
	}
	cgoByID := map[string]*listed{}
	for _, p := range withCgo {
		cgoByID[p.ImportPath] = p
	}
	byID := map[string]*listed{}
	var main *listed
	for _, p := range pure {
		byID[p.ImportPath] = p
		if p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") && p.ForTest == "" {
			if main != nil {
				return nil, fmt.Errorf("%s names more than one test binary", pattern)
			}
			main = p
		}
	}
	if main == nil {
		return nil, fmt.Errorf("%s has no test binary: name one package that has tests", pattern)
	}
	target := strings.TrimSuffix(main.ImportPath, ".test")
	modcache := env[modCache] + string(filepath.Separator)
	delete(env, modCache)
	b := &Binary{Env: env, Tags: tags, GODEBUG: main.DefaultGODEBUG}
	in := map[string]bool{}
	for _, id := range main.Deps {
		in[id] = true
	}
	for _, p := range pure {
		if !in[p.ImportPath] {
			continue
		}
		if p.Error != nil {
			return nil, fmt.Errorf("list %s: %s", p.ImportPath, p.Error.Err)
		}
		pkg := convert(p, modcache)
		if c := cgoByID[p.ImportPath]; !p.Standard && c == nil {
			pkg.Unknown = "a build with cgo lists no package " + pkg.Path
		} else if !p.Standard && !sameBase(append(slices.Clone(c.GoFiles), c.CgoFiles...), p.GoFiles) {
			pkg = cgoPackage(c, modcache)
		}
		b.Packages = append(b.Packages, pkg)
		if p.ForTest == target && (pkg.Path == target || pkg.Path == target+"_test") {
			b.Tests = append(b.Tests, pkg)
		}
	}
	if len(b.Tests) == 0 {
		return nil, fmt.Errorf("%s has no test package in its binary", pattern)
	}
	b.Packages = importsFirst(withCgoImports(b.Packages, cgoByID, modcache))
	workspace, err := workspaceLines(env["GOWORK"])
	if err != nil {
		return nil, err
	}
	b.Workspace = workspace
	return b, nil
}

func cgoPackage(c *listed, modcache string) *Package {
	pkg := convert(c, modcache)
	pkg.Cgo = true
	for _, f := range c.CgoFiles {
		pkg.GoFiles = append(pkg.GoFiles, filepath.Join(c.Dir, f))
	}
	delete(pkg.Imports, "C")
	if !c.Standard {
		pkg.Unknown = outsideFiles(pkg)
	}
	return pkg
}

var systemLibraries = map[string]bool{"c": true, "m": true, "dl": true, "pthread": true, "rt": true, "util": true, "resolv": true}

func outsideFiles(pkg *Package) string {
	for _, f := range pkg.GoFiles {
		src, err := os.ReadFile(f)
		if err != nil {
			return err.Error()
		}
		for _, line := range strings.Split(string(src), "\n") {
			line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "/*"))
			rest, ok := strings.CutPrefix(line, "#cgo ")
			if !ok {
				continue
			}
			head, flags, ok := strings.Cut(rest, ":")
			if !ok {
				continue
			}
			kind := head
			if i := strings.LastIndexByte(head, ' '); i >= 0 {
				kind = head[i+1:]
			}
			if kind == "pkg-config" {
				return pkg.Path + " links libraries through pkg-config, which are outside its files"
			}
			for _, flag := range strings.Fields(flags) {
				name, isLib := strings.CutPrefix(flag, "-l")
				switch {
				case kind == "LDFLAGS" && isLib && !systemLibraries[name],
					kind == "LDFLAGS" && strings.HasPrefix(flag, "-L"),
					kind == "LDFLAGS" && (strings.HasSuffix(flag, ".a") || strings.HasSuffix(flag, ".so") || strings.HasSuffix(flag, ".o")):
					return pkg.Path + " links " + flag + ", a library outside its files"
				case pkg.Own && strings.HasPrefix(flag, "-I"):
					return pkg.Path + " reads C headers from " + flag + ", outside its files"
				}
			}
		}
	}
	return ""
}

func withCgoImports(pkgs []*Package, cgoByID map[string]*listed, modcache string) []*Package {
	have := map[string]bool{"unsafe": true}
	for _, p := range pkgs {
		have[p.ID] = true
	}
	queue := slices.Clone(pkgs)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if !p.Cgo {
			continue
		}
		for _, id := range p.Imports {
			if have[id] {
				continue
			}
			have[id] = true
			c := cgoByID[id]
			if c == nil {
				p.Unknown = "a build with cgo makes " + p.Path + " import " + id + ", which it does not list"
				continue
			}
			dep := cgoPackage(c, modcache)
			pkgs = append(pkgs, dep)
			queue = append(queue, dep)
		}
	}
	return pkgs
}

func importsFirst(pkgs []*Package) []*Package {
	byID := map[string]*Package{}
	for _, p := range pkgs {
		byID[p.ID] = p
	}
	done := map[string]bool{}
	out := make([]*Package, 0, len(pkgs))
	var visit func(*Package)
	visit = func(p *Package) {
		if done[p.ID] {
			return
		}
		done[p.ID] = true
		for _, path := range slices.Sorted(maps.Keys(p.Imports)) {
			if dep := byID[p.Imports[path]]; dep != nil {
				visit(dep)
			}
		}
		out = append(out, p)
	}
	for _, p := range pkgs {
		visit(p)
	}
	return out
}

func convert(p *listed, modcache string) *Package {
	pkg := &Package{ID: p.ImportPath, Path: p.ImportPath, Name: p.Name, Dir: p.Dir, Std: p.Standard, Imports: map[string]string{}}
	if i := strings.IndexByte(pkg.Path, ' '); i >= 0 {
		pkg.Path = pkg.Path[:i]
	}
	for _, f := range p.GoFiles {
		pkg.GoFiles = append(pkg.GoFiles, filepath.Join(p.Dir, f))
	}
	pkg.Ignored = append(slices.Clone(p.IgnoredGoFiles), p.IgnoredOtherFiles...)
	for _, group := range [][]string{p.CgoFiles, p.SFiles, p.CFiles, p.CXXFiles, p.HFiles, p.MFiles, p.FFiles, p.SysoFiles, p.SwigFiles, p.SwigCXXFiles} {
		for _, f := range group {
			pkg.Others = append(pkg.Others, filepath.Join(p.Dir, f))
		}
	}
	sort.Strings(pkg.Others)
	embeds := map[string]bool{}
	for _, f := range append(slices.Clone(p.EmbedFiles), p.TestEmbedFiles...) {
		embeds[filepath.ToSlash(f)] = true
	}
	for f := range embeds {
		pkg.Embeds = append(pkg.Embeds, f)
	}
	sort.Strings(pkg.Embeds)
	for _, imp := range p.Imports {
		pkg.Imports[imp] = imp
	}
	for from, to := range p.ImportMap {
		pkg.Imports[from] = to
	}
	pkg.Own = !p.Standard && !strings.HasPrefix(p.Dir, modcache)
	if m := p.Module; m != nil {
		pkg.GoVersion = m.GoVersion
		if !pkg.Own {
			pkg.Module = m.String()
			if m.Replace != nil {
				pkg.Module += " => " + m.Replace.String()
			}
		}
	}
	return pkg
}

func (m module) String() string {
	return m.Path + "@" + m.Version + " " + m.Sum
}

func sameBase(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	sort.Strings(a)
	sort.Strings(b)
	return slices.Equal(a, b)
}

func list(ctx context.Context, dir, pattern string, tags []string, cgo string) ([]*listed, error) {
	args := []string{"list", "-e", "-deps", "-test", "-json=" + fields}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	args = append(args, "--", pattern)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED="+cgo, "GOTOOLCHAIN=local")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w: %s", pattern, err, strings.TrimSpace(stderr.String()))
	}
	var pkgs []*listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list %s: %w", pattern, err)
		}
		pkgs = append(pkgs, &p)
	}
	return pkgs, nil
}

func goEnv(ctx context.Context, dir string) (map[string]string, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"env", "-json", modCache}, EnvNames...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	env := map[string]string{}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	return env, nil
}

func workspaceLines(gowork string) ([]string, error) {
	if gowork == "" || gowork == "off" {
		return nil, nil
	}
	raw, err := os.ReadFile(gowork)
	if err != nil {
		return nil, err
	}
	work, err := modfile.ParseWork(gowork, raw, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	if work.Go != nil {
		out = append(out, "go "+work.Go.Version)
	}
	if work.Toolchain != nil {
		out = append(out, "toolchain "+work.Toolchain.Name)
	}
	for _, d := range work.Godebug {
		out = append(out, "godebug "+d.Key+"="+d.Value)
	}
	return out, nil
}
