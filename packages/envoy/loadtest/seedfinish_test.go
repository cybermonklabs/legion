package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
)

// seedFinishResolve parses args as `loadgen seed-finish` parses them (parseArgs, which refuses a
// secret on the command line) and resolves the flags, so a test reads what a command line
// resolves to without a database to connect to.
func seedFinishResolve(t *testing.T, args ...string) (seedFinishFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f seedFinishFlags
	f.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return f, err
	}
	return f, f.resolve(fs)
}

// TestSeedFinishReadsItsCredentialsFromFiles: seed-finish runs on the pod that drives the
// deployment, so its two credentials -- the Postgres URL with its password and the Dispatch
// agent bearer -- would be arguments anything that can list processes there reads for the whole
// embedding gate, which waits hours (dispatch://INFRA-988). Each file's content with its
// trailing white space trimmed is the value, and the four refusals are the ones every credential
// of this package is read with (readCredentials).
func TestSeedFinishReadsItsCredentialsFromFiles(t *testing.T) {
	const (
		pg          = "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require"
		token       = "dispatch-agent-token"
		dispatchURL = "http://10.138.0.21:8766"
	)
	// Each file ends in white space, as one written with printf does (vm/vm.sh writes these
	// under the run's own directory).
	pgFile := credentialFileAt(t, "pg-url", pg+"\n")
	tokenFile := credentialFileAt(t, "dispatch-token", token+" \t\n")
	// bothFiles is a command line that gives each credential as a file alone; given replaces one
	// of those files with another path.
	bothFiles := func() []string {
		return []string{"-pg-file", pgFile, "-url", dispatchURL, "-token-file", tokenFile}
	}
	given := func(replace, with string) []string {
		args := bothFiles()
		for i, a := range args {
			if a == replace {
				args[i] = with
			}
		}
		return args
	}

	f, err := seedFinishResolve(t, bothFiles()...)
	if err != nil {
		t.Fatalf("seed-finish given both its credentials as files was refused: %v", err)
	}
	if f.pg != pg || f.token != token {
		t.Errorf("-pg is %q and -token %q, want each its file's content with the trailing white space trimmed",
			redactPG(f.pg), f.token)
	}

	// -pg given with -pg-file too is refused naming the two forms; that -pg has no password, since
	// one with a password is refused before the forms are compared. A -token given at all is
	// refused as a removed flag (TestACredentialOnTheCommandLineIsRefused).
	_, err = seedFinishResolve(t, append(bothFiles(), "-pg", "postgres://dispatch@10.139.0.3:5432/dispatch")...)
	var both *bothCredentialFormsError
	if !errors.As(err, &both) || both.Flag != "-pg" || both.FileFlag != "-pg-file" {
		t.Errorf("-pg given with -pg-file too: refusal %v, want one naming the two forms", err)
	}
	// A file whose connection string pgx cannot parse is refused by -pg alone, before pgx.Connect,
	// whose own refusal of it quotes the string, password included.
	const fileSecret = "file-secret-4c2e"
	unparsed := "host=10.139.0.3 user=dispatch password = '" + fileSecret + "' sslmode=invalid"
	_, err = seedFinishResolve(t, given(pgFile, credentialFileAt(t, "unparsed-pg", unparsed+"\n"))...)
	if err == nil || !strings.Contains(err.Error(), "is not a Postgres URL") || strings.Contains(err.Error(), fileSecret) {
		t.Errorf("a -pg-file pgx cannot parse: refusal %v, want one naming -pg without the password", err)
	}
	for _, c := range []struct{ fileFlag, file string }{{"-pg-file", pgFile}, {"-token-file", tokenFile}} {
		// A file that cannot be read, and one that holds no credential: each refused by the flag
		// and the path, before the first connection.
		absent := filepath.Join(t.TempDir(), "absent")
		for _, bad := range []string{absent, credentialFileAt(t, "empty", "\n")} {
			_, err := seedFinishResolve(t, given(c.file, bad)...)
			if err == nil || !strings.Contains(err.Error(), c.fileFlag) || !strings.Contains(err.Error(), bad) {
				t.Errorf("%s %s: refusal %v, want one naming the flag and the path", c.fileFlag, bad, err)
			}
		}
	}

	// Neither form of the Postgres URL: refused naming both forms, so a caller that gave none
	// reads which flags it has; -url with no bearer file is refused naming -token-file.
	if _, err := seedFinishResolve(t); err == nil || !strings.Contains(err.Error(), "-pg or -pg-file is required") {
		t.Errorf("no -pg and no -pg-file: refusal %v, want one naming both forms", err)
	}
	_, err = seedFinishResolve(t, "-pg-file", pgFile, "-url", dispatchURL)
	if err == nil || !strings.Contains(err.Error(), "-token-file is required with -url") {
		t.Errorf("-url with no bearer file: refusal %v, want one naming -token-file", err)
	}
}

