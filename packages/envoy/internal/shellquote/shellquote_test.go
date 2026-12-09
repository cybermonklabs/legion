package shellquote_test

//ci:reads packages/envoy/scripts/fixtures/shell-quote.json TestQuoteMatchesTheSharedTable reads ../../scripts/fixtures/shell-quote.json

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/shellquote"
)

// The shared table fixes which words stay bare and which need POSIX shell quoting.
// @legion/envoy-client's shellQuote and scripts/dev-postgres.sh's quote read the same cases.
// Quote keeps shlex.quote's apostrophe spelling so generated infrastructure scripts keep their
// bytes; each word must still read back whole in sh.
func TestQuoteMatchesTheSharedTable(t *testing.T) {
	raw, err := os.ReadFile("../../scripts/fixtures/shell-quote.json")
	require.NoError(t, err)
	var cases []struct{ Word, Quoted string }
	require.NoError(t, json.Unmarshal(raw, &cases))
	for _, c := range cases {
		// Quote spells a ' inside a quoted word as shlex.quote does, '"'"', where the table spells
		// it '\'' (both close the quote, write one ', and reopen it): a case holding a ' is held
		// to the table with that one spelling swapped.
		want := strings.ReplaceAll(c.Quoted, `'\''`, `'"'"'`)
		require.Equal(t, want, shellquote.Quote(c.Word), "Quote(%q), the table's %q", c.Word, c.Quoted)
		out, err := exec.Command("sh", "-c", "printf '%s' "+shellquote.Quote(c.Word)).Output()
		require.NoError(t, err, "sh reading %s", shellquote.Quote(c.Word))
		require.Equal(t, c.Word, string(out), "sh read %s back", shellquote.Quote(c.Word))
	}
}

// The moved core tests keep their cases as well as the paths a temporary directory may name,
// each read back whole.
func TestQuote(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"", "''"},
		{"a-b_c", "a-b_c"},
		{"@%+=:,./-", "@%+=:,./-"},
		{"a b", "'a b'"},
		{"it's", `'it'"'"'s'`},
		{"line\nbreak", "'line\nbreak'"},
		{"caf\u00e9", "'caf\u00e9'"},
		{"$JS", "'$JS'"},
		{"/tmp/tmp with space/x", "'/tmp/tmp with space/x'"},
		{"/tmp/tmp-sq'x/y", `'/tmp/tmp-sq'"'"'x/y'`},
		{"/tmp/tmp-q?x/*", "'/tmp/tmp-q?x/*'"},
	}
	for _, c := range cases {
		require.Equal(t, c.want, shellquote.Quote(c.in), "Quote(%q)", c.in)
		out, err := exec.Command("sh", "-c", "printf '%s' "+shellquote.Quote(c.in)).Output()
		require.NoError(t, err)
		require.Equal(t, c.in, string(out))
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()
	require.Equal(t, `nats-server --config '/tmp/x y' -js ''`,
		shellquote.Join([]string{"nats-server", "--config", "/tmp/x y", "-js", ""}))
}
