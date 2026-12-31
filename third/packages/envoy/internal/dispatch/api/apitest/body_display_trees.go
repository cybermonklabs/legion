//go:build testhooks

package apitest

import (
	"encoding/json"
	"strings"
	"testing"
)

const BodyTreeFooter = `<!-- legion: {"session":"s1","phase":"retro"} -->`

func FootedBody(words string) string {
	return UnshownText(words) + "\n\n" + BodyTreeFooter
}

func TreeStrings(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(tree, &decoded); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	var held []string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			held = append(held, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return held
}

func RequireTreeWithoutTheFooter(t *testing.T, what string, tree json.RawMessage, words ...string) {
	t.Helper()
	found := false
	for _, text := range TreeStrings(t, tree) {
		if strings.Contains(text, "<!--") || strings.Contains(text, "legion:") {
			t.Errorf("%s's body tree holds the footer as %q, want it drawn as nothing:\n\t%s", what, text, tree)
		}
		for _, word := range words {
			found = found || text == word
		}
	}
	if !found {
		t.Errorf("%s's body tree holds no text node of %q, want the body's own words kept:\n\t%s", what, words, tree)
	}
}

func RequireTreeKeepsTheFooter(t *testing.T, what, want string, tree json.RawMessage) {
	t.Helper()
	for _, text := range TreeStrings(t, tree) {
		if text == BodyTreeFooter {
			return
		}
	}
	t.Errorf("%s holds no %q, want %s:\n\t%s", what, BodyTreeFooter, want, tree)
}
