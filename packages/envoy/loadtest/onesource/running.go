package onesource

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	looksEvery  = time.Minute
	wordsSaid   = 40
	tablesNamed = 5

	runningNow = `select state, concat_ws(' ', wait_event_type, wait_event), coalesce(extract(epoch from clock_timestamp() - query_start), 0)::float8,
			coalesce(extract(epoch from clock_timestamp() - xact_start), 0)::float8, query
		from pg_stat_activity where datname = current_database() and application_name like '` + migrating + `%' and state <> 'idle' order by xact_start nulls last, pid`
	namesHere = `select relname::text from pg_class where relnamespace = 'public'::regnamespace union select proname::text from pg_proc where pronamespace = 'public'::regnamespace`
	wroteHere = `select relname::text, n_tup_ins + n_tup_upd + n_tup_del from pg_stat_user_tables where schemaname = 'public'`
)

var (
	sqlWord  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	sqlVerbs = strings.Fields(`select insert update delete merge truncate create alter drop index trigger validate reindex refresh vacuum analyze cluster set begin commit rollback`)
)

// Outlined is a statement as far as anybody may read it: its verbs and the names of the database's own tables and functions,
// in their order. Every other word can be a value of a row.
func Outlined(statement string, names map[string]bool) Word {
	var said []string
	for _, word := range sqlWord.FindAllString(statement, -1) {
		word = strings.ToLower(word)
		if (names[word] || slices.Contains(sqlVerbs, word)) && (len(said) == 0 || said[len(said)-1] != word) {
			if said = append(said, word); len(said) == wordsSaid {
				break
			}
		}
	}
	return Word(strings.Join(said, " "))
}

type runningStatement struct {
	State, Waits string
	For, Open    float64
	Query        string
}

func lasting(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

type writtenTable struct {
	Table string
	Rows  int64
}

type running struct {
	log   *Log
	of    Field
	wrote map[string]int64
}

func (r *running) look(ctx context.Context, db *pgx.Conn) error {
	said, err := rowsOf[runningStatement](ctx, db, runningNow)
	if err != nil {
		return err
	}
	all, err := column(ctx, db, namesHere)
	if err != nil {
		return err
	}
	tables, err := rowsOf[writtenTable](ctx, db, wroteHere)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, name := range all {
		names[name] = true
	}
	if len(said) == 0 {
		r.log.Say("the migrate step runs no statement now", r.of)
	}
	for _, one := range said {
		r.log.Say("what the migrate step runs now", r.of, Name("state", Word(one.State)), Name("waits_for", Word(one.Waits)), Millis("for", lasting(one.For)), Millis("transaction_open_for", lasting(one.Open)), Name("statement", Outlined(one.Query, names)))
	}
	before := r.wrote
	r.wrote = map[string]int64{}
	var more []writtenTable
	for _, table := range tables {
		r.wrote[table.Table] = table.Rows
		if table.Rows -= before[table.Table]; before != nil && table.Rows > 0 {
			more = append(more, table)
		}
	}
	slices.SortFunc(more, func(a, b writtenTable) int { return cmp.Or(cmp.Compare(b.Rows, a.Rows), cmp.Compare(a.Table, b.Table)) })
	for _, table := range more[:min(tablesNamed, len(more))] {
		r.log.Say("rows that were written since the last look", r.of, Name("table", Word(table.Table)), Count("rows", table.Rows))
	}
	return nil
}

func rowsOf[T any](ctx context.Context, db *pgx.Conn, statement string) ([]T, error) {
	rows, err := db.Query(ctx, statement)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

func (s *Station) running(ctx context.Context, build Build) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var looking sync.WaitGroup
	looking.Go(func() {
		r, failed := &running{log: s.Log, of: Name("build", Word(build))}, false
		tick := time.NewTicker(cmp.Or(s.Looks, looksEvery))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			err := onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return r.look(ctx, db) })
			if err != nil && ctx.Err() == nil && !failed {
				failed = true
				s.Log.Say("a look at what the migrate step runs failed, and the next ones are not named", r.of, Failure("why", err))
			}
		}
	})
	return func() { cancel(); looking.Wait() }
}
