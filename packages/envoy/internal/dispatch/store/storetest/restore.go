package storetest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Clients are the paths of a pg_dump and a pg_restore from one place (RequireClients).
type Clients struct {
	dump, restore string
}

const postgresLibraries = "/usr/lib/postgresql"

var clientMajor = regexp.MustCompile(`\(PostgreSQL\) (\d+)`)

// DeclaredClients uses the two PostgreSQL clients in directory and refuses an unusable input.
func DeclaredClients(t testing.TB, directory string) Clients {
	t.Helper()
	if !filepath.IsAbs(directory) {
		t.Fatalf("PostgreSQL clients need an absolute directory, got %q", directory)
	}
	clients := Clients{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
	for _, path := range []string{clients.dump, clients.restore} {
		version, err := exec.CommandContext(t.Context(), path, "--version").CombinedOutput()
		if err != nil || !clientMajor.Match(version) {
			t.Fatalf("read the version of declared PostgreSQL client %s: %v\n%s", path, err, version)
		}
	}
	return clients
}

// RequireClients takes the pg_dump and the pg_restore that PATH gives where both are of the major
// version of database's server or later, else the two of the newest /usr/lib/postgresql/<major>/bin
// that holds both: PATH's pg_wrapper can run an older client after a newer one is installed. It fails
// t, and never skips, where none gives both, naming each pair it tried and the server's version.
func RequireClients(t testing.TB, database *store.Store) Clients {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('server_version_num')::int`).Scan(&number); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	serverMajor := number / 10000
	version := func(path string) (string, bool) {
		output, err := exec.CommandContext(t.Context(), path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), false
		}
		printed := strings.TrimSpace(string(output))
		found := clientMajor.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), false
		}
		major, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), major >= serverMajor
	}
	var tried []string
	take := func(from string, clients Clients) bool {
		dump, dumpFits := version(clients.dump)
		restore, restoreFits := version(clients.restore)
		if dumpFits && restoreFits {
			t.Logf("the restore runs %s and %s, from %s, for a server of %d (server_version_num %d)",
				dump, restore, from, serverMajor, number)
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, dump, restore))
		return false
	}

	onPath := func(client string) string {
		if path, err := exec.LookPath(client); err == nil {
			return path
		}
		return client
	}
	if clients := (Clients{dump: onPath("pg_dump"), restore: onPath("pg_restore")}); take("PATH", clients) {
		return clients
	}
	entries, err := os.ReadDir(postgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", postgresLibraries, err))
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
		directory := filepath.Join(postgresLibraries, strconv.Itoa(major), "bin")
		clients := Clients{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
		if take(directory, clients) {
			return clients
		}
	}
	t.Fatalf("the restore needs a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, number)
	return Clients{}
}

// Dump writes a dump of database, without the rows of the tables excludedData names, to a file of t's
// and returns its path.
func (c Clients) Dump(t testing.TB, database *store.Store, excludedData ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "database.dump")
	c.DumpTo(t, database, path, excludedData...)
	return path
}

// DumpTo writes the database dump to a path supplied by the caller.
func (c Clients) DumpTo(t testing.TB, database *store.Store, path string, excludedData ...string) {
	t.Helper()
	arguments := []string{"--format=custom", "--file=" + path}
	for _, table := range excludedData {
		arguments = append(arguments, "--exclude-table-data=public."+table)
	}
	runClient(t, c.dump, database.Pool.Config().ConnString(), arguments...)
}

// Restore restores dump into a new database of t's (Empty) and returns its connection string.
func (c Clients) Restore(t testing.TB, dump string) string {
	t.Helper()
	target := Empty(t)
	runClient(t, c.restore, target, "--exit-on-error", "--no-owner", "--no-comments", dump)
	return target
}

func runClient(t testing.TB, client, databaseURL string, arguments ...string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("%s: the database URL does not parse", client)
	}
	environment := os.Environ()
	if parsed.User != nil {
		if password, set := parsed.User.Password(); set {
			environment = append(environment, "PGPASSWORD="+password)
		}
		parsed.User = url.User(parsed.User.Username())
	}
	command := exec.CommandContext(t.Context(), client, append([]string{"--dbname=" + parsed.String()}, arguments...)...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s of the database %s: %v\n%s", client, strings.TrimPrefix(parsed.Path, "/"), err, output)
	}
}

// Restore opens a store on a restore of source: a new database of t's that a pg_restore filled from a
// pg_dump of it, which no migration ran over.
func Restore(t testing.TB, source *store.Store) *store.Store {
	t.Helper()
	clients := RequireClients(t, source)
	return clients.OpenRestored(t, clients.Dump(t, source))
}

// OpenRestored opens a store on a fresh database restored from dump.
func (c Clients) OpenRestored(t testing.TB, dump string) *store.Store {
	t.Helper()
	restored, err := store.Open(context.Background(), c.Restore(t, dump), store.WithDecorator(defaultDecorators...))
	if err != nil {
		t.Fatalf("open the restored database: %v", err)
	}
	closeThroughTheSharedWait(t, "the restored database's pool", restored.Pool)
	return restored
}
