package storetest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A Write is the span of one write to a test's database, from Bracket: the database's clock and
// its next transaction id read before the write and after it. EveryRow reads a timestamp and a
// transaction id from within it against the other values the write left, since a second database
// cannot repeat them.
type Write struct {
	from, to       time.Time
	xidFrom, xidTo uint64
}

// Bracket runs write, which writes to database, between two reads of database's clock
// (clock_timestamp) and of its next transaction id (the xmax of pg_current_snapshot), and answers
// the span for EveryRow. It fails t where the clock did not move on or a transaction id wrapped
// round within the span, since EveryRow could not tell what the write left from what was there.
func Bracket(t testing.TB, database *store.Store, write func()) Write {
	t.Helper()
	var w Write
	read := func(when string, at *time.Time, xid *uint64) {
		var text string
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp(), pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(at, &text); err != nil {
			t.Fatalf("storetest: read the clock and the next transaction id %s the write: %v", when, err)
		}
		var err error
		if *xid, err = strconv.ParseUint(text, 10, 64); err != nil {
			t.Fatalf("storetest: the next transaction id %s the write, %q: %v", when, text, err)
		}
	}
	read("before", &w.from, &w.xidFrom)
	write()
	read("after", &w.to, &w.xidTo)
	if !w.from.Before(w.to) || w.xidFrom>>32 != w.xidTo>>32 {
		t.Fatalf("storetest: the write ran from %s to %s and from transaction id %d to %d: want a later clock after it, and no wraparound", w.from, w.to, w.xidFrom, w.xidTo)
	}
	return w
}

