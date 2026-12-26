package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"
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
	t.Run("shared call graph", func(t *testing.T) {
		check := func(body string, assigned bool) (string, []string, map[string]bool) {
			parameter := program.Text{Kind: program.TextParam}
			functions := []program.TextFunc{{Name: "m.branch0", Code: "branch0", Returns: []program.Text{parameter}}}
			for depth := 1; depth <= 17; depth++ {
				called := program.Text{Kind: program.TextCall, Name: functions[depth-1].Name, Of: []program.Text{parameter}}
				functions = append(functions, program.TextFunc{
					Name: "m.branch" + strconv.Itoa(depth), Code: "branch" + strconv.Itoa(depth),
					Returns: []program.Text{{Kind: program.TextJoin, Of: []program.Text{called, called}}},
				})
			}
			pkg := &program.Package{
				Texts: functions,
				Declarations: []program.TextDeclaration{{
					Name: leaf, Code: body, Var: true, Value: program.Text{Kind: program.TextConst, Name: body},
				}},
			}
			if assigned {
				pkg.AssignedVars = []string{leaf}
			}
			code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg}})
			text := program.Text{Kind: program.TextCall, Name: "m.branch17", Of: []program.Text{{Kind: program.TextDecl, Name: leaf}}}
			lines := map[string]bool{}
			_, hard := code.followSources(&program.TextFunc{Name: "m.read", Code: "read"}, text, lines, nil, false)
			return linesHash(lines), hard, lines
		}
		first, hard, lines := check("select 1", false)
		if first == "" || len(hard) > 0 {
			t.Fatalf("a finite shared call graph exhausts its proof: hash %q, hard %q", first, hard)
		}
		for depth := 0; depth <= 17; depth++ {
			name := "branch" + strconv.Itoa(depth)
			if !lines["func m."+name+" "+name] {
				t.Errorf("shared call proof drops %s", name)
			}
		}
		if second, hard, _ := check("select 2", false); second == "" || second == first || len(hard) > 0 {
			t.Errorf("shared call proof loses changed supplier: first %q, second %q, hard %q", first, second, hard)
		}
		if hash, hard, _ := check("select 1", true); hash != "" || len(hard) == 0 {
			t.Errorf("shared call proof hides assigned supplier: hash %q, hard %q", hash, hard)
		}
	})
}

func TestOpaqueActualProofKeepsExecutedSQLSources(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"built", "sent", "pin-sent"} {
		t.Run(kind, func(t *testing.T) {
			nested := program.TextFunc{Name: "m.nested", Code: "nested", Returns: []program.Text{{Kind: program.TextConst, Name: "id"}}}
			write := program.Text{Kind: program.TextDecl, Name: "m.write"}
			switch kind {
			case "built":
				nested.Built = []program.Text{write}
			case "sent":
				nested.Sent = []program.SentText{{Text: write}}
			case "pin-sent":
				nested.PinSent = []program.Text{write}
			}
			code := newBuiltCode(&program.Program{Packages: []*program.Package{{
				Texts: []program.TextFunc{
					{Name: "m.ignore", Code: "ignore", Returns: []program.Text{{Kind: program.TextConst, Name: "select 1"}}},
					nested,
				},
				Declarations: []program.TextDeclaration{{
					Name: "m.write", Code: "write", Value: program.Text{Kind: program.TextConst, Name: "delete from rows"},
				}},
			}}})
			text := program.Text{Kind: program.TextCall, Name: "m.ignore", Of: []program.Text{{
				Kind: program.TextOther, Name: "the call external",
				Of: []program.Text{{Kind: program.TextCall, Name: "m.nested"}},
			}}}
			lines, sources := map[string]bool{}, map[string]bool{}
			others, hard := code.followSources(&program.TextFunc{Name: "m.Read", Code: "read"}, text, lines, sources, false)
			if linesHash(lines) == "" || len(others) != 0 || len(hard) != 0 {
				t.Errorf("ignored ordinary opacity changes dependency proof: hash %q, leaves %q, hard %q", linesHash(lines), others, hard)
			}
			if !sources["decl m.write write"] {
				t.Errorf("executed %s SQL inside an ignored opaque actual loses its source: %v", kind, sources)
			}
			if !sources["func m.nested nested"] {
				t.Errorf("executed %s SQL loses its containing function's source: %v", kind, sources)
			}
		})
	}
}

func TestOpaqueActualHardFailuresCannotSupplyRawPins(t *testing.T) {
	t.Parallel()
	for _, semantic := range []bool{false, true} {
		for _, hard := range []bool{false, true} {
			opaque := program.Text{Kind: program.TextOther, Name: "the call external", Of: []program.Text{{
				Kind: program.TextOther, Name: "failed dependency", Unpinned: hard,
			}}}
			code := newBuiltCode(&program.Program{Packages: []*program.Package{{
				Texts: []program.TextFunc{{Name: "m.ignore", Code: "ignore", Returns: []program.Text{{Kind: program.TextConst, Name: "select 1"}}}},
			}}})
			text := opaque
			if !semantic {
				text = program.Text{Kind: program.TextCall, Name: "m.ignore", Of: []program.Text{opaque}}
			}
			lines := map[string]bool{}
			others, unpinned := code.followSources(&program.TextFunc{Name: "m.Read", Code: "read"}, text, lines, nil, false)
			if (linesHash(lines) == "") != hard || (len(unpinned) > 0) != hard {
				t.Errorf("semantic %t, hard %t keeps raw hash %q and failures %q", semantic, hard, linesHash(lines), unpinned)
			}
			ordinary := slices.ContainsFunc(others, func(why string) bool { return strings.Contains(why, "the call external") })
			if ordinary != semantic {
				t.Errorf("semantic %t, hard %t keeps ordinary opaque leaf %t: %q", semantic, hard, ordinary, others)
			}
		}
	}
}

func TestExplicitFunctionPinsKeepSuccessfulStatementProofIdentities(t *testing.T) {
	t.Parallel()
	check := func(helper string, hard bool) (string, string, []string) {
		text := program.Text{Kind: program.TextOther, Name: "runtime SQL", Of: []program.Text{{Kind: program.TextCall, Name: "m.helper"}}}
		if hard {
			text.Of = append(text.Of, program.Text{Kind: program.TextOther, Name: "failed dependency", Unpinned: true})
		}
		code := newBuiltCode(&program.Program{Packages: []*program.Package{{Texts: []program.TextFunc{
			{Name: "m.read", Code: "unchanged", PinSent: []program.Text{text}},
			{Name: "m.helper", Code: helper, Returns: []program.Text{{Kind: program.TextConst, Name: "select 1"}}},
		}}}})
		explicit, missing := code.codeOf([]string{"m.read"})
		return code.ownCode("m.read"), explicit, missing
	}
	own, explicit, missing := check("first", false)
	nextOwn, nextExplicit, nextMissing := check("second", false)
	if own == "" || explicit == "" || len(missing) != 0 || nextOwn == "" || nextExplicit == "" || len(nextMissing) != 0 {
		t.Fatalf("successful statement proof loses a pin: first %q/%q/%q, second %q/%q/%q", own, explicit, missing, nextOwn, nextExplicit, nextMissing)
	}
	if own == nextOwn || explicit == nextExplicit {
		t.Errorf("a helper-only proof edit preserves own/explicit pins %q/%q", own, explicit)
	}
	if own, explicit, missing := check("first", true); own != "" || explicit != "" || !slices.Equal(missing, []string{"m.read"}) {
		t.Errorf("hard-invalid statement proof supplies own/explicit pins %q/%q, missing %q", own, explicit, missing)
	}
}
