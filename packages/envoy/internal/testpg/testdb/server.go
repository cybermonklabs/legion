package testdb

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
)

// DatabaseURLEnv names the Postgres server the tests run against. Its database path is ignored:
// a test makes a database of its own on the server (DatabaseOn, storetest.Open).
const DatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// DatabaseURLFromEnv, where it is set, names another variable that names the server in place of
// DatabaseURLEnv, for a test binary whose tests need a server of their own: the Bazel target
// //packages/envoy/internal/dispatch/api:api_pg_stat_test sets it to DISPATCH_PG_STAT_DATABASE_URL,
// the URL its service gives of a Postgres of its own that preloads pg_stat_statements, and sets no
// DatabaseURLEnv. Where the variable it names is unset or empty, the server is DatabaseURLEnv's,
// so a run that sets only DatabaseURLEnv still chooses the server.
const DatabaseURLFromEnv = "DISPATCH_TEST_DATABASE_URL_FROM"

// ServerVariable is the variable that names the server: the one DatabaseURLFromEnv names where
// that one is set and not empty, and DatabaseURLEnv otherwise. A test names it in what it prints.
func ServerVariable() string {
	if from := os.Getenv(DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		return from
	}
	return DatabaseURLEnv
}

// Server reads the server's variable (ServerVariable): raw is its value, set is whether it names
// one, and err, where it does not parse, is a fixed text that carries nothing of the URL. url.Parse's
// error quotes the URL, and even the error it wraps can (an invalid port's quotes what follows the
// authority's last colon, which for a password holding an unescaped '#', '/' or '?' is the
// password's first part). Every test reads the server's URL through here, TrimmedServer or
// SkipWithoutServer, so each test of a binary whose server DatabaseURLFromEnv names runs on that
// server rather than skipping (internal/textcheck's TestEveryTestServerReadGoesThroughTestdb).
func Server() (raw string, set bool, err error) {
	return read(false)
}

// TrimmedServer is Server on the variable's value without the white space around it, for the two
// tests whose own read trimmed it before the variable moved here (cmd/dispatch's defectsDatabase
// and TestABootCreatesPgTextsearchInADatabaseMadeFromTemplate0): a value with a space or a newline
// around a valid URL names that URL, and one of white space alone names no server. Server does not
// trim, as storetest's read never did.
func TrimmedServer() (raw string, set bool, err error) {
	return read(true)
}

// read is Server, and with trim TrimmedServer.
func read(trim bool) (raw string, set bool, err error) {
	variable := ServerVariable()
	raw = os.Getenv(variable)
	if trim {
		raw = strings.TrimSpace(raw)
	}
	if raw == "" {
		return "", false, nil
	}
	if _, err = url.Parse(raw); err != nil {
		return "", true, errors.New(variable + " does not parse")
	}
	return raw, true, nil
}

// SkipWithoutServer is the test server's URL (Server) for a test that needs one: where no server
// is set it skips t, naming the variables that set one, and on GitHub Actions, where the job
// starts the server, it fails t with the same words, since a skip there would test nothing
// (SkipOutsideCI). It fails t when the URL does not parse.
func SkipWithoutServer(t testing.TB) string {
	t.Helper()
	raw, set, err := Server()
	if !set {
		SkipOutsideCI(t, "%s (or the variable %s names) must be set to run Postgres-backed tests", DatabaseURLEnv, DatabaseURLFromEnv)
	}
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
