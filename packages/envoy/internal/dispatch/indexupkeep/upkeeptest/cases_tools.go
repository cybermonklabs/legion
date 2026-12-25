package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// statement is one SQL statement the harness runs on a connection of its own, as another program
// or an operator would, with the pid of its backend and its end.
type statement struct {
	PID  int32
	conn *pgx.Conn
	done chan error
}

// async starts sql on a new connection named application and returns once it is sent, with its
// backend's pid; Wait returns its end and closes the connection.
func (h Harness) async(ctx context.Context, application, sql string) (*statement, error) {
	config := h.DB.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	s := &statement{PID: int32(conn.PgConn().PID()), conn: conn, done: make(chan error, 1)}
	go func() {
		_, err := conn.Exec(context.WithoutCancel(ctx), sql)
		s.done <- err
	}()
	return s, nil
}

// Wait waits for the statement's end, at most until ctx ends, and closes its connection.
func (s *statement) Wait(ctx context.Context) error {
	defer s.conn.Close(context.Background())
	select {
	case err := <-s.done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the statement of backend %d: %w", s.PID, ctx.Err())
	}
}

// signal sends pg_cancel_backend or pg_terminate_backend to pid, as an operator does.
func (h Harness) signal(ctx context.Context, function string, pid int32) error {
	var sent bool
	if err := h.DB.Pool.QueryRow(ctx, `select pg_catalog.`+function+`($1)`, pid).Scan(&sent); err != nil {
		return err
	}
	if !sent {
		return fmt.Errorf("%s(%d) found no backend", function, pid)
	}
	return nil
}

// waitGone waits until backend pid has ended.
func (h Harness) waitGone(ctx context.Context, pid int32) error {
	return h.wait(ctx, fmt.Sprintf("backend %d to end", pid), func() (bool, error) {
		var alive bool
		err := h.DB.Pool.QueryRow(ctx, `select exists (select 1 from pg_catalog.pg_stat_activity where pid = $1)`, pid).Scan(&alive)
		return !alive, err
	})
}

// startedIndex is the index of the rebuild that backend pid runs on table, from the last start line
// naming that backend; the line is written before the statement is sent.
func (h Harness) startedIndex(ctx context.Context, p Process, table string, pid int32) (string, error) {
	var index string
	err := h.wait(ctx, fmt.Sprintf("the start line of backend %d", pid), func() (bool, error) {
		for _, l := range after(p, 0, indexupkeep.LineStarted, table) {
			if l.Field("backend") == fmt.Sprint(pid) && l.Field("statement") == string(indexupkeep.StatementRebuild) {
				index = l.Field("index")
			}
		}
		return index != "", nil
	})
	return index, err
}

// The phases of a REINDEX CONCURRENTLY (pg_stat_progress_create_index) that a release meets.
// A release that comes while the rebuild still builds, up to its wait for the table's writers before
// validation, is among the transactions the rebuild's later wait for old snapshots must outlast,
// while it waits for the rebuild's table lock: a deadlock, deadlockArm's subject. One that comes once
// the rebuild waits for old snapshots is not, and only the lock watch's give-way ends that wait, the
// release-first arms' subject.
const (
	phaseWritersBeforeBuild      = "waiting for writers before build"
	phaseWritersBeforeValidation = "waiting for writers before validation"
	phaseOldSnapshots            = "waiting for old snapshots"
)

