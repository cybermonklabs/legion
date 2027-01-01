package pgmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const giveWayMessage = "pgmigrate: cancelled a background index build that blocked the migration, which gives way to it"

const giveWayIndexName = `coalesce(
					(select p.index_relid::regclass::text from pg_stat_progress_create_index p
						where p.pid = a.pid and p.datid = a.datid and p.index_relid <> 0),
					(select string_agg(l.relation::regclass::text, ', ' order by l.relation)
						from pg_locks l join pg_class c on c.oid = l.relation
						where l.pid = a.pid and l.database = a.datid and l.granted and l.locktype = 'relation'
							and c.relkind = 'i'))`

// AdvisoryKeyHeld is the SQL condition that the pg_locks row under alias is a granted advisory key
// of key, a bigint SQL expression such as a placeholder, taken in its bigint form. It reads
// neither the key's mode nor its lifetime. Postgres stores the key as two unsigned 32-bit oids,
// so both halves are masked: a negative key's arithmetic shift is no oid.
func AdvisoryKeyHeld(alias, key string) string {
	return alias + `.locktype = 'advisory' and ` + alias + `.granted and ` + alias + `.objsubid = 1
		and ` + alias + `.classid = ((` + key + `::bigint >> 32) & 4294967295)::oid and ` + alias + `.objid = (` + key + `::bigint & 4294967295)::oid`
}

func giveWayJobSession(runner, application, keys string) string {
	return `a.datid = (select oid from pg_database where datname = current_database())
				and a.application_name = ` + application + `::text
				and a.pid <> ` + runner + `
				and exists (select 1 from pg_locks k, unnest(` + keys + `::bigint[]) gk (key)
					where k.pid = a.pid and k.database = a.datid and ` + AdvisoryKeyHeld("k", "gk.key") + `)`
}

func giveWayCancel(runner, application, keys, blockers string) string {
	return `coalesce((
		select json_agg(json_build_object('pid', g.pid, 'index', g.index_name)) filter (where pg_cancel_backend(g.pid))
		from (
			select a.pid, ` + giveWayIndexName + ` as index_name
			from pg_stat_activity a
			where ` + giveWayJobSession(runner, application, keys) + `
				and (` + blockers + `)
			offset 0
		) g
	), '[]')`
}

func giveWayColumn(runner, application, keys string) string {
	return `,
	` + giveWayCancel(runner, application, keys, `w.locktype = 'relation' and a.pid = any((select pg_blocking_pids(w.pid))::int[])
					and exists (select 1 from pg_locks h
						where h.pid = a.pid and h.database = w.database and h.locktype = 'relation' and h.relation = w.relation)`)
}

var (
	giveWayLockWaitQuery   = lockWaitColumns + giveWayColumn("$1", "$2", "$3") + lockWaitRows
	giveWayCancelWaitQuery = lockWaitColumns + cancelWaitColumn + giveWayColumn("$1", "$3", "$4") + lockWaitRows
	giveWayOnQuery         = `select ` + giveWayCancel("pg_backend_pid()", "$2", "$3", `exists (select 1 from pg_locks h
					where h.pid = a.pid and h.database = a.datid and h.locktype = 'relation' and h.relation = to_regclass($1::text))`)
)

type gaveWay struct {
	PID   uint32 `json:"pid"`
	Index string `json:"index"`
}

type giveWay struct {
	migration, application string
	keys                   []int64
	logged                 map[uint32]bool
}

func withGiveWay(migration, application string, keys []int64) watchOption {
	return func(w *watch) {
		w.giveWay = &giveWay{migration: migration, application: application, keys: keys, logged: map[uint32]bool{}}
	}
}

func (g *giveWay) log(wait LockWait, signalled []gaveWay) {
	for _, s := range signalled {
		if g.logged[s.PID] {
			continue
		}
		g.logged[s.PID] = true
		slog.Warn(giveWayMessage, "migration", g.migration, "index", s.Index, "table", wait.Object, "pid", s.PID, "mode", wait.Mode)
	}
}

// A LockMode is a table lock mode as pg_locks names it. LockTableGivingWay writes it as LOCK TABLE
// does, AccessExclusiveLock as "access exclusive".
type LockMode string

const (
	AccessExclusiveLock      LockMode = "AccessExclusiveLock"
	ShareUpdateExclusiveLock LockMode = "ShareUpdateExclusiveLock"
)

func (m LockMode) statement() string {
	name := strings.TrimSuffix(string(m), "Lock")
	var words []string
	start := 0
	for i := 1; i <= len(name); i++ {
		if i == len(name) || 'A' <= name[i] && name[i] <= 'Z' {
			words = append(words, strings.ToLower(name[start:i]))
			start = i
		}
	}
	return strings.Join(words, " ")
}

// GiveWayOn gives way, under GiveWayTo, to the sessions of that application that hold a key of
// GiveWayKeys and hold or wait for a lock on table in the current database. It cancels each through
// q and logs it once at WARN as the lock watch logs a session it cancels, with mode the lock the migration
// asked for. Where a lock the lock watch does not read finds table taken (SQLSTATE 55P03), a
// migration's NOWAIT lock (LockTableGivingWay) or a lock_timeout that refuses a statement's own
// lock, the caller gives way here and tries again within its budget. With no GiveWayTo it cancels
// nobody.
func (l Locking) GiveWayOn(ctx context.Context, q Querier, migration, table string, mode LockMode) error {
	if l.GiveWayTo == "" {
		return nil
	}
	var raw []byte
	if err := q.QueryRow(ctx, giveWayOnQuery, table, l.GiveWayTo, l.GiveWayKeys).Scan(&raw); err != nil {
		return fmt.Errorf("cancel the sessions of %s that hold a lock on %s: %w", l.GiveWayTo, table, err)
	}
	var signalled []gaveWay
	if err := json.Unmarshal(raw, &signalled); err != nil {
		return fmt.Errorf("read the sessions of %s cancelled on %s: %w", l.GiveWayTo, table, err)
	}
	(&giveWay{migration: migration, application: l.GiveWayTo, logged: map[uint32]bool{}}).log(LockWait{Mode: string(mode), Object: table}, signalled)
	return nil
}

// LockTableGivingWay takes mode on table in tx with NOWAIT, for a migration that locks a table
// before its statements, outside the statements the lock watch reads. Where the lock is refused
// (SQLSTATE 55P03), it rolls back to the savepoint it set before the lock, so tx stays usable, gives
// way on table (GiveWayOn) and returns the refusal, which RetryTableLockTimeouts tries again within
// the run's budget.
func (l Locking) LockTableGivingWay(ctx context.Context, tx pgx.Tx, migration, table string, mode LockMode) error {
	if _, err := tx.Exec(ctx, "savepoint nowait_lock"); err != nil {
		return fmt.Errorf("set the savepoint before the lock of %s: %w", table, err)
	}
	_, err := tx.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in "+mode.statement()+" mode nowait")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
		return err
	}
	if _, rollbackErr := tx.Exec(ctx, "rollback to savepoint nowait_lock"); rollbackErr != nil {
		return errors.Join(err, rollbackErr)
	}
	return errors.Join(err, l.GiveWayOn(ctx, tx, migration, table, mode))
}
