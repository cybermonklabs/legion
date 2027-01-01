// Package analysis gives other tools testkeys' analysis of one Go test binary, in the form that a
// record of a run needs: what each declaration is to a run that executed it (keys.Use), and what
// every test of the binary depends on whatever it executes.
package analysis

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// Use is one declaration of the binary's own packages.
type Use = keys.Use

// Place is where a declaration stands.
type Place = keys.Place

// Start is one package of the binary with what it runs before the first test.
type Start = keys.Start

// Package is one package of the binary.
type Package = golist.Package

// Format names the encoding and the meaning of a Binary.
const Format = "go-analysis/v7"

// Options are how the test binary is built, and where the analysis of its packages is kept.
type Options struct {
	Tags []string
	Race bool
	// Env adds variables to the go command's environment.
	Env []string
	// Store is a directory, or empty to keep nothing.
	Store string
	// Settings are what else decides how the binary is built, such as a file of a build system.
	Settings []string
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

// PathOf is the import path in what Name gives.
func PathOf(name string) string {
	path, _, _ := strings.Cut(name, "[")
	return path
}

// Binary is the analysis of one test binary. Path is the import path of the package under test, and Name
// what Options.Name gives for it.
//
// Unknown says why nothing here can be trusted. Tests are the top-level tests, fuzz targets and
// examples that a plain go test runs. Build hashes the toolchain, its settings and the version of
// each module, and Order what fixes when each package's initialization runs.
type Binary struct {
	Format  string   `json:"format"`
	Path    string   `json:"path"`
	Name    string   `json:"name"`
	Unknown string   `json:"unknown,omitempty"`
	Tests   []string `json:"tests"`
	Build   string   `json:"build"`
	Order   string   `json:"order"`
	Uses    []Use    `json:"uses"`
	// Turns are Tests in the order of the source, and Parallel those of them that nothing keeps from running beside each
	// other. Whoever runs the tests fills them in.
	Turns    []string          `json:"turns,omitempty"`
	Parallel []string          `json:"parallel,omitempty"`
	Keys     map[string]string `json:"keys"`
	// Dirs are the directories of the packages in which Uses stand, by the packages' paths.
	Dirs map[string]string `json:"dirs"`
	// Sources hashes every file that the go command hashes for the binary (Bytes).
	Sources  string            `json:"sources"`
	Closed   map[string]string `json:"-"`
	Packages []*golist.Package `json:"-"`
	Stats    keys.Stats        `json:"-"`
	// Versions are the files that decide which version of each module the binary links, there or not. And
	// Repository is a directory of the repository whose list of files the analysis looked through, or empty.
	Versions   []string `json:"-"`
	Repository string   `json:"-"`
	// Recorder names the programs that built the recorded binary that goes with this, where there is one.
	Recorder string `json:"recorder,omitempty"`
	// Paths are the directories with which the paths in the recorded binary begin, and Entry names a package outside Uses
	// that reads the field Entry of a runtime.Frame, where there is one.
	Paths string `json:"paths,omitempty"`
	Entry string `json:"entry,omitempty"`
	// Unmarked are the declarations that run without a mark in that binary, and Sum is the hash of its file.
	Unmarked []string `json:"unmarked,omitempty"`
	Sum      string   `json:"sum,omitempty"`
	// Settings and Inits are the lines that Build and Order hash, for a person who asks what moved.
	Settings []string `json:"settings"`
	Inits    []string `json:"inits"`
	// Starts are what Inits say, for a program.
	Starts []Start `json:"starts"`
}

// Load analyses the test binary of the package that pattern names, from dir.
func Load(ctx context.Context, dir, pattern string, o Options) (*Binary, error) {
	listed, err := golist.Load(ctx, dir, pattern, golist.Options{Tags: o.Tags, Race: o.Race, Env: o.Env})
	if err != nil {
		return nil, err
	}
	kept, err := store.Open(o.Store)
	if err != nil {
		return nil, err
	}
	version, err := keys.AnalyserVersion()
	if err != nil {
		return nil, err
	}
	engine := &keys.Engine{Store: kept, Analyser: version, Settings: o.Settings, NeedGraph: true}
	res, err := engine.Run(ctx, listed)
	if err != nil {
		return nil, err
	}
	b := &Binary{Format: Format, Path: listed.Target, Name: o.Name(listed.Target), Packages: listed.Packages, Stats: res.Stats, Versions: listed.Versions, Repository: res.Repository, Sources: res.Sources, Keys: map[string]string{}, Dirs: map[string]string{}}
	for _, p := range listed.Packages {
		if p.Own {
			b.Dirs[p.Path] = p.Dir
		}
	}
	if res.Graph == nil {
		return nil, fmt.Errorf("%s: the analysis gave no graph", pattern)
	}
	for _, t := range res.Tests {
		b.Unknown = cmp.Or(b.Unknown, t.Unknown)
		b.Keys[t.Name] = t.Key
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
	b.Settings, b.Inits, b.Starts = res.Graph.Settings(), res.Graph.InitOrder(), res.Graph.Starts()
	b.Build = store.Key(append([]string{"go-build/v2"}, b.Settings...)...)
	b.Order = store.Key(append([]string{"go-order/v1"}, b.Inits...)...)
	b.Uses, b.Closed = res.Graph.Uses(), res.Graph.DeclKeys()
	return b, nil
}

// Digest covers everything that an answer about the binary can say, so while it is the same, so is each of
// them.
func (b *Binary) Digest() string {
	parts := append([]string{Format, b.Unknown, b.Build, b.Order, strconv.Itoa(len(b.Tests))}, b.Tests...)
	for _, u := range b.Uses {
		parts = append(parts, u.ID, u.Code, u.Place.Key())
	}
	return store.Key(parts...)
}

// Bytes covers all that the bytes of the binary depend on but the directories that they name, which Paths are. The go command puts
// a hash of each file into them, so they are other ones after an edit of a comment, and Digest is not.
func (b *Binary) Bytes() string { return store.Key(b.Digest(), b.Sources) }

// Unlisted are the variables that change these bytes and that go env does not list.
var Unlisted = golist.Unlisted

// Version is the hash of the running program, which an analysis by another program is never mixed with.
func Version() (string, error) { return keys.AnalyserVersion() }

// RepositoryNames hashes the names of the files that the repository around dir tracks. The analysis looks
// through them for a file that an include of C or assembly code could find.
func RepositoryNames(ctx context.Context, dir string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "--full-name", "-z", "--", ":/").Output()
	if err != nil {
		return "", err
	}
	return store.Key(string(out)), nil
}

// Closure lists the declarations that these reach by mention, themselves among them, by their place in uses.
func Closure(uses []Use, from ...int32) []int32 { return keys.Closure(uses, from...) }

// Write encodes b to a file.
func (b *Binary) Write(path string) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// Read decodes a file that Write made.
func Read(path string) (*Binary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b Binary
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if b.Format != Format {
		return nil, fmt.Errorf("%s is not of the format %q", path, Format)
	}
	return &b, nil
}

// Preamble is the C code that stands in a Go file.
func Preamble(src []byte) ([]byte, error) { return keys.Preamble(src) }

// Includes lists what the C compiler reads for a source file besides that file. command is the compiler with its flags. Of a Go
// file it compiles text, which is its Preamble.
func Includes(command []string, language, file string, text []byte) ([]string, error) {
	return keys.Includes(command, language, file, text)
}
