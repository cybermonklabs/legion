package statements

import (
	"cmp"
	_ "embed"
	"fmt"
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

// Kinds are the kinds of nodes and links that one place holds or declares. Ends are kinds of nodes that stand without a
// type, as at the ends of a link. Types are types of nodes that stand without their kind.
type Kinds struct {
	Nodes              []Node
	Ends, Types, Links []string
}

// Node is the kind and the type that some nodes have.
type Node struct{ Kind, Type string }

type kindStatements struct {
	set    Set
	faults []string
	kindOf map[string]string
	types  []string
}

func readKinds(text, standing string) kindStatements {
	stated, faults := read(kindsPath, text, true)
	kinds := kindStatements{
		set:    Set{Words: kindWords, Stated: stated, Standing: Lines(standing), Concepts: Concepts},
		faults: faults,
		kindOf: map[string]string{},
	}
	for _, statement := range stated {
		kinds.set.Exist = append(kinds.set.Exist, statement.Name)
		if node, isNode := strings.CutPrefix(statement.Name, "node/"); isNode {
			kinds.kindOf[node] = cmp.Or(statement.Kind, node)
			if statement.Kind != "" {
				kinds.types = append(kinds.types, node)
			}
		}
	}
	for _, kind := range kinds.kindOf {
		if name := "node/" + kind; kinds.kindOf[kind] == "" && slices.Contains(kinds.set.Standing, name) {
			kinds.set.Implied = append(kinds.set.Implied, name)
		}
	}
	return kinds
}

func (kinds kindStatements) isKind(name string) bool {
	return kinds.kindOf[name] == name || slices.Contains(kinds.set.Implied, "node/"+name)
}

var theKinds = sync.OnceValue(func() kindStatements { return readKinds(kindsText, standingKindsText) })

// KindRefusals gives one refusal for each kind and each type of found that has no statement, with the file where its
// statement goes and the kinds that have the most words of its name, for each name that begins with InventedKind, and for
// each kind and type that the statements do not give together.
func KindRefusals(found Kinds) []string { return theKinds().missing(found) }

// SchemaTypeRefusals gives the refusals of KindRefusals for schema, which are all the types of nodes of the schema, and
// one for each type of the statements that is not among them.
func SchemaTypeRefusals(schema []string) []string {
	kinds := theKinds()
	problems := kinds.missing(Kinds{Types: schema})
	for _, nodeType := range kinds.types {
		if !slices.Contains(schema, nodeType) {
			problems = append(problems, fmt.Sprintf("node/%s is a type in %s, and the schema has no such type: take its line out, or the part \"kind\" where the name is still a kind",
				nodeType, kindsPath))
		}
	}
	return problems
}

func (kinds kindStatements) missing(found Kinds) []string {
	var problems []string
	for _, link := range found.Links {
		problems = append(problems, kinds.nameRefusal("link/"+link))
	}
	for _, kind := range found.Ends {
		problems = append(problems, kinds.kindRefusal(kind))
	}
	for _, nodeType := range found.Types {
		problems = append(problems, kinds.typeRefusal(nodeType))
	}
	for _, node := range found.Nodes {
		kind, of := kinds.kindRefusal(node.Kind), kinds.kindOf[node.Type]
		if of == node.Kind {
			problems = append(problems, kind)
			continue
		}
		nodeType := kinds.typeRefusal(node.Type)
		problems = append(problems, kind, nodeType)
		if kind == "" && nodeType == "" {
			problems = append(problems, fmt.Sprintf("node/%s is the type of nodes of the kind %s in %s, and here of the kind %s: give a new type a name of its own, or correct the line",
				node.Type, of, kindsPath, node.Kind))
		}
	}
	slices.Sort(problems)
	return slices.DeleteFunc(slices.Compact(problems), func(problem string) bool { return problem == "" })
}

func (kinds kindStatements) nameRefusal(name string) string {
	if problem := inventedRefusal(name); problem != "" || slices.Contains(kinds.set.Exist, name) {
		return problem
	}
	return kinds.set.missingRefusal(name)
}

func (kinds kindStatements) kindRefusal(kind string) string {
	if of := kinds.kindOf[kind]; of != "" && of != kind {
		return fmt.Sprintf("node/%s is only a type in %s, of nodes of the kind %s, and here it is a kind: give a new kind a name of its own, or correct the line", kind, kindsPath, of)
	}
	if kinds.isKind(kind) {
		return ""
	}
	return kinds.nameRefusal("node/" + kind)
}

func (kinds kindStatements) typeRefusal(nodeType string) string {
	if kinds.kindOf[nodeType] != "" && !slices.Contains(kinds.types, nodeType) {
		return fmt.Sprintf("node/%s is only a kind in %s, and here it is a type: give a new type a name of its own, or, if that line is about this type, add \"kind <the kind of its nodes>\"",
			nodeType, kindsPath)
	}
	if !slices.Contains(kinds.set.Implied, "node/"+nodeType) {
		return kinds.nameRefusal("node/" + nodeType)
	}
	var types []string
	for other, kind := range kinds.kindOf {
		if kind == nodeType {
			types = append(types, "node/"+other)
		}
	}
	slices.Sort(types)
	return fmt.Sprintf("node/%s is only a kind in %s, and here it is a type: the types of its nodes are %s, so take one of them, or give a new type a name of its own",
		nodeType, kindsPath, strings.Join(types, ", "))
}

func inventedRefusal(name string) string {
	if _, kind, _ := strings.Cut(name, "/"); !strings.HasPrefix(kind, InventedKind) {
		return ""
	}
	return name + " begins with " + InventedKind + ", as only a kind that a test invents does: give it another name"
}
