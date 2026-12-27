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

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// Use is one declaration of the binary's own packages.
type Use = keys.Use

// Format names the encoding and the meaning of a Binary.
const Format = "go-analysis/v1"

// Options are how the test binary is built, and where the analysis of its packages is kept.
type Options struct {
	Tags []string
	Race bool
	// Store is a directory, or empty to keep nothing.
	Store string
	// Settings are what else decides how the binary is built, such as a file of a build system.
	Settings []string
}

// Binary is the analysis of one test binary.
//
// Unknown says why nothing here can be trusted. Tests are the top-level tests, fuzz targets and
// examples that a plain go test runs. Build hashes the toolchain, its settings and the version of
// each module, and Order what fixes when each package's initialization runs.
type Binary struct {
	Format   string            `json:"format"`
	Path     string            `json:"path"`
	Unknown  string            `json:"unknown,omitempty"`
	Tests    []string          `json:"tests"`
	Build    string            `json:"build"`
	Order    string            `json:"order"`
	Uses     []Use             `json:"uses"`
	Keys     map[string]string `json:"keys"`
	Closed   map[string]string `json:"-"`
	Packages []*golist.Package `json:"-"`
	Stats    keys.Stats        `json:"-"`
	// Settings and Inits are the lines that Build and Order hash, for a person who asks what moved.
	Settings []string `json:"settings"`
	Inits    []string `json:"inits"`
}

// Load analyses the test binary of the package that pattern names, from dir.
func Load(ctx context.Context, dir, pattern string, o Options) (*Binary, error) {
	listed, err := golist.Load(ctx, dir, pattern, golist.Options{Tags: o.Tags, Race: o.Race})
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
	b := &Binary{Format: Format, Path: listed.Target, Packages: listed.Packages, Stats: res.Stats, Keys: map[string]string{}}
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
	b.Settings, b.Inits = res.Graph.Settings(), res.Graph.InitOrder()
	b.Build = store.Key(append([]string{"go-build/v2"}, b.Settings...)...)
	b.Order = store.Key(append([]string{"go-order/v1"}, b.Inits...)...)
	b.Uses, b.Closed = res.Graph.Uses(), res.Graph.DeclKeys()
	return b, nil
}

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

// Closure lists the declarations that one reaches by mention, by their place in uses.
func Closure(uses []Use, from int32) []int32 { return keys.Closure(uses, from) }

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
