package keys

import (
	"fmt"
	"sort"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// Graph is the declarations of the repository's own packages in one test binary, in the order of their IDs.
type Graph struct {
	decls    []*summary.Decl
	byID     map[string]int32
	pathOf   map[string]string
	refs     [][]int32
	settings []string
	unknown  string
}

// NewGraph resolves the summaries of a binary's own packages. unknown, when set, says why nothing about the binary can be trusted, for a
// reason that no summary gives.
func NewGraph(sums []*summary.Summary, settings []string, unknown string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, pathOf: map[string]string{}, settings: settings, unknown: unknown}
	for _, s := range sums {
		if s.Unknown != "" && g.unknown == "" {
			g.unknown = s.Unknown
		}
		for i := range s.Decls {
			g.decls = append(g.decls, &s.Decls[i])
			g.pathOf[s.Decls[i].ID] = s.Path
		}
	}
	sort.Slice(g.decls, func(i, j int) bool { return g.decls[i].ID < g.decls[j].ID })
	for i, d := range g.decls {
		if _, twice := g.byID[d.ID]; twice {
			return nil, fmt.Errorf("two declarations have the ID %s", d.ID)
		}
		g.byID[d.ID] = int32(i)
	}
	g.refs = make([][]int32, len(g.decls))
	for i, d := range g.decls {
		for _, ref := range d.Refs {
			j, ok := g.byID[ref]
			if !ok && g.unknown == "" {
				g.unknown = d.ID + " mentions " + ref + ", which no package of the binary declares"
			} else if ok {
				g.refs[i] = append(g.refs[i], j)
			}
		}
	}
	return g, nil
}
