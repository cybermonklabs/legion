package storetest

import (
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

// DumpTools are the paths of the pg_dump and the pg_restore a dump and its restore run, one pair
// from one place (RequireDumpTools).
type DumpTools struct {
	dump, restore string
}

// postgresLibraries holds a directory <major>/bin for each major of PostgreSQL's client that
// Debian's and Ubuntu's postgresql-client-<major> installed, each with its pg_dump and pg_restore.
const postgresLibraries = "/usr/lib/postgresql"

// RequireDumpTools answers the pg_dump and the pg_restore the restore runs, both of the
// server's major version or later, which a dump of the server needs ("pg_dump N dumps servers
// <= N", packages/envoy/deploy/scripts/autodeploy.sh). It takes the two PATH gives where both run
// and print such a major, else the two of the newest postgresLibraries/<major>/bin where both
// run and print such a major: PATH can give an older major first, as on CI's runner, whose
// /usr/bin/pg_dump, postgresql-common's pg_wrapper, printed 16.16 after
// postgresql-client-18 installed its two in /usr/lib/postgresql/18/bin. It logs the two it takes,
// with their versions, and where no pair is it fails t, naming each pair it tried, with what each
// tool printed for --version or why it did not run, and the server's version.
func RequireDumpTools(t *testing.T, database *store.Store) DumpTools {
	t.Helper()
	var serverVersion string
	if err := database.Pool.QueryRow(t.Context(), `show server_version_num`).Scan(&serverVersion); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	number, err := strconv.Atoi(serverVersion)
	if err != nil {
		t.Fatalf("the server's version %q is no number: %v", serverVersion, err)
	}
	serverMajor := number / 10000
	major := regexp.MustCompile(`\(PostgreSQL\) (\d+)`)
	// version answers the tool at path and what it prints for --version, or why it does not run,
	// and whether it runs and prints a major of the server's or later.
	version := func(path string) (string, bool) {
		output, err := exec.CommandContext(t.Context(), path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), false
		}
		printed := strings.TrimSpace(string(output))
		found := major.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), false
		}
		toolMajor, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), toolMajor >= serverMajor
	}
	var tried []string
	// take answers whether both of tools run and print a major of the server's or later, and
	// logs them where they do; where they do not, it adds them to tried, as from's pair.
	take := func(from string, tools DumpTools) bool {
		dump, dumpFits := version(tools.dump)
		restore, restoreFits := version(tools.restore)
		if dumpFits && restoreFits {
			t.Logf("the restore runs %s and %s, from %s, for a server of %d (server_version_num %d)",
				dump, restore, from, serverMajor, number)
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, dump, restore))
		return false
	}

	// A tool PATH does not give stays its bare name, which fails to run with exec.LookPath's error.
	onPath := func(tool string) string {
		if path, err := exec.LookPath(tool); err == nil {
			return path
		}
		return tool
	}
	if tools := (DumpTools{dump: onPath("pg_dump"), restore: onPath("pg_restore")}); take("PATH", tools) {
		return tools
	}
	entries, err := os.ReadDir(postgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", postgresLibraries, err))
	}
	var majors []int
	for _, entry := range entries {
		if libraryMajor, err := strconv.Atoi(entry.Name()); err == nil {
			majors = append(majors, libraryMajor)
		}
	}
	slices.Sort(majors)
	slices.Reverse(majors)
	for _, libraryMajor := range majors {
		directory := filepath.Join(postgresLibraries, strconv.Itoa(libraryMajor), "bin")
		tools := DumpTools{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
		if take(directory, tools) {
			return tools
		}
	}
	t.Fatalf("the restore needs a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, number)
	return DumpTools{}
}

// Dump writes database whole, with tools' pg_dump, into a dump of pg_dump's custom format (-Fc)
// under t's own directory, the data of each of excludedData left out, and answers its path.
func Dump(t *testing.T, tools DumpTools, database *store.Store, name string, excludedData ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".dump")
	arguments := []string{"--format=custom", "--file=" + path}
	for _, table := range excludedData {
		arguments = append(arguments, "--exclude-table-data=public."+table)
	}
	runTool(t, tools.dump, database.Pool.Config().ConnString(), arguments...)
	return path
}

// Restore restores dump into a new database of the test's own (Empty: a file copy with JIT off,
// dropped when the test ends) with tools' pg_restore, and answers its connection string.
//
// The restore stops at its first error, writes no owner, and writes no comment: the new database
// is a copy of template1, which on a server can hold already an extension the dump creates, owned
// by another role, as the issue pods' test server holds vector, so the dump's COMMENT ON EXTENSION
// is refused to the role that restores it. No read reads a comment.
func Restore(t *testing.T, tools DumpTools, dump string) string {
	t.Helper()
	target := Empty(t)
	runTool(t, tools.restore, target, "--exit-on-error", "--no-owner", "--no-comments", dump)
	return target
}

// runTool runs the pg_dump or pg_restore at the path tool, one RequireDumpTools answered, with
// arguments on the database databaseURL names, given as --dbname with no password and the
// password in PGPASSWORD for that one command, so no password is in a process's arguments. A
// failure names the tool by its path, the database's name and the tool's output, never the URL.
func runTool(t *testing.T, tool, databaseURL string, arguments ...string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatalf("%s: the database URL does not parse", tool)
	}
	environment := os.Environ()
	if parsed.User != nil {
		if password, set := parsed.User.Password(); set {
			environment = append(environment, "PGPASSWORD="+password)
		}
		parsed.User = url.User(parsed.User.Username())
	}
	command := exec.CommandContext(t.Context(), tool, append([]string{"--dbname=" + parsed.String()}, arguments...)...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s of the database %s: %v\n%s", tool, strings.TrimPrefix(parsed.Path, "/"), err, output)
	}
}
