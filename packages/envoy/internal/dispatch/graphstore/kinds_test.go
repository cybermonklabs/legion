package graphstore

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryDeclaredKindSaysWhatItIs(t *testing.T) {
	var declared statements.Kinds
	for name := range declaredLinks {
		declared.Links = append(declared.Links, name)
	}
	for nodeType := range declaredTypes {
		declared.Nodes = append(declared.Nodes, statements.Node{Kind: nodeType.Kind(), Type: nodeType.Supertag()})
	}
	if len(declared.Links) == 0 || len(declared.Nodes) == 0 {
		t.Fatal("no link or no type of node is declared, so nothing was compared")
	}
	for _, problem := range statements.KindRefusals(declared) {
		t.Error(problem)
	}
}

func named(name string, tuple Tuple) Tuple {
	tuple.Kind, tuple.Attribute = LinkKind{}, ""
	if tuple.ToKind == KindValue {
		tuple.Attribute = name
	} else {
		tuple.Kind = LinkKind{name: name}
	}
	return tuple
}

func TestAWriteNamesWhatItAssertsByADeclaration(t *testing.T) {
	link := func(kind LinkKind, asserted bool) []Tuple {
		return []Tuple{{FromKind: KindAsk, FromID: "ask", Kind: kind, ToKind: KindPerson, ToID: "alice", Asserted: asserted}}
	}
	for what, err := range map[string]error{
		"node ask":                      armsError([]Node{{ID: "ask", Visibility: VisibilityProject, State: StateLive}}, nil, nil),
		"link from ask/ask":             armsError(nil, link(LinkKind{}, true), nil),
		"has no declared kind: \"old\"": armsError(nil, link(WithdrawnLink("old"), true), nil),
		"value of ask/ask":              armsError(nil, []Tuple{{FromKind: KindAsk, FromID: "ask", ToKind: KindValue, ToID: "words", Asserted: true}}, nil),
		"link from ask/claimed":         armsError(nil, nil, []Claim{{FromKind: KindAsk, FromID: "claimed", ToKind: KindPerson, ToID: "alice"}}),
		"claim ask/valued":              armsError(nil, nil, []Claim{{FromKind: KindAsk, FromID: "valued", Kind: LinkPartOf, ToKind: KindValue, ToID: "words"}}),
	} {
		if err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("the write answers %v, want a refusal that names the %s", err, what)
		}
	}
	for what, kind := range map[string]LinkKind{
		"a stored link of an undeclared kind": WithdrawnLink("old"),
		"a stored link of an empty kind":      WithdrawnLink(""),
	} {
		if err := armsError(nil, link(kind, false), nil); err != nil {
			t.Errorf("the withdrawal of %s is refused: %v", what, err)
		}
	}
	if err := armsError(nil, nil, []Claim{{FromKind: KindAsk, FromID: "ask", Kind: WithdrawnLink("old"), ToKind: KindPerson}}); err != nil {
		t.Errorf("the claim that only withdraws the stored links of an undeclared kind is refused: %v", err)
	}
	if err := armsError(nil, link(SchemaLink("newer"), true), nil); err != nil {
		t.Errorf("the link of a field that only a newer block schema has is refused: %v", err)
	}
}

func armsError(nodes []Node, tuples []Tuple, claims []Claim) error {
	_, _, err := WriteArms(context.Background(), 1, nodes, tuples, claims)
	return err
}

func TestALookupAnswersADeclarationAlone(t *testing.T) {
	if link, declared := DeclaredLink(TuplePartOf); !declared || link != LinkPartOf {
		t.Errorf("DeclaredLink(%q) = %v, %t, want the declaration", TuplePartOf, link, declared)
	}
	if nodeType, declared := DeclaredType(KindArtifact, SupertagDocument); !declared || nodeType != TypeDocument {
		t.Errorf("DeclaredType(%q, %q) = %v, %t, want the declaration", KindArtifact, SupertagDocument, nodeType, declared)
	}
	if link, declared := DeclaredLink("newer"); declared || link != (LinkKind{}) {
		t.Errorf("DeclaredLink of an undeclared name = %v, %t, want the empty link, which a write refuses", link, declared)
	}
	if nodeType, declared := DeclaredType(KindAsk, SupertagMessage); declared || nodeType != (NodeType{}) {
		t.Errorf("DeclaredType of an undeclared type = %v, %t, want the empty type, which a write refuses", nodeType, declared)
	}
}
