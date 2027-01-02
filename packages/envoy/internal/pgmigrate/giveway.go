package pgmigrate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
)

const giveWayMessage = "pgmigrate: cancelled a background index build or vacuum that blocked the migration, which gives way to it"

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
	return advisoryKeyHeld(alias, key, "= 1")
}

// advisoryKeyHeld is AdvisoryKeyHeld for the forms of key that objsubid names: 1 is its bigint form,
// and 2 the form of two ints, its upper and its lower half.
func advisoryKeyHeld(alias, key, objsubid string) string {
	return alias + `.locktype = 'advisory' and ` + alias + `.granted and ` + alias + `.objsubid ` + objsubid + `
		and ` + alias + `.classid = ((` + key + `::bigint >> 32) & 4294967295)::oid and ` + alias + `.objid = (` + key + `::bigint & 4294967295)::oid`
}

func giveWayJobSession(runner, application, keys string) string {
	return `a.datid = (select oid from pg_database where datname = current_database())
				and a.application_name = ` + application + `::text
				and a.pid <> ` + runner + `
				and exists (select 1 from pg_locks k, unnest(` + keys + `::bigint[]) gk (key)
					where k.pid = a.pid and k.database = a.datid and ` + advisoryKeyHeld("k", "gk.key", "in (1, 2)") + `)`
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

// A LockMode is a table lock mode as pg_locks names it.
type LockMode string

const ShareUpdateExclusiveLock LockMode = "ShareUpdateExclusiveLock"

var lockConflicts = map[LockMode][]LockMode{
	"AccessShareLock":          {"AccessExclusiveLock"},
	"RowShareLock":             {"ExclusiveLock", "AccessExclusiveLock"},
	"RowExclusiveLock":         {"ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
	"ShareUpdateExclusiveLock": {"ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
	"ShareLock":                {"RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
	"ShareRowExclusiveLock":    {"RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
	"ExclusiveLock":            {"RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
	"AccessExclusiveLock":      {"AccessShareLock", "RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"},
}

// GiveWayOn gives way, under GiveWayTo, to the sessions of that application that hold a key of
// GiveWayKeys and hold or wait for a lock on table in the current database. It cancels each through
// q and logs it once at WARN as the lock watch logs a session it cancels, with mode the lock the migration
// asked for. Where a lock the lock watch does not read finds table taken (SQLSTATE 55P03), a
// lock_timeout that refuses a statement's own lock, the caller gives way here and tries again within its budget. With no GiveWayTo it cancels
// nobody. Under EndLogins it also ends each session of theirs whose lock on table conflicts with mode.
func (l Locking) GiveWayOn(ctx context.Context, q Querier, migration, table string, mode LockMode) error {
	l.EndLogins.endHolders(ctx, q, migration, table, mode)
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
