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
			// The control of Drive's check: the same reading finds the answer while the frame still holds it.
			if frames := readCopiedFrames(t, database, run); frames != (copiedFrames{All: 1, Whole: 1, HoldAnswer: 1}) {
				t.Fatalf("before the copy the run's frames read %+v, want one whole frame that holds the private answer", frames)
			}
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
			if err := os.WriteFile(publicProjects, []byte(`{"read_at":"`+snapshot+`","public_projects":["CORE"]}`), 0o600); err != nil {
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
			if _, err := database.Pool.Exec(ctx, `update graph_tuples set to_id = jsonb_set(to_id::jsonb, '{data}', '"CopiedFramePrivateAnswer"')::text
				where from_kind = 'interaction' and from_id = $1 and kind = 'frame'`, run); err != nil {
				t.Fatal(err)
			}
			if frames := readCopiedFrames(t, database, run); frames != (copiedFrames{All: 1, Whole: 1}) {
				t.Fatalf("after the copy the run's frames read %+v, want one whole frame without the private answer", frames)
			}
			// The copy leaves the stream out, so the frame has no row to be compared with.
			var requests, events int
			if err := database.Pool.QueryRow(ctx, `select (select count(*) from going_requests), (select count(*) from going_events)`).Scan(&requests, &events); err != nil {
				t.Fatal(err)
			}
			if requests != 0 || events != 0 {
				t.Fatalf("the copy holds %d rows of going_requests and %d of going_events, want none", requests, events)
			}
		},
		Counts: map[StoredKind][]string{},
	}}
}

type copiedFrames struct {
	All, Whole, HoldAnswer int
}

// readCopiedFrames reads every frame of the run that graph_tuples holds, a retracted one too, since its text would leave with the copy as well.
// It compares a frame by its meaning, as each of its readers does: the scrub writes the same JSON with other spaces than the server.
func readCopiedFrames(t *testing.T, database *store.Store, run string) (frames copiedFrames) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select count(*),
		count(*) filter (where to_id::jsonb - 'data' = '{"sequence": 1, "name": "text"}'::jsonb and to_id::jsonb->>'data' <> ''),
		count(*) filter (where to_id like '%CopiedFramePrivateAnswer%')
		from graph_tuples where from_kind = 'interaction' and from_id = $1 and kind = 'frame' and to_kind = 'value'`,
		run).Scan(&frames.All, &frames.Whole, &frames.HoldAnswer); err != nil {
		t.Fatalf("read the frames of run %s: %v", run, err)
	}
	return frames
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
