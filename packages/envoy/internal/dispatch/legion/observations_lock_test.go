package legion

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnObservationWaitsForTheWriterBeforeItSoNoCursorSkipsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedProject(t, database, "ALPHA")
	seedProject(t, database, "BRAVO")
	var before int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from legion_observations`).Scan(&before); err != nil {
		t.Fatalf("read the newest observation: %v", err)
	}
	written := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select project from legion_observations where id > $1 order by id`, before)
		if err != nil {
			t.Fatalf("read the observations after %d: %v", before, err)
		}
		projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the observations after %d: %v", before, err)
		}
		return projects
	}
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	phase := func(issue, value string) []Observation {
		return []Observation{{IssueKey: issue, Field: FieldPhase, Value: json.RawMessage(`"` + value + `"`)}}
	}

	alpha, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin ALPHA's batch: %v", err)
	}
	defer func() { _ = alpha.Rollback(context.Background()) }()
	if _, err := recordEvents(ctx, alpha, "ALPHA", at, phase("ALPHA-1", "implementing")); err != nil {
		t.Fatalf("ALPHA's batch: %v", err)
	}

	bravo, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin BRAVO's write: %v", err)
	}
	bravoPID := store.BackendPID(bravo)
	bravoDone := make(chan error, 1)
	go func() {
		bravoDone <- func() error {
			defer func() { _ = bravo.Rollback(context.Background()) }()
			if _, err := recordObservations(ctx, bravo, "BRAVO", at, phase("BRAVO-1", "testing")); err != nil {
				return err
			}
			return bravo.Commit(ctx)
		}()
	}()

	if err, committed := storetest.WaitForQueuedBehind(t, alpha, bravoPID, bravoDone); committed {
		t.Fatalf("BRAVO's write ended (error %v) while ALPHA's transaction was open: a reader at that moment read %v, and its cursor passed ALPHA's id, which commits after it",
			err, written())
	}
	var observationWait bool
	if err := alpha.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2
			  and database = (select oid from pg_database where datname = current_database())
			  and classid::bigint = $2 and objid = 0
			  and pg_backend_pid() = any(pg_blocking_pids(pid))
		)`, bravoPID, advisorystore.ObservationsLockKey).Scan(&observationWait); err != nil {
		t.Fatalf("read whether BRAVO waits on the observations' lock: %v", err)
	}
	if !observationWait {
		t.Fatalf("BRAVO's write on backend %d waits on a lock other than the observations' lock (%d, 0)", bravoPID, advisorystore.ObservationsLockKey)
	}
	if read := written(); len(read) != 0 {
		t.Fatalf("a reader read %v while ALPHA's transaction was open and BRAVO's write waited, want nothing", read)
	}

	if err := alpha.Commit(ctx); err != nil {
		t.Fatalf("commit ALPHA's batch: %v", err)
	}
	if err := testwait.Receive(t, "BRAVO's write to commit once ALPHA's has", bravoDone); err != nil {
		t.Fatalf("BRAVO's write: %v", err)
	}
	if read := written(); !slices.Equal(read, []string{"ALPHA", "BRAVO"}) {
		t.Fatalf("a reader read %v in id order, want ALPHA's row below BRAVO's", read)
	}
}
