// Package pgcluster starts isolated native PostgreSQL clusters for tests which
// mutate cluster-wide roles. It links no container runtime. TestMain wraps its
// run in Main so initdb runs once and each test starts a pristine copy.
package pgcluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

var pristine struct {
	data, postgres string
	err            error
}

// Main prepares one untouched initdb directory and removes it after run. A
// missing native server is recorded here, then reported only by tests asking
// for a cluster, so unrelated tests keep their existing behavior.
func Main(m interface{ Run() int }) int {
	pristine.data, pristine.postgres, pristine.err = makePristineData()
	if pristine.data != "" {
		defer os.RemoveAll(pristine.data)
	}
	return m.Run()
}

// Start returns an isolated cluster's postgres database as its administrator.
// required makes missing binaries/root execution fail everywhere; false keeps
// the old storetest behavior of skipping those resources outside GitHub Actions.
// Non-administrator logins authenticate with SCRAM; postgres alone uses trust.
func Start(t *testing.T, required bool) url.URL {
	t.Helper()
	var unavailable serverUnavailable
	if !required && errors.As(pristine.err, &unavailable) {
		testdb.SkipOutsideCI(t, "%s", unavailable)
	}
	if pristine.err != nil {
		t.Fatal(pristine.err)
	}
	if pristine.data == "" {
		t.Fatal("pgcluster.Main must wrap this test binary's TestMain")
	}
	began := time.Now()
	data := filepath.Join(t.TempDir(), "data")
	if err := os.CopyFS(data, os.DirFS(pristine.data)); err != nil {
		t.Fatalf("copy the untouched PostgreSQL data directory: %v", err)
	}
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if required {
		if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("local all postgres trust\nlocal all all scram-sha-256\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const port = "5432" // No TCP bind: every cluster has a socket directory of its own.
	sockets := testtmp.Dir(t, ".s.PGSQL."+port)
	// pg_textsearch.compress_segments is off on every test server, as production's Cloud SQL flag
	// sets it (testpg.Server); without the extension loaded, PostgreSQL keeps it as a placeholder.
	server := exec.Command(pristine.postgres, "-D", data, "-p", port,
		"-c", "listen_addresses=", "-c", "unix_socket_directories="+sockets, "-c", "fsync=off",
		"-c", "pg_textsearch.compress_segments=off")
	var output bytes.Buffer
	server.Stdout, server.Stderr = &output, &output
	if err := startServer(server); err != nil {
		t.Fatalf("start the isolated PostgreSQL server: %v", err)
	}
	started := time.Now()
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = server.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		if err := server.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("send the isolated PostgreSQL server SIGINT: %v", err)
		}
		testwait.Receive(t, "the isolated PostgreSQL server to exit after SIGINT", exited)
		if exit != nil {
			t.Errorf("the isolated PostgreSQL server exited with %v", exit)
		}
		if t.Failed() {
			t.Logf("the isolated PostgreSQL server wrote:\n%s", &output)
		}
	})
	own := url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20") + "&port=" + port}
	raw := testdb.WithConnectDeadline(t, own.String())
	var ready time.Time
	testwait.Until(t, "the isolated PostgreSQL server to accept connections", func() (error, bool) {
		select {
		case <-exited:
			t.Fatalf("the isolated PostgreSQL server exited before accepting connections: %v", exit)
		default:
		}
		conn, err := pgx.Connect(context.Background(), raw)
		if err != nil {
			return err, false
		}
		ready = time.Now()
		conn.Close(context.Background())
		return nil, true
	})
	// The copy and start through the first connection, with the server's own pid, as
	// process-start and process-ready; Main's once-per-binary initdb is process-prepare.
	if err := testservicetiming.Process("postgres", server.Process.Pid, began, started, ready, testservicetiming.Server(testdb.Endpoint(own.String()))); err != nil {
		t.Fatal(err)
	}
	bounded, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the isolated PostgreSQL server URL does not parse")
	}
	return *bounded
}

type serverUnavailable string

