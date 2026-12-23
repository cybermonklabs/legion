package dbcompare

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// The command Client starts over a URL that gives a password holds it in no argument, which every
// user of the machine reads (/proc/<pid>/cmdline), and holds it in its environment's PGPASSWORD,
// whether the user info gives it or a password query key does, whose name may be percent-encoded
// and which wins over the user info's; over `?password=` its PGPASSWORD is empty, as libpq reads
// that key over the caller's PGPASSWORD; over a URL that gives none it keeps the caller's. Its
// --dbname is the URL without the password. Then a dump of the test server's database through the
// server's own URL succeeds: under Bazel the server checks that URL's password by SCRAM
// (bazel/postgres/pg_server.sh), so the dump proves the password reaches pg_dump.
func TestAClientKeepsThePasswordOutOfItsArguments(t *testing.T) {
	// Not parallel: it sets the caller's PGPASSWORD.
	const callersOwn = "the-callers-own-not-a-secret"
	t.Setenv("PGPASSWORD", callersOwn)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const bare = "--dbname=postgres://tester@127.0.0.1:5999/postgres?sslmode=disable"
	for _, row := range []struct{ name, url, pgpassword string }{
		{"a password in the user info", "postgres://tester:not-a-secret%40w@127.0.0.1:5999/postgres?sslmode=disable", "not-a-secret@w"},
		{"a password key, percent-encoded, after the user info's",
			"postgres://tester:not-a-secret-first@127.0.0.1:5999/postgres?pass%77ord=not-a-secret-last&sslmode=disable", "not-a-secret-last"},
		{"an empty password key", "postgres://tester@127.0.0.1:5999/postgres?password=&sslmode=disable", ""},
		{"no password", "postgres://tester@127.0.0.1:5999/postgres?sslmode=disable", callersOwn},
	} {
		run, err := command(t.Context(), Command{Program: program, Shown: row.name, DatabaseURL: row.url, Args: []string{"--schema-only"}})
		if err != nil {
			t.Errorf("%s: %v", row.name, err)
			continue
		}
		for _, arg := range run.Args {
			if strings.Contains(arg, "not-a-secret") {
				t.Errorf("%s: the argument %q holds the password", row.name, arg)
			}
		}
		if want := []string{program, "--schema-only", bare}; !slices.Equal(run.Args, want) {
			t.Errorf("%s: the arguments are %q; want %q", row.name, run.Args, want)
		}
		var pgpasswords []string
		for _, entry := range run.Environ() {
			if value, ok := strings.CutPrefix(entry, "PGPASSWORD="); ok {
				pgpasswords = append(pgpasswords, value)
			}
		}
		if !slices.Equal(pgpasswords, []string{row.pgpassword}) {
			t.Errorf("%s: the environment's PGPASSWORD entries are %q; want %q alone", row.name, pgpasswords, row.pgpassword)
		}
	}

	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server whose database the dump reads, as the target's postgres service does", databaseURLEnv)
	}
	if _, _, given, _ := pgdsn.WithoutPassword(server); !given {
		t.Logf("%s gives no password, so the dump shows that the bare URL reaches pg_dump, and not that a password does", databaseURLEnv)
	}
	dump, err := Dump(t.Context(), server, "--schema-only")
	if _, missing := errors.AsType[*exec.Error](err); missing {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dump, "\\restrict "+RestrictKey+"\n") {
		t.Errorf("the dump holds no line `\\restrict %s`, so two dumps of one schema differ on a random key", RestrictKey)
	}
}
