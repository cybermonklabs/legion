package keys

import (
	"slices"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// Use is one declaration as a run that executed it depends on it.
//
// Code is what the declaration is to such a run: its own source, and of each declaration it
// mentions the part that shows without running it. Of a type that is its definition, with the
// names and signatures of its methods and all this says of the types it is made of; of a constant
// its value; of a variable its initializer; of a function its signature. The body of a function it
// mentions is left out, because a run that executes that body has the function among what it
// executed.
//
// Refs are the declarations it mentions, Vars those of them that are variables, and Writes the
// variables its code writes, by their place in the table.
//
// Runs says that every process of the binary executes it before any test, and Takes that its caller
// hands it a value. Var says that it is a variable.
type Use struct {
	ID     string  `json:"id"`
	Code   string  `json:"code"`
	Refs   []int32 `json:"refs,omitempty"`
	Vars   []int32 `json:"vars,omitempty"`
	Writes []int32 `json:"writes,omitempty"`
	Runs   bool    `json:"runs,omitempty"`
	Takes  bool    `json:"takes,omitempty"`
	Var    bool    `json:"var,omitempty"`
}

const codeFormat = "go-code/v1"

// Uses lists every declaration of the binary's own packages, in the order of their IDs.
func (g *Graph) Uses() []Use {
	edges := make([][]int32, len(g.decls))
	for i, d := range g.decls {
		switch d.Kind {
		case "func", "method", "init":
			for _, ref := range d.SigRefs {
				if j, ok := g.byID[ref]; ok {
					edges[i] = append(edges[i], j)
				}
			}
		default:
			for _, j := range g.refs[i] {
				if g.decls[j].Kind != "var" {
					edges[i] = append(edges[i], j)
				}
			}
		}
	}
	shown := g.closedKeys("go-shown/v1", func(i int32) string {
		if d := g.decls[i]; d.Sig != "" {
			return d.Sig
		}
		return g.decls[i].Local
	}, edges)
	out := make([]Use, len(g.decls))
	for i, d := range g.decls {
		u := Use{ID: d.ID, Refs: g.refs[i], Writes: g.writes[i], Runs: d.Runs, Takes: d.Takes, Var: d.Kind == "var"}
		parts := []string{codeFormat, d.ID, d.Local}
		for _, j := range g.refs[i] {
			parts = append(parts, g.decls[j].ID, shown[j])
			if g.decls[j].Kind == "var" {
				u.Vars = append(u.Vars, j)
			}
		}
		u.Code = store.Key(parts...)
		out[i] = u
	}
	return out
}

// InitOrder is what fixes when each package's initialization runs.
func (g *Graph) InitOrder() []string { return g.order }

// Settings are what every key of the binary holds of how it is built.
func (g *Graph) Settings() []string { return g.settings }

// Closure lists the declarations that from reaches by mention, from itself among them.
func Closure(uses []Use, from int32) []int32 {
	seen := map[int32]bool{from: true}
	queue := []int32{from}
	for at := 0; at < len(queue); at++ {
		for _, j := range uses[queue[at]].Refs {
			if !seen[j] {
				seen[j] = true
				queue = append(queue, j)
			}
		}
	}
	slices.Sort(queue)
	return queue
}