func (e serverUnavailable) Error() string { return string(e) }

// makePristineData has initdb make the untouched data directory, and appends its making, from its
// directory to initdb's exit, to the timing file as process-prepare with initdb's pid
// (testservicetiming.Preparation). An append that fails is answered as an error, so that each test
// that asks Start for a cluster fails with it.
func makePristineData() (dir, postgres string, err error) {
	initdb, postgres, err := serverPrograms()
	if err != nil {
		return "", "", err
	}
	if os.Geteuid() == 0 {
		return "", "", serverUnavailable("initdb and postgres cannot run as root")
	}
	began := time.Now()
	dir, err = os.MkdirTemp("", "testpg-pristine-")
	if err != nil {
		return "", "", err
	}
	made := exec.Command(initdb, "-D", dir, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--no-locale", "--no-sync", "--no-instructions")
	if out, err := made.CombinedOutput(); err != nil {
		return dir, "", fmt.Errorf("%s: %v\n%s", initdb, err, out)
	}
	if err := testservicetiming.Preparation("postgres", made.Process.Pid, began, time.Now()); err != nil {
		return dir, "", fmt.Errorf("time the untouched PostgreSQL data directory: %w", err)
	}
	return dir, postgres, nil
}

// postgresEnv optionally names the runfiles path of the pinned PostgreSQL 18's bin/postgres.
// An opted-in target supplies $(rlocationpath //bazel/postgres:bin_postgres) and that archive's
// tree in data. With no variable, serverPrograms keeps the host lookup.
const postgresEnv = "BROKER_TEST_POSTGRES"

// serverPrograms is the paths of initdb and postgres. With postgresEnv present they come only
// from the test's runfiles, under RUNFILES_DIR or TEST_SRCDIR, with initdb beside postgres so both
// are of one release. Missing or invalid archive inputs are errors, never a host lookup.
// Otherwise they are in the directory pg_config --bindir names where pg_config is on the PATH,
// and on the PATH where it is not; one missing there is a serverUnavailable naming it.
func serverPrograms() (initdb, postgres string, err error) {
	if rel, configured := os.LookupEnv(postgresEnv); configured {
		root := os.Getenv("RUNFILES_DIR")
		if root == "" {
			root = os.Getenv("TEST_SRCDIR")
		}
		switch {
		case !filepath.IsLocal(filepath.FromSlash(rel)):
			return "", "", fmt.Errorf("%s must name a relative path inside the test's runfiles", postgresEnv)
		case root == "":
			return "", "", fmt.Errorf("%s is set, but neither RUNFILES_DIR nor TEST_SRCDIR is set", postgresEnv)
		}
		postgres = filepath.Join(root, filepath.FromSlash(rel))
		initdb = filepath.Join(filepath.Dir(postgres), "initdb")
		for _, program := range []string{initdb, postgres} {
			info, err := os.Stat(program)
			switch {
			case err != nil:
				return "", "", fmt.Errorf("the pinned PostgreSQL 18 in the test's runfiles: %w", err)
			case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
				return "", "", fmt.Errorf("the pinned PostgreSQL 18 in the test's runfiles: %s is not an executable file", program)
			}
		}
		return initdb, postgres, nil
	}
	find := exec.LookPath
	if config, err := exec.LookPath("pg_config"); err == nil {
		out, err := exec.Command(config, "--bindir").Output()
		if err != nil {
			return "", "", fmt.Errorf("pg_config --bindir: %w", err)
		}
		bin := strings.TrimSpace(string(out))
		find = func(name string) (string, error) { return exec.LookPath(filepath.Join(bin, name)) }
	}
	program := func(name string) (string, error) {
		path, err := find(name)
		if err != nil {
			return "", serverUnavailable(fmt.Sprintf("an isolated PostgreSQL server requires %s: %v", name, err))
		}
		return path, nil
	}
	if initdb, err = program("initdb"); err != nil {
		return "", "", err
	}
	if postgres, err = program("postgres"); err != nil {
		return "", "", err
	}
	return initdb, postgres, nil
}
