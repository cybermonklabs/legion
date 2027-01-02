//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheCheckInReportMigrationsStopNoReadOfCommentsButForHalfASecond runs the three migrations of
// the check-in report behind the transactions that a busy comments table has. Behind a long read,
// the first one waits half a second, and a read that comes during that wait ends once it gives up;
// it ends with 55P03 having applied nothing, and applies on the next try. Behind a write, the
// second is refused at once and applies on the next try; beside a read it takes no wait at all.
// The third waits for a write and holds up no read while it waits.
func TestTheCheckInReportMigrationsStopNoReadOfCommentsButForHalfASecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	sqlOf := map[string]string{}
	for _, m := range all {
		sqlOf[m.Name] = m.SQL
	}
	var stems []string
	first := 0
	for _, name := range []string{"comments_check_in_report", "comments_check_in_report_check_in", "comments_check_in_report_due"} {
		at := slices.IndexFunc(all, func(m pgmigrate.Migration) bool { return m.Name == fmt.Sprintf("%d_%s.up.sql", m.Version, name) })
		if at < 0 {
			t.Fatalf("no migration is named %s", name)
		}
		if first == 0 {
			first = all[at].Version
		}
		stems = append(stems, strings.TrimSuffix(all[at].Name, ".up.sql"))
	}
	db := openMigratedTestStore(t, migrationBefore(t, first))
	runner, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close(ctx)
	runnerPID := runner.PgConn().PID()

	hold := func(sql string) func() {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		return sync.OnceFunc(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	}
	apply := func(stem string) error {
		tx, err := runner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sqlOf[stem+".up.sql"]); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}
	runnerWaits := func() bool {
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and not granted)`, runnerPID).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	}
	readComments := func() (time.Duration, error) {
		started := time.Now()
		_, err := db.Pool.Exec(ctx, `select count(*) from public.comments`)
		return time.Since(started), err
	}
	count := func(sql string) int {
		var n int
		if err := db.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	columns := func() int {
		return count(`select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'comments' and column_name in ('check_in_id', 'check_in_due_at')`)
	}

	longRead := hold(`select from public.comments limit 0`)
	started := time.Now()
	applied := make(chan error, 1)
	go func() { applied <- apply(stems[0]) }()
	testwait.Until(t, "the columns' migration to wait behind the long read", func() (bool, bool) { return runnerWaits(), runnerWaits() })
	readDuring := make(chan time.Duration, 1)
	go func() {
		took, err := readComments()
		if err != nil {
			t.Error(err)
		}
		readDuring <- took
	}()
	gaveUp := testwait.Receive(t, "the columns' migration to give up", applied)
	waited := time.Since(started)
	took := testwait.Receive(t, "the read of comments that came during the wait", readDuring)
	if !ReadSQLState(gaveUp).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("the columns' migration behind a long read ended with %v, want 55P03", gaveUp)
	}
	if waited < 400*time.Millisecond || waited > 3*time.Second || took > 3*time.Second {
		t.Fatalf("the migration waited %v and the read during its wait took %v, want about half a second each", waited, took)
	}
	if got := columns(); got != 0 {
		t.Fatalf("the migration that gave up left %d of its columns", got)
	}
	longRead()
	if err := apply(stems[0]); err != nil {
		t.Fatalf("the columns' migration on its next try: %v", err)
	}
	if got := columns(); got != 2 {
		t.Fatalf("the columns' migration made %d columns, want 2", got)
	}

	foreignKeys := func() int {
		return count(`select count(*) from pg_constraint where conname = 'comments_check_in_id_fkey'`)
	}
	write := hold(`lock table public.comments in row exclusive mode`)
	if err := apply(stems[1]); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("the foreign key's migration beside a write ended with %v, want 55P03 at once", err)
	}
	if got := foreignKeys(); got != 0 {
		t.Fatalf("the refused migration left %d foreign keys", got)
	}
	write()
	reads := hold(`select from public.comments limit 0; select from public.check_ins limit 0`)
	if err := apply(stems[1]); err != nil {
		t.Fatalf("the foreign key's migration beside long reads: %v", err)
	}
	reads()
	if got := foreignKeys(); got != 1 {
		t.Fatalf("the foreign key's migration made %d foreign keys, want 1", got)
	}

	write = hold(`lock table public.comments in row exclusive mode`)
	built := make(chan error, 1)
	go func() {
		_, err := runner.Exec(ctx, sqlOf[stems[2]+".up.sql"])
		built <- err
	}()
	testwait.Until(t, "the index build to wait for the write", func() (bool, bool) { return runnerWaits(), runnerWaits() })
	if took, err := readComments(); err != nil || took > time.Second {
		t.Fatalf("a read of comments while the index builds took %v and ended with %v", took, err)
	}
	write()
	if err := testwait.Receive(t, "the index build", built); err != nil {
		t.Fatalf("build the index: %v", err)
	}
	if got := count(`select count(*) from pg_index where indexrelid = 'public.comments_check_in_report_due'::regclass and indisvalid and indisunique`); got != 1 {
		t.Fatalf("the index is not a valid unique index")
	}
}
