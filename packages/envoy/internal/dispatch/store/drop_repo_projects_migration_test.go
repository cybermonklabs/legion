package store

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const repoProjectsDropVersion = 20270101051004

// TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaiting has the runner drop the table while another transaction has read
// projects and stays open, and reads projects again and again until the table is gone. The runner is refused at once at each
// attempt, so each read ends within a second. The control is the plain drop, which waits for the open transaction: a read
// behind it ends at its lock timeout of a second.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaiting(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, repoProjectsDropVersion-1)
	changeRow(t, database, `insert into projects (key, name) values ('ALPHA', 'Alpha')`)
	changeRow(t, database, `insert into repo_projects (repo, project, created_by) values ('org/repo', 'ALPHA', '{"kind":"user","id":"alice"}')`)

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(t.Context()) }()
	if _, err := open.Exec(ctx, `select from projects`); err != nil {
		t.Fatal(err)
	}
	reader := connectForTest(t, ctx, database)
	if _, err := reader.Exec(ctx, `set lock_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	read := func() (time.Duration, error) {
		began := time.Now()
		_, err := reader.Exec(ctx, `select from projects`)
		return time.Since(began), err
	}

	waiting := connectForTest(t, ctx, database)
	dropped := make(chan error, 1)
	go func() {
		_, err := waiting.Exec(ctx, `drop table repo_projects`)
		dropped <- err
	}()
	testwait.Eventually(t, "the plain drop to wait for projects", func() bool {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and not granted and relation = 'projects'::regclass)`,
			waiting.PgConn().PID()).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
	if took, err := read(); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: a read behind the plain drop took %s and ended with %v, want it to wait until its lock timeout", took, err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_cancel_backend($1)`, waiting.PgConn().PID()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the plain drop to end", dropped); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled plain drop ended with %v", err)
	}

	refusals := func() int {
		refused := 0
		for _, line := range records.Records() {
			if strings.Contains(line.Message, "was refused a lock") {
				refused++
			}
		}
		return refused
	}
	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateThrough(ctx, repoProjectsDropVersion) }()
	reads, longest, released := 0, time.Duration(0), false
	for running := true; running; {
		took, err := read()
		if err != nil {
			t.Fatalf("a read of projects beside the migration ended after %s with %v", took, err)
		}
		reads, longest = reads+1, max(longest, took)
		if !released && refusals() >= 3 {
			if err := open.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			released = true
		}
		select {
		case err := <-migrated:
			if err != nil || !released {
				t.Fatalf("the migration ended with %v, and the transaction that had read projects had ended: %t", err, released)
			}
			running = false
		default:
		}
	}
	var stands bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.repo_projects') is not null`).Scan(&stands); err != nil || stands {
		t.Fatalf("repo_projects stands after the migration: %t (%v)", stands, err)
	}
	t.Logf("%d reads of projects beside the migration, which was refused %d times: the longest took %s", reads, refusals(), longest)
}
