package envoyload

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const postgresProgram = "postgres"

func startRecordedPostgres(ctx context.Context, rec *AttemptRecorder, workDir string, command func(context.Context, string, ...string) *exec.Cmd, readyTimeout time.Duration) (string, error) {
	if command == nil {
		command = func(_ context.Context, name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }
	}
	bin, err := exec.LookPath("pg_ctl")
	if err != nil {
		matches, globErr := filepath.Glob("/usr/lib/postgresql/*/bin/pg_ctl")
		if globErr != nil || len(matches) == 0 {
			return "", errors.New("Postgres setup: pg_ctl is not installed")
		}
		slices.Sort(matches)
		bin = matches[len(matches)-1]
	}
	dir := filepath.Join(workDir, "postgres")
	start := func(program, instanceID string, cmd *exec.Cmd) (*ProcessSpool, error) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("Postgres setup: %s not started: %w", instanceID, err)
		}
		return rec.StartChild(context.WithoutCancel(ctx), program, instanceID, cmd)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	init := command(ctx, filepath.Join(filepath.Dir(bin), "initdb"), "-D", filepath.Join(dir, "data"), "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C.UTF-8", "--no-sync")
	child, err := start("initdb", "postgres-init", init)
	if err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-child.Done():
	}
	if !child.Output().WaitResult.Succeeded() {
		return "", errors.New("Postgres setup: initdb failed; see postgres-init output")
	}
	script := `trap '"$1" -D "$2/data" -m fast -w stop || exit $?' EXIT
trap 'exit 0' TERM INT
"$1" -D "$2/data" -l "$2/server.log" -o "-k $2 -c listen_addresses= -p 55433 -c max_connections=400 -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off" -w start || exit
: > "$2/ready"
while :; do sleep 1 & wait $!; done`
	cmd := command(ctx, "/bin/sh", "-c", script, "postgres-supervisor", bin, dir)
	supervisor, err := start(postgresProgram, postgresProgram, cmd)
	if err != nil {
		return "", err
	}
	dsn := (&url.URL{Scheme: "postgres", User: url.User("postgres"), Host: "localhost:55433", Path: "/postgres", RawQuery: url.Values{"host": {dir}, "sslmode": {"disable"}}.Encode()}).String()
	psql := filepath.Join(filepath.Dir(bin), "psql")
	readyCtx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		select {
		case <-supervisor.Done():
			return "", errors.New("Postgres setup: Postgres ended before readiness")
		default:
		}
		if err := workloadSleep(readyCtx, 100*time.Millisecond); err != nil {
			return "", err
		}
	}
	check := command(readyCtx, psql, "-h", dir, "-p", "55433", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", "CREATE EXTENSION IF NOT EXISTS vector")
	extension, err := start("psql", "postgres-vector", check)
	if err != nil {
		return "", err
	}
	select {
	case <-readyCtx.Done():
		return "", readyCtx.Err()
	case <-extension.Done():
	}
	if !extension.Output().WaitResult.Succeeded() {
		return "", errors.New("Postgres setup: vector extension failed; see postgres-vector output")
	}
	return dsn, nil
}

func recordedPostmasterPID(workDir string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(workDir, "postgres", "data", "postmaster.pid"))
	if err != nil {
		return 0, fmt.Errorf("Postgres setup: %w", err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, fmt.Errorf("Postgres setup: postmaster.pid: %w", err)
	}
	return pid, nil
}
