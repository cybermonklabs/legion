package instrument

import (
	"cmp"
	"fmt"
	"go/parser"
	"go/token"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func (g *generator) output() (*Output, error) {
	c, out, names := g.census, &Output{}, g.census.program.names()
	for _, pkg := range c.program.packages {
		if pkg.path == c.recorder() {
			continue
		}
		for _, file := range pkg.files {
			file.imported(c.recorder())
			data, err := file.render(names)
			if err != nil {
				return nil, err
			}
			if err := parses(file.path, data); err != nil {
				return nil, err
			}
			out.Files = append(out.Files, File{Path: file.path, Data: data})
			out.Inputs = append(out.Inputs, register.Input{Path: file.path, SHA256: digest(file.data)})
		}
		for _, file := range pkg.excluded {
			out.Files = append(out.Files, file)
			out.Inputs = append(out.Inputs, register.Input{Path: file.Path, SHA256: digest(file.Data)})
		}
		held := g.adapters[pkg]
		if err := parses(held.path, held.render(names, c.recorder(), "")); err != nil {
			return nil, err
		}
		out.bindings = append(out.bindings, binding{path: held.path, render: func(prelink string) []byte {
			return held.render(names, c.recorder(), prelink)
		}})
	}
	if err := parses(BindingFile, g.relays.renderBinding(names, "")); err != nil {
		return nil, err
	}
	out.bindings = append(out.bindings, binding{path: BindingFile, render: func(prelink string) []byte {
		return g.relays.renderBinding(names, prelink)
	}})
	slices.SortFunc(out.Inputs, func(a, b register.Input) int { return strings.Compare(a.Path, b.Path) })
	for own := range g.entered {
		row := register.GeneratedEntry{ID: g.entry(own), Source: own.source, Signature: signatureText(own.signature)}
		if own.line != 0 {
			row.Position = at(own.file, own.line)
		}
		g.entries = append(g.entries, inPackage[register.GeneratedEntry]{own.pkg.path, row})
	}
	roots := slices.Clone(c.config.Roots)
	slices.Sort(roots)
	for _, root := range roots {
		out.Maps = append(out.Maps, g.root(root))
	}
	return out, nil
}

func parses(path string, data []byte) error {
	if _, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution); err != nil {
		return fmt.Errorf("instrument: the generated %s does not parse: %w", path, err)
	}
	return nil
}

func (g *generator) root(root string) register.GeneratedMap {
	out := register.GeneratedMap{Version: register.GeneratedMapVersion, Root: root}
	closure := g.census.program.closures[root]
	wiring := map[register.Source][]register.Source{}
	for _, described := range g.census.config.Index.Roots {
		if described.Root == root {
			for _, binding := range described.Interfaces {
				wiring[binding.Method] = binding.Implementations
			}
		}
	}
	out.Entries = rows(closure, g.entries)
	out.Applications = rows(closure, g.applications)
	out.Origins = rows(closure, g.origins)
	for i := range out.Applications {
		if g.dispatched[out.Applications[i].ID] {
			out.Applications[i].Implementations = wiring[out.Applications[i].Target]
		}
	}
	for _, call := range g.census.program.objectCalls {
		if closure[call.Package] {
			out.NativeCalls = append(out.NativeCalls, call)
		}
	}
	slices.SortFunc(out.Entries, func(a, b register.GeneratedEntry) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(out.Applications, func(a, b register.GeneratedApplication) int {
		return cmp.Or(strings.Compare(a.Position.File, b.Position.File), cmp.Compare(a.Position.Line, b.Position.Line))
	})
	slices.SortFunc(out.Origins, func(a, b register.GeneratedOrigin) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func rows[T any](closure map[string]bool, held []inPackage[T]) []T {
	var out []T
	for _, row := range held {
		if closure[row.pkg] {
			out = append(out, row.row)
		}
	}
	return out
}
