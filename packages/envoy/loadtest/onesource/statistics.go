package onesource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	statisticsIn = "kept_statistics"

	atTheStart = 0
)

type measure struct{ name, is string }

var (
	ofRelations = []measure{{"relpages", "integer"}, {"reltuples", "real"}, {"relallvisible", "integer"}, {"relallfrozen", "integer"}}
	ofColumns   = []measure{
		{"null_frac", "real"}, {"avg_width", "integer"}, {"n_distinct", "real"}, {"most_common_vals", "text"}, {"most_common_freqs", "real[]"},
		{"histogram_bounds", "text"}, {"correlation", "real"}, {"most_common_elems", "text"}, {"most_common_elem_freqs", "real[]"}, {"elem_count_histogram", "real[]"},
		{"range_length_histogram", "text"}, {"range_empty_frac", "real"}, {"range_bounds_histogram", "text"},
	}

	relationsNow = `select c.oid, c.relname::text as relation, c.relkind::text as kind, ` + spelled(ofRelations, "c.%[1]s::%[2]s as %[1]s") + `
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm', 'p', 'i', 'I')`
	columnsNow = `select s.tablename::text as relation, s.attname::text as attribute, s.inherited, ` + spelled(ofColumns, "s.%[1]s::%[2]s as %[1]s") + `
		from pg_stats s where s.schemaname = 'public'`
)

func spelled(all []measure, form string) string {
	parts := make([]string, len(all))
	for i, one := range all {
		parts[i] = fmt.Sprintf(form, one.name, one.is)
	}
	return strings.Join(parts, ", ")
}

// Drift is what a later build has otherwise than the kept statistics: the tables, the indexes and the columns
// that are gone, for which nothing comes back, and the tables and indexes that they do not hold.
type Drift struct {
	Gone  []string `json:"gone,omitempty"`
	Newer []string `json:"newer,omitempty"`
}

// KeepStart keeps the statistics of a clone as they are before its first server starts, in a table of the
// clone itself: they hold the most frequent values of each column, so no file and no log may have them.
func KeepStart(ctx context.Context, db *pgx.Conn) error {
	there, err := keptNow(ctx, db, atTheStart)
	if err != nil || there {
		return err
	}
	return keepSet(ctx, db, atTheStart)
}

// KeepSets reads the statistics of every table anew for each round and keeps them, unless the clone has the
// sets already. Both builds of part 3 then run a round with the same set: where two indexes are equally cheap,
// the sample of a table decides which one the database takes, and that choice is the work of no build.
func KeepSets(ctx context.Context, db *pgx.Conn) error {
	for set := 1; set <= rounds; set++ {
		there, err := keptNow(ctx, db, set)
		if err != nil {
			return err
		}
		if there {
			continue
		}
		if err := Freshen(ctx, db, false); err != nil {
			return err
		}
		if err := keepSet(ctx, db, set); err != nil {
			return err
		}
	}
	return nil
}

func keptNow(ctx context.Context, db *pgx.Conn, set int) (there bool, err error) {
	for _, sql := range []string{
		`create schema if not exists ` + statisticsIn,
		`create table if not exists ` + statisticsIn + `.relations (set integer not null, relation text not null, kind text not null, ` + spelled(ofRelations, "%[1]s %[2]s") + `)`,
		`create table if not exists ` + statisticsIn + `.columns (set integer not null, relation text not null, attribute text not null, inherited boolean not null, ` + spelled(ofColumns, "%[1]s %[2]s") + `)`,
		`create table if not exists ` + statisticsIn + `.without_autovacuum (relation text not null)`,
	} {
		if _, err := db.Exec(ctx, sql); err != nil {
			return false, Fail("a table for the kept statistics", err)
		}
	}
	if err := db.QueryRow(ctx, `select exists (select from `+statisticsIn+`.relations where set = $1)`, set).Scan(&there); err != nil {
		return false, Fail("the kept statistics", err)
	}
	return there, nil
}

