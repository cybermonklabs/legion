package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func declOf(t *testing.T, source string) ast.Decl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "a.go", "package p\n"+source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("the source does not parse: %v", err)
	}
	return file.Decls[len(file.Decls)-1]
}

func hashOf(t *testing.T, source string) string {
	t.Helper()
	hash, err := DeclHash("example.com/p", "example.com/p.F", declOf(t, source))
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestTheHashIsTheSameThroughCommentsPositionAndFormatting(t *testing.T) {
	plain := hashOf(t, "func F(n int) int { return n + 1 }\n")
	for name, source := range map[string]string{
		"a doc comment":      "// F adds one, and says so at length.\nfunc F(n int) int { return n + 1 }\n",
		"a comment inside":   "func F(n int) int {\n\t// add one\n\treturn n + 1 // here\n}\n",
		"a directive":        "//go:noinline\nfunc F(n int) int { return n + 1 }\n",
		"another formatting": "func F(n int) int {\n\n\treturn n +\n\t\t1\n}\n",
		"another position":   "var before = 1\n\nfunc F(n int) int { return n + 1 }\n",
	} {
		if got := hashOf(t, source); got != plain {
			t.Errorf("%s changed the hash: %s, want %s", name, got, plain)
		}
	}
}

func TestTheHashChangesWithTheDeclarationItself(t *testing.T) {
	plain := hashOf(t, "func F(n int) int { return n + 1 }\n")
	for name, source := range map[string]string{
		"a body edit":            "func F(n int) int { return n * 1 }\n",
		"a signature edit":       "func F(n int64) int { return n + 1 }\n",
		"a result edit":          "func F(n int) int64 { return n + 1 }\n",
		"a constant in the body": "func F(n int) int { return n + 2 }\n",
		"a name edit":            "func G(n int) int { return n + 1 }\n",
		"a statement added":      "func F(n int) int { _ = n; return n + 1 }\n",
	} {
		if got := hashOf(t, source); got == plain {
			t.Errorf("%s left the hash at %s", name, got)
		}
	}
}

func TestTheHashHoldsThePackageAndTheIdentity(t *testing.T) {
	decl := declOf(t, "func F(n int) int { return n + 1 }\n")
	one, err := DeclHash("example.com/p", "example.com/p.F", decl)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range [][2]string{{"example.com/q", "example.com/p.F"}, {"example.com/p", "example.com/p.(T).F"}} {
		got, err := DeclHash(other[0], other[1], decl)
		if err != nil {
			t.Fatal(err)
		}
		if got == one {
			t.Errorf("%v hashes as example.com/p.F does", other)
		}
	}
}

func TestTheHashKeepsSyntaxThatIsOnlyAPosition(t *testing.T) {
	for _, pair := range [][2]string{
		{"func F(ns []int) { g(ns...) }\n", "func F(ns []int) { g(ns) }\n"},
		{"type A = B\n", "type A B\n"},
		{"var (\n\ta = 1\n)\n", "var a = 1\n"},
	} {
		if hashOf(t, pair[0]) == hashOf(t, pair[1]) {
			t.Errorf("%q and %q hash the same", pair[0], pair[1])
		}
	}
}

func TestTheHashRefusesAPartThatHoldsANewline(t *testing.T) {
	decl := declOf(t, "func F() {}\n")
	if _, err := DeclHash("example.com/p", "example.com/p.F\nexample.com/p.G", decl); err == nil || !strings.Contains(err.Error(), "newline") {
		t.Errorf("an identity holding a newline gave %v", err)
	}
}

func TestTheHashVersionIsTheFirstLineOfWhatItHashes(t *testing.T) {
	if !strings.HasPrefix(DeclHashVersion, "go-decl-syntax/") {
		t.Errorf("DeclHashVersion = %q", DeclHashVersion)
	}
	one := hashOf(t, "func F() {}\n")
	two, err := DeclHash("example.com/p", "example.com/p.F", declOf(t, "func F() {}\n"))
	if err != nil || one != two {
		t.Errorf("two hashes of one declaration: %s, %s, %v", one, two, err)
	}
}
