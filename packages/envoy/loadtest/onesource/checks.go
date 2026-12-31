package onesource

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Expected is what a clone has to show before its first server starts.
type Expected struct {
	Machine, Given           string
	SharedBuffers, CacheSize float64
	Logs                     map[string]string
	Bare                     bool
}

// SilentLogs are the settings of a masked copy on Cloud SQL.
var SilentLogs = map[string]string{"log_min_messages": "log", "log_min_error_statement": "panic", "log_error_verbosity": "terse"}

const sizeAtLeast = 0.9

// Ready refuses a clone that is no fair place for a measurement, or whose log would hold a row.
func (e Expected) Ready(ctx context.Context, log *Log, db *pgx.Conn) error {
	settings := map[string]string{}
	rows, err := db.Query(ctx, `select name, setting from pg_settings where name = any($1)`,
		append([]string{"shared_buffers", "effective_cache_size", "track_io_timing", "max_worker_processes"}, slices.Collect(keysOf(e.Logs))...))
	if err != nil {
		return Fail("the settings of the clone", err)
	}
	var name, setting string
	if _, err := pgx.ForEachRow(rows, []any{&name, &setting}, func() error {
		settings[name] = setting
		return nil
	}); err != nil {
		return Fail("the settings of the clone", err)
	}
	for name, want := range e.Logs {
		if settings[name] != want {
			return Refuse("the database's log has another " + Word(name) + " than the terms for masked data ask")
		}
	}
	if e.Machine != e.Given {
		return Refuse("the clone has another machine than expected")
	}
	for name, want := range map[string]float64{"shared_buffers": e.SharedBuffers, "effective_cache_size": e.CacheSize} {
		have, err := strconv.ParseFloat(settings[name], 64)
		if err != nil {
			return Refuse("the clone's " + Word(name) + " is no number")
		}
		log.Say("the size of the clone", Name("setting", Word(name)), Count("pages", have), Count("expected", want))
		if have < sizeAtLeast*want {
			return Refuse("the clone's " + Word(name) + " is below nine tenths of what was expected")
		}
	}
	if settings["track_io_timing"] != "on" && !e.Bare {
		return Refuse("track_io_timing is off, so nobody could tell the time of reading from the disk")
	}
	going, err := StillGoing(ctx, db)
	if err != nil {
		return err
	}
	if going != 0 {
		return Refuse("the copy holds short answers, whose nodes the scrub did not change with them")
	}
	if e.Bare {
		return nil
	}
	return Named(ctx, db)
}

func keysOf(all map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for name := range all {
			if !yield(name) {
				return
			}
		}
	}
}

// Freshen reads the statistics of every table anew, with a vacuum where it says so, and refuses a
// database in which a table was left out: another plan would be no fault of the build.
func Freshen(ctx context.Context, db *pgx.Conn, vacuum bool) error {
	var began time.Time
	if err := db.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		return Fail("the clock of the database", err)
	}
	how := `analyze`
	if vacuum {
		how = `vacuum (analyze)`
	}
	if _, err := db.Exec(ctx, how); err != nil {
		return Fail(Word(how), err)
	}
	var left int64
	if err := db.QueryRow(ctx, `select count(*) from pg_class c left join pg_stat_all_tables s on s.relid = c.oid
where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm', 'p')
and (coalesce(s.last_analyze, '-infinity') < $1 or $2 and c.relkind <> 'p' and coalesce(s.last_vacuum, '-infinity') < $1)`, began, vacuum).Scan(&left); err != nil {
		return Fail("the age of the statistics", err)
	}
	if left > 0 {
		return Refuse("a table was left out when the statistics were read anew")
	}
	return nil
}

// Whole refuses a database in which an index is missing or invalid.
func Whole(ctx context.Context, db *pgx.Conn) error {
	for _, check := range []struct {
		what Word
		sql  string
	}{
		{"an index that a migration declares is not built", `select count(*) from public.index_build_declarations d where to_regclass(quote_ident(d.schema) || '.' || quote_ident(d.index_name)) is null`},
		{"an index is invalid", `select count(*) from pg_index where not indisvalid`},
	} {
		var wrong int64
		if err := db.QueryRow(ctx, check.sql).Scan(&wrong); err != nil {
			return Fail(check.what, err)
		}
		if wrong > 0 {
			return Refuse(check.what)
		}
	}
	return nil
}

// Untaken prints the rows of a queue that only a later build empties. On a server without it they grow
// with each write, so the pages of a measurement read beside a long one mean something else.
func Untaken(ctx context.Context, log *Log, db *pgx.Conn) error {
	there, err := column(ctx, db, `select 'yes' where to_regclass('public.meaning_vectors_repeat_queue') is not null`)
	if err != nil {
		return Fail("the queue that only a later build empties", err)
	}
	if len(there) == 0 {
		return nil
	}
	var rows int64
	if err := db.QueryRow(ctx, `select count(*) from public.meaning_vectors_repeat_queue`).Scan(&rows); err != nil {
		return Fail("the queue that only a later build empties", err)
	}
	log.Say("a queue that only a later build empties", Name("table", "meaning_vectors_repeat_queue"), Count("rows", rows))
	return nil
}

var unknownVersion = regexp.MustCompile(`(?m)^versions: NO FILE version (\d+):`)

// Known reads what a build says about the migrations that a database has seen. Its exit code would
// also fail for a migration of a later build that is no danger, which allowed names.
func Known(log *Log, said string, allowed []int64) error {
	switch {
	case !strings.Contains(said, "versions: schema_migrations records "):
		return Refuse("the build did not read the migrations of the database")
	case strings.Contains(said, "versions: REFUSED"):
		return Refuse("the build refuses a migration of the database, whose file has changed since")
	case strings.Contains(said, "versions: pending"):
		return Refuse("a migration of the build is still to come")
	}
	for _, found := range unknownVersion.FindAllStringSubmatch(said, -1) {
		version, err := strconv.ParseInt(found[1], 10, 64)
		if err != nil {
			return Fail("the version of a migration", err)
		}
		if !slices.Contains(allowed, version) {
			return Refuse("the build does not know the migration of version " + Word(strconv.FormatInt(version, 10)))
		}
		log.Say("the build does not know a migration that may be there", Count("version", version))
	}
	return nil
}
