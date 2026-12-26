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

func TestForwardedActualProofKeepsItsDependenciesWithinTheBound(t *testing.T) {
	t.Parallel()
	const leaf = "m.statement"
	check := func(body string, assigned bool) (string, []string) {
		pkg := &program.Package{
			Texts: []program.TextFunc{{Name: "m.forward", Code: "forward", Returns: []program.Text{{Kind: program.TextParam, Value: 0}}}},
			Declarations: []program.TextDeclaration{{
				Name: leaf, Code: body, Var: true, Value: program.Text{Kind: program.TextConst, Name: body},
			}},
		}
		if assigned {
			pkg.AssignedVars = []string{leaf}
		}
		text := program.Text{Kind: program.TextDecl, Name: leaf}
		for range 20 {
			text = program.Text{Kind: program.TextCall, Name: "m.forward", Of: []program.Text{text}}
		}
		code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg}})
		return code.closure(&program.TextFunc{Name: "m.read", Code: "read"}, text)
	}
	baseline, unread := check("select 1", false)
	if baseline == "" || len(unread) != 0 {
		t.Fatalf("forwarding a complete actual exhausts its proof: pin %q, unread %q", baseline, unread)
	}
	changed, unread := check("select 2", false)
	if changed == "" || changed == baseline || len(unread) != 0 {
		t.Errorf("a changed forwarded dependency keeps pin %q with unread %q", changed, unread)
	}
	if pin, unread := check("select 1", true); pin != "" || len(unread) == 0 {
		t.Errorf("an assigned forwarded dependency supplies pin %q with unread %q", pin, unread)
	}
}