// atPhase waits for the rebuild that backend pid runs to reach phase.
func (h Harness) atPhase(ctx context.Context, pid int32, phase string) error {
	return h.wait(ctx, fmt.Sprintf("backend %d %s", pid, phase), func() (bool, error) {
		var at bool
		err := h.DB.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_stat_progress_create_index
			where pid = $1 and phase = $2)`, pid, phase).Scan(&at)
		return at, err
	})
}

// holdKey takes the maintenance key on a connection of its own, as another session holding it
// would, so no server's pass gets past its key check, and returns the function that gives it back
// and closes the connection.
func (h Harness) holdKey(ctx context.Context) (func() error, error) {
	conn, err := pgx.ConnectConfig(ctx, h.DB.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return nil, err
	}
	if _, err = conn.Exec(ctx, `select pg_catalog.pg_advisory_lock($1, 0)`, indexupkeep.KeyNamespace); err != nil {
		return nil, errors.Join(err, conn.Close(context.Background()))
	}
	return func() error { return conn.Close(context.WithoutCancel(ctx)) }, nil
}

// slowVacuums makes every vacuum a new session of this database starts slow, or fast again, through
// the database's own defaults: a cycle's cleanup takes tens of seconds on a scratch table, long
// enough to kill its server, cancel it or restart PostgreSQL under it. A running vacuum keeps the
// cost it started with.
func (h Harness) slowVacuums(ctx context.Context, slow bool) error {
	var database string
	if err := h.DB.Pool.QueryRow(ctx, `select pg_catalog.current_database()`).Scan(&database); err != nil {
		return err
	}
	name := pgx.Identifier{database}.Sanitize()
	if slow {
		return h.exec(ctx, `alter database `+name+` set vacuum_cost_delay = '20ms'`, `alter database `+name+` set vacuum_cost_limit = 1`)
	}
	return h.exec(ctx, `alter database `+name+` reset vacuum_cost_delay`, `alter database `+name+` reset vacuum_cost_limit`)
}

// migrate runs sql as one migration through the migration runner's own watched path
// (pgmigrate.Locking.Exec) on the harness's store, which is opened with the give-way as a server
// opens its store, each attempt in a transaction of its own under the runner's retry
// (RetryLockTimeouts), as the store applies a migration (Store.applyMigrationWith), and returns how
// long the migration took.
func (h Harness) migrate(ctx context.Context, name, sql string) (time.Duration, error) {
	started := time.Now()
	locking := h.DB.IndexBuildLocking()
	migration := pgmigrate.Migration{Version: 1, Name: name, SQL: sql, Checksum: pgmigrate.Checksum([]byte(sql))}
	err := locking.RetryLockTimeouts(ctx, name, func(ctx context.Context) error {
		tx, err := h.DB.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err = locking.Exec(ctx, tx, migration, nil); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	return time.Since(started), err
}

// dropRetired drops index, retired, through the store's own watched path for a retired index's drop
// (IndexBuildLocking().ExecIndexDrop) under the runner's retry, and returns how long the drop took.
func (h Harness) dropRetired(ctx context.Context, index string) (time.Duration, error) {
	started := time.Now()
	locking := h.DB.IndexBuildLocking()
	err := locking.RetryLockTimeouts(ctx, "retire "+index, func(ctx context.Context) error {
		conn, err := h.DB.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		return locking.ExecIndexDrop(ctx, conn.Conn(), pgmigrate.IndexDrop{Name: "retire " + index, Schema: schema, Index: index}, nil)
	})
	return time.Since(started), err
}

// consumeXIDs assigns count transaction IDs in rolled-back subtransactions, with no catalog write.
func (h Harness) consumeXIDs(ctx context.Context, count int64) error {
	if err := h.exec(ctx, `create table if not exists `+qualified("xids")+` (id bigint) with (autovacuum_enabled = false)`); err != nil {
		return err
	}
	return h.exec(ctx, fmt.Sprintf(`do $$ begin for i in 1..%d loop begin insert into %s values (i);
		raise exception 'xid fixture'; exception when raise_exception then null; end; end loop; end $$`, count, qualified("xids")))
}

// leftovers is each invalid _ccnew or _ccold of the named indexes on a table now.
func (h Harness) leftovers(ctx context.Context, table string, of []string) ([]Index, error) {
	indexes, err := h.Indexes(ctx, table)
	return Leftovers(indexes, of), err
}

// waitNoLeftover waits for the leftovers present at the end, atEnd, to be gone from table and for a
// pass to end after that, so the pass that dropped them has logged each drop, and judges the drops
// logged after mark for them. Only those are judged, by OID: the pass that drops them may then start
// the index's rebuild again, whose own _ccnew is the running statement's index, not a leftover of
// the one that ended.
func (h Harness) waitNoLeftover(ctx context.Context, p Process, mark int, table string, of []string, atEnd []Index) error {
	var left []Index
	gone := -1
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	err := h.wait(waitCtx, "no leftover of "+strings.Join(of, ", "), func() (bool, error) {
		now, err := h.leftovers(ctx, table, of)
		if err != nil {
			return false, err
		}
		left = slices.DeleteFunc(now, func(x Index) bool {
			return !slices.ContainsFunc(atEnd, func(e Index) bool { return e.OID == x.OID })
		})
		if len(left) > 0 {
			return false, nil
		}
		if gone < 0 {
			gone = from(p)
		}
		return passes(p, gone) >= 1, nil
	})
	if judged := judgeLeftoverDropped(atEnd, left, after(p, mark, indexupkeep.LineLeftoverDropped, table)); judged != nil {
		return errors.Join(judged, err)
	}
	return nil
}

// startedAgain waits for a started line after mark of the index, or of the table's cleanup when
// index is empty.
func (h Harness) startedAgain(ctx context.Context, p Process, mark int, table, index string) bool {
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	match := field("statement", string(indexupkeep.StatementCleanup))
	if index != "" {
		match = fields("statement", string(indexupkeep.StatementRebuild), "index", index)
	}
	_, err := h.waitLine(waitCtx, "the statement started again", p, mark, indexupkeep.LineStarted, table, match)
	return err == nil
}

// endLine waits for the line of a statement's end after mark, a rebuild's of index or the table's
// cleanup's when index is empty, whatever its outcome.
func (h Harness) endLine(ctx context.Context, p Process, mark int, table, index string) (Line, error) {
	if index == "" {
		return h.waitLine(ctx, "the cleanup's end on "+table, p, mark, indexupkeep.LineCleanup, table, func(Line) bool { return true })
	}
	return h.waitLine(ctx, "the rebuild's end of "+index, p, mark, indexupkeep.LineRebuild, table, field("index", index))
}

// vacuumCount is the table's pg_stat_user_tables.vacuum_count.
func (h Harness) vacuumCount(ctx context.Context, table string) (int64, error) {
	c, err := h.TableCounters(ctx, table)
	return c.VacuumCount, err
}

// cycleDueAt is index_upkeep_tables.cycle_due_at of a table, zero where none is set.
func (h Harness) cycleDueAt(ctx context.Context, table string) (time.Time, error) {
	records, err := h.TableRecords(ctx)
	for _, r := range records {
		if r.Table == table && r.CycleDueAt != nil {
			return *r.CycleDueAt, err
		}
	}
	return time.Time{}, err
}

// owedCleanup reports whether a table's cycle has rebuilt each of names and its cleanup has not
// started, as index_upkeep_tables holds it.
func (h Harness) owedCleanup(ctx context.Context, table string, names []string) (bool, error) {
	records, err := h.TableRecords(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range records {
		if r.Table != table || r.CleanupStartedAt != nil {
			continue
		}
		rebuilt := map[string]bool{}
		for _, x := range r.Rebuilt {
			rebuilt[unqualified(x)] = true
		}
		for _, name := range names {
			if !rebuilt[name] {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}
