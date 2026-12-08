package main

import (
	"reflect"
	"testing"
)

// canonicalDeclaration reads the canonical identity of Copy at one path in each source tree.
func canonicalDeclaration(t *testing.T, source string) string {
	t.Helper()
	got := scanTree(t, map[string]string{"p/canonical.go": "package p\n\n" + source}, request{Names: []string{"Copy"}})
	if len(got.Failures) != 0 {
		t.Fatalf("unexpected parse failures: %+v", got.Failures)
	}
	return find(t, got, "p/canonical.go", "Copy").Canonical
}

// An alias has its target's type identity; a defined type has its own. Dropping the optional '='
// position must not make those two declarations at the same path and symbol compare unchanged.
func TestContractScanCanonicalPreservesAliasIdentity(t *testing.T) {
	type Target struct{ X string }
	type Alias = Target
	type Defined Target
	if reflect.TypeOf(Alias{}) == reflect.TypeOf(Defined{}) {
		t.Fatal("encoding the alias and the definition as one type would hide their distinct Go identities")
	}
	alias := canonicalDeclaration(t, "type Target struct{ X string }\ntype Copy = Target\n")
	defined := canonicalDeclaration(t, "type Target struct{ X string }\ntype Copy Target\n")
	if alias == defined {
		t.Fatalf("an alias and a defined type have the same canonical identity:\n%s", alias)
	}
}

// Variadic expansion passes the elements, while the slice without '...' is one argument. The
// optional ellipsis position is syntax, not a source-layout hint that the printer may drop.
func TestContractScanCanonicalPreservesVariadicExpansion(t *testing.T) {
	take := func(values ...any) int { return len(values) }
	values := []any{1, 2}
	spreadCount, singleCount := take(values...), take(values)
	if spreadCount != 2 || singleCount != 1 {
		t.Fatalf("Go argument counts: spread=%d single=%d, want 2 and 1", spreadCount, singleCount)
	}
	prefix := "func Take(values ...any) int { return len(values) }\n"
	spread := canonicalDeclaration(t, prefix+"func Copy(values []any) int { return Take(values...) }\n")
	single := canonicalDeclaration(t, prefix+"func Copy(values []any) int { return Take(values) }\n")
	if spread == single {
		t.Fatalf("variadic expansion and one slice argument have the same canonical identity:\n%s", spread)
	}
}

// Both forms of each semantic distinction keep the same identity when only layout and comments
// change. The alias and the variadic expansion also occur nested inside other declarations.
func TestContractScanCanonicalOptionalSyntaxIgnoresLayout(t *testing.T) {
	for _, row := range []struct {
		name, oneLine, laidOut string
	}{
		{
			"alias",
			"type Target struct{ X string }; type Copy = Target\n",
			"type Target struct {\n X string\n}\n// same alias\ntype Copy /* name */ = /* target */ Target\n",
		},
		{
			"defined type",
			"type Target struct{ X string }; type Copy Target\n",
			"type Target struct {\n X string\n}\n// same definition\ntype Copy /* target */ Target\n",
		},
		{
			"variadic expansion",
			"func Copy(v []any) int { return Take(v...) }\n",
			"func Copy(\n v []any,\n) int {\n // same expansion\n return Take(\n  v...,\n )\n}\n",
		},
		{
			"one slice argument",
			"func Copy(v []any) int { return Take(v) }\n",
			"func Copy(\n v []any,\n) int {\n // same slice\n return Take(\n  v,\n )\n}\n",
		},
		{
			"nested alias and expansion",
			"func Copy(v []any) int { type Alias = []any; return func() int { return Take(Alias(v)...) }() }\n",
			"func Copy(v []any) int {\n // local alias\n type Alias = []any\n return func() int {\n  return Take(\n   Alias(v)...,\n  )\n }()\n}\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			one := canonicalDeclaration(t, row.oneLine)
			laidOut := canonicalDeclaration(t, row.laidOut)
			if one != laidOut {
				t.Fatalf("layout changed the canonical identity:\n%s\n---\n%s", one, laidOut)
			}
		})
	}
}

// Other optional tokens are represented structurally by AST nodes or flags: an Ellipsis type,
// channel direction and an inferred array length. Their syntax survives position normalization.
func TestContractScanCanonicalRetainsOtherOptionalSyntax(t *testing.T) {
	for _, row := range []struct {
		name, first, second string
	}{
		{"variadic parameter", "func Copy(v ...any) {}\n", "func Copy(v []any) {}\n"},
		{"channel direction", "type Copy <-chan int\n", "type Copy chan<- int\n"},
		{"inferred array length", "var Copy = [...]int{1, 2}\n", "var Copy = []int{1, 2}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if first, second := canonicalDeclaration(t, row.first), canonicalDeclaration(t, row.second); first == second {
				t.Fatalf("%s has the same canonical identity:\n%s", row.name, first)
			}
		})
	}
}