// EveryRow reads every row of every table of database's public schema, and the state of every
// trigger, as sorted lines, for a test that holds two databases to the same rows after write, a
// span from Bracket on each. A value write left, which a second database cannot repeat, reads
// against the other values it left; any other value reads as itself, so a row write left out,
// added or moved differs, as does a row it changed that was there before.
//
//   - A timestamp within write reads as "written" and its rank among the distinct timestamps
//     within write that database's rows hold, the earliest 1, so the rows one statement or
//     transaction stamps read alike, and a stamp moved within the write, or onto another
//     statement's time, differs.
//   - Each row's xmin, and each xid or xid8 column, reads, where write assigned it, as "xact" and
//     its rank among the distinct transaction ids write assigned that database's rows hold, so
//     the rows one transaction wrote read alike, and a transaction id taken from another
//     transaction differs. An xid8 is within write by its whole value, so one an epoch away is not.
//   - Every table, a partition and an empty one included, reads as its count of rows, so a table
//     one database holds and the other lacks differs though it holds no row; each row names the
//     table or partition that holds it.
//   - Every sequence reads as its last value and whether nextval took it, so a write that took a
//     value it left unused, or set the sequence elsewhere, differs.
//   - search_coverage_issues.inputs, a fingerprint, reads with its issue's created_at and its
//     embedding's id and xmin named, since EveryRow reads those where their rows are. Every
//     fingerprint of an issue must start with them: one that does not fails t, so a wrong
//     fingerprint that both databases share does not compare equal.
func EveryRow(t testing.TB, database *store.Store, write Write) []string {
	t.Helper()
	ctx := t.Context()
	type table struct {
		name                string
		stamps, xid8s, xids []string
	}
	rows, err := database.Pool.Query(ctx, `
		select c.relname,
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.atttypid in ('timestamptz'::regtype, 'timestamp'::regtype)), '{}'),
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.atttypid = 'xid8'::regtype), '{}'),
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.atttypid = 'xid'::regtype), '{}')
		from pg_class c left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
		group by c.relname order by c.relname`)
	if err != nil {
		t.Fatalf("storetest: list the tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var each table
		return each, row.Scan(&each.name, &each.stamps, &each.xid8s, &each.xids)
	})
	if err != nil {
		t.Fatalf("storetest: list the tables: %v", err)
	}
	// A transaction id is read as its low 32 bits, as xmin and xid hold it; Bracket refused a
	// span that wrapped round, so within it the low bits keep the ids' order. An xid8 is within
	// write by its whole value (wide), and then read by its low bits like the others.
	low := func(column string) string { return "((" + column + "::text::numeric % 4294967296)::bigint)" }
	wide := func(column string) string { return "(" + column + "::text::numeric)" }
	inWrite := fmt.Sprintf("between %d and %d", int64(write.xidFrom%(1<<32)), int64(write.xidTo%(1<<32))-1)
	inWriteWide := fmt.Sprintf("between %d and %d", write.xidFrom, write.xidTo-1)
	var stamped, assigned []string
	for _, each := range tables {
		source := "public." + pgx.Identifier{each.name}.Sanitize() + " r"
		for _, stamp := range each.stamps {
			stamped = append(stamped, fmt.Sprintf(`select r.%s::timestamptz as at from %s`, pgx.Identifier{stamp}.Sanitize(), source))
		}
		assigned = append(assigned, fmt.Sprintf(`select %s as id from %s`, low("r.xmin"), source))
		for _, column := range each.xids {
			assigned = append(assigned, fmt.Sprintf(`select %s as id from %s`, low("r."+pgx.Identifier{column}.Sanitize()), source))
		}
		for _, column := range each.xid8s {
			name := "r." + pgx.Identifier{column}.Sanitize()
			assigned = append(assigned, fmt.Sprintf(`select %s as id from %s where %s %s`, low(name), source, wide(name), inWriteWide))
		}
	}
	var written []time.Time
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(distinct at order by at), '{}') from (`+
		strings.Join(stamped, " union all ")+`) s where at between $1 and $2`, write.from, write.to).Scan(&written); err != nil {
		t.Fatalf("storetest: read the timestamps within the write: %v", err)
	}
	var xacts []int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(distinct id order by id), '{}') from (`+
		strings.Join(assigned, " union all ")+`) s where id `+inWrite).Scan(&xacts); err != nil {
		t.Fatalf("storetest: read the transaction ids the write assigned: %v", err)
	}
	if len(written) == 0 || len(xacts) == 0 {
		t.Fatalf("storetest: the rows hold %d timestamps and %d transaction ids from within the write, from %s to %s and from transaction id %d to %d: want some of each, or the write left nothing to read",
			len(written), len(xacts), write.from, write.to, write.xidFrom, write.xidTo)
	}
	xact := func(column, within string) string {
		return fmt.Sprintf(`case when %[2]s then to_jsonb('xact ' || array_position(w.xacts, %[1]s)) else to_jsonb(%[3]s::text) end`, low(column), within, column)
	}
	var lines []string
	for _, each := range tables {
		readAs := []string{`'xmin', ` + xact("r.xmin", low("r.xmin")+" "+inWrite)}
		for _, stamp := range each.stamps {
			name := pgx.Identifier{stamp}.Sanitize()
			readAs = append(readAs, fmt.Sprintf(`%s, coalesce(to_jsonb('written ' || array_position(w.stamps, r.%s::timestamptz)), to_jsonb(r.*) -> %s)`,
				quoted(stamp), name, quoted(stamp)))
		}
		for _, column := range each.xids {
			name := "r." + pgx.Identifier{column}.Sanitize()
			readAs = append(readAs, quoted(column)+", "+xact(name, low(name)+" "+inWrite))
		}
		for _, column := range each.xid8s {
			name := "r." + pgx.Identifier{column}.Sanitize()
			readAs = append(readAs, quoted(column)+", "+xact(name, wide(name)+" "+inWriteWide))
		}
		source := "public." + pgx.Identifier{each.name}.Sanitize() + " r"
		if each.name == "search_coverage_issues" {
			source += `
				left join public.issues i on i.key = r.key
				left join public.embeddings e on e.kind = 'issue' and e.id = r.key
				cross join lateral (select extract(epoch from i.created_at)::text || ':'
					|| coalesce(e.id, '-') || ':' || coalesce(e.xmin::text, '-') || ':' as prefix) fingerprint`
			var unnamed *string
			if err := database.Pool.QueryRow(ctx, `select min(r.key) from `+source+`
				where i.key is not null and starts_with(r.inputs, fingerprint.prefix) is not true`).Scan(&unnamed); err != nil {
				t.Fatalf("storetest: check the search coverage fingerprints: %v", err)
			}
			if unnamed != nil {
				t.Fatalf("storetest: the search coverage fingerprint of %s does not start with its issue's created_at and its embedding's id and xmin", *unnamed)
			}
			readAs = append(readAs, `'inputs', case when starts_with(r.inputs, fingerprint.prefix) then jsonb_build_object(
				'issue created_at', true, 'embedding id and xmin', true, 'then', substr(r.inputs, length(fingerprint.prefix) + 1)) else to_jsonb(r.inputs) end`)
		}
		rows, err := database.Pool.Query(ctx, fmt.Sprintf(`
			select $1::text || ' ' || r.tableoid::regclass::text || ' ' || (to_jsonb(r.*) || jsonb_build_object(%s))::text
			from %s cross join (values ($2::timestamptz[], $3::bigint[])) as w(stamps, xacts) order by 1`,
			strings.Join(readAs, ", "), source), each.name, written, xacts)
		if err != nil {
			t.Fatalf("storetest: read %s: %v", each.name, err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("storetest: read %s: %v", each.name, err)
		}
		lines = append(lines, read...)
	}
	rows, err = database.Pool.Query(ctx, `select c.relname from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') order by 1`)
	if err != nil {
		t.Fatalf("storetest: list every table and partition: %v", err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: list every table and partition: %v", err)
	}
	counted := make([]string, len(relations))
	for i, relation := range relations {
		counted[i] = fmt.Sprintf(`select format('count %%s %%s', %s, count(*)) from only public.%s`, quoted(relation), pgx.Identifier{relation}.Sanitize())
	}
	rows, err = database.Pool.Query(ctx, strings.Join(counted, " union all ")+" order by 1")
	if err != nil {
		t.Fatalf("storetest: count the rows of every table and partition: %v", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: count the rows of every table and partition: %v", err)
	}
	lines = append(lines, counts...)
	rows, err = database.Pool.Query(ctx, `select sequencename from pg_sequences where schemaname = 'public' order by 1`)
	if err != nil {
		t.Fatalf("storetest: list the sequences: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: list the sequences: %v", err)
	}
	if len(names) > 0 {
		// A sequence read as a relation answers its last value and whether nextval has taken it,
		// and does not move it on.
		states := make([]string, len(names))
		for i, name := range names {
			states[i] = fmt.Sprintf(`select format('sequence %%s %%s %%s', %s, last_value, is_called) from public.%s`, quoted(name), pgx.Identifier{name}.Sanitize())
		}
		rows, err = database.Pool.Query(ctx, strings.Join(states, " union all ")+" order by 1")
		if err != nil {
			t.Fatalf("storetest: read the sequences: %v", err)
		}
		sequences, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("storetest: read the sequences: %v", err)
		}
		lines = append(lines, sequences...)
	}
	rows, err = database.Pool.Query(ctx, `select format('trigger %s %s %s', tgrelid::regclass, tgname, tgenabled) from pg_trigger where not tgisinternal order by 1`)
	if err != nil {
		t.Fatalf("storetest: read the triggers: %v", err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: read the triggers: %v", err)
	}
	return append(lines, triggers...)
}

// quoted is name as an SQL string literal.
func quoted(name string) string {
	return "'" + strings.ReplaceAll(name, "'", "''") + "'"
}
