package store

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openContentReaderGrantStore gives a store on a server of its own, without the read login, with every migration before
// the version first.
func openContentReaderGrantStore(t *testing.T, first int) *Store {
	t.Helper()
	bin := os.Getenv("PGBIN")
	env := append(os.Environ(), "TZ=UTC")
	if bin == "" {
		config, err := exec.LookPath("pg_config")
		if err != nil {
			t.Fatalf("find pg_config for the private producer-grant cluster: %v", err)
		}
		output, err := exec.CommandContext(testwait.Context(t), config, "--bindir").Output()
		if err != nil {
			t.Fatalf("read the native Postgres binary directory: %v", err)
		}
		bin = strings.TrimSpace(string(output))
	} else {
		env = append(env, "LOCPATH="+filepath.Join(bin, "..", "share", "locale"))
		if os.Getenv("TEST_SRCDIR") != "" {
			path := t.TempDir()
			locale := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = \"-a\" ] || exit 2\nprintf '%s\\n' C C.utf8 en_US.utf8 POSIX\n"
			if err := os.WriteFile(filepath.Join(path, "locale"), []byte(locale), 0o555); err != nil {
				t.Fatal(err)
			}
			env = append(env, "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
	}
	data := filepath.Join(t.TempDir(), "data")
	sockets := testtmp.Dir(t, ".s.PGSQL.5432")
	ctx := testwait.Context(t)
	initdb := exec.CommandContext(ctx, filepath.Join(bin, "initdb"), "-D", data, "-U", "postgres",
		"--auth=trust", "--encoding=UTF8", "--locale=en_US.utf8", "--no-sync", "-c", "dynamic_shared_memory_type=mmap")
	initdb.Env = env
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("init the private producer-grant Postgres: %v\n%s", err, out)
	}
	cmd := exec.Command(filepath.Join(bin, "postgres"), "-D", data, "-p", "5432", "-c", "listen_addresses=",
		"-c", "unix_socket_directories="+sockets, "-c", "shared_preload_libraries=pg_textsearch",
		"-c", "pg_textsearch.compress_segments=off", "-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off")
	cmd.Env = env
	server := cmdtest.Start(t, "private producer-grant Postgres", cmd)
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("private producer-grant Postgres exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	dsn := url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20")}
	serverURL := testdb.WithConnectDeadline(t, dsn.String())
	testwait.Until(t, "private producer-grant Postgres to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("private producer-grant Postgres exited before accepting a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
	databaseURL := testdb.DatabaseOn(t, serverURL, "", "content_reader_grants")
	database, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the private producer-grant pool to close", database.Pool.Close) })
	withTestDeadline(t, database)
	prerequisites := migrationSubset(t, migrationFiles, func(version int) bool {
		return version < first
	})
	if err := database.migrate(ctx, prerequisites); err != nil {
		t.Fatalf("migrate the actual producer prerequisites: %v", err)
	}
	return database
}
