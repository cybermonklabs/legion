package onesource

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const migrating = "values-kept-migrate"

// Watched is what looks at the locks saw while a migration ran.
type Watched struct {
	Looks          int
	Held           []Held
	Behind, Itself Blocked
	Versions       []Version
}

// Held is the strongest lock of the migration on a table, and the longest time for which it was
// seen look after look.
type Held struct {
	Table, Mode string
	For         time.Duration
}

// Blocked is a wait for a lock.
type Blocked struct {
	For   time.Duration
	Table string
}

// Version is a migration that is there.
type Version struct {
	Version int64
	Seen    time.Time
}

var lockStrength = []string{
	"AccessShareLock", "RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock",
}

const (
	heldLocks = `select distinct c.relname::text, l.mode from pg_locks l join pg_stat_activity a on a.pid = l.pid
		join pg_class c on c.oid = l.relation and c.relkind in ('r', 'p') and c.relnamespace = 'public'::regnamespace
		where l.locktype = 'relation' and l.granted and l.database = (select oid from pg_database where datname = current_database()) and a.application_name like '` + migrating + `%'`
	waitingLocks = `select a.application_name like '` + migrating + `%', extract(epoch from clock_timestamp() - l.waitstart)::float8, coalesce(c.relname::text, l.locktype)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid left join pg_class c on c.oid = l.relation and l.locktype = 'relation'
		where not l.granted and l.waitstart is not null and a.datname = current_database()
			and (a.application_name like '` + migrating + `%' or exists (select from pg_stat_activity b where b.pid = any(pg_blocking_pids(a.pid)) and b.application_name like '` + migrating + `%'))`
	lookAtLocks = 100 * time.Millisecond
)

// Watch looks at the locks of the migration ten times a second until the context ends.
func Watch(ctx context.Context, config *pgx.ConnConfig) (func() (Watched, error), error) {
	db, err := connect(ctx, config)
	if err != nil {
		return nil, err
	}
	w := &watcher{since: map[Held]time.Time{}, strongest: map[string]Held{}}
	if err := w.versions(ctx, db, false); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	var looking sync.WaitGroup
	var failed error
	looking.Go(func() {
		tick := time.NewTicker(lookAtLocks)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if err := w.look(ctx, db); err != nil && ctx.Err() == nil {
				failed = err
				return
			}
		}
	})
	return func() (Watched, error) {
		stop()
		looking.Wait()
		_ = db.Close(context.WithoutCancel(ctx))
		if failed != nil {
			return Watched{}, Fail("looking at the locks", failed)
		}
		for _, held := range w.strongest {
			w.seen.Held = append(w.seen.Held, held)
		}
		slices.SortFunc(w.seen.Held, func(a, b Held) int {
			return cmp.Or(cmp.Compare(slices.Index(lockStrength, b.Mode), slices.Index(lockStrength, a.Mode)), cmp.Compare(b.For, a.For), cmp.Compare(a.Table, b.Table))
		})
		return w.seen, nil
	}, nil
}

type watcher struct {
	seen      Watched
	known     int64
	since     map[Held]time.Time
	strongest map[string]Held
}

func (w *watcher) versions(ctx context.Context, db *pgx.Conn, note bool) error {
	rows, err := db.Query(ctx, `select version from public.schema_migrations where version > $1 order by version`, w.known)
	if err != nil {
		return err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, version := range versions {
		if w.known = version; note {
			w.seen.Versions = append(w.seen.Versions, Version{version, time.Now()})
		}
	}
	return nil
}

func (w *watcher) look(ctx context.Context, db *pgx.Conn) error {
	w.seen.Looks++
	rows, err := db.Query(ctx, heldLocks)
	if err != nil {
		return err
	}
	var table, mode string
	now, held := time.Now(), map[Held]time.Time{}
	if _, err := pgx.ForEachRow(rows, []any{&table, &mode}, func() error {
		w.hold(held, table, mode, now)
		return nil
	}); err != nil {
		return err
	}
	w.since = held
	rows, err = db.Query(ctx, waitingLocks)
	if err != nil {
		return err
	}
	var own bool
	var seconds float64
	if _, err := pgx.ForEachRow(rows, []any{&own, &seconds, &table}, func() error {
		longest, long := &w.seen.Behind, time.Duration(seconds*float64(time.Second))
		if own {
			longest = &w.seen.Itself
		}
		if long > longest.For {
			*longest = Blocked{long, table}
		}
		return nil
	}); err != nil {
		return err
	}
	return w.versions(ctx, db, true)
}

func (w *watcher) hold(held map[Held]time.Time, table, mode string, now time.Time) {
	one := Held{Table: table, Mode: mode}
	began, before := w.since[one]
	if !before {
		began = now
	}
	held[one] = began
	one.For = now.Sub(began)
	strongest, known := w.strongest[table]
	stronger := slices.Index(lockStrength, mode) - slices.Index(lockStrength, strongest.Mode)
	if !known || stronger > 0 || stronger == 0 && one.For > strongest.For {
		w.strongest[table] = one
	}
}
