package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

const versionTable = "schema_migrations"

// The longest path of a Unix socket that Linux takes.
const maxSocketPath = 107

type scratchServer struct {
	dir     string
	process *exec.Cmd
	super   *pgx.Conn
	config  *pgx.ConnConfig
	log     io.Writer
	bodies  bodyCache
}

// startServer starts a PostgreSQL 18 of its own, reachable only through a Unix socket.
func startServer(ctx context.Context, postgres string, output io.Writer) (_ *scratchServer, result error) {
	if postgres == "" {
		return nil, errors.New("added migrations need PostgreSQL 18: pass --postgres <the postgres executable>")
	}
	dir, err := os.MkdirTemp("", "owner-")
	if err != nil {
		return nil, err
	}
	if len(dir)+len("/.s.PGSQL.5432") > maxSocketPath {
		if err := os.RemoveAll(dir); err != nil {
			return nil, err
		}
		if dir, err = os.MkdirTemp("/tmp", "owner-"); err != nil {
			return nil, err
		}
	}
	s := &scratchServer{dir: dir, log: output, bodies: bodyCache{}}
	defer func() {
		if result != nil {
			s.close()
		}
	}()
	logPath := filepath.Join(dir, "postgres.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	failure := func(step string, err error) error {
		text, _ := os.ReadFile(logPath)
		return fmt.Errorf("%s: %w\n%s", step, err, text)
	}
	data := filepath.Join(dir, "data")
	initdb := exec.CommandContext(ctx, filepath.Join(filepath.Dir(postgres), "initdb"), "-D", data, "-U", "postgres",
		"--auth=trust", "--no-sync", "--no-instructions", "--locale=C", "-E", "UTF8", "-c", "dynamic_shared_memory_type=mmap")
	initdb.Stdout, initdb.Stderr = logFile, logFile
	if err := initdb.Run(); err != nil {
		return nil, failure("initdb", err)
	}
	server := exec.Command(postgres, "-D", data, "-c", "listen_addresses=", "-c", "unix_socket_directories="+dir,
		"-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off", "-c", "autovacuum=off",
		"-c", "jit=off", "-c", "shared_preload_libraries=pg_textsearch")
	server.Stdout, server.Stderr = logFile, logFile
	if err := server.Start(); err != nil {
		return nil, err
	}
	s.process = server
	if s.config, err = pgx.ParseConfig("host=" + dir + " port=5432 user=postgres dbname=postgres"); err != nil {
		return nil, err
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if s.super, err = pgx.ConnectConfig(ctx, s.config); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, failure("start PostgreSQL", ctx.Err())
		case <-tick.C:
		}
	}
	var version int
	if err := s.super.QueryRow(ctx, "select current_setting('server_version_num')::int").Scan(&version); err != nil {
		return nil, err
	}
	if version/10000 != 18 {
		return nil, fmt.Errorf("the owner check needs PostgreSQL 18, not %d", version)
	}
	return s, nil
}

func (s *scratchServer) close() {
	if s.super != nil {
		_ = s.super.Close(context.Background())
	}
	if s.process != nil {
		_ = s.process.Process.Signal(syscall.SIGQUIT)
		_ = s.process.Wait()
	}
	_ = os.RemoveAll(s.dir)
}

// load builds the schema of set, from its baseline where it has one, with full rights.
func (s *scratchServer) load(ctx context.Context, set []pgmigrate.Migration) error {
	began := time.Now()
	if err := s.createVersionTable(ctx); err != nil {
		return err
	}
	plan := pgmigrate.PlanRun(set, nil, func(int) bool { return true })
	if baseline := plan.Baseline; baseline != nil {
		if err := pgx.BeginFunc(ctx, s.super, func(tx pgx.Tx) error {
			if err := (pgmigrate.Locking{}).ExecBaseline(ctx, tx, *baseline, nil); err != nil {
				return err
			}
			return pgmigrate.RecordBaseline(ctx, tx, versionTable, set, *baseline)
		}); err != nil {
			return err
		}
	}
	for _, migration := range plan.Steps {
		if err := s.apply(ctx, migration); err != nil {
			return err
		}
	}
	fmt.Fprintf(s.log, "edited-migrations: schema load %.3fs\n", time.Since(began).Seconds())
	return nil
}

func (s *scratchServer) createVersionTable(ctx context.Context) error {
	_, err := s.super.Exec(ctx, "create table "+versionTable+" (version bigint primary key, applied_at timestamptz not null default now(), "+pgmigrate.IdentityColumns+")")
	return err
}

// apply runs one migration as the runner does, with full rights.
func (s *scratchServer) apply(ctx context.Context, migration pgmigrate.Migration) error {
	if migration.NonTransactional {
		if err := pgmigrate.ExecNonTransactional(ctx, s.super, migration, nil); err != nil {
			return err
		}
		return pgmigrate.Record(ctx, s.super, versionTable, migration)
	}
	return pgx.BeginFunc(ctx, s.super, func(tx pgx.Tx) error {
		if err := pgmigrate.Exec(ctx, tx, migration, nil); err != nil {
			return err
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
}

// prepare installs the extensions that set's files name, which an owner's role may not, and the one
// function through which a file of an owner runs a statement with full rights.
func (s *scratchServer) prepare(ctx context.Context, set []pgmigrate.Migration) error {
	extensions := map[string]bool{}
	for _, migration := range set {
		if migration.Baseline != nil {
			continue
		}
		tree, err := pgquery.Parse(migration.SQL)
		if err != nil {
			return fmt.Errorf("%s: %w", migration.Name, err)
		}
		for _, raw := range tree.Stmts {
			if extension := raw.Stmt.GetCreateExtensionStmt(); extension != nil {
				extensions[extension.Extname] = true
			}
		}
	}
	for _, extension := range slices.Sorted(maps.Keys(extensions)) {
		if _, err := s.super.Exec(ctx, "create extension if not exists "+pgx.Identifier{extension}.Sanitize()); err != nil {
			return err
		}
	}
	_, err := s.super.Exec(ctx, `create schema owner_check;
		create function owner_check.apply(statement text) returns void language plpgsql security definer as $$ begin execute statement; end $$;
		revoke execute on function owner_check.apply(text) from public`)
	return err
}

func quote(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
