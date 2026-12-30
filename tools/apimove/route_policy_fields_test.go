package main

import (
	"go/format"
	"strings"
	"testing"
)

func TestMoveRoutePolicyFieldNames(t *testing.T) {
	t.Parallel()
	const source = `package api

type routeRow struct { gate bool }

type apiRoute struct {
	routeRow
	storesNothing bool
	Description string
}

func RouteStoresNothing(r apiRoute) bool { return r.storesNothing || r.gate }
`
	p, fset := loadMoveFixture(t, censusFixtureAPIPath, source)
	rw, err := newRewrite(p, fset, map[*decl]string{
		moveFixtureDecl(t, p, "apiRoute"):           "core",
		moveFixtureDecl(t, p, "routeRow"):           "core",
		moveFixtureDecl(t, p, "RouteStoresNothing"): "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	const fixture = `package rest_test

func TestARowsPolicyKeepsEachGate() {
	unrelated := "storesNothing"
	compared := map[string]bool{
		"gate": true,
	}
	excluded := map[string]string{
		"storesNothing": "computed across rows",
		"Description": "the declaration's prose",
	}
	_, _, _ = unrelated, compared, excluded
}
`
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, censusFixtureFile, "")
	path := writeCensusFixture(t, root, "tests/rest/policy_hooks_test.go", fixture)
	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := format.Source([]byte(strings.NewReplacer(`"storesNothing":`, `"StoresNothing":`, `"gate":`, `"Gate":`).Replace(fixture)))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out[path]); got != string(want) {
		t.Errorf("staged route policy test = %q, want %q", got, want)
	}
	for _, bad := range []struct{ key, replacement, diagnostic string }{
		{`"storesNothing":`, `"unknownExclusion":`, "no apiRoute field named unknownExclusion"},
		{`"gate":`, `"unknownGate":`, "no apiRoute field named unknownGate"},
	} {
		t.Run(bad.replacement, func(t *testing.T) {
			root := censusFixtureRoot(t)
			writeCensusFixture(t, root, censusFixtureFile, "")
			writeCensusFixture(t, root, "tests/rest/policy_hooks_test.go", strings.Replace(fixture, bad.key, bad.replacement, 1))
			out, err := rw.prepare(root)
			if err == nil || !strings.Contains(err.Error(), bad.diagnostic) || out != nil {
				t.Fatalf("prepare returned %d staged files and %v, want %q", len(out), err, bad.diagnostic)
			}
		})
	}
}
