package main

import (
	"cmp"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const continuationPGBinEnv = "LOADTEST_PG_POSTGRES"

func continuationPGBin() (string, error) {
	rel, ok := os.LookupEnv(continuationPGBinEnv)
	if !ok {
		return "/usr/lib/postgresql/18/bin", nil
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", fmt.Errorf("%s=%q names no file of the test's runfiles", continuationPGBinEnv, rel)
	}
	return filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))), nil
}

func continuationPGEnv(bin string) []string {
	return append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(bin, "..", "lib"))
}

func continuationPostgres(t *testing.T) (string, string) {
	t.Helper()
	bin, err := continuationPGBin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "initdb")); err != nil {
		testdb.SkipOutsideCI(t, "the copy safety tests need PostgreSQL 18's initdb, pg_ctl and psql: %v", err)
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Env = continuationPGEnv(bin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	run("initdb", "-D", data, "-U", "postgres", "--auth=trust", "--no-locale")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	options := fmt.Sprintf("-h 127.0.0.1 -p %d -c unix_socket_directories=''", port)
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o", options, "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("host all copy_credential 127.0.0.1/32 scram-sha-256\nhost all all 127.0.0.1/32 trust\nlocal all all trust\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("pg_ctl", "-D", data, "reload")
	return bin, fmt.Sprintf("postgresql://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
}
