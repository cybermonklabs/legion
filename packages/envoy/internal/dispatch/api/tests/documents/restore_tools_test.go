//go:build testhooks

package documents_test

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

type r3RestoreTools struct {
	dump, restore string
}

const r3PostgresLibraries = "/usr/lib/postgresql"

func requireR3RestoreTools(t *testing.T, database *store.Store) r3RestoreTools {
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
	take := func(from string, tools r3RestoreTools) bool {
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

	onPath := func(tool string) string {
		if path, err := exec.LookPath(tool); err == nil {
			return path
		}
		return tool
	}
	if tools := (r3RestoreTools{dump: onPath("pg_dump"), restore: onPath("pg_restore")}); take("PATH", tools) {
		return tools
	}
	entries, err := os.ReadDir(r3PostgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", r3PostgresLibraries, err))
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
		directory := filepath.Join(r3PostgresLibraries, strconv.Itoa(libraryMajor), "bin")
		tools := r3RestoreTools{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
		if take(directory, tools) {
			return tools
		}
	}
	t.Fatalf("the restore needs a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, number)
	return r3RestoreTools{}
}

func r3RunTool(t *testing.T, tool, databaseURL string, arguments ...string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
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
