package storetest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PGBinEnv names the directory holding pg_dump and pg_restore when the test host's PATH carries an
// older major version than the Postgres server.
const PGBinEnv = "DISPATCH_TEST_PG_BIN"

var pgVersionPattern = regexp.MustCompile(`\(PostgreSQL\)\s+(\d+)`)

// Restore dumps source with pg_dump --format=custom --no-owner --no-privileges and streams it
// directly into pg_restore --no-owner --no-privileges --exit-on-error on a new empty database,
// then opens a store on the restored database without migrating it and drops it when t ends.
//
// It looks for pg_dump and pg_restore in DISPATCH_TEST_PG_BIN if set, else on PATH, and fails t
// (never skips) if either client is missing or its major version is below the server's.
func Restore(t testing.TB, source *store.Store) *store.Store {
	t.Helper()
	ctx := context.Background()

	dumpPath := findPGClient(t, "pg_dump")
	restorePath := findPGClient(t, "pg_restore")

	var serverVersionNum int
	if err := source.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&serverVersionNum); err != nil {
		t.Fatalf("read server_version_num from source database: %v", err)
	}
	serverMajor := serverVersionNum / 10000
	requirePGClientVersion(t, "pg_dump", dumpPath, serverMajor)
	requirePGClientVersion(t, "pg_restore", restorePath, serverMajor)

	sourceURL := source.Pool.Config().ConnString()
	destURL := Empty(t)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe between pg_dump and pg_restore: %v", err)
	}

	var dumpStderr, restoreStderr bytes.Buffer
	dump := exec.CommandContext(ctx, dumpPath, "--format=custom", "--no-owner", "--no-privileges", sourceURL)
	dump.Stdout = pw
	dump.Stderr = &dumpStderr

	// --no-comments skips COMMENT ON EXTENSION statements that fail for non-superuser test roles
	// when an extension such as vector is preinstalled in template1 by the superuser.
	restore := exec.CommandContext(ctx, restorePath, "--no-owner", "--no-privileges", "--no-comments", "--exit-on-error", "--dbname", destURL)
	restore.Stdin = pr
	restore.Stderr = &restoreStderr

	if err := dump.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		t.Fatalf("start pg_dump (%s): %v", dumpPath, err)
	}
	_ = pw.Close()

	if err := restore.Start(); err != nil {
		_ = pr.Close()
		_ = dump.Process.Kill()
		_ = dump.Wait()
		t.Fatalf("start pg_restore (%s): %v", restorePath, err)
	}
	_ = pr.Close()

	restoreDone := make(chan error, 1)
	go func() {
		restoreDone <- restore.Wait()
	}()
	dumpErr := dump.Wait()
	restoreErr := <-restoreDone

	if dumpErr != nil || restoreErr != nil {
		t.Fatalf("restore database failed: pg_dump err=%v (stderr: %s); pg_restore err=%v (stderr: %s)",
			dumpErr, strings.TrimSpace(dumpStderr.String()),
			restoreErr, strings.TrimSpace(restoreStderr.String()))
	}

	restored, err := store.Open(ctx, destURL)
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	closeThroughTheSharedWait(t, "the restored database pool", restored.Pool)
	return restored
}

func findPGClient(t testing.TB, name string) string {
	t.Helper()
	if dir := os.Getenv(PGBinEnv); dir != "" {
		candidate := filepath.Join(dir, name)
		path, err := exec.LookPath(candidate)
		if err != nil {
			t.Fatalf("%s is missing in %s=%q (%s): %v", name, PGBinEnv, dir, candidate, err)
		}
		return path
	}
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s not found on PATH (or set %s): %v", name, PGBinEnv, err)
	}
	return path
}

func requirePGClientVersion(t testing.TB, name, path string, serverMajor int) {
	t.Helper()
	out, err := exec.Command(path, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("check %s version (%s --version): %v (%s)", name, path, err, strings.TrimSpace(string(out)))
	}
	major, err := parsePGClientMajorVersion(string(out))
	if err != nil {
		t.Fatalf("parse %s version (%s): %v", name, path, err)
	}
	if major < serverMajor {
		t.Fatalf("%s (%s) major version %d is below Postgres server major version %d; set %s to clients matching the server (%s)",
			name, path, major, serverMajor, PGBinEnv, strings.TrimSpace(string(out)))
	}
}

func parsePGClientMajorVersion(output string) (int, error) {
	m := pgVersionPattern.FindStringSubmatch(output)
	if len(m) < 2 {
		return 0, fmt.Errorf("unexpected version output %q", strings.TrimSpace(output))
	}
	return strconv.Atoi(m[1])
}
