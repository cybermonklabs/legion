package statements

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
)

const (
	kindsPath         = "packages/envoy/internal/dispatch/statements/kinds.txt"
	standingKindsPath = "packages/envoy/internal/dispatch/statements/testdata/standing_kinds.txt"
)

// InventedKind begins the name of each kind that a test invents. Such a kind needs no statement, and no real kind has
// a name that begins so.
const InventedKind = "invented_"

var (
	//go:embed kinds.txt
	kindsText string
	//go:embed testdata/standing_kinds.txt
	standingKindsText string
)

var kindWords = Words{
	Thing: "kind",
	Says:  "what one such node or link is",
	Same:  "say the same thing",
	Missing: "has no line in " + kindsPath + ". Look there first for a kind that says the same thing. If none does, " +
		"add a line that says what this one is and which kind is the nearest; the head of the file gives the form",
	Until:    `"until <end>, then <issue> deletes it"`,
	Replaces: `"replaces <kind>"`,
	Nearest:  `"nearest <kind>: <why>"`,
}

// NodeKind is the kind of a node and its type, which most nodes give one name.
type NodeKind struct{ Kind, Type string }

// Kinds are the kinds of nodes and links that one place holds or declares. Ends are the kinds that stand at an end of
// a link.
type Kinds struct {
	Nodes []NodeKind
	Ends  []string
	Links []string
}

type kindStatements struct {
	set    Set
	faults []string
	exist  map[string]bool
}

func readKinds(text, standing string) kindStatements {
	stated, faults := read(kindsPath, text, true)
	kinds := kindStatements{
		set:    Set{Words: kindWords, Stated: stated, Standing: Lines(standing), Concepts: Concepts},
		faults: faults,
		exist:  map[string]bool{},
	}
	for _, statement := range stated {
		kinds.set.Exist = append(kinds.set.Exist, statement.Name)
		kinds.exist[statement.Name] = true
		if of := "node/" + statement.Kind; slices.Contains(kinds.set.Standing, of) {
			kinds.exist[of] = true
		}
	}
	return kinds
}

var theKinds = sync.OnceValue(func() kindStatements { return readKinds(kindsText, standingKindsText) })

// KindRefusals gives one refusal for each kind and each type of found that has no statement. It names the kind, the
// file where its statement goes, and the kinds that have the most words of its name.
func KindRefusals(found Kinds) []string { return theKinds().missing(found) }

func (kinds kindStatements) missing(found Kinds) []string {
	var names []string
	add := func(sort, kind string) {
		if !strings.HasPrefix(kind, InventedKind) {
			names = append(names, sort+"/"+kind)
		}
	}
	for _, node := range found.Nodes {
		add("node", node.Kind)
		add("node", node.Type)
	}
	for _, end := range found.Ends {
		add("node", end)
	}
	for _, link := range found.Links {
		add("link", link)
	}
	slices.Sort(names)
	var problems []string
	for _, name := range slices.Compact(names) {
		if !kinds.exist[name] {
			problems = append(problems, kinds.set.missingRefusal(name))
		}
	}
	return problems
}
