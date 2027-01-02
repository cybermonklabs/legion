// Package analysis gives other tools testkeys' analysis of one Go test binary, in the form that a
// record of a run needs: what each declaration is to a run that executed it (keys.Use), and what
// every test of the binary depends on whatever it executes.
package analysis

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// Use is one declaration of the binary's own packages.
type Use = keys.Use

// Place is where a declaration stands.
type Place = keys.Place

// Package is one package of the binary.
type Package = golist.Package

// Options are how the test binary is built, and where the analysis of its packages is kept.
type Options struct {
	Tags []string
	Race bool
	// Program says that the pattern names a main package, and that its program is what is built, and not its tests.
	Program bool
	// Env adds variables to the go command's environment.
	Env []string
	// Store is a directory, or empty to keep nothing.
	Store string
	// Settings are what else decides how the binary is built, such as a file of a build system.
	Settings []string
	// Listed hears of the packages as soon as the go command has listed them, which is long before they are analysed. The Binary that it
	// gets has its Path and its Packages alone.
	Listed func(*Binary)
}

// Name names the test binary of a package as it is built: the package's import path, and after it, where
// there are any, the build tags and the race detector, as in "example.com/p[race,tags=a,b]". Two builds
// of one package have different answers to the same question, so a question has to say which it means.
func (o Options) Name(path string) string {
	var how []string
	if o.Race {
		how = append(how, "race")
	}
	if len(o.Tags) > 0 {
		how = append(how, "tags="+strings.Join(o.Tags, ","))
	}
	if len(how) == 0 {
		return path
	}
	return path + "[" + strings.Join(how, ",") + "]"
}

// Binary is the analysis of one test binary. Path is the import path of the package under test.
//
// Unknown says why nothing here can be trusted. Tests are the top-level tests, fuzz targets and
// examples that a plain go test runs. Build hashes the toolchain, its settings and the version of
// each module.
type Binary struct {
	Path string
	// Program says that this is the package's own program, and not the binary of its tests.
	Program  bool
	Unknown  string
	Tests    []string
	Build    string
	Uses     []Use
	Packages []*golist.Package
	Stats    keys.Stats
	// Versions are the files that decide which version of each module the binary links, there or not. And
	// Repository is a directory of the repository whose list of files the analysis looked through, or empty.
	Versions   []string
	Repository string
	// Included are the names of C and assembly files that outside code includes and for which it looked there: the analysis holds only
	// where no file of the repository can stand in for one (StandsIn).
	Included []string
}

// Version names the running program by its bytes, so that what an earlier one left is not taken for its own.
func Version() (string, error) { return keys.AnalyserVersion() }

// Compiled says what the compiler takes for these packages by themselves, without their tests: a Binary with its Packages and Versions alone.
func Compiled(ctx context.Context, dir string, packages []string, o Options) (*Binary, error) {
	listed, err := golist.Compiled(ctx, dir, packages, golist.Options{Tags: o.Tags, Race: o.Race, Env: o.Env})
	if err != nil {
		return nil, err
	}
	return &Binary{Packages: listed.Packages, Versions: listed.Versions}, nil
}

// Load analyses the test binary of the package that pattern names, from dir, or the package's own program.
func Load(ctx context.Context, dir, pattern string, o Options) (*Binary, error) {
	listed, err := golist.Load(ctx, dir, pattern, golist.Options{Tags: o.Tags, Race: o.Race, Env: o.Env, Program: o.Program})
	if err != nil {
		return nil, err
	}
	if o.Listed != nil {
		o.Listed(&Binary{Path: listed.Target, Program: o.Program, Packages: listed.Packages})
	}
	kept, err := store.Open(o.Store)
	if err != nil {
		return nil, err
	}
	version, err := keys.AnalyserVersion()
	if err != nil {
		return nil, err
	}
	engine := &keys.Engine{Store: kept, Analyser: version, Settings: o.Settings}
	res, err := engine.Run(ctx, listed)
	if err != nil {
		return nil, err
	}
	b := &Binary{
		Path: listed.Target, Program: o.Program, Unknown: res.Graph.Unknown(), Build: store.Key(append([]string{"go-build/v2"}, res.Graph.Settings()...)...), Uses: res.Graph.Uses(),
		Packages: listed.Packages, Stats: res.Stats, Versions: listed.Versions, Repository: res.Repository, Included: res.Included,
	}
	for _, s := range res.Summaries {
		for _, p := range listed.Tests {
			if s.Path == p.Path {
				b.Tests = append(b.Tests, s.Tests...)
			}
		}
	}
	slices.Sort(b.Tests)
	b.Tests = slices.Compact(b.Tests)
	return b, nil
}

// Unlisted are the variables that change a program and that go env does not list.
var Unlisted = golist.Unlisted

// Profile is the file beside a main package that is tested by which the compiler builds the whole program. Build covers what it holds.
const Profile = golist.Profile

// StandsIn looks in the repository of a directory for a file that one of these includes could name, and gives both.
func StandsIn(ctx context.Context, dir string, names []string) (name, file string, err error) {
	return keys.StandsIn(ctx, dir, names)
}

// Closure lists the declarations that these reach by mention, themselves among them, by their place in uses.
func Closure(uses []Use, from ...int32) []int32 { return keys.Closure(uses, from...) }
