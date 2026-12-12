package storetest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// Exercise the public command helper on every original corpus URL, not on net/url's parsed
// form: net/url rejects the multi-host IPv6 cases and rewrites some user-info escapes and raw
// @ delimiters. The string API keeps those cases testable and follows libpq instead.
func TestPostgresCommandKeepsTheSharedPgURLCorpusPasswordsOutOfArgv(t *testing.T) {
	body, err := os.ReadFile("../../../../scripts/fixtures/pg-url.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Accepted []struct {
			URL          string
			Bare         string
			Password     *string
			LibpqRefuses string `json:"libpq_refuses"`
		}
		Refused []struct {
			URL string
		}
	}
	if err := json.Unmarshal(body, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Accepted) == 0 || len(corpus.Refused) == 0 {
		t.Fatal("the shared pg-url corpus must hold accepted and refused URLs")
	}
	for i, accepted := range corpus.Accepted {
		t.Run(fmt.Sprintf("accepted_%02d", i+1), func(t *testing.T) {
			const inherited = "the-callers-own-password"
			t.Setenv("PGPASSWORD", inherited)
			command := PostgresCommand(t, accepted.URL, "psql", "--no-password", "--command=select 1")
			wantArgs := []string{"psql", "--dbname=" + accepted.Bare, "--no-password", "--command=select 1"}
			if !slices.Equal(command.Args, wantArgs) {
				t.Errorf("arguments = %q, want %q", command.Args, wantArgs)
			}
			wantPassword := inherited
			if accepted.Password != nil {
				wantPassword = *accepted.Password
			}
			// os/exec uses the last value of a repeated environment key.
			var password string
			var given bool
			for _, entry := range command.Env {
				if value, ok := strings.CutPrefix(entry, "PGPASSWORD="); ok {
					password, given = value, true
				}
			}
			if !given || password != wantPassword {
				t.Errorf("PGPASSWORD = %q (present: %t), want %q", password, given, wantPassword)
			}
			// The corpus's BOM-prefixed query key is not password: libpq refuses that key,
			// and the corpus requires it to stay untouched rather than be treated as a secret.
			if accepted.LibpqRefuses == "" && strings.Contains(command.String(), "not-a-secret") {
				t.Errorf("the command line exposes a corpus password: %s", command.String())
			}
			if got := os.Getenv("PGPASSWORD"); got != inherited {
				t.Errorf("the caller's PGPASSWORD changed to %q, want %q", got, inherited)
			}
		})
	}
	for i, refused := range corpus.Refused {
		t.Run(fmt.Sprintf("refused_%02d", i+1), func(t *testing.T) {
			returned := false
			message := fatalOf(t, func(tb testing.TB) {
				PostgresCommand(tb, refused.URL, "psql")
				returned = true
			})
			if returned {
				t.Error("a refused URL returned a command that a caller could run")
			}
			if strings.Contains(message, "not-a-secret") || strings.Contains(message, refused.URL) {
				t.Errorf("the refusal exposes the URL or its password: %q", message)
			}
		})
	}
}