func keepSet(ctx context.Context, db *pgx.Conn, set int) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for _, sql := range []string{
			`insert into ` + statisticsIn + `.columns select $1::integer, n.* from (` + columnsNow + `) n`,
			`insert into ` + statisticsIn + `.relations select $1::integer, n.relation, n.kind, ` + spelled(ofRelations, "n.%[1]s") + ` from (` + relationsNow + `) n`,
		} {
			if _, err := tx.Exec(ctx, sql, set); err != nil {
				return Fail("keeping the statistics", err)
			}
		}
		unread, err := column(ctx, tx.Conn(), `select distinct c.relname::text from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm', 'p') and (row_security_active(c.oid) or not has_column_privilege(c.oid, a.attnum, 'select')) order by 1`)
		if err != nil {
			return Fail("the kept statistics", err)
		}
		if len(unread) > 0 {
			return Refuse("the login may not read the statistics of a table: " + Word(strings.Join(unread, ", ")))
		}
		return nil
	})
}

func neverRead(set string) string {
	return `exists (select from ` + statisticsIn + `.relations r where r.set = ` + set + ` and r.relation = n.relation) and not exists (select from ` + statisticsIn + `.columns k where k.set = ` + set + ` and k.relation = n.relation)`
}

func bringing(set int) []string {
	from := fmt.Sprintf(`from `+statisticsIn+`.relations k join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = k.relation where k.set = %d`, set)
	named := `'version', current_setting('server_version_num')::integer, 'schemaname', 'public', 'relname', k.relation`
	relations := `select count(pg_restore_relation_stats(` + named + `, ` + spelled(ofRelations, "'%[1]s', k.%[1]s") + `)) ` + from
	return []string{
		fmt.Sprintf(`select count(pg_clear_attribute_stats('public', n.relation, n.attribute, n.inherited)) from (`+columnsNow+`) n
			where exists (select from `+statisticsIn+`.columns k where k.set = %[1]d and (k.relation, k.attribute, k.inherited) = (n.relation, n.attribute, n.inherited)) or `+neverRead("%[1]d"), set),
		fmt.Sprintf(`select count(pg_restore_attribute_stats(`+named+`, 'attname', k.attribute, 'inherited', k.inherited, `+spelled(ofColumns, "'%[1]s', k.%[1]s")+`))
			from `+statisticsIn+`.columns k join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = k.relation
			join pg_attribute a on a.attrelid = c.oid and a.attname = k.attribute and not a.attisdropped where k.set = %d`, set),
		`select count(pg_restore_relation_stats(` + named + `, 'reltuples', (k.reltuples + 1)::real)) ` + from,
		relations,
	}
}

// Bring gives the database a kept set of statistics again and makes every open connection plan anew: a server
// keeps the plan of a prepared statement until the row of one of its tables in pg_class changes. A column loses
// what it has first, since a restore leaves each part alone for which it gets no value.
func Bring(ctx context.Context, db *pgx.Conn, set int) error {
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for _, sql := range bringing(set) {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return Fail("bringing back the kept statistics", err)
	}
	others, err := otherThan(ctx, db, set)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		return Refuse("statistics did not come back as they were kept: " + Word(strings.Join(others, ", ")))
	}
	return nil
}

func otherThan(ctx context.Context, db *pgx.Conn, set int) ([]string, error) {
	others, err := column(ctx, db, `select k.relation from `+statisticsIn+`.relations k join (`+relationsNow+`) n using (relation)
			where k.set = $1 and (`+spelled(ofRelations, "k.%[1]s")+`) is distinct from (`+spelled(ofRelations, "n.%[1]s")+`)
		union all select k.relation || '.' || k.attribute from `+statisticsIn+`.columns k
			join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = k.relation join pg_attribute a on a.attrelid = c.oid and a.attname = k.attribute and not a.attisdropped
			left join (`+columnsNow+`) n using (relation, attribute, inherited)
			where k.set = $1 and (`+spelled(ofColumns, "k.%[1]s")+`) is distinct from (`+spelled(ofColumns, "n.%[1]s")+`)
		union all select n.relation || '.' || n.attribute from (`+columnsNow+`) n where `+neverRead("$1")+`
		order by 1`, set)
	if err != nil {
		return nil, Fail("the statistics beside the kept ones", err)
	}
	return others, nil
}

