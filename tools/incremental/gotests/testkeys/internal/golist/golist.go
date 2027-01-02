// Package golist lists the packages of one Go test binary as the go command builds it, with the
// files that decide each package's summary.
package golist

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
)

// Package is one package of a test binary. ID is the go command's name for it, which names a
// package compiled for the test, such as "p [p.test]", apart from the plain one; Path is the path
// it compiles under. GoFiles (cgo files among them, which CgoFiles lists) and Others (assembly, C,
// headers, .syso) are absolute paths; Ignored are the names of the source files of Dir that the build leaves out;
// Embeds are slash paths from Dir, and Patterns those of the //go:embed lines that found them. Imports maps each import path the package's files write to the
// ID of the package it names.
//
// Own says that nothing but the package's files says what they hold: it is neither in the standard
// library, which the Go version fixes, nor in the module cache, which a module's version and
// checksum fix. A workspace module, a vendored one and one that a replace takes from a directory
// are Own.
//
// Module is the path, version and checksum of the package's module, with those of its replacement:
// all of them are in the binary, where runtime/debug.ReadBuildInfo finds them. Root is that
// module's directory, and CPPFlags, CFlags and CXXFlags are those that the package's #cgo lines
// add.
//
// Reads are the files that the C compiler reads for a package from another module: those of that module, which can lie in any of its
// directories, those of the machine, and the compiler's own headers. The analysis of the binary finds them.
//
// Unknown says why the package cannot be analysed as the binary compiles it: it is Own and
// compiles code that is not Go, or its C code is built with a flag that can bring in a file or a
// library from outside its module.
type Package struct {
	ID        string
	Path      string
	Name      string
	Dir       string
	Std       bool
	Own       bool
	GoFiles   []string
	CgoFiles  []string
	Ignored   []string
	Embeds    []string
	Patterns  []string
	Others    []string
	Imports   map[string]string
	Module    string
	GoVersion string
	Root      string
	CPPFlags  []string
	CFlags    []string
	CXXFlags  []string
	Reads     []string
	Unknown   string
}

// Binary is the packages of one test binary, each after the packages it imports. Target is the
// import path of the package under test. Tests are the
// packages that hold the test functions: the package under test compiled with its _test.go files,
// and its external test package when it has one. Of a plain program Target is its main package, and it has no Tests. Env holds the go command's settings, without those
// that only name places or say how modules are fetched, Tags the build tags, Race whether the
// binary is built with the race detector, Workspace the go,
// toolchain and godebug lines of the workspace file, and GODEBUG the binary's default GODEBUG,
// which the //go:debug lines of its main package and its module set. Unknown says why these
// settings do not show what the binary is made of. GOROOT is the Go toolchain's directory, and
// GCCFlags are those the go command always gives the C compiler; neither enters a key. Versions is what
// versionFiles gives.
type Binary struct {
	Target    string
	Packages  []*Package
	Tests     []*Package
	Env       map[string]string
	Tags      []string
	Race      bool
	Workspace []string
	GODEBUG   string
	Unknown   string
	GOROOT    string
	GCCFlags  []string
	Versions  []string
}

var places = []string{"AR", "GCCGO", "GO111MODULE", "GOAUTH", "GOBIN", "GOCACHE", "GOCACHEPROG", "GOENV", "GOEXE", "GOGCCFLAGS", "GOHOSTARCH", "GOHOSTOS",
	"GOINSECURE", "GOMOD", "GOMODCACHE", "GONOPROXY", "GONOSUMDB", "GOPACKAGESDRIVER", "GOPATH", "GOPRIVATE", "GOPROXY", "GOROOT", "GOSUMDB", "GOTELEMETRY",
	"GOTELEMETRYDIR", "GOTMPDIR", "GOTOOLCHAIN", "GOTOOLDIR", "GOVCS", "GOWORK", "PKG_CONFIG"}

