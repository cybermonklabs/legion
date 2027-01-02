package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// EndableLogins are the logins whose sessions a run may end. Only CheckEndableLogins makes one, so
// each of its logins exists, owns nothing, is not the run's own and can be both seen and ended by
// it. A nil one ends nobody and sends nothing.
//
// It ends a session, rather than cancel its statement, because a session that is idle in its
// transaction keeps its locks and has no statement to cancel. A lock asked for with NOWAIT never
// waits, so neither pg_locks nor pg_blocking_pids shows the lock watch who is in its way: its
// refusal names the table alone, and the run reads the mode from the migration's text. Where the
// text leaves the mode open it ends nobody, since a plain read is in the way of ACCESS EXCLUSIVE
// alone.
type EndableLogins struct {
	names  []string
	logged map[endedSession]bool
	failed map[string]bool
}

type endedSession struct {
	pid   uint32
	began time.Time
}

type listedLogin struct {
	name, owned, missing string
	exists, own          bool
}

// CheckEndableLogins reads names on q, a session of the run's own login, and refuses the run's own
// login and one that owns a relation. A temporary table is no ground: a reader may hold one at the
// moment of a release. A login that does not exist, or that the run lacks the right to end or to
// see, is logged at WARN and left out, so a list that is ahead of its database stops no release.
// PostgreSQL hides backend_type and xact_start of another login's session from a login without
// pg_read_all_stats, so without that right the run could not tell a client's session or its age.
func CheckEndableLogins(ctx context.Context, q Querier, names []string) (*EndableLogins, error) {
	if len(names) == 0 {
		return nil, nil
	}
	listed, err := readListedLogins(ctx, q, names)
	if err != nil {
		return nil, fmt.Errorf("read the listed logins: %w", err)
	}
	endable := &EndableLogins{logged: map[endedSession]bool{}, failed: map[string]bool{}}
	for _, login := range listed {
		switch {
		case login.own:
			return nil, fmt.Errorf("it lists %s, the run's own login: the run would end sessions of its own", login.name)
		case login.owned != "":
			return nil, fmt.Errorf("it lists %s, which owns %s: a login that owns data does not only read", login.name, login.owned)
		case !login.exists:
			slog.Warn("pgmigrate: no login has this name, so the run ends no session of it", "login", login.name)
		case login.missing != "":
			slog.Warn("pgmigrate: the run lacks the right to end this login's sessions, so one that blocks a migration stays", "login", login.name, "missing", login.missing)
		default:
			endable.names = append(endable.names, login.name)
		}
	}
	return endable, nil
}

const listedLoginsQuery = `
	select n.name, r.oid is not null, n.name in (session_user, current_user),
		coalesce((select c.oid::regclass::text from pg_class c
			where c.relowner = r.oid and c.relkind in ('r', 'p', 'v', 'm', 'S') and c.relpersistence <> 't'
			order by c.oid limit 1), ''),
		concat_ws(', ',
			case when r.rolsuper and current_setting('is_superuser') <> 'on' then 'superuser' end,
			case when not (pg_has_role(r.oid, 'usage') or pg_has_role('pg_signal_backend', 'usage')) then 'pg_signal_backend' end,
			case when not (pg_has_role(r.oid, 'usage') or pg_has_role('pg_read_all_stats', 'usage')) then 'pg_read_all_stats' end)
	from unnest($1::text[]) with ordinality n (name, at) left join pg_roles r on r.rolname = n.name
	order by n.at`

func readListedLogins(ctx context.Context, q Querier, names []string) ([]listedLogin, error) {
	rows, err := q.Query(ctx, listedLoginsQuery, pgx.QueryExecModeExec, names)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (login listedLogin, err error) {
		err = row.Scan(&login.name, &login.exists, &login.own, &login.owned, &login.missing)
		return login, err
	})
}

func endSessions(holders string) string {
	return `
	select g.pid, g.backend_start, g.login, g.object, g.age
	from (
		select a.pid, a.backend_start, a.usename::text as login, b.relation::regclass::text as object,
			coalesce(clock_timestamp() - a.xact_start, interval '0') as age
		from (` + holders + `) b join pg_stat_activity a using (pid)
		where a.usename = any($1::text[]) and a.backend_type = 'client backend'
			and a.datid = (select oid from pg_database where datname = current_database())
		offset 0
	) g
	where pg_terminate_backend(g.pid)`
}

