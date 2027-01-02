package keys

import (
	"path"
	"slices"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// Use is one declaration.
//
// Local hashes its own source, and Refs are the declarations it mentions, by their place in the table. Runs says that every process of the binary
// executes it before any test, and Starts that the compiler writes code for it that runs before any test, or may: also for a variable whose first
// value is a map literal, as an example, which runs no code of ours. Var says that it is a variable. Place is where a function, a method or a
// variable stands, and its File begins with the path of the package.
type Use struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"`
	Local  string  `json:"local"`
	Refs   []int32 `json:"refs,omitempty"`
	Starts bool    `json:"starts,omitempty"`
	Runs   bool    `json:"runs,omitempty"`
	Var    bool    `json:"var,omitempty"`
	Place  *Place  `json:"place,omitempty"`
}

// Place is where a declaration stands.
type Place = summary.Place

// Uses lists every declaration of the binary's own packages, in the order of their IDs.
func (g *Graph) Uses() []Use {
	out := make([]Use, len(g.decls))
	for i, d := range g.decls {
		out[i] = Use{ID: d.ID, Kind: d.Kind, Local: d.Local, Refs: g.refs[i], Starts: d.Task, Runs: d.Runs, Var: d.Kind == "var"}
		if d.Place != nil {
			at := *d.Place
			if !path.IsAbs(at.File) {
				at.File = g.pathOf[d.ID] + "/" + at.File
			}
			out[i].Place = &at
		}
	}
	return out
}

// Unknown says why nothing about the binary can be trusted, or is empty.
func (g *Graph) Unknown() string { return g.unknown }

// Settings are what every key of the binary holds of how it is built.
func (g *Graph) Settings() []string { return g.settings }

// Closure lists the declarations that these reach by mention, themselves among them.
func Closure(uses []Use, from ...int32) []int32 {
	seen := make(map[int32]bool, len(from))
	var queue []int32
	for _, i := range from {
		if !seen[i] {
			seen[i] = true
			queue = append(queue, i)
		}
	}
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
