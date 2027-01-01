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

// InventedKind begins the name of each kind that a test invents. Such a kind needs no statement where a test leaves it
// in its database. A kind that the code or the schema declares is refused with such a name.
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

// Kinds are the kinds of nodes and links that one place holds or declares. Nodes are the kinds of nodes, their types and
// the kinds that stand at an end of a link.
type Kinds struct{ Nodes, Links []string }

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

// KindRefusals gives one refusal for each kind and each type of found that has no statement, with the file where its
// statement goes and the kinds that have the most words of its name, and for each name that begins with InventedKind.
func KindRefusals(found Kinds) []string { return theKinds().missing(found) }

func (kinds kindStatements) missing(found Kinds) []string {
	var names []string
	for _, node := range found.Nodes {
		names = append(names, "node/"+node)
	}
	for _, link := range found.Links {
		names = append(names, "link/"+link)
	}
	slices.Sort(names)
	var problems []string
	for _, name := range slices.Compact(names) {
		if problem := inventedRefusal(name); problem != "" {
			problems = append(problems, problem)
		} else if !kinds.exist[name] {
			problems = append(problems, kinds.set.missingRefusal(name))
		}
	}
	return problems
}

func inventedRefusal(name string) string {
	if _, kind, _ := strings.Cut(name, "/"); !strings.HasPrefix(kind, InventedKind) {
		return ""
	}
	return name + " begins with " + InventedKind + ", as only a kind that a test invents does: give it another name"
}
