// Package instrument generates the store audit's tagged module sources and pinned NATS observation.
//
// The generated sources record which original expression made each store request. Go still
// evaluates every value and every branch: the package adds positions, adapters and activations
// around the original expressions, and models no execution. Original obligations and their public
// keys come from the semantic index alone.
//
// Each original call that can lead to a request gets a compiler line directive with a line of its
// own past the end of its file, so a runtime frame names one original call even where the
// original line holds several. The map of each root relates those lines to the original sources.
// The observed NATS root keeps native request behavior and original positions while recording
// candidate-specific enqueue receipts. Untagged builds use original module and dependency sources.
package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	buildTag = "storeaudit"

	// PositionRoot starts the file name of every generated position. It is absolute, so the
	// checkout, the sandbox and -trimpath leave it unchanged.
	PositionRoot = "/storeaudit.generated/"
	// AdapterFile is the file that each rewritten package gains.
	AdapterFile = "storeaudit_generated.go"
	// BindingFile is the one file that the recorder's package gains, relative to the module.
	BindingFile = "internal/siterecord/storeaudit_binding.go"
)

// Config names the original module, the roots to generate and their verified semantic index.
type Config struct {
	ModuleDir  string
	ModulePath string
	Roots      []string
	Index      *register.Index
	// Env is the environment of the go command that lists the sources: the caller's declared SDK
	// and module proxy, never an ambient one.
	Env []string
}

// File is one generated source, relative to the module.
type File struct {
	Path string
	Data []byte
}

// Output holds the generated sources and one map for each root.
type Output struct {
	Files []File
	Maps  []register.GeneratedMap
	// Inputs are the original sources that the generated ones replace.
	Inputs []register.Input

	bindings []binding
	prelink  string
}

type binding struct {
	path   string
	render func(prelink string) []byte
}

// Transform typechecks the original tagged sources of the roots and generates their instrumented
// replacements. The output is unbound: Bind gives it the identity of its build inputs, which
// themselves cover the unbound maps.
func Transform(config Config) (*Output, error) {
	switch {
	case config.ModuleDir == "" || config.ModulePath == "":
		return nil, errors.New("instrument: the module directory and path are required")
	case len(config.Roots) == 0:
		return nil, errors.New("instrument: no root to generate")
	case config.Index == nil || config.Index.Version != register.IndexVersion:
		return nil, fmt.Errorf("instrument: a semantic index of version %s is required", register.IndexVersion)
	}
	for _, root := range config.Roots {
		if !slices.ContainsFunc(config.Index.Roots, func(held register.RootDescriptor) bool { return held.Root == root }) {
			return nil, fmt.Errorf("instrument: the semantic index does not describe root %s", root)
		}
	}
	p, err := load(config)
	if err != nil {
		return nil, err
	}
	return generate(config, p)
}

func generate(config Config, p *program) (*Output, error) {
	c := newCensus(config, p)
	for _, pkg := range p.packages {
		if pkg.path == c.recorder() {
			continue
		}
		if err := c.read(pkg); err != nil {
			return nil, err
		}
	}
	if err := c.verify(); err != nil {
		return nil, err
	}
	c.reach()
	c.mark()
	g := newGenerator(c)
	g.promotions()
	for _, own := range c.callables {
		if err := g.rewrite(own); err != nil {
			return nil, err
		}
	}
	return g.output()
}

func (c *census) verify() error {
	selected := map[string]bool{}
	for _, pkg := range c.program.packages {
		for _, file := range pkg.files {
			selected[file.path] = true
		}
	}
	held := map[register.Origin]bool{}
	for _, own := range c.callables {
		for _, app := range own.calls {
			held[app.source.Origin] = true
		}
		for _, value := range own.values {
			held[value.source.Origin] = true
		}
	}
	for _, origins := range []map[register.Origin]bool{c.sites, c.entries} {
		for origin := range origins {
			if selected[origin.Path] && !held[origin] {
				return fmt.Errorf("instrument: the semantic index names no call or callable value at %s:%d:%d", origin.Path, origin.Line, origin.Column)
			}
		}
	}
	return nil
}

// Bind gives the output its canonical pre-link identity.
func (out *Output) Bind(prelink string) error {
	if prelink == "" {
		return errors.New("instrument: the pre-link identity is empty")
	}
	if out.prelink != "" {
		return errors.New("instrument: the output already has a pre-link identity")
	}
	out.prelink = prelink
	for i := range out.Maps {
		out.Maps[i].Prelink = prelink
	}
	for _, bound := range out.bindings {
		out.Files = append(out.Files, File{Path: bound.path, Data: bound.render(prelink)})
	}
	slices.SortFunc(out.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

// WriteOutput writes a bound output's sources under directory and replaces no file.
func WriteOutput(directory string, output *Output) error {
	if output == nil || output.prelink == "" {
		return errors.New("instrument: the output has no pre-link identity")
	}
	for _, file := range output.Files {
		path := filepath.Join(directory, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("instrument: write %s: %w", file.Path, err)
		}
		written, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("instrument: write %s: %w", file.Path, err)
		}
		_, err = written.Write(file.Data)
		if err := errors.Join(err, written.Close()); err != nil {
			return fmt.Errorf("instrument: write %s: %w", file.Path, err)
		}
	}
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
