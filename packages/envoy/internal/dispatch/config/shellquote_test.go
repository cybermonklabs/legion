package config

//ci:reads packages/envoy/scripts/fixtures/shell-quote.json TestQuoteMatchesTheSharedTable reads ../../../scripts/fixtures/shell-quote.json

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

// The shared table fixes which words stay bare and how the rest are quoted.
// @legion/envoy-client's shellQuote and scripts/dev-postgres.sh's quote read the same cases.
func TestQuoteMatchesTheSharedTable(t *testing.T) {
	raw, err := os.ReadFile("../../../scripts/fixtures/shell-quote.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Word, Quoted string }
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := ShellQuote(c.Word); got != c.Quoted {
			t.Errorf("ShellQuote(%q) = %q, the table's %q", c.Word, got, c.Quoted)
		}
		expectReadBack(t, c.Word)
	}
}

// Words the table does not hold, among them a line break, a character past ASCII and the paths a
// temporary directory may name.
func TestQuote(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"", "''"},
		{"a-b_c", "a-b_c"},
		{"@%+=:,./-", "@%+=:,./-"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{"line\nbreak", "'line\nbreak'"},
		{"caf\u00e9", "'caf\u00e9'"},
		{"$JS", "'$JS'"},
		{"/tmp/tmp with space/x", "'/tmp/tmp with space/x'"},
		{"/tmp/tmp-sq'x/y", `'/tmp/tmp-sq'\''x/y'`},
		{"/tmp/tmp-q?x/*", "'/tmp/tmp-q?x/*'"},
	}
	for _, c := range cases {
		if got := ShellQuote(c.in); got != c.want {
			t.Errorf("ShellQuote(%q) = %q, want %q", c.in, got, c.want)
		}
		expectReadBack(t, c.in)
	}
}

// expectReadBack fails unless sh, handed ShellQuote(word), reads back word whole.
func expectReadBack(t *testing.T, word string) {
	t.Helper()
	out, err := exec.Command("sh", "-c", "printf '%s' "+ShellQuote(word)).Output()
	if err != nil {
		t.Errorf("sh reading %s: %v", ShellQuote(word), err)
	} else if string(out) != word {
		t.Errorf("sh read %s back as %q, want %q", ShellQuote(word), out, word)
	}
}