// -only names the boot work seed-finish waits on alone. It takes meaning_vectors; any other name,
// a Work of the boot work among them, is refused naming the ones it takes; and -url and the
// -embed-* flags are refused beside it, since it waits on no deployment.
func TestSeedFinishOnlyTakesAKnownBootWorkAndNoEmbeddingFlag(t *testing.T) {
	pgFile := credentialFileAt(t, "pg-url", "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch\n")
	tokenFile := credentialFileAt(t, "dispatch-token", "dispatch-agent-token\n")
	only := []string{"-pg-file", pgFile, "-only", "meaning_vectors"}
	if f, err := seedFinishResolve(t, only...); err != nil || f.only != "meaning_vectors" {
		t.Fatalf("-only meaning_vectors resolved to %q (%v), want meaning_vectors", f.only, err)
	}
	_, err := seedFinishResolve(t, "-pg-file", pgFile, "-only", "search_indexes")
	if err == nil || !strings.Contains(err.Error(), "search_indexes") || !strings.Contains(err.Error(), "meaning_vectors") {
		t.Errorf("-only search_indexes: refusal %v, want one naming it and meaning_vectors", err)
	}
	for _, extra := range [][]string{
		{"-url", "http://10.138.0.21:8766", "-token-file", tokenFile},
		{"-embed-timeout", "1h"},
		{"-embed-progress", filepath.Join(t.TempDir(), "seedfinish.embed.json")},
	} {
		_, err := seedFinishResolve(t, append(slices.Clone(only), extra...)...)
		if err == nil || !strings.Contains(err.Error(), extra[0]) || !strings.Contains(err.Error(), "-only") {
			t.Errorf("-only with %s: refusal %v, want one naming %s and -only", extra[0], err, extra[0])
		}
	}
}

// fakeSeedDB answers seed-finish's queries: each count query its counts in turn (the last one
// again once they run out), the request_keys table check `keyed` and the search_term_totals table
// check `termTotals`. Every other table check reads false, so the database holds none of the
// server's boot work (a build older than each Work's migration), and no Query is answered. ran is
// every statement in order.
type fakeSeedDB struct {
	counts     map[string][]int64
	keyed      bool
	termTotals bool
	ran        []string
}

type fakeRow struct{ v any }

func (r fakeRow) Scan(dest ...any) error {
	switch d := dest[0].(type) {
	case *int64:
		*d = r.v.(int64)
	case *bool:
		*d = r.v.(bool)
	default:
		return fmt.Errorf("fakeRow: cannot scan into %T", d)
	}
	return nil
}

func (db *fakeSeedDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	db.ran = append(db.ran, sql)
	switch sql {
	case sqlRequestKeysTable:
		return fakeRow{db.keyed}
	case sqlSearchTermTotalsTable:
		return fakeRow{db.termTotals}
	}
	if strings.HasPrefix(sql, "select to_regclass(") {
		return fakeRow{false}
	}
	seq := db.counts[sql]
	if len(seq) > 1 {
		db.counts[sql] = seq[1:]
	}
	return fakeRow{seq[0]}
}

func (db *fakeSeedDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	db.ran = append(db.ran, sql)
	return pgconn.CommandTag{}, nil
}

func (db *fakeSeedDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	db.ran = append(db.ran, sql)
	return nil, fmt.Errorf("fakeSeedDB answers no Query: %s", sql)
}

// fakeFinisher is a seedFinisher on a fake clock that each sleep advances; it logs into logged.
func fakeFinisher(timeout time.Duration, logged *logtest.Buffer) (*seedFinisher, *time.Time) {
	clock := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := &seedFinisher{
		timeout: timeout, poll: seedFinishPoll,
		now:   func() time.Time { return clock },
		sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true },
		lg:    log.New(logged, "", 0),
	}
	return f, &clock
}

// count is how many times sql is in ran.
func count(ran []string, sql string) int {
	n := 0
	for _, s := range ran {
		if s == sql {
			n++
		}
	}
	return n
}
