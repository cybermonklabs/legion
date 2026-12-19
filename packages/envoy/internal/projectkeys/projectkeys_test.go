package projectkeys_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/projectkeys"
)

// keys is n project keys, P00 onwards, each named once.
func keys(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("P%02d", i)
	}
	return out
}

// TestParseSortsAndRefusesWhatIsNoList: a list is project keys separated by white space, at most
// MaxKeys of them, each once, answered sorted; anything else is refused before any of it is asked
// about, and the refusal names the rule. A blank list is no projects at all: nil, not an empty
// list.
func TestParseSortsAndRefusesWhatIsNoList(t *testing.T) {
	t.Parallel()
	seventeen := keys(projectkeys.MaxKeys + 1)
	for _, bad := range []struct{ raw, says string }{
		{"priv", `"priv" is not a project key: ` + projectkeys.Rule},
		{"PUB Priv", `"Priv" is not a project key`},
		{strings.Join(seventeen, " "), "17 projects are named, and a token names at most 16"},
		{"PRIV PUB PRIV", "PRIV is named twice, and a list names each project once"},
		{"PRIV,PUB", `"PRIV,PUB" is not a project key`},
		{"P", `"P" is not a project key`},
		{"ABCDEFGHIJK", `"ABCDEFGHIJK" is not a project key`},
	} {
		got, err := projectkeys.Parse(bad.raw)
		if err == nil || !strings.Contains(err.Error(), bad.says) || got != nil {
			t.Errorf("Parse(%q) = %v, %v; want no list and a refusal saying %q", bad.raw, got, err, bad.says)
		}
	}
	for raw, want := range map[string][]string{
		"PUB  PRIV":        {"PRIV", "PUB"},
		"\tPRIV\n":         {"PRIV"},
		"ZZ A1 MM":         {"A1", "MM", "ZZ"},
		"ACME ACME2 ACME3": {"ACME", "ACME2", "ACME3"},
	} {
		got, err := projectkeys.Parse(raw)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q) = %v, %v; want %v sorted and no error", raw, got, err, want)
		}
	}
	for _, blank := range []string{"", "   ", "\n\t "} {
		if got, err := projectkeys.Parse(blank); got != nil || err != nil {
			t.Errorf("Parse(%q) = %#v, %v; want nil and no error: a blank list names no project", blank, got, err)
		}
	}
	sixteen, err := projectkeys.Parse(strings.Join(seventeen[:projectkeys.MaxKeys], " "))
	if err != nil || !reflect.DeepEqual(sixteen, seventeen[:projectkeys.MaxKeys]) {
		t.Fatalf("Parse of %d keys = %v, %v; want all of them", projectkeys.MaxKeys, sixteen, err)
	}
}

// TestValidHoldsAListToItsOwnSpelling: Valid takes exactly what Parse answers — keys, sorted,
// each once, at most MaxKeys — and refuses anything else, which is how a reader of a list it did
// not parse itself (an introspection answer, a grant's projects) holds it to the rule.
func TestValidHoldsAListToItsOwnSpelling(t *testing.T) {
	t.Parallel()
	for _, good := range [][]string{nil, {}, {"PRIV"}, {"PRIV", "PUB"}, keys(projectkeys.MaxKeys)} {
		if err := projectkeys.Valid(good); err != nil {
			t.Errorf("Valid(%v) = %v, want nil", good, err)
		}
	}
	for _, bad := range []struct {
		list []string
		says string
	}{
		{[]string{"PUB", "PRIV"}, `the projects "PUB" and "PRIV" are not sorted and named once each`},
		{[]string{"PRIV", "PRIV"}, `the projects "PRIV" and "PRIV" are not sorted and named once each`},
		{[]string{"priv"}, `"priv" is not a project key: ` + projectkeys.Rule},
		{[]string{""}, `"" is not a project key`},
		{keys(projectkeys.MaxKeys + 1), "17 projects are named, and a token names at most 16"},
	} {
		if err := projectkeys.Valid(bad.list); err == nil || !strings.Contains(err.Error(), bad.says) {
			t.Errorf("Valid(%q) = %v, want a refusal saying %q", bad.list, err, bad.says)
		}
	}
}

// TestValidKeyReadsOneKeyWithTheGeneratedPattern: one key is a project key exactly when it is an
// uppercase letter and then 1 to 9 uppercase letters or digits, the whole of it, which is how a
// reader of one key (a tag, a subject token, a route's path) and an unbounded operator set hold
// it without building a list.
func TestValidKeyReadsOneKeyWithTheGeneratedPattern(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"CORE":        true,
		"A1":          true,
		"ABCDEFGHIJ":  true,
		"C":           false,
		"core":        false,
		"Core":        false,
		"ABCDEFGHIJK": false,
		"1A":          false,
		"":            false,
		"CORE ":       false,
		" CORE":       false,
		"CO-RE":       false,
		"CORE\n":      false,
		"CORE,PRIV":   false,
	} {
		if got := projectkeys.ValidKey(key); got != want {
			t.Errorf("ValidKey(%q) = %t, want %t", key, got, want)
		}
	}
}
