package capabilitycensus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestAJoinKeepsTheQualifiedNamesAtItsEnds(t *testing.T) {
	t.Parallel()
	for joined, want := range map[string]string{
		`select key from other.`:            `select $0 other.`,
		`select key from "other:schema" .`:  `select $0 "other:schema" .`,
		`select key from u&"other" .`:       `select $0 u&"other" .`,
		`other . now(), key from steps`:     `other . now( $0 steps`,
		`u&"other" . now(), key from steps`: `u&"other" . now( $0 steps`,
	} {
		if got := ends(joined); got != want {
			t.Errorf("ends(%q) = %q, want %q", joined, got, want)
		}
	}
}

func TestExhaustedTextDependenciesCannotSupplyACodePin(t *testing.T) {
	t.Parallel()
	const declaration = "m.query"
	text := program.Text{Kind: program.TextAll, Of: make([]program.Text, 1<<16+1)}
	for index := range text.Of {
		text.Of[index] = program.Text{Kind: program.TextConst, Name: "select 1"}
	}
	text.Of[len(text.Of)-1] = program.Text{Kind: program.TextDecl, Name: "m.tail"}
	prog := &program.Program{Packages: []*program.Package{{
		Declarations: []program.TextDeclaration{
			{Name: declaration, Code: "query", Value: text},
			{Name: "m.tail", Code: "tail", Value: program.Text{Kind: program.TextConst, Name: "select 2"}},
		},
		Texts: []program.TextFunc{
			{Name: "m.named", Code: "named", Names: []string{declaration}},
			{Name: "m.built", Code: "built", Built: []program.Text{{Kind: program.TextDecl, Name: declaration}}},
			{Name: "m.returned", Code: "returned", Returns: []program.Text{{Kind: program.TextDecl, Name: declaration}}},
		},
		Hashes: []program.TextHash{{Name: "m.hashed", Code: "hashed", Names: []string{declaration}}},
	}}}
	code := newBuiltCode(prog)
	if got := code.withNames("main", "", nil); got != "" {
		t.Errorf("an unassigned main field has hash %q, want no store", got)
	}
	if got := code.withNames("literal", "body", []string{declaration}); got != "" {
		t.Errorf("an exhausted literal dependency walk supplies the pin %q", got)
	}
	for _, name := range []string{"m.named", "m.built", "m.hashed"} {
		if got := code.functionCode(name); got != "" {
			t.Errorf("an exhausted dependency walk of %s supplies the pin %q", name, got)
		}
		if got, found := code.pinned(name); found {
			t.Errorf("an exhausted dependency walk of %s supplies the facts pin %q", name, got)
		}
	}
	if got, found := code.pinned("m.query"); found {
		t.Errorf("an exhausted declaration dependency walk supplies the facts pin %q", got)
	}
	if got, missing := code.codeOf([]string{"m.named", "m.hashed"}); got != "" || len(missing) != 2 {
		t.Errorf("exhausted ParamSent dependencies supply hash %q and missing %q", got, missing)
	}
	in := code.funcs["m.returned"]
	if got, unread := code.closure(in, in.Returns[0]); got != "" || len(unread) == 0 {
		t.Errorf("an exhausted returned dependency walk supplies hash %q and unread %q", got, unread)
	}
}
