// Package pgclienttest finds native PostgreSQL clients for tests that dump and restore files.
// It imports no Dispatch package, so the store package's own tests can use it.
//
// pg_restore --jobs needs a file it can seek. DISPATCH_TEST_PG_BIN's service-container wrappers
// see no file of the runner, so file-based restores need native clients. storetest.Restore streams
// through standard input and output instead, so it may use those wrappers.
package pgclienttest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Clients are the paths of a pg_dump and a pg_restore from one place (Require).
type Clients struct {
	Dump, Restore string
}

// libraries holds a directory <major>/bin for each major of PostgreSQL's client that Debian's and
// Ubuntu's postgresql-client-<major> installed, each with its pg_dump and pg_restore.
const libraries = "/usr/lib/postgresql"

var clientMajor = regexp.MustCompile(`\(PostgreSQL\)\s+(\d+)`)

// Require takes the pg_dump and pg_restore on PATH if both print the server's major or later,
// else the pair from the newest /usr/lib/postgresql/<major>/bin that does. serverVersionNum is
// PostgreSQL's server_version_num. pg_dump N can dump servers up to N, and PATH's pg_wrapper can
// run an older client even after a newer postgresql-client-<major> is installed.
// Require logs the chosen paths and versions, or fails t, never skipping, with every pair tried,
// each client's version or execution error, and the server's version.
func Require(t testing.TB, serverVersionNum int) Clients {
	t.Helper()
	serverMajor := serverVersionNum / 10000
	version := func(path string) (string, bool) {
		out, err := exec.CommandContext(t.Context(), path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), false
		}
		printed := strings.TrimSpace(string(out))
		found := clientMajor.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), false
		}
		major, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), major >= serverMajor
	}
	var tried []string
	take := func(from string, clients Clients) bool {
		dump, dumpFits := version(clients.Dump)
		restore, restoreFits := version(clients.Restore)
		if dumpFits && restoreFits {
			t.Logf("the dump and the restore run %s and %s, from %s, for a server of %d (server_version_num %d)",
				dump, restore, from, serverMajor, serverVersionNum)
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, dump, restore))
		return false
	}

	// A client PATH does not give stays its bare name, which fails to run with exec.LookPath's
	// error.
	onPath := func(name string) string {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
		return name
	}
	if clients := (Clients{Dump: onPath("pg_dump"), Restore: onPath("pg_restore")}); take("PATH", clients) {
		return clients
	}
	entries, err := os.ReadDir(libraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", libraries, err))
	}
	var majors []int
	for _, entry := range entries {
		if major, err := strconv.Atoi(entry.Name()); err == nil {
			majors = append(majors, major)
		}
	}
	slices.Sort(majors)
	slices.Reverse(majors)
	for _, major := range majors {
		directory := filepath.Join(libraries, strconv.Itoa(major), "bin")
		clients := Clients{Dump: filepath.Join(directory, "pg_dump"), Restore: filepath.Join(directory, "pg_restore")}
		if take(directory, clients) {
			return clients
		}
	}
	t.Fatalf("a dump of the server and its restore need a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, serverVersionNum)
	return Clients{}
}
