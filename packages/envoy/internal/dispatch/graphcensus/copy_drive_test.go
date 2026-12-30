package graphcensus

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedFrameDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := copiedFrameDatabase(t)
	ctx := context.Background()
	var run, binary, dsnFile, out string
	return []StoreDrive{{
		Name:  "loadtest/copy_scrub.go#finishPrivateData",
		Sites: []string{"loadtest/copy_scrub.go#finishPrivateData"}, Database: database,
		Ready: func(t *testing.T) {
			t.Helper()
			run = olderPodRun(t, database, model.Actor{Kind: "user", ID: "alice"}, "",
				"CopiedFramePrivateQuestion", "CopiedFramePrivateAnswer")
			giveRunItsNode(t, database, run)
			if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at)
				values ('copied-frame-session', 'A titled session of the copied frames', now())`); err != nil {
				t.Fatal(err)
			}
			binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "loadgen", Dir: "../../../loadtest"})
			out = t.TempDir()
			dsnFile = filepath.Join(out, "database-url")
			if err := os.WriteFile(dsnFile, []byte(database.Pool.Config().ConnString()), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		Drive: func(t *testing.T) {
			t.Helper()
			snapshot := time.Now().UTC().Format(time.RFC3339)
			publicProjects := filepath.Join(out, "public-projects.json")
			var reading []byte
			if err := database.Pool.QueryRow(ctx, `select jsonb_build_object('read_at', $1::text,
				'public_projects', jsonb_agg(key)) from projects where visibility <> 'private'`,
				snapshot).Scan(&reading); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(publicProjects, reading, 0o600); err != nil {
				t.Fatal(err)
			}
			process := cmdtest.Start(t, "loadgen copy", exec.Command(binary, "copy",
				"-dsn-file", dsnFile, "-target", "cloudsql", "-instance", "copy-census",
				"-instance-prefix", "copy-", "-prod-address", "192.0.2.1",
				"-multiple", "1", "-private-projects", "none", "-public-projects", publicProjects, "-out", out,
				"-recovery-point", snapshot, "-build-start", snapshot))
			process.WaitExit(t, "the offline copy finishes")
			if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
				t.Fatalf("loadgen copy exited %d; it wrote:\n%s", code, process.Output)
			}
			var canonical bool
			if err := database.Pool.QueryRow(ctx, `select count(*) = 1 and bool_and(t.to_id =
				jsonb_build_object('sequence', e.sequence, 'name', e.name, 'data', e.data)::text)
				and bool_and(e.data::text not like '%CopiedFramePrivateAnswer%')
				from graph_tuples t join going_events e on e.request_id::text = t.from_id
				and e.sequence = (t.to_id::jsonb->>'sequence')::integer
				where t.from_kind = 'interaction' and t.from_id = $1 and t.kind = 'frame' and t.to_kind = 'value'`,
				run).Scan(&canonical); err != nil {
				t.Fatal(err)
			}
			if !canonical {
				t.Fatal("the copied frame differs from its scrubbed stream row")
			}
		},
		Counts: map[StoredKind][]string{},
	}}
}

func copiedFrameDatabase(t *testing.T) *store.Store {
	t.Helper()
	postgres := os.Getenv("DISPATCH_TEST_POSTGRES")
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		if postgres == "" || !filepath.IsLocal(postgres) {
			t.Fatal("DISPATCH_TEST_POSTGRES must name the pinned Postgres binary in TEST_SRCDIR")
		}
		postgres = filepath.Join(root, postgres)
	} else if postgres == "" {
		t.Fatal("set DISPATCH_TEST_POSTGRES to Postgres 18's postgres binary with vector and pg_textsearch installed")
	}
	data := filepath.Join(t.TempDir(), "data")
	ctx := testwait.Context(t)
	initdb := exec.CommandContext(ctx, filepath.Join(filepath.Dir(postgres), "initdb"),
		"-D", data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-sync")
	initdb.Env = []string{"TZ=UTC"}
	if output, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("initialize the isolated copy database: %v\n%s", err, output)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(postgres, "-D", data, "-p", port,
		"-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories=",
		"-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off",
		"-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off",
		"-c", "full_page_writes=off", "-c", "synchronous_commit=off")
	command.Env = []string{"TZ=UTC"}
	server := cmdtest.Start(t, "the isolated copy Postgres", command)
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("the isolated copy Postgres exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	adminURL := testdb.WithConnectDeadline(t, fmt.Sprintf("postgres://postgres@%s/postgres?sslmode=disable", address))
	if err := testwait.Until(t, "the isolated copy Postgres to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("the isolated copy Postgres exited before accepting a connection:\n%s", server.Output)
		default:
		}
		connection, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			return err, false
		}
		return connection.Close(ctx), true
	}); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `create database dispatch`); err != nil {
		_ = admin.Close(ctx)
		t.Fatal(err)
	}
	if err := admin.Close(ctx); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, strings.Replace(adminURL, "/postgres?", "/dispatch?", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}