// DriftFrom compares what the database has now with what the set of the first round holds.
func DriftFrom(ctx context.Context, db *pgx.Conn) (drift Drift, err error) {
	if drift.Gone, err = column(ctx, db, `select k.relation from `+statisticsIn+`.relations k where k.set = 1 and not exists (select from (`+relationsNow+`) n where n.relation = k.relation)
		union select k.relation || '.' || k.attribute from `+statisticsIn+`.columns k join (`+relationsNow+`) n using (relation)
			where k.set = 1 and not exists (select from pg_attribute a where a.attrelid = n.oid and a.attname = k.attribute and not a.attisdropped)`); err == nil {
		drift.Newer, err = column(ctx, db, `select n.relation from (`+relationsNow+`) n where not exists (select from `+statisticsIn+`.relations k where k.set = 1 and k.relation = n.relation)`)
	}
	if err != nil {
		return Drift{}, Fail("what the kept statistics hold beside what the database has", err)
	}
	slices.Sort(drift.Gone)
	slices.Sort(drift.Newer)
	return drift, nil
}

// WithoutAutovacuum runs do while autovacuum leaves every table alone, since it would read statistics of its own.
// What an earlier pod left switched off is switched on first.
func WithoutAutovacuum(ctx context.Context, db *pgx.Conn, do func() error) error {
	on := func(ctx context.Context) error {
		tables, err := column(ctx, db, `select w.relation from `+statisticsIn+`.without_autovacuum w where to_regclass(format('public.%I', w.relation)) is not null order by 1`)
		if err == nil {
			_, err = db.Exec(ctx, altering(tables, "reset (autovacuum_enabled)")+`truncate `+statisticsIn+`.without_autovacuum`)
		}
		if err != nil {
			return Fail("switching autovacuum on again", err)
		}
		return nil
	}
	if err := on(ctx); err != nil {
		return err
	}
	tables, err := column(ctx, db, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm')
		and not exists (select from unnest(c.reloptions) o where o like 'autovacuum_enabled=%') order by 1`)
	if err == nil {
		_, err = db.Exec(ctx, `insert into `+statisticsIn+`.without_autovacuum select unnest($1::text[])`, tables)
	}
	if err == nil && len(tables) > 0 {
		_, err = db.Exec(ctx, altering(tables, "set (autovacuum_enabled = false)"))
	}
	if err != nil {
		return Fail("switching autovacuum off", err)
	}
	err = do()
	return errors.Join(err, on(context.WithoutCancel(ctx)))
}

func altering(tables []string, how string) string {
	var out strings.Builder
	for _, table := range tables {
		out.WriteString("alter table " + pgx.Identifier{"public", table}.Sanitize() + " " + how + "; ")
	}
	return out.String()
}

func (b *Bench) otherwise(ctx context.Context, sent []Sent) (map[string]string, error) {
	if len(sent) == 0 {
		return nil, nil
	}
	plans := [2]map[string][]string{}
	for i, set := range []int{-1, atTheStart} {
		replay, err := b.Tap.Replay(ctx, sent)
		if err != nil {
			return nil, err
		}
		if set == atTheStart {
			replay.With(bringing(set))
		}
		explained, err := replay.Run(ctx, false)
		replay.Close(ctx)
		if err != nil {
			return nil, Fail("the plans with other statistics", err)
		}
		plans[i] = map[string][]string{}
		for _, one := range explained {
			id := IDOf(one.Plan)
			plans[i][id] = append(plans[i][id], one.Plan.Shape())
		}
	}
	others := map[string]string{}
	for id, now := range plans[0] {
		if then := plans[1][id]; !slices.Equal(now, then) {
			for i, shape := range then {
				if i >= len(now) || now[i] != shape {
					others[id] = shape
					break
				}
			}
		}
	}
	return others, nil
}
