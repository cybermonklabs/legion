package summary

import (
	"go/types"
	"testing"
)

// Two types that hold each other show the same whichever of them is asked for first.
func TestATypeOfACycleShowsATestInAnyOrder(t *testing.T) {
	_, testingPkg := check(t, nil, "testing", map[string]string{"testing.go": testingMethods})
	_, pkg := check(t, pkgs{"testing": testingPkg}, "p", map[string]string{"p.go": `package p

import "testing"

type Ring struct {
	Next *Link
	T    *testing.T
}

type Link struct{ Ring *Ring }

type Chain struct{ Next *Chain }
`})
	for _, order := range [][]string{{"Ring", "Link", "Chain"}, {"Link", "Ring", "Chain"}, {"Chain", "Link", "Ring"}} {
		a := newAnalysis(&Package{Path: "p", Types: pkg, Info: &types.Info{}, Own: func(path string) bool { return path == "p" }})
		for _, name := range order {
			of := pkg.Scope().Lookup(name).Type()
			if got, want := a.shows(of), name != "Chain"; got != want {
				t.Errorf("asked in the order %v, the type %s shows a test: %t, want %t", order, name, got, want)
			}
			if got, want := a.carries(of), name != "Chain"; got != want {
				t.Errorf("asked in the order %v, the type %s can hold a test: %t, want %t", order, name, got, want)
			}
		}
	}
}
