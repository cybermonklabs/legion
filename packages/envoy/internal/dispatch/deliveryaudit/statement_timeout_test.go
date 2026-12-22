package deliveryaudit_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const auditRunnerPIDQuery = `select pid from pg_stat_activity where datname = current_database() and application_name = $1`

// Each script answers past the role's default statement_timeout, and writes what psql writes for
// it. The role's sessions start at storetest.LockWaitRoleDefault, and a transaction of the test's
// own holds the first table the script reads in access exclusive mode until
// storetest.LockWaitPastTheDefault after the runner's backend queued behind it: the script's first
// statement lifts that default for the runner's transaction, so the runner answers nil, and what it
// writes is byte for byte what the real psql (PostgreSQL 18.7) wrote for the same script over an
// empty migrated store, run from this directory as
//
//	psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv -c 'SET TRANSACTION READ ONLY' -v from=2026-10-01T00:00:00Z -v to=2026-11-01T00:00:00Z -f comments.sql > testdata/comments-psql.csv
//	psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv -c 'SET TRANSACTION READ ONLY' -v comment=00000000-0000-4000-8000-000000000000 -f trace.sql > testdata/trace-psql.csv
//
// So the set local writes nothing in either form: each output is the script's headers alone.
//
//nolint:paralleltest // each subtest runs every statement around the wait under the 200 ms role default storetest.SetRoleDefault sets (storetest.LockWaitRoleDefault), a wall-clock bound parallel tests' load could push one past.
func TestTheScriptsAnswerPastTheRolesDefaultAndWriteWhatPsqlWrites(t *testing.T) {
	ctx := context.Background()
	staleDatabase := storetest.Open(t)
	staleURL := staleDatabase.Pool.Config().ConnString()
	// A previous runner can remain in pg_stat_activity after it answers. Leave a same-named
	// connection open so each script must prove it cannot select that unrelated backend.
	config, err := pgx.ParseConfig(staleURL)
	if err != nil {
		t.Fatalf("parse the stale runner's connection: %v", err)
	}
	config.RuntimeParams["application_name"] = "envoy-dispatch delivery-audit"
	stale, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the stale runner's backend: %v", err)
	}
	t.Cleanup(func() { _ = stale.Close(context.Background()) })
	stalePID := stale.PgConn().PID()
	for _, script := range []struct {
		name, sql, table, psql string
		variables              map[string]string
	}{
		{"comments.sql", deliveryaudit.CommentsSQL, "comments", "comments-psql.csv",
			map[string]string{"from": "2026-10-01T00:00:00Z", "to": "2026-11-01T00:00:00Z"}},
		{"trace.sql", deliveryaudit.TraceSQL, "events", "trace-psql.csv",
			map[string]string{"comment": "00000000-0000-4000-8000-000000000000"}},
	} {
		t.Run(script.name, func(t *testing.T) {
			database := storetest.Open(t)
			storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
			databaseURL := database.Pool.Config().ConnString()
			var unrelatedPID uint32
			err := database.Pool.QueryRow(ctx, auditRunnerPIDQuery, "envoy-dispatch delivery-audit").Scan(&unrelatedPID)
			if err == nil {
				t.Fatalf("the runner lookup sees unrelated backend %d (stale backend %d), want no backend before this runner starts", unrelatedPID, stalePID)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("check for an unrelated runner backend: %v", err)
			}
			psql, err := os.ReadFile(filepath.Join("testdata", script.psql))
			if err != nil {
				t.Fatalf("read psql's output: %v", err)
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds %s: %v", script.table, err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
				t.Fatalf("lift the holder's statement_timeout: %v", err)
			}
			if _, err := holder.Exec(ctx, "lock table "+script.table+" in access exclusive mode"); err != nil {
				t.Fatalf("hold %s: %v", script.table, err)
			}
			type answer struct {
				out []byte
				err error
			}
			answered := make(chan answer, 1)
			go func() {
				var out bytes.Buffer
				err := deliveryaudit.Run(ctx, databaseURL, script.sql, script.variables, &out)
				answered <- answer{out.Bytes(), err}
			}()
			pid := testwait.Until(t, "the runner's backend to connect, or the runner to answer", func() (uint32, bool) {
				select {
				case early := <-answered:
					t.Fatalf("the runner answered %v before its backend was seen", early.err)
				default:
				}
				var pid uint32
				err := database.Pool.QueryRow(ctx, auditRunnerPIDQuery, "envoy-dispatch delivery-audit").Scan(&pid)
				if errors.Is(err, pgx.ErrNoRows) {
					return 0, false
				}
				if err != nil {
					t.Fatalf("read the runner's backend: %v", err)
				}
				return pid, true
			})
			if early, answeredFirst := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredFirst {
				t.Fatalf("the runner answered %v before it queued behind the hold on %s", early.err, script.table)
			}
			storetest.HoldPastTheDefault(t)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let %s go: %v", script.table, err)
			}
			got := testwait.Receive(t, "the runner to answer once the lock was let go", answered)
			if got.err != nil {
				t.Fatalf("the runner answered %v after waiting %s past the role's default of %s, want nil: the script's first statement lifts that default for its transaction",
					got.err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
			}
			if !bytes.Equal(got.out, psql) {
				t.Errorf("the runner wrote %q, psql wrote %q", got.out, psql)
			}
		})
	}
}
