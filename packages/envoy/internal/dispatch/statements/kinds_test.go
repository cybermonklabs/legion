package statements

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const standingKindsSum = "34204736f8b09681613e65473d6679d49e215e83868bea0143d49253ade02521"

func (kinds kindStatements) refusals() []string {
	problems := kinds.faults
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	for _, statement := range kinds.set.Stated {
		sort, kind, _ := strings.Cut(statement.Name, "/")
		if sort != "node" && sort != "link" || kind == "" {
			refuse("%s names neither a node nor a link: begin the name with node/ or link/", statement.Name)
		}
		if strings.HasPrefix(kind, InventedKind) {
			refuse("%s begins with %s, as only a kind that a test invents does: give it another name", statement.Name, InventedKind)
		}
		switch of := "node/" + statement.Kind; {
		case statement.Kind == "":
		case sort == "link":
			refuse("%s gives a kind, and only a type of node has one: take \"kind\" out", statement.Name)
		case !slices.Contains(kinds.set.Standing, of):
			refuse("%s gives its nodes the kind %s, which is new: a new kind gets a line of its own, %s", statement.Name, statement.Kind, of)
		}
	}
	return append(problems, kinds.set.Refusals()...)
}

func TestEveryKindSaysWhatItIs(t *testing.T) {
	t.Parallel()
	refusal := func(standing string) string {
		return StandingRefusal(standingKindsPath, standingKindsSum, []byte(standing), kindWords)
	}
	if problem := refusal(standingKindsText); problem != "" {
		t.Error(problem)
	}
	if refusal(standingKindsText+"node/parcel\n") == "" {
		t.Errorf("control, a kind added to %s: no refusal", standingKindsPath)
	}
	for _, problem := range theKinds().refusals() {
		t.Error(problem)
	}
}

const (
	standingKinds = "link/follows\nnode/artifact\nnode/document\nnode/document version\n"

	followsLine  = "link/follows link | one person follows another"
	documentLine = "node/document node | a document | kind artifact"
	versionLine  = "node/document version text | one version of a document"
)

func TestAStatementOfAKindIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"links, types and a type whose name has a space", []string{followsLine, documentLine, versionLine}, ""},
		{"a new type of a kind that stands", []string{documentLine, "node/folder node | a folder | nearest node/document: it has no text | kind artifact"}, ""},
		{"a name that is no node and no link", []string{"follows link | a person follows | nearest link/follows: it is older", followsLine}, "follows names neither a node nor a link"},
		{"a name with the prefix of a test's kinds", []string{followsLine, "link/" + InventedKind + "a link | a link of a test | nearest link/follows: it is real"}, "link/" + InventedKind + "a begins with"},
		{"a new kind in the line of an old type", []string{"node/document node | a document | kind parcel"}, "a new kind gets a line of its own, node/parcel"},
		{"a kind in the line of a link", []string{followsLine + " | kind artifact"}, "link/follows gives a kind"},
		{"the sentence of another kind", []string{followsLine, "node/document node | one person follows another"}, "link/follows and node/document say the same thing"},
		{"a new kind alone", []string{"link/carries link | a person carries a thing", followsLine}, "link/carries is a new kind"},
		{"an unknown part", []string{followsLine + " | because of speed"}, "replaces, nearest or kind"},
	} {
		checkRefusals(t, row.name, readKinds(strings.Join(row.lines, "\n"), standingKinds).refusals(), row.want)
	}

	_, problems := Read("list.txt", "posts text | the posts | kind artifact")
	checkRefusals(t, "a kind in the line of a table", problems, `part "kind artifact"`)
}

func TestAKindWithoutAStatementIsRefused(t *testing.T) {
	t.Parallel()
	kinds := readKinds(strings.Join([]string{followsLine, "node/document node | a document | kind artifact", versionLine, "node/letter text | a letter | kind parcel"}, "\n"), standingKinds)
	node := func(kind, typ string) Kinds { return Kinds{Nodes: []NodeKind{{Kind: kind, Type: typ}}} }
	for _, row := range []struct {
		name  string
		found Kinds
		want  string
	}{
		{"every kind has one", Kinds{Nodes: []NodeKind{{Kind: "artifact", Type: "document"}, {Kind: "document version", Type: "document version"}}, Ends: []string{"artifact"}, Links: []string{"follows"}}, ""},
		{"a new link, found twice", Kinds{Links: []string{"follows", "carries", "carries"}}, "link/carries has no line in " + kindsPath},
		{"a new node that is its own type", node("parcel_post", "parcel_post"), "node/parcel_post has no line"},
		{"a new kind with a type that stands", node("folder", "document"), "node/folder has no line"},
		{"a new type of a kind that stands", node("artifact", "folder"), "node/folder has no line"},
		{"a new kind at the end of a link", Kinds{Ends: []string{"artifact", "folder"}}, "node/folder has no line"},
		{"a new kind that only the line of its type names", node("parcel", "letter"), "node/parcel has no line"},
		{"a link with the name of a node", Kinds{Links: []string{"document"}}, "link/document has no line"},
		{"a kind that a test invents", Kinds{Nodes: []NodeKind{{Kind: InventedKind + "a", Type: InventedKind + "b"}}, Ends: []string{InventedKind + "c"}, Links: []string{InventedKind + "d"}}, ""},
		{"the names like it", node("document_versions", "document_versions"), "The kinds that share the most words of its name: node/document version"},
	} {
		checkRefusals(t, row.name, kinds.missing(row.found), row.want)
	}

	if problems := KindRefusals(node("artifact", "document")); len(problems) != 0 {
		t.Errorf("the kind and the type of a document: %q, want no refusal", problems)
	}
	checkRefusals(t, "a link that no statement names", KindRefusals(Kinds{Links: []string{"carries"}}), "link/carries has no line")
}
