package shellword

import (
	"os/exec"
	"testing"
)

// TestWordReadsBackAsItself: each word, quoted, reads back from a real shell as the one argument
// it was, a bare word left bare and any other quoted.
func TestWordReadsBackAsItself(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ in, quoted string }{
		{"plain-word_1.0:a@b/c", "plain-word_1.0:a@b/c"},
		{"", "''"},
		{"two words", "'two words'"},
		{"it's", `'it'\''s'`},
		{"$HOME;rm -rf /", "'$HOME;rm -rf /'"},
	} {
		if got := Word(row.in); got != row.quoted {
			t.Errorf("Word(%q) = %q, want %q", row.in, got, row.quoted)
		}
		out, err := exec.Command("sh", "-c", `printf '%s' `+Word(row.in)).Output()
		if err != nil {
			t.Fatalf("sh reading %s: %v", Word(row.in), err)
		}
		if string(out) != row.in {
			t.Errorf("sh read %s as %q, want %q", Word(row.in), out, row.in)
		}
	}
}

// TestCommandQuotesEachWordAfterThePrefix: the prefix comes first as it is, then agent-secrets,
// then each word quoted.
func TestCommandQuotesEachWordAfterThePrefix(t *testing.T) {
	t.Parallel()
	got := Command("CLOUDSDK_CORE_ACCOUNT=ada@example.com ", "secret", "show", "MY KEY")
	if want := "CLOUDSDK_CORE_ACCOUNT=ada@example.com agent-secrets secret show 'MY KEY'"; got != want {
		t.Errorf("Command = %q, want %q", got, want)
	}
}
