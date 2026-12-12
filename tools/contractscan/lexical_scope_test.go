package main

import (
	"encoding/json"
	"slices"
	"testing"
)

// jsonKeys returns the JSON object keys encoding/json emits for v, in sorted order.
func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// A local alias in an inner block replaces the outer type there, but not outside that block.
// The structural request alone must find the promoted copy; its name is not requested.
func TestContractScanFindsAnInnerBlockAliasCopy(t *testing.T) {
	type Source struct {
		Required string `json:"required"`
		Other    string `json:"other"`
		Third    string `json:"third"`
	}
	type Base string
	_ = Base("")
	var wantKeys []string
	{
		type Base = Source
		type Copied struct{ Base }
		wantKeys = jsonKeys(t, Copied{})
	}

	got := scanTree(t, map[string]string{
		"p/source.go": "package p\n\ntype Source struct { Required string `json:\"required\"`; Other string `json:\"other\"`; Third string `json:\"third\"` }\n",
		"p/candidate.go": lines(
			"package p",
			"",
			"func build() {",
			"\ttype Base string",
			"\t_ = Base(\"\")",
			"\t{",
			"\t\ttype Base = Source",
			"\t\ttype Copied struct { Base }",
			"\t\t_ = Copied{}",
			"\t}",
			"\ttype Unrelated struct { Base }",
			"\t_ = Unrelated{}",
			"}",
		),
	}, request{Requirements: [][]string{{"required"}}})
	if len(got.Failures) != 0 {
		t.Fatalf("unexpected parse failures: %+v", got.Failures)
	}
	if have, want := declared(got, "p/candidate.go"), []string{"Copied go-local-type"}; !slices.Equal(have, want) {
		t.Fatalf("structural candidates %q, want %q", have, want)
	}
	have := slices.Clone(members(t, find(t, got, "p/candidate.go", "Copied")))
	if !slices.Equal(have, []string{"required", "other", "third"}) {
		t.Fatalf("Copied members %q, want %q", have, []string{"required", "other", "third"})
	}
	slices.Sort(have)
	if !slices.Equal(have, wantKeys) {
		t.Fatalf("Copied members %q disagree with encoding/json keys %q", have, wantKeys)
	}
}

// Case and communication clauses have implicit blocks of their own, just as explicit blocks do.
// A type of a sibling block or an earlier branch is never in scope in another branch.
func TestContractScanKeepsSiblingAliasesInTheirOwnScopes(t *testing.T) {
	for _, row := range []struct {
		name, first, second, between, after string
	}{
		{"blocks", "{", "{", "}\n", "}"},
		{"if branches", "if true {", "else {", "} ", "}"},
		{"switch clauses", "switch 0 { case 0:", "case 1:", "", "}"},
		{"type switch clauses", "switch any(0).(type) { case int:", "case string:", "", "}"},
		{"select clauses", "select { case <-make(chan int):", "default:", "", "}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := scanTree(t, map[string]string{"p/p.go": lines(
				"package p",
				"type Base struct { Package string }",
				"type Left struct { Left string }",
				"type Right struct { Right string }",
				"func build() {",
				row.first,
				"type Base = Left",
				"type First struct { Base }",
				"_ = First{}",
				row.between+row.second,
				"type Base = Right",
				"type Second struct { Base }",
				"_ = Second{}",
				row.after,
				"type Outside struct { Base }",
				"_ = Outside{}",
				"}",
			)}, request{Names: []string{"First", "Second", "Outside"}})
			for symbol, want := range map[string][]string{
				"First": {"Left"}, "Second": {"Right"}, "Outside": {"Package"},
			} {
				if have := members(t, find(t, got, "p/p.go", symbol)); !slices.Equal(have, want) {
					t.Errorf("%s members %q, want %q", symbol, have, want)
				}
			}
		})
	}
}

