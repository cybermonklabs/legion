package statements

import (
	"fmt"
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
		if problem := inventedRefusal(statement.Name); problem != "" {
			problems = append(problems, problem)
		}
		switch {
		case statement.Kind == "":
		case sort == "link":
			refuse("%s gives a kind, and only a type of node has one: take \"kind\" out", statement.Name)
		case !kinds.isKind(statement.Kind):
			refuse("%s gives its nodes the kind %s, and no line says what that kind is: a new kind gets a line of its own, node/%[2]s", statement.Name, statement.Kind)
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
	standingKinds = "link/follows\nnode/artifact\nnode/ask\nnode/document\nnode/document version\n"

	followsLine  = "link/follows link | one person follows another"
	askLine      = "node/ask text | a question"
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
		{"a new type of a new kind", []string{documentLine, "node/folder node | a folder | nearest node/parcel: it has one name | kind parcel", "node/parcel node | a parcel | nearest node/artifact: it has no text"}, ""},
		{"a type in the line of a type", []string{documentLine, "node/folder node | a folder | nearest node/document: it has no text | kind document"}, "no line says what that kind is"},
		{"a kind that only the lines of its types name is the nearest", []string{documentLine, "node/parcel node | a parcel | nearest node/artifact: it has no text"}, ""},
		{"a kind that only the lines of its types name is replaced", []string{documentLine, "node/parcel node | a parcel | replaces node/artifact"}, "node/parcel replaces node/artifact, which has no end"},
		{"a kind that no line names is the nearest", []string{askLine, "node/parcel node | a parcel | nearest node/artifact: it has no text"}, "names node/artifact as the nearest kind, and there is no such kind"},
		{"a kind in the line of a link", []string{followsLine + " | kind artifact"}, "link/follows gives a kind"},
		{"the sentence of another kind, with a full stop", []string{followsLine, "node/document node | one person follows another."}, "link/follows and node/document say the same thing"},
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
	kinds := readKinds(strings.Join([]string{followsLine, askLine, documentLine, versionLine, "node/letter text | a letter | kind parcel"}, "\n"), standingKinds)
	node := func(kind, nodeType string) Kinds { return Kinds{Nodes: []Node{{kind, nodeType}}} }
	end := func(kind string) Kinds { return Kinds{Links: []string{"follows"}, Ends: []string{kind}} }
	for _, row := range []struct {
		name  string
		found Kinds
		want  string
	}{
		{"every kind has one", Kinds{Nodes: []Node{{"artifact", "document"}, {"document version", "document version"}}, Ends: []string{"artifact", "ask"}, Types: []string{"ask", "document"}, Links: []string{"follows"}}, ""},
		{"a new link, found twice", Kinds{Links: []string{"follows", "carries", "carries"}}, "link/carries has no line in " + kindsPath},
		{"a new node that is its own type", node("parcel_post", "parcel_post"), "node/parcel_post has no line"},
		{"a new kind with a type that stands", node("folder", "document"), "node/folder has no line"},
		{"a new type of a kind that stands", node("artifact", "folder"), "node/folder has no line"},
		{"a new kind that only the line of its type names", node("parcel", "letter"), "node/parcel has no line"},
		{"a new kind with the name of a type", node("document", "document"), "node/document is only a type in " + kindsPath + ", of nodes of the kind artifact, and here it is a kind"},
		{"a new type with the name of a kind that only its types name", node("artifact", "artifact"), "node/artifact is only a kind in " + kindsPath + ", and here it is a type: the types of its nodes are node/document"},
		{"a new type with the name of a kind that has a line", node("artifact", "ask"), "node/ask is the type of nodes of the kind ask in " + kindsPath + ", and here of the kind artifact"},
		{"a type whose line gives another kind", node("ask", "document"), "node/document is the type of nodes of the kind artifact in " + kindsPath + ", and here of the kind ask"},
		{"a type alone with the name of a kind", Kinds{Types: []string{"artifact"}}, "node/artifact is only a kind"},
		{"a new type alone", Kinds{Types: []string{"folder"}}, "node/folder has no line"},
		{"a link whose end is a type", end("document"), "node/document is only a type"},
		{"a link whose end is new", end("folder"), "node/folder has no line"},
		{"a link with the name of a node", Kinds{Links: []string{"document"}}, "link/document has no line"},
		{"a node with the name of one that a test invents", node("artifact", InventedKind+"box"), "node/invented_box begins with invented_"},
		{"a link with the name of one that a test invents", Kinds{Links: []string{InventedKind + "by"}}, "link/invented_by begins with invented_"},
		{"the names like it", node("document_versions", "document_versions"), "The kinds that share the most words of its name: node/document version"},
	} {
		checkRefusals(t, row.name, kinds.missing(row.found), row.want)
	}

	if problems := KindRefusals(node("artifact", "document")); len(problems) != 0 {
		t.Errorf("the kind and the type of a document: %q, want no refusal", problems)
	}
	checkRefusals(t, "a link that no statement names", KindRefusals(Kinds{Links: []string{"carries"}}), "link/carries has no line")
}