var knownGoFlags = regexp.MustCompile(`^--?(mod|modfile|modcacherw|tags|trimpath|buildvcs|race|p|v|count|short|timeout)(=|$)`)

type listed struct {
	ImportPath        string
	Name              string
	Dir               string
	Standard          bool
	ForTest           string
	DepOnly           bool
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
	CgoCFLAGS         []string
	CgoCPPFLAGS       []string
	CgoCXXFLAGS       []string
	CgoFFLAGS         []string
	CgoLDFLAGS        []string
	CgoPkgConfig      []string
	EmbedFiles        []string
	EmbedPatterns     []string
	TestEmbedPatterns []string
	TestEmbedFiles    []string
	// The go command names these with the package that is tested, and not with its external tests.
	XTestEmbedPatterns []string
	Imports            []string
	ImportMap          map[string]string
	Deps               []string
	DefaultGODEBUG     string
	Module             *struct {
		module
		Dir       string
		GoVersion string
		Replace   *module
	}
	// Pos is where the reason stands, for one that stands in a file.
	Error *struct{ Pos, Err string }
}

type module struct{ Path, Version, Sum string }

func (m module) String() string {
	return m.Path + "@" + m.Version + " " + m.Sum
}

func fields() string {
	var names []string
	for f := range reflect.TypeFor[listed]().Fields() {
		names = append(names, f.Name)
	}
	return strings.Join(names, ",")
}

// Options are the build of the test binary beyond the go command's own settings: Tags are its
// build tags, Race builds it with the race detector, as a Bazel target with race = "on" does, and
// Env adds variables to the go command's environment.
// Program says that the pattern names a main package, and that the binary is that program and not its tests.
type Options struct {
	Tags    []string
	Race    bool
	Env     []string
	Program bool
}

// Unlisted are the variables that the go command puts into its keys of a package and of a binary, and that go env does not list.
// It says what some of them are where it is asked by name, from its own file of settings too, and nothing for the others.
var Unlisted = []string{"FC", "GOCLOBBERDEADHASH", "GOCOMPILEDEBUG", "GOSSADIR", "GOSSAFUNC", "GO_EXTLINK_ENABLED"}

// Profile is the file beside a main package that says which of its functions are called most.
const Profile = "default.pgo"