// A local type enters scope at its identifier, not at the beginning of the containing block.
// This also holds for successive specs of a grouped type declaration.
func TestContractScanUsesTheBindingAtTheDeclarationPosition(t *testing.T) {
	got := scanTree(t, map[string]string{
		"p/outer.go": "package p\n\ntype Self struct { Outer string }\n",
		"p/p.go": lines(
			"package p",
			"type Base struct { Package string }",
			"type Local struct { Local string }",
			"type Deep struct { Deep string }",
			"func build() {",
			"type Before struct { Base }",
			"type Base = Local",
			"type After struct { Base }",
			"{",
			"type DeeperBefore struct { Base }",
			"type Base = Deep",
			"type DeeperAfter struct { Base }",
			"_ = DeeperBefore{}; _ = DeeperAfter{}",
			"}",
			"type Restored struct { Base }",
			"_ = Before{}; _ = After{}; _ = Restored{}",
			"}",
			"func grouped() {",
			"type ( Early = Base; Base = Local; Late = Base )",
			"type GroupBefore struct { Early }",
			"type GroupAfter struct { Late }",
			"_ = GroupBefore{}; _ = GroupAfter{}",
			"}",
			"func closureBeforeLocal() {",
			"_ = func() { type BeforeClosure struct { Base }; _ = BeforeClosure{} }",
			"type Base = Local",
			"type Self struct { *Self; Own string }",
			"_ = Base{}; _ = Self{}",
			"}",
		),
	}, request{Names: []string{"Before", "After", "DeeperBefore", "DeeperAfter", "Restored", "GroupBefore", "GroupAfter", "BeforeClosure", "Self"}})
	for symbol, want := range map[string][]string{
		"Before": {"Package"}, "After": {"Local"}, "DeeperBefore": {"Local"},
		"DeeperAfter": {"Deep"}, "Restored": {"Local"}, "GroupBefore": {"Package"},
		"GroupAfter": {"Local"}, "BeforeClosure": {"Package"}, "Self": {"Own"},
	} {
		if have := members(t, find(t, got, "p/p.go", symbol)); !slices.Equal(have, want) {
			t.Errorf("%s members %q, want %q", symbol, have, want)
		}
	}
}

// A type's underlying expression is read where the type was declared, not where a later struct
// embeds it. Both an alias and a defined struct retain that declaration-site binding.
func TestContractScanResolvesAliasesAtTheirDeclarationSite(t *testing.T) {
	got := scanTree(t, map[string]string{"p/p.go": lines(
		"package p",
		"type Source struct { Required string `json:\"required\"` }",
		"func build() {",
		"type Alias = Source",
		"type Named struct { Alias }",
		"{",
		"type Source string",
		"type Alias string",
		"type ThroughAlias struct { Named }",
		"_ = Source(\"\"); _ = Alias(\"\"); _ = ThroughAlias{}",
		"}",
		"type Later struct { Alias }",
		"_ = Later{}",
		"}",
		"func alias() {",
		"type Alias = Source",
		"type Defined Source",
		"{",
		"type Source string",
		"type Direct struct { Alias }",
		"type ViaDefined struct { Defined }",
		"_ = Source(\"\"); _ = Direct{}; _ = ViaDefined{}",
		"}",
		"}",
	)}, request{Names: []string{"ThroughAlias", "Later", "Direct", "ViaDefined"}})
	for _, symbol := range []string{"ThroughAlias", "Later", "Direct", "ViaDefined"} {
		if have, want := members(t, find(t, got, "p/p.go", symbol)), []string{"required"}; !slices.Equal(have, want) {
			t.Errorf("%s members %q, want %q", symbol, have, want)
		}
	}
}

// A local type in a nested function or loop body does not replace the type outside it. A type
// parameter is likewise shadowed only inside the explicit block that declares a replacement.
func TestContractScanUsesLexicalScopesAcrossFunctionsAndLoops(t *testing.T) {
	got := scanTree(t, map[string]string{"p/p.go": lines(
		"package p",
		"type Base struct { Package string }",
		"type Source struct { Required string `json:\"required\"` }",
		"func build() {",
		"type Base = Source",
		"_ = func() {",
		"type Captured struct { Base }",
		"type Base string",
		"type Own struct { Base }",
		"_ = Captured{}; _ = Own{}",
		"}",
		"for false {",
		"type Base string",
		"type InLoop struct { Base }",
		"_ = InLoop{}",
		"}",
		"type Outside struct { Base }",
		"_ = Outside{}",
		"}",
		"func generic[Base any]() {",
		"type Parameter struct { Base }",
		"{",
		"type Base = Source",
		"type Copied struct { Base }",
		"_ = struct{ Base }{}",
		"_ = Copied{}",
		"}",
		"_ = Parameter{}",
		"}",
		"type Box[Base any] struct{}",
		"func (Box[Base]) method() {",
		"type RecvParam struct { Base }",
		"{",
		"type Base = Source",
		"type RecvCopied struct { Base }",
		"_ = RecvCopied{}",
		"}",
		"_ = RecvParam{}",
		"}",
	)}, request{Names: []string{"Captured", "Own", "InLoop", "Outside", "Parameter", "Copied", "RecvParam", "RecvCopied"}, Requirements: [][]string{{"required"}}})
	for symbol, want := range map[string][]string{
		"Captured": {"required"}, "Own": {"Base"}, "InLoop": {"Base"}, "Outside": {"required"},
		"Copied": {"required"}, "generic/struct": {"required"}, "RecvCopied": {"required"},
	} {
		if have := members(t, find(t, got, "p/p.go", symbol)); !slices.Equal(have, want) {
			t.Errorf("%s members %q, want %q", symbol, have, want)
		}
	}
	for _, symbol := range []string{"Parameter", "RecvParam"} {
		if d := find(t, got, "p/p.go", symbol); d.Unresolved == "" {
			t.Errorf("%s: embedded type parameter resolved to %v", symbol, d.Members)
		}
	}
}
