//go:build testhooks

package searchkit

import (
	"fmt"
	"strings"
	"testing"
)

func TestPrintSearchCountAndScreenStatements(t *testing.T) {
	engine := searchEngine{ranked: "words", conditions: ""}
	forms := []struct {
		name string
		p    SearchParameters
	}{
		{"one-list-one-project", SearchParameters{Kinds: SearchNoKind, lists: SearchOneKeywordList, Project: "P1"}},
		{"one-list-several-projects", SearchParameters{Kinds: SearchNoKind, lists: SearchOneKeywordList, Projects: []string{"P1", "P2"}}},
		{"kind-lists-one-project", SearchParameters{Kinds: SearchNoKind, lists: SearchKindLists, Project: "P1"}},
		{"kind-lists-several-projects", SearchParameters{Kinds: SearchNoKind, lists: SearchKindLists, Projects: []string{"P1", "P2"}}},
	}
	for _, form := range forms {
		arguments := searchBM25CountArguments(form.p, engine)
		types := make([]string, len(arguments))
		for at, argument := range arguments {
			types[at] = fmt.Sprintf("$%d %T", at+1, argument)
		}
		set, reset := form.p.countScan()
		t.Logf("\n=== BEGIN COUNT %s\n%s\n=== END COUNT %s", form.name, form.p.bm25Count(), form.name)
		t.Logf("\n=== ARGS COUNT %s: %s", form.name, strings.Join(types, "; "))
		t.Logf("\n=== SCAN COUNT %s authorFirst=%v set=%q reset=%q", form.name, form.p.countsAuthorFirst(), set, reset)
	}
	t.Logf("\n=== BEGIN SCREEN\n%s\n=== END SCREEN", searchCallerSeesSQL)
	t.Logf("\n=== ARGS SCREEN: $1 %T; $2 %T", []string{}, []string{})
	t.Fail()
}