// Load lists the test binary of the one package pattern names, as a go test run from dir with
// these options builds it, or with Program the binary that go build makes of it.
func Load(ctx context.Context, dir, pattern string, opt Options) (*Binary, error) {
	var more []string
	if !opt.Program {
		more = []string{"-test"}
	}
	b, modcache, list, err := settle(ctx, dir, opt, more, pattern)
	if err != nil {
		return nil, err
	}
	binary := "test binary"
	if opt.Program {
		binary = "program"
	}
	var pkgs []*listed
	var main *listed
	for dec := json.NewDecoder(bytes.NewReader(list)); dec.More(); {
		p := &listed{}
		if err := dec.Decode(p); err != nil {
			return nil, fmt.Errorf("go list %s: %w", pattern, err)
		}
		isMain := p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") && p.ForTest == ""
		if opt.Program {
			isMain = !p.DepOnly
		}
		if isMain {
			if main != nil {
				return nil, fmt.Errorf("%s names more than one %s", pattern, binary)
			}
			main = p
		}
		pkgs = append(pkgs, p)
	}
	if main == nil || opt.Program && main.Name != "main" {
		if opt.Program {
			return nil, fmt.Errorf("%s is no program: name one main package", pattern)
		}
		return nil, fmt.Errorf("%s has no test binary: name one package that has tests", pattern)
	}
	b.GODEBUG = main.DefaultGODEBUG
	in := map[string]bool{}
	for _, id := range main.Deps {
		in[id] = true
	}
	if opt.Program {
		in[main.ImportPath] = true
	}
	target := strings.TrimSuffix(main.ImportPath, ".test")
	b.Target = target
	var outside []string
	for _, p := range pkgs {
		if path, _, _ := strings.Cut(p.ImportPath, " "); path == target {
			outside = p.XTestEmbedPatterns
		}
	}
	for _, p := range pkgs {
		if !in[p.ImportPath] {
			continue
		}
		if p.Error != nil {
			return nil, fmt.Errorf("list %s: %s", p.ImportPath, strings.TrimPrefix(p.Error.Pos+": "+p.Error.Err, ": "))
		}
		pkg := convert(p, modcache, b.Env)
		if p.ForTest == target && pkg.Path == target+"_test" {
			pkg.Patterns = slices.Concat(pkg.Patterns, outside)
		}
		if pkg.Own && pkg.Path == target && pkg.Name == "main" {
			// The compiler builds every package of the program by this profile, those of Go too.
			profile, err := os.ReadFile(filepath.Join(p.Dir, Profile))
			if err == nil {
				b.Env[Profile] = fmt.Sprintf("%x", sha256.Sum256(profile))
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		b.Packages = append(b.Packages, pkg)
		if p.ForTest == target && (pkg.Path == target || pkg.Path == target+"_test") {
			b.Tests = append(b.Tests, pkg)
		}
	}
	if len(b.Tests) == 0 && !opt.Program {
		return nil, fmt.Errorf("%s has no test package in its binary", pattern)
	}
	return b, nil
}

// settle asks the go command for its settings and, with more flags, for these packages and all that they import. It gives a Binary that has no packages
// yet, the begin of the directory of each package of another module, and what the go command listed.
func settle(ctx context.Context, dir string, opt Options, more []string, patterns ...string) (*Binary, string, []byte, error) {
	args := append([]string{"list", "-e", "-deps", "-json=" + fields()}, more...)
	if len(opt.Tags) > 0 {
		args = append(args, "-tags="+strings.Join(opt.Tags, ","))
	}
	if opt.Race {
		args = append(args, "-race")
	}
	var settings, unlisted, list []byte
	var envErr, unlistedErr, listErr error
	var wg sync.WaitGroup
	wg.Go(func() { settings, envErr = goCommand(ctx, dir, opt.Env, "env", "-json") })
	wg.Go(func() {
		unlisted, unlistedErr = goCommand(ctx, dir, opt.Env, append([]string{"env", "-json"}, Unlisted...)...)
	})
	wg.Go(func() { list, listErr = goCommand(ctx, dir, opt.Env, append(append(args, "--"), patterns...)...) })
	wg.Wait()
	if err := errors.Join(envErr, unlistedErr, listErr); err != nil {
		return nil, "", nil, err
	}
	b := &Binary{Tags: opt.Tags, Race: opt.Race}
	if err := json.Unmarshal(settings, &b.Env); err != nil {
		return nil, "", nil, fmt.Errorf("go env: %w", err)
	}
	var further map[string]string
	err := json.Unmarshal(unlisted, &further)
	if err != nil {
		return nil, "", nil, fmt.Errorf("go env: %w", err)
	}
	for _, name := range Unlisted {
		if value := cmp.Or(further[name], os.Getenv(name)); value != "" {
			b.Env[name] = value
		}
	}
	if b.Workspace, err = workspaceLines(b.Env["GOWORK"]); err != nil {
		return nil, "", nil, err
	}
	if b.Versions, err = versionFiles(b.Env["GOWORK"], b.Env["GOMOD"]); err != nil {
		return nil, "", nil, err
	}
	b.GOROOT, b.GCCFlags = b.Env["GOROOT"], strings.Fields(b.Env["GOGCCFLAGS"])
	modcache := b.Env["GOMODCACHE"] + string(filepath.Separator)
	for _, name := range places {
		delete(b.Env, name)
	}
	for _, flag := range strings.Fields(b.Env["GOFLAGS"]) {
		if !knownGoFlags.MatchString(flag) && b.Unknown == "" {
			b.Unknown = "GOFLAGS holds " + flag + ", and testkeys does not know what it brings into the binary"
		}
	}
	return b, modcache, list, nil
}

// Compiled lists what the compiler takes for these packages by themselves, without tests and without a program: them and all that they import. It holds
// also those that the go command can't take in, as far as it knows them.
func Compiled(ctx context.Context, dir string, packages []string, opt Options) (*Binary, error) {
	b, modcache, list, err := settle(ctx, dir, opt, nil, packages...)
	if err != nil {
		return nil, err
	}
	for dec := json.NewDecoder(bytes.NewReader(list)); dec.More(); {
		p := &listed{}
		if err := dec.Decode(p); err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		b.Packages = append(b.Packages, convert(p, modcache, b.Env))
	}
	return b, nil
}

func convert(p *listed, modcache string, env map[string]string) *Package {
	pkg := &Package{ID: p.ImportPath, Name: p.Name, Dir: p.Dir, Std: p.Standard, Imports: map[string]string{}}
	pkg.Own = !p.Standard && !strings.HasPrefix(p.Dir, modcache)
	pkg.Path, _, _ = strings.Cut(p.ImportPath, " ")
	pkg.Ignored = append(slices.Clone(p.IgnoredGoFiles), p.IgnoredOtherFiles...)
	for _, f := range p.CgoFiles {
		pkg.CgoFiles = append(pkg.CgoFiles, filepath.Join(p.Dir, f))
	}
	for _, f := range p.GoFiles {
		pkg.GoFiles = append(pkg.GoFiles, filepath.Join(p.Dir, f))
	}
	pkg.GoFiles = append(pkg.GoFiles, pkg.CgoFiles...)
	compiled := slices.Concat(p.CgoFiles, p.SFiles, p.CFiles, p.CXXFiles, p.MFiles, p.FFiles, p.SysoFiles, p.SwigFiles, p.SwigCXXFiles)
	for _, f := range slices.Concat(compiled[len(p.CgoFiles):], p.HFiles) {
		pkg.Others = append(pkg.Others, filepath.Join(p.Dir, f))
	}
	for _, f := range slices.Concat(p.EmbedFiles, p.TestEmbedFiles) {
		pkg.Embeds = append(pkg.Embeds, filepath.ToSlash(f))
	}
	pkg.Patterns = slices.Concat(p.EmbedPatterns, p.TestEmbedPatterns)
	slices.Sort(pkg.Embeds)
	pkg.Embeds = slices.Compact(pkg.Embeds)
	for _, imp := range p.Imports {
		pkg.Imports[imp] = imp
	}
	for from, to := range p.ImportMap {
		pkg.Imports[from] = to
	}
	delete(pkg.Imports, "C")
	if len(p.CgoFiles) > 0 && p.ImportPath != "runtime/cgo" {
		pkg.Imports["runtime/cgo"], pkg.Imports["syscall"] = "runtime/cgo", "syscall"
	}
	if m := p.Module; m != nil {
		pkg.GoVersion, pkg.Module, pkg.Root = m.GoVersion, m.String(), m.Dir
		if m.Replace != nil {
			pkg.Module += " => " + m.Replace.String()
		}
	}
	pkg.CPPFlags, pkg.CFlags, pkg.CXXFlags = p.CgoCPPFLAGS, p.CgoCFLAGS, p.CgoCXXFLAGS
	if pkg.Own && len(compiled) > 0 {
		pkg.Unknown = pkg.Path + " compiles " + compiled[0] + ", and testkeys follows Go code alone"
	} else if len(p.CgoFiles) > 0 {
		pkg.Unknown = outsideFlag(pkg, p, env)
	}
	return pkg
}

var selfContained = regexp.MustCompile(`^-(D.*|U\w+|O\w?|g\w*|std=[\w+]+|W[a-z][\w=+-]*|[fm][a-z][\w=+-]*|pthread|l(c|m|dl|pthread|rt|util|resolv))$`)

func outsideFlag(pkg *Package, p *listed, env map[string]string) string {
	var flags []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if strings.HasPrefix(name, "CGO_") && strings.HasSuffix(name, "FLAGS") {
			flags = append(flags, strings.Fields(env[name])...)
		}
	}
	if !p.Standard {
		flags = slices.Concat(flags, p.CgoCFLAGS, p.CgoCPPFLAGS, p.CgoCXXFLAGS, p.CgoFFLAGS, p.CgoLDFLAGS, p.CgoPkgConfig)
	}
	for _, flag := range flags {
		dir, isDir := includeDir(flag, p.Dir)
		if isDir && p.Module != nil && strings.HasPrefix(dir+string(filepath.Separator), p.Module.Dir+string(filepath.Separator)) || selfContained.MatchString(flag) && !strings.HasPrefix(flag, "-fuse-ld=") {
			continue
		}
		return pkg.Path + " builds its C code with " + flag + ", which can bring in what is outside its module"
	}
	return ""
}

func includeDir(flag, pkgDir string) (string, bool) {
	dir, ok := strings.CutPrefix(flag, "-I")
	if !ok {
		return "", false
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(pkgDir, dir)
	}
	return filepath.Clean(dir), true
}

func goCommand(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	// The list of a large program is much memory for a short time. Collecting it less often saves a fifth of the processor time, and
	// a GOGC of the caller wins.
	cmd.Env = append(append(append([]string{"GOGC=400"}, os.Environ()...), "GOTOOLCHAIN=local"), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ModuleFiles are the files of a checkout that say which version of each module its workspace links: the
// workspace file, the go.mod of each module it uses, and the checksums beside them, as slash paths.
func ModuleFiles(root string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		return nil, err
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		return nil, err
	}
	out := []string{"go.work"}
	sums := []string{"go.work.sum"}
	for _, use := range work.Use {
		dir := path.Clean(filepath.ToSlash(use.Path))
		out, sums = append(out, path.Join(dir, "go.mod")), append(sums, path.Join(dir, "go.sum"))
	}
	for _, sum := range sums {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(sum))); err == nil {
			out = append(out, sum)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return out, nil
}

// versionFiles are the files that decide which version of each module a build links, for what the go
// command says in GOWORK and GOMOD: the workspace file, the go.mod of each module that it uses and of each
// directory that stands for a module, and the checksums and the lists of vendored modules beside them. A
// module of the workspace can decide a version though no package of the build is from it. One that is not
// there is named as well, because it can come.
func versionFiles(gowork, gomod string) ([]string, error) {
	var out, mains []string
	local := func(base string, replaces []*modfile.Replace) {
		for _, r := range replaces {
			if r.New.Version != "" {
				continue
			}
			dir := filepath.FromSlash(r.New.Path)
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(base, dir)
			}
			out = append(out, filepath.Join(dir, "go.mod"))
		}
	}
	if gowork != "" && gowork != "off" {
		raw, err := os.ReadFile(gowork)
		if err != nil {
			return nil, err
		}
		work, err := modfile.ParseWork(gowork, raw, nil)
		if err != nil {
			return nil, err
		}
		base := filepath.Dir(gowork)
		out = append(out, gowork, strings.TrimSuffix(gowork, ".work")+".work.sum", filepath.Join(base, "vendor", "modules.txt"))
		local(base, work.Replace)
		for _, use := range work.Use {
			dir := filepath.FromSlash(use.Path)
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(base, dir)
			}
			mains = append(mains, filepath.Join(dir, "go.mod"))
		}
	} else if gomod != "" && gomod != os.DevNull {
		mains = append(mains, gomod)
	}
	for _, file := range mains {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		mod, err := modfile.Parse(file, raw, nil)
		if err != nil {
			return nil, err
		}
		base := filepath.Dir(file)
		out = append(out, file, filepath.Join(base, "go.sum"), filepath.Join(base, "vendor", "modules.txt"))
		local(base, mod.Replace)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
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
