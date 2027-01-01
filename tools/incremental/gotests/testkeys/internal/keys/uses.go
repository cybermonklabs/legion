package keys

import (
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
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
// Refs are the declarations it mentions, and Vars those of them that are variables, by their place in the table.
//
// Local hashes its own source alone. Starts says that the compiler writes code for it that runs before any test, or may: for a variable whose
// first value is a map literal, as an example, which runs no code of ours. Runs says that every process of the binary executes it before any test, and Quiet that
// it is a variable whose first value does nothing else all the same, so that only a use of the variable can see it. Blocks says
// what keeps another one from being Quiet, and Reads that the first value takes that of another variable. Var says that it is a variable. Place is where
// a function, a method or a variable stands, and its File begins with the path of the package. Entry says that its own code
// reads the field Entry of a runtime.Frame. Neither is in a Code, because a run sees it only where it asks.
type Use struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Code   string   `json:"code"`
	Local  string   `json:"local"`
	Refs   []int32  `json:"refs,omitempty"`
	Vars   []int32  `json:"vars,omitempty"`
	Starts bool     `json:"starts,omitempty"`
	Runs   bool     `json:"runs,omitempty"`
	Quiet  bool     `json:"quiet,omitempty"`
	Blocks []string `json:"blocks,omitempty"`
	Reads  bool     `json:"reads,omitempty"`
	Var    bool     `json:"var,omitempty"`
	Place  *Place   `json:"place,omitempty"`
	Entry  bool     `json:"entry,omitempty"`
}

// Place is where a declaration stands.
type Place = summary.Place

const codeFormat = "go-code/v2"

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
			edges[i] = g.refs[i]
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
		quiet := d.Runs && d.Kind == "var" && !strings.Contains(d.ID, "._#") && len(d.Blocks) == 0
		u := Use{ID: d.ID, Kind: d.Kind, Local: d.Local, Blocks: d.Blocks, Reads: d.Reads, Quiet: quiet, Refs: g.refs[i], Starts: d.Task, Runs: d.Runs, Var: d.Kind == "var", Entry: d.Entry}
		if d.Place != nil {
			at := *d.Place
			if !path.IsAbs(at.File) {
				at.File = g.pathOf[d.ID] + "/" + at.File
			}
			u.Place = &at
		}
		// Code can ask for the file in which it stands (runtime.Caller), and some does when it starts.
		parts := []string{codeFormat, d.ID, path.Base(d.File), d.Local}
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

// Starts are the packages of the binary, by their IDs, with what each runs before the first test.
func (g *Graph) Starts() []Start { return g.starts }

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
