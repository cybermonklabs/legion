package testdb

import (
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

// SkipWithoutServer answers the server's URL where one is set, the from variable's included,
// skips naming both variables where none is, fails with the same words where none is on GitHub
// Actions (GITHUB_ACTIONS=true), and fails on a URL that does not parse.
func TestSkipWithoutServerSkipsFailsOrAnswersTheServer(t *testing.T) {
	// Not parallel: each row sets the process's environment (t.Setenv).
	const own = "postgres://own@127.0.0.1:5433/postgres"
	const missing = DatabaseURLEnv + " (or the variable " + DatabaseURLFromEnv + " names) must be set to run Postgres-backed tests"
	for _, row := range []struct {
		name, plain, named, actions string
		wantRaw, wantSkip, wantFail string
	}{
		{name: "only the from variable", named: own, wantRaw: own},
		{name: "only the from variable on GitHub Actions", named: own, actions: "true", wantRaw: own},
		{name: "neither", wantSkip: missing},
		{name: "neither on GitHub Actions", actions: "true", wantFail: missing},
		{name: "a URL that does not parse", plain: "postgres://user:pw@host:port/db", wantFail: DatabaseURLEnv + " does not parse"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(DatabaseURLEnv, row.plain)
			t.Setenv(DatabaseURLFromEnv, "TESTDB_OWN_DATABASE_URL")
			t.Setenv("TESTDB_OWN_DATABASE_URL", row.named)
			t.Setenv("GITHUB_ACTIONS", row.actions)
			recorder := &fatalRecorder{TB: t}
			var raw string
			done := make(chan struct{})
			go func() {
				defer close(done)
				raw = SkipWithoutServer(recorder)
			}()
			<-done
			failed := strings.Join(recorder.messages, "\n")
			if raw != row.wantRaw || recorder.skipped != row.wantSkip || failed != row.wantFail {
				t.Errorf("SkipWithoutServer answered %q, skipped %q, failed %q; want %q, %q, %q",
					raw, recorder.skipped, failed, row.wantRaw, row.wantSkip, row.wantFail)
			}
		})
	}
}

// TrimmedServer answers the server's URL without the white space around it, from the variable
// Server reads, so a value with a space or a newline around a valid URL runs; a value of white
// space alone names no server. Server itself still refuses such a value: the trim is for the
// callers that ask for it.
func TestTrimmedServerAnswersTheURLWithoutTheSpaceAroundIt(t *testing.T) {
	// Not parallel: each row sets the process's environment (t.Setenv).
	const valid, secret = "postgres://u@127.0.0.1:5432/postgres", "s3cret"
	for _, row := range []struct {
		name, plain, named      string
		wantRaw, wantErr        string
		wantSet, wantServerFail bool
	}{
		{name: "a newline after the plain variable's URL", plain: " " + valid + "\n", wantRaw: valid, wantSet: true, wantServerFail: true},
		{name: "a tab before the named variable's URL", named: "\t" + valid + " ", wantRaw: valid, wantSet: true, wantServerFail: true},
		{name: "white space alone", plain: "   ", wantSet: false},
		{name: "a URL that does not parse once trimmed", plain: " postgres://user:" + secret + "@host:port/db\n", wantSet: true, wantErr: DatabaseURLEnv + " does not parse", wantServerFail: true},
		{name: "a URL with nothing around it", plain: valid, wantRaw: valid, wantSet: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(DatabaseURLEnv, row.plain)
			t.Setenv(DatabaseURLFromEnv, "TESTDB_OWN_DATABASE_URL")
			t.Setenv("TESTDB_OWN_DATABASE_URL", row.named)
			raw, set, err := TrimmedServer()
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if raw != row.wantRaw || set != row.wantSet || gotErr != row.wantErr || strings.Contains(gotErr, secret) {
				t.Errorf("TrimmedServer() = %q, %t, %q; want %q, %t, %q", raw, set, gotErr, row.wantRaw, row.wantSet, row.wantErr)
			}
			if _, _, err := Server(); (err != nil) != row.wantServerFail {
				t.Errorf("Server() answered the error %v for the same value; want an error: %t", err, row.wantServerFail)
			}
		})
	}
}