var (
	endBlockersQuery = endSessions(`
			select distinct h.pid, h.relation
			from (
				select w.database, w.relation, pg_blocking_pids(w.pid) as pids
				from pg_locks w where w.pid = $2 and not w.granted and w.locktype = 'relation'
				offset 0
			) w join pg_locks h on h.pid = any(w.pids) and h.granted and h.locktype = 'relation'
				and h.database = w.database and h.relation = w.relation`)
	endHoldersQuery = endSessions(`
			select distinct h.pid, h.relation from pg_locks h
			where h.granted and h.locktype = 'relation' and h.relation = to_regclass($2::text) and h.mode = any($3::text[])`)
)

func (e *EndableLogins) endBlockers(migration string) watchRead {
	return func(ctx context.Context, conn *pgx.Conn, pid uint32) error {
		return e.end(ctx, conn, migration, endBlockersQuery, pid)
	}
}

func (e *EndableLogins) endHolders(ctx context.Context, q Querier, migration, table string, mode LockMode) {
	if e != nil {
		_ = e.end(ctx, q, migration, endHoldersQuery, table, lockConflicts[mode])
	}
}

func (e *EndableLogins) end(ctx context.Context, q Querier, migration, query string, args ...any) error {
	rows, err := q.Query(ctx, query, append([]any{e.names}, args...)...)
	if err == nil {
		var session endedSession
		var login, table string
		var age time.Duration
		_, err = pgx.ForEachRow(rows, []any{&session.pid, &session.began, &login, &table, &age}, func() error {
			if !e.logged[session] {
				e.logged[session] = true
				slog.Warn("pgmigrate: ended the session of a listed login that held a lock in the migration's way", "migration", migration,
					"login", login, "pid", session.pid, "table", table, "transaction_age", age.Round(time.Millisecond))
			}
			return nil
		})
	}
	e.logFailure(migration, err)
	return err
}

func (e *EndableLogins) logFailure(migration string, err error) {
	if err == nil || e.failed[err.Error()] {
		return
	}
	e.failed[err.Error()] = true
	slog.Warn("pgmigrate: could not end the sessions of the listed logins, so one that blocks the migration may stay", "migration", migration, "reason", err.Error())
}

func (l Locking) endTheRefusing(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, refusal error) {
	if l.EndLogins == nil {
		return
	}
	table, mode := refusedLock(migration.SQL, refusal)
	if mode == "" {
		return
	}
	l.EndLogins.logFailure(migration.Name, withDialed(ctx, l.clock(), l.deadline(), l.watchDial(conn, signIn), func(ctx context.Context, conn *pgx.Conn) func(context.Context) {
		l.EndLogins.endHolders(ctx, conn, migration.Name, table, mode)
		return nil
	}))
}

var nowaitLock = regexp.MustCompile(`(?is)\block\s+(?:table\s+)?((?:only\s+)?[\w."]+(?:\s*,\s*(?:only\s+)?[\w."]+)*)(?:\s+in\s+([a-z\s]+?)\s+mode)?\s+nowait\b`)

const refusedRelation = `could not obtain lock on relation "`

func refusedLock(sql string, refusal error) (table string, mode LockMode) {
	pgErr, ok := errors.AsType[*pgconn.PgError](refusal)
	if !ok {
		return "", ""
	}
	refused, ok := strings.CutPrefix(pgErr.Message, refusedRelation)
	if !ok {
		return "", ""
	}
	refused = strings.TrimPrefix(strings.TrimSuffix(refused, `"`), "public.")
	var code strings.Builder
	readMigration(sql, &code, nil, false)
	for _, match := range nowaitLock.FindAllStringSubmatch(code.String(), -1) {
		for raw := range strings.SplitSeq(match[1], ",") {
			name := normalizeMatchedName(onlyBeforeName.ReplaceAllString(strings.TrimSpace(raw), ""))
			if strings.ReplaceAll(name, `"`, "") != refused {
				continue
			}
			asked := lockModeOf(match[2])
			if table != "" && asked != mode {
				return "", ""
			}
			table, mode = name, asked
		}
	}
	return table, mode
}

func lockModeOf(words string) LockMode {
	if words == "" {
		return "AccessExclusiveLock"
	}
	for mode := range lockConflicts {
		if strings.EqualFold(strings.Join(strings.Fields(words), "")+"lock", string(mode)) {
			return mode
		}
	}
	return ""
}
