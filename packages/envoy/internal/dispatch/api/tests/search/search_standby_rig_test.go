//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

type standbyServer struct {
	primary               *store.Store
	binary, data, sockets string
	settings, env         []string
	server                *cmdtest.Process
}

func runfile(t *testing.T, variable string) string {
	t.Helper()
	rel, root := os.Getenv(variable), os.Getenv("TEST_SRCDIR")
	if root == "" || rel == "" || !filepath.IsLocal(rel) {
		t.Fatalf("%s must name a file in TEST_SRCDIR", variable)
	}
	return filepath.Join(root, rel)
}

func flushedStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["synchronous_commit"] = "on"
	})
}

func startStandby(t *testing.T, primary *store.Store, settings ...string) *standbyServer {
	t.Helper()
	locale := strings.TrimSuffix(runfile(t, "STANDBY_LOCALE_CTYPE"), "/C.utf8/LC_CTYPE")
	s := &standbyServer{
		primary: primary,
		binary:  runfile(t, "STANDBY_POSTGRES"),
		data:    filepath.Join(t.TempDir(), "data"),
		sockets: testtmp.Dir(t, ".s.PGSQL.5432"),
		env:     []string{"TZ=UTC", "LOCPATH=" + locale},
	}
	rows, err := primary.Pool.Query(t.Context(), `select name || '=' || setting from pg_settings
		where source = 'command line' and name not in ('port', 'listen_addresses', 'unix_socket_directories') order by name`)
	if err != nil {
		t.Fatalf("read the primary's settings: %v", err)
	}
	if s.settings, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatalf("read the primary's settings: %v", err)
	}
	s.settings = append(append(s.settings, "max_standby_streaming_delay=1s"), settings...)
	at := primary.Pool.Config().ConnConfig
	backup := exec.CommandContext(testwait.Context(t), filepath.Join(filepath.Dir(s.binary), "pg_basebackup"),
		"-h", at.Host, "-p", strconv.Itoa(int(at.Port)), "-U", at.User, "-D", s.data, "-R", "-X", "stream", "--checkpoint=fast", "--no-sync")
	backup.Env = append([]string{"PGPASSWORD=" + at.Password, "LD_LIBRARY_PATH=" + filepath.Join(filepath.Dir(s.binary), "..", "lib")}, s.env...)
	if out, err := backup.CombinedOutput(); err != nil {
		t.Fatalf("copy the primary: %v\n%s", err, out)
	}
	s.start(t)
	testcleanup.Add(t, func() {
		select {
		case <-s.server.Exited:
		default:
			s.stop(t)
		}
	})
	return s
}

func (s *standbyServer) start(t *testing.T) {
	t.Helper()
	args := []string{"-D", s.data, "-p", "5432", "-c", "listen_addresses=", "-c", "unix_socket_directories=" + s.sockets}
	for _, setting := range s.settings {
		args = append(args, "-c", setting)
	}
	cmd := exec.Command(s.binary, args...)
	cmd.Env = s.env
	server := cmdtest.Start(t, "the standby", cmd)
	s.server = server
	ctx := testwait.Context(t)
	testwait.Until(t, "the standby to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("the standby exited before it accepted a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.ConnectConfig(ctx, s.at(s.primary.Pool.Config().ConnConfig))
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
}

func (s *standbyServer) stop(t *testing.T) {
	t.Helper()
	if err := s.server.Cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("stop the standby: %v", err)
	}
	s.server.WaitExit(t, "SIGINT")
}

func (s *standbyServer) at(config *pgx.ConnConfig) *pgx.ConnConfig {
	config.Host, config.Port, config.Password, config.Fallbacks = s.sockets, 5432, "", nil
	return config
}

func (s *standbyServer) open(t *testing.T, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, s.primary, func(config *pgxpool.Config) {
		s.at(config.ConnConfig)
		config.ConnConfig.Tracer = tracer
	})
}

func flushedPosition(ctx context.Context, primary store.Queryer) (position string, err error) {
	if err := primary.QueryRow(ctx, `select pg_current_wal_flush_lsn()::text`).Scan(&position); err != nil {
		return "", fmt.Errorf("read the primary's log position: %w", err)
	}
	return position, nil
}

const (
	replayedPositionQuery = `select coalesce(pg_last_wal_replay_lsn() >= $1::text::pg_lsn, false)`
	restOfTheLogQuery     = `select pg_logical_emit_message(false, 'dispatch', '', true)`
	restOfTheLogAfter     = 5 * time.Millisecond
)

func writeRestOfTheLog(ctx context.Context, primary store.Queryer) error {
	if err := primary.QueryRow(ctx, restOfTheLogQuery).Scan(nil); err != nil {
		return fmt.Errorf("make the primary write the rest of its log: %w", err)
	}
	return nil
}

func awaitReplay(ctx context.Context, primary, standby store.Queryer, position string) error {
	if position != "" {
		return nil
	}
	began, asked := time.Now(), false
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		var replayed bool
		if err := standby.QueryRow(ctx, replayedPositionQuery, position).Scan(&replayed); err != nil {
			return fmt.Errorf("read the position that the standby replayed: %w", err)
		}
		if replayed {
			return nil
		}
		if !asked && time.Since(began) >= restOfTheLogAfter {
			asked = true
			if err := writeRestOfTheLog(ctx, primary); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the standby to replay %s: %w", position, ctx.Err())
		case <-poll.C:
		}
	}
}
