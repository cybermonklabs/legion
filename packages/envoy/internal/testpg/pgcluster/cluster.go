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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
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
		conn.Close(context.Background())
		return nil, true
	})
	bounded, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the isolated PostgreSQL server URL does not parse")
	}
	return *bounded
}

type serverUnavailable string

func (e serverUnavailable) Error() string { return string(e) }

func makePristineData() (dir, postgres string, err error) {
	initdb, postgres, err := serverPrograms()
	if err != nil {
		return "", "", err
	}
	if os.Geteuid() == 0 {
		return "", "", serverUnavailable("initdb and postgres cannot run as root")
	}
	dir, err = os.MkdirTemp("", "testpg-pristine-")
	if err != nil {
		return "", "", err
	}
	if out, err := exec.Command(initdb, "-D", dir, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--no-locale", "--no-sync", "--no-instructions").CombinedOutput(); err != nil {
		return dir, "", fmt.Errorf("%s: %v\n%s", initdb, err, out)
	}
	return dir, postgres, nil
}

func serverPrograms() (initdb, postgres string, err error) {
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
