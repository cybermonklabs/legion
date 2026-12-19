package testdb

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// Server answers the server the variable DatabaseURLFromEnv names, where that one is set, for a
// run that sets no DatabaseURLEnv (api_pg_stat_test's), and DatabaseURLEnv's otherwise.
func TestServerReadsTheVariableTheFromVariableNames(t *testing.T) {
	// Not parallel: each row sets the process's environment (t.Setenv).
	const own, plain = "postgres://own@127.0.0.1:5433/postgres", "postgres://plain@127.0.0.1:5432/postgres"
	for _, row := range []struct {
		name                  string
		plain, from, named    string
		wantVariable, wantRaw string
		wantSet               bool
	}{
		{"only the from variable", "", "TESTDB_OWN_DATABASE_URL", own, "TESTDB_OWN_DATABASE_URL", own, true},
		{"both", plain, "TESTDB_OWN_DATABASE_URL", own, "TESTDB_OWN_DATABASE_URL", own, true},
		{"a from variable naming an empty one", plain, "TESTDB_OWN_DATABASE_URL", "", DatabaseURLEnv, plain, true},
		{"only the plain variable", plain, "", "", DatabaseURLEnv, plain, true},
		{"neither", "", "", "", DatabaseURLEnv, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(DatabaseURLEnv, row.plain)
			t.Setenv(DatabaseURLFromEnv, row.from)
			t.Setenv("TESTDB_OWN_DATABASE_URL", row.named)
			if got := ServerVariable(); got != row.wantVariable {
				t.Errorf("ServerVariable() = %q, want %q", got, row.wantVariable)
			}
			raw, set, err := Server()
			if raw != row.wantRaw || set != row.wantSet || err != nil {
				t.Errorf("Server() = %q, %t, %v; want %q, %t, nil", raw, set, err, row.wantRaw, row.wantSet)
			}
		})
	}
}

// A server URL that does not parse is answered as set, with an error that names the variable and
// carries nothing of the URL, whose password url.Parse's own error can quote.
func TestServerRefusesAnUnparsedURLWithoutQuotingIt(t *testing.T) {
	// Not parallel: it sets the process's environment (t.Setenv).
	const secret = "s3cret"
	t.Setenv(DatabaseURLFromEnv, "")
	t.Setenv(DatabaseURLEnv, "postgres://user:"+secret+"@host:port/db")
	raw, set, err := Server()
	if raw != "" || !set || err == nil {
		t.Fatalf("Server() = %q, %t, %v; want \"\", true and an error", raw, set, err)
	}
	if text := err.Error(); text != DatabaseURLEnv+" does not parse" || strings.Contains(text, secret) {
		t.Errorf("Server()'s error is %q, want %q", text, DatabaseURLEnv+" does not parse")
	}
}

// stopRecorder is a testing.TB whose Skip and Fatal record their words and end the goroutine, as
// the real ones do, so a row can read what SkipWithoutServer did to its test.
type stopRecorder struct {
	testing.TB
	skipped, failed string
}

func (r *stopRecorder) Helper() {}

func (r *stopRecorder) Skip(args ...any) { r.skipped = fmt.Sprint(args...); runtime.Goexit() }

func (r *stopRecorder) Fatal(args ...any) { r.failed = fmt.Sprint(args...); runtime.Goexit() }

// SkipWithoutServer answers the server's URL where one is set, the from variable's included,
// skips naming both variables where none is, and fails on a URL that does not parse.
func TestSkipWithoutServerSkipsFailsOrAnswersTheServer(t *testing.T) {
	// Not parallel: each row sets the process's environment (t.Setenv).
	const own = "postgres://own@127.0.0.1:5433/postgres"
	for _, row := range []struct {
		name, plain, named          string
		wantRaw, wantSkip, wantFail string
	}{
		{name: "only the from variable", named: own, wantRaw: own},
		{name: "neither", wantSkip: DatabaseURLEnv + " (or the variable " + DatabaseURLFromEnv + " names) must be set to run Postgres-backed tests"},
		{name: "a URL that does not parse", plain: "postgres://user:pw@host:port/db", wantFail: DatabaseURLEnv + " does not parse"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(DatabaseURLEnv, row.plain)
			t.Setenv(DatabaseURLFromEnv, "TESTDB_OWN_DATABASE_URL")
			t.Setenv("TESTDB_OWN_DATABASE_URL", row.named)
			recorder := &stopRecorder{TB: t}
			var raw string
			done := make(chan struct{})
			go func() {
				defer close(done)
				raw = SkipWithoutServer(recorder)
			}()
			<-done
			if raw != row.wantRaw || recorder.skipped != row.wantSkip || recorder.failed != row.wantFail {
				t.Errorf("SkipWithoutServer answered %q, skipped %q, failed %q; want %q, %q, %q",
					raw, recorder.skipped, recorder.failed, row.wantRaw, row.wantSkip, row.wantFail)
			}
		})
	}
}
