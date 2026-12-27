package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

func TestExplainSaysWhyASubtestHasNoKey(t *testing.T) {
	// at is a binary whose one test registers each of these names, those with a reason without a key.
	at := func(local string, refused map[string]string) *keys.Result {
		t.Helper()
		test := summary.Decl{ID: "p.TestX", Kind: "func", Local: local}
		decls := []summary.Decl{{ID: "p.TestX#self", Kind: "self", Local: local}}
		for _, name := range []string{"always", "gains", "loses", "never"} {
			item := summary.Item{Name: name, Refused: refused[name]}
			if item.Refused == "" {
				item.Sub = "p.TestX#" + name
				decls = append(decls, summary.Decl{ID: item.Sub, Kind: "sub", Local: name})
			}
			test.Items = append(test.Items, item)
		}
		g, err := keys.NewGraph([]*summary.Summary{{Path: "p", Decls: append(decls, test), Tests: []string{"TestX"}}}, nil, nil, []string{"p"}, "")
		if err != nil {
			t.Fatal(err)
		}
		return &keys.Result{Tests: g.Keys(), Graph: g}
	}
	before := at("one", map[string]string{"gains": "a loop registers it", "never": "a loop registers it"})
	after := at("two", map[string]string{"loses": "its body is a value", "never": "a loop registers it"})
	for only, want := range map[string]string{
		"TestX/never":  "TestX/never: no key: a loop registers it\n",
		"TestX/gains":  "TestX/gains: a key now, and none before: a loop registers it\n",
		"TestX/loses":  "TestX/loses: no key now: its body is a value\n",
		"TestX/always": "TestX/always: key changed\n  changed p.TestX#self\n",
		"":             "4 of 5 tests changed key\n",
	} {
		var out strings.Builder
		if err := explain(&out, before, after, only); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != want && (only != "" || !strings.HasSuffix(got, want) || strings.Contains(got, "never")) {
			t.Errorf("explain %q says %q, want %q", only, got, want)
		}
	}
}
