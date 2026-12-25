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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Package is one package of a test binary. ID is the go command's name for it, which names a
// package compiled for the test, such as "p [p.test]", apart from the plain one; Path is the path
// it compiles under. GoFiles and Others (assembly, C, .syso) are absolute paths; Ignored are the
// names of the source files of Dir that the build leaves out; Embeds are slash paths from Dir. Imports
// maps each import path the package's files write to the ID of the package it names. Unknown says
// why the package cannot be analysed as the binary compiles it.
type Package struct {
	ID        string
	Path      string
	Name      string
	Dir       string
	Std       bool
	GoFiles   []string
	Ignored   []string
	Embeds    []string
	Others    []string
	Imports   map[string]string
	Module    string
	GoVersion string
	Unknown   string
}

// Binary is the packages of one test binary, each after the packages it imports. Tests are the
// packages that hold the test functions: the package under test compiled with its _test.go files,
// and its external test package when it has one. Env holds the go command's settings the build
// depends on, and Workspace the go, toolchain and godebug lines of the workspace file.
type Binary struct {
	Packages  []*Package
	Tests     []*Package
	Env       map[string]string
	Workspace []string
}

// EnvNames are the go command settings that change what a test binary compiles to.
var EnvNames = []string{"GOVERSION", "GOOS", "GOARCH", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOARM", "GO386", "GOWORK", "GOFLAGS", "GOROOT"}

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
	Module            *struct {
		Path      string
		Version   string
		Main      bool
		GoVersion string
		Replace   *struct {
			Path    string
			Version string
		}
	}
	Error      *struct{ Err string }
	DepsErrors []*struct{ Err string }
}

const fields = "ImportPath,Name,Dir,Standard,ForTest,GoFiles,IgnoredGoFiles,IgnoredOtherFiles,CgoFiles,SFiles,CFiles,CXXFiles,HFiles,MFiles,FFiles,SysoFiles,SwigFiles,SwigCXXFiles,EmbedFiles,TestEmbedFiles,Imports,ImportMap,Deps,Module,Error,DepsErrors"

// Load lists the test binary of the one package pattern names, run from dir. The analysis reads
// the files a build without cgo compiles; a package outside the standard library that a cgo build
// compiles from other files is marked Unknown.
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
	cgoFiles := map[string][]string{}
	for _, p := range withCgo {
		cgoFiles[p.ImportPath] = append(slices.Clone(p.GoFiles), p.CgoFiles...)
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
	b := &Binary{Env: env}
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
		pkg := convert(p)
		if !p.Standard {
			if want := cgoFiles[p.ImportPath]; !sameBase(want, p.GoFiles) {
				pkg.Unknown = "a build with cgo compiles other Go files of " + pkg.Path
			}
		}
		b.Packages = append(b.Packages, pkg)
		if p.ForTest == target && (pkg.Path == target || pkg.Path == target+"_test") {
			b.Tests = append(b.Tests, pkg)
		}
	}
	if len(b.Tests) == 0 {
		return nil, fmt.Errorf("%s has no test package in its binary", pattern)
	}
	workspace, err := workspaceLines(env["GOWORK"])
	if err != nil {
		return nil, err
	}
	b.Workspace = workspace
	return b, nil
}

func convert(p *listed) *Package {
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
		if to, ok := p.ImportMap[imp]; ok {
			pkg.Imports[imp] = to
		}
	}
	for from, to := range p.ImportMap {
		pkg.Imports[from] = to
	}
	if m := p.Module; m != nil {
		pkg.GoVersion = m.GoVersion
		if !m.Main {
			pkg.Module = m.Path + "@" + m.Version
			if r := m.Replace; r != nil {
				pkg.Module += " => " + r.Path + "@" + r.Version
			}
		}
	}
	return pkg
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
	cmd := exec.CommandContext(ctx, "go", append([]string{"env", "-json"}, EnvNames...)...)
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
	var out []string
	block := ""
	for line := range strings.SplitSeq(string(raw), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case block != "" && f[0] == ")":
			block = ""
		case block == "godebug":
			out = append(out, "godebug "+strings.Join(f, " "))
		case len(f) == 2 && f[1] == "(":
			block = f[0]
		case f[0] == "go" || f[0] == "toolchain" || f[0] == "godebug":
			out = append(out, strings.Join(f, " "))
		}
	}
	return out, nil
}
