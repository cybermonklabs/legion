package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	mrand "math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var neighbourWriteOperations = []struct{ op, column string }{
	{"INSERT", "inserts"}, {"UPDATE", "updates"}, {"DELETE", "deletes"},
}

const neighbourWritesRule = "each database's INSERT, UPDATE and DELETE statements and tuples in each minute are its own " +
	"statements_executed_count and tuples_processed_count of that operation in the replayed hour, at the multiple; " +
	"the catalog snapshot pair sets only how each operation divides across its tables (each relation's inserts, updates or deletes " +
	"in the newer snapshot less the older, a relation the older lacks counting from 0), never a total, but for the tables that the daemon upserts: " +
	"each takes one INSERT statement of one row for each row that the pair counts inserted or updated, at the multiple, out of the INSERT's own statements and tuples, " +
	"and no UPDATE; where an operation's tuples have no statements " +
	"in a minute, tuples decide: the integer tuple target is divided by largest remainder across those shares, " +
	"with one additional synthetic statement per table receiving tuples and the zero measured statement count preserved"

// neighbourUpserted are the daemon's tables whose rows it writes one at a time by insert … on conflict do
// update. Postgres counts such a row among the table's updates, though no UPDATE statement wrote it: shared
// out by the counts, the database's UPDATE statements would ask these tables of one to four rows for as many
// rows as an UPDATE of the others takes, and the others would get too few of them.
var neighbourUpserted = []string{"consumer_positions", "state_publication", "state_published"}

const neighbourTupleOnlyReason = "tuples with no statement of that operation; cause not measured"

type neighbourTableWrites struct {
	first, second time.Time
	byOp          map[string]map[string]int64
	rows          map[string]int64
}

// neighbourDrainMost is how much of a table an hour's deletes may take beyond its inserts.
const neighbourDrainMost = 0.05

// keepRows moves the deletes that would empty a table to the database's largest one. The pair's hour is
// another than the replayed, so the two operations' totals, each shared out by the pair's counts, part
// a table whose rows production deletes and writes again from its inserts.
func (tw *neighbourTableWrites) keepRows(inserts *neighbourWriteOp, deletes *neighbourWriteOp) {
	total := deletes.Tuples.sum()
	if total == 0 || len(deletes.Tables) == 0 {
		return
	}
	inserted := map[string]float64{}
	if inserts != nil {
		_, tuples := inserts.shared()
		for _, t := range inserts.Tables {
			inserted[t.Table] = t.Share * tuples.sum()
		}
	}
	largest, over := 0, 0.0
	for i := range deletes.Tables {
		if tw.rows[deletes.Tables[i].Table] > tw.rows[deletes.Tables[largest].Table] {
			largest = i
		}
	}
	for i := range deletes.Tables {
		t := &deletes.Tables[i]
		most := inserted[t.Table] + neighbourDrainMost*float64(tw.rows[t.Table])
		if excess := t.Share*total - most; i != largest && excess > 0 {
			t.Share -= excess / total
			over += excess
		}
	}
	deletes.Tables[largest].Share += over / total
}

// upsert gives each table of neighbourUpserted its calls. Each is one statement of one row, so they divide over
// the minutes by the lesser of the operation's statements and tuples, which leaves the other tables' never
// under 0. It returns what the operation has too few for.
func (tw *neighbourTableWrites) upsert(op *neighbourWriteOp, multiple float64) string {
	var room neighbourMinutes
	for m := range room {
		room[m] = min(op.Statements[m], op.Tuples[m])
	}
	counted, all := map[string]int64{}, int64(0)
	for _, table := range neighbourUpserted {
		counted[table] = tw.byOp["INSERT"][table] + tw.byOp["UPDATE"][table]
		all += counted[table]
	}
	asked := float64(all) * multiple / tw.second.Sub(tw.first).Hours()
	for _, table := range neighbourUpserted {
		if n := counted[table]; n > 0 {
			calls := room.scaled(ratio(min(asked, room.sum())*float64(n)/float64(all), room.sum()))
			op.Tables = append(op.Tables, neighbourTableShare{Table: table, Tuples: n, Upserts: &calls})
		}
	}
	if asked > room.sum() {
		return fmt.Sprintf("%s: the tables that the daemon upserts took %g rows an hour at the multiple, and the operation holds only %g statements of one row for them",
			op.Operation, asked, room.sum())
	}
	return ""
}

// shared is what the operation's tables divide by their shares: its statements and tuples beside the upserts,
// to a millionth, so that a minute that the upserts take whole leaves none.
func (op neighbourWriteOp) shared() (statements, tuples neighbourMinutes) {
	statements, tuples = op.Statements, op.Tuples
	less := func(all, n float64) float64 { return max(0, math.Round(1e6*(all-n))/1e6) }
	for _, t := range op.Tables {
		if t.Upserts == nil {
			continue
		}
		for m, n := range t.Upserts {
			statements[m], tuples[m] = less(statements[m], n), less(tuples[m], n)
		}
	}
	return statements, tuples
}

func neighbourWritesOf(f neighbourHourFigures, db string, multiple float64, tw *neighbourTableWrites, missing string) (*neighbourWrites, []string) {
	var gaps []string
	out := &neighbourWrites{}
	if tw != nil {
		out.FirstRead, out.SecondRead = tw.first, tw.second
	}
	for _, w := range neighbourWriteOperations {
		statements, tuples := f.byOperation[db][w.op], f.tuplesByOperation[db][w.op]
		if statements.sum() == 0 && tuples.sum() == 0 {
			continue
		}
		op := neighbourWriteOp{Operation: w.op, Statements: statements.scaled(multiple), Tuples: tuples.scaled(multiple)}
		if tw != nil {
			counts := maps.Clone(tw.byOp[w.op])
			if w.op != "DELETE" {
				for _, table := range neighbourUpserted {
					delete(counts, table)
				}
			}
			var total int64
			for _, n := range counts {
				total += n
			}
			for _, table := range slices.Sorted(maps.Keys(counts)) {
				op.Tables = append(op.Tables, neighbourTableShare{Table: table, Tuples: counts[table], Share: float64(counts[table]) / float64(total)})
			}
			if total == 0 {
				gaps = append(gaps, fmt.Sprintf("%s: the catalog snapshot pair counts no table's %s between its snapshots, so its %g statements at the multiple run on no table",
					w.op, w.column, op.Statements.sum()))
			}
		}
		if tw != nil && w.op == "INSERT" {
			if gap := tw.upsert(&op, multiple); gap != "" {
				gaps = append(gaps, gap)
			}
		}
		if tw != nil && w.op == "DELETE" {
			var inserts *neighbourWriteOp
			for i := range out.Operations {
				if out.Operations[i].Operation == "INSERT" {
					inserts = &out.Operations[i]
				}
			}
			tw.keepRows(inserts, &op)
		}
		for i, tuples := range neighbourTupleOnlyTuples(op) {
			for m, n := range tuples {
				if n > 0 {
					op.Tables[i].SyntheticStatements[m] = 1
					op.SyntheticStatements[m]++
				}
			}
		}
		out.Operations = append(out.Operations, op)
	}
	if len(out.Operations) == 0 {
		return nil, gaps
	}
	if tw == nil {
		gaps = append(gaps, missing)
	}
	return out, gaps
}

func neighbourTupleOnlyTuples(op neighbourWriteOp) []neighbourMinutes {
	needed := false
	for m, tuples := range op.Tuples {
		if op.Statements[m] == 0 && tuples > 0 {
			needed = true
			break
		}
	}
	if !needed {
		return nil
	}
	order := make([]int, 0, len(op.Tables))
	for i, table := range op.Tables {
		if table.Share > 0 {
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]neighbourMinutes, len(op.Tables))
	remainders := make([]float64, len(op.Tables))
	for m, tuples := range op.Tuples {
		if op.Statements[m] != 0 || tuples <= 0 {
			continue
		}
		target := int64(math.Round(tuples))
		var allocated int64
		for _, i := range order {
			share := float64(target) * op.Tables[i].Share
			n := int64(math.Floor(share))
			out[i][m] = float64(n)
			allocated += n
			remainders[i] = share - float64(n)
		}
		slices.SortFunc(order, func(a, b int) int {
			if remainders[a] > remainders[b] {
				return -1
			}
			if remainders[a] < remainders[b] {
				return 1
			}
			return a - b
		})
		for i := int64(0); i < target-allocated; i++ {
			out[order[i]][m]++
		}
	}
	return out
}

func checkNeighbourWrites(db string, got, want *neighbourWrites, minutes func(what string, got, want neighbourMinutes), add func(string)) {
	ops := func(w *neighbourWrites) map[string]neighbourWriteOp {
		out := map[string]neighbourWriteOp{}
		if w != nil {
			for _, op := range w.Operations {
				out[op.Operation] = op
			}
		}
		return out
	}
	stored, recomputed := ops(got), ops(want)
	for _, w := range neighbourWriteOperations {
		g, inStored := stored[w.op]
		r, inRecomputed := recomputed[w.op]
		switch {
		case inStored != inRecomputed:
			add(fmt.Sprintf("%s's %s writes are in the profile %t, recomputed %t", db, w.op, inStored, inRecomputed))
			continue
		case !inStored:
			continue
		}
		minutes(fmt.Sprintf("%s's %s statements", db, w.op), g.Statements, r.Statements)
		minutes(fmt.Sprintf("%s's %s tuples", db, w.op), g.Tuples, r.Tuples)
		minutes(fmt.Sprintf("%s's %s synthetic statements", db, w.op), g.SyntheticStatements, r.SyntheticStatements)
		tables := map[string]neighbourTableShare{}
		for _, t := range g.Tables {
			tables[t.Table] = t
		}
		for _, t := range r.Tables {
			got, ok := tables[t.Table]
			if !ok || math.Abs(got.Share-t.Share) > 1e-9 {
				add(fmt.Sprintf("%s's %s share of %s is %g, recomputed %g", db, t.Table, w.op, got.Share, t.Share))
			}
			minutes(fmt.Sprintf("%s's %s %s synthetic statements", db, w.op, t.Table), got.SyntheticStatements, t.SyntheticStatements)
			minutes(fmt.Sprintf("%s's %s %s upserts", db, w.op, t.Table), got.upserts(), t.upserts())
			delete(tables, t.Table)
		}
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			add(fmt.Sprintf("%s's %s share of %s is %g, recomputed none", db, table, w.op, tables[table].Share))
		}
	}
}

func (t neighbourTableShare) upserts() neighbourMinutes {
	if t.Upserts == nil {
		return neighbourMinutes{}
	}
	return *t.Upserts
}

const neighbourOriginWrites = "writes"

// neighbourUpsert is the write of an upserted table: the row of a key, inserted whole again, so that it meets
// itself and is updated.
const neighbourUpsert = "UPSERT"

func neighbourWriteBase(start time.Time) int64 { return 1_000_000_000 + start.Unix()%1_000_000*1000 }

type neighbourWrite struct {
	op          string
	perCall     neighbourMinutes
	tupleOnly   [60]bool
	hourPerCall float64
	carry       float64
	next        int64
	// kept is the share of an insert's made rows that meet the table's checks.
	kept    float64
	parents []neighbourWriteParent
	key     neighbourPool
}

// neighbourSpareRows are made beside twice the rows an insert needs, since the rows a check refuses
// follow each other.
const neighbourSpareRows = 8

const neighbourKeptProbe = 1000

type neighbourWriteParent struct {
	pool neighbourPool
	cols []string
}

func (w *neighbourWrite) args(r *mrand.Rand, measured bool, m int) ([]any, int64) {
	per := w.hourPerCall
	if measured {
		per = w.perCall[m]
	}
	n := int64(per)
	if !measured || !w.tupleOnly[m] {
		n = int64(math.Floor(w.carry + per))
		w.carry += per - float64(n)
	}
	if len(w.key.rows) > 0 {
		return []any{neighbourDraw{}.row(r, w.key)[0], n}, n
	}
	made := n
	if w.kept < 1 && n > 0 {
		made = int64(math.Ceil(2*float64(n)/w.kept)) + neighbourSpareRows
	}
	args := []any{w.next, w.next + made - 1, n}
	w.next += made
	for _, p := range w.parents {
		row := neighbourDraw{}.row(r, p.pool)
		for _, c := range p.cols {
			args = append(args, row[slices.Index(p.pool.columns, c)])
		}
	}
	return args, n
}

func neighbourWriteStatements(ctx context.Context, conn *pgx.Conn, db neighbourDatabase, base int64) ([]*neighbourDrivenStatement, []neighbourNotRun, error) {
	if db.Writes == nil {
		return nil, nil, nil
	}
	fill := &neighbourFill{conn: conn, db: db, types: map[uint32]fillType{}}
	tables, err := fill.readTables(ctx)
	if err != nil {
		return nil, nil, err
	}
	byName, byOID := map[string]*fillTable{}, map[uint32]*fillTable{}
	oids := make([]uint32, 0, len(tables))
	for _, t := range tables {
		name := t.name
		if t.schema != "public" {
			name = t.schema + "." + t.name
		}
		byName[name], byOID[t.oid] = t, t
		oids = append(oids, t.oid)
	}
	keys := map[uint32]string{}
	rows, err := conn.Query(ctx, `select c.oid, greatest(c.reltuples, 0)::int8, coalesce((select a.attname from pg_index i
		join pg_attribute a on a.attrelid = i.indrelid and a.attnum = i.indkey[0] where i.indrelid = c.oid and i.indisprimary), '')
		from pg_class c where c.oid = any($1)`, oids)
	if err != nil {
		return nil, nil, fmt.Errorf("read the tables' rows and keys: %w", err)
	}
	var oid uint32
	var n int64
	var key string
	if _, err := pgx.ForEachRow(rows, []any{&oid, &n, &key}, func() error {
		byOID[oid].rows, byOID[oid].k, keys[oid] = n, distinctValues(n, db.Distribution.DistinctRatio), key
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the tables' rows and keys: %w", err)
	}
	pool := func(t *fillTable, cols []string) (neighbourPool, error) {
		return readNeighbourPool(ctx, conn, t.schema+"."+t.name, slices.Clone(cols))
	}
	writes := func(operation string) map[*fillTable]bool {
		out := map[*fillTable]bool{}
		for _, op := range db.Writes.Operations {
			for _, share := range op.Tables {
				if t := byName[share.Table]; t != nil && op.Operation == operation && share.Share > 0 {
					out[t] = true
				}
			}
		}
		return out
	}
	inserted, deleted := writes("INSERT"), writes("DELETE")
	var out []*neighbourDrivenStatement
	var notRun []neighbourNotRun
	for _, op := range db.Writes.Operations {
		tupleOnly := neighbourTupleOnlyTuples(op)
		otherCalls, otherTuples := op.shared()
		for i, share := range op.Tables {
			by, allCalls, allTuples := op.Operation, otherCalls, otherTuples
			calls, tuples := allCalls.scaled(share.Share), allTuples.scaled(share.Share)
			if share.Upserts != nil {
				by, allCalls, allTuples = neighbourUpsert, *share.Upserts, *share.Upserts
				calls, tuples = allCalls, allTuples
			}
			part := ratio(tuples.sum(), op.Tuples.sum())
			var perCall neighbourMinutes
			var synthetic [60]int64
			var extra int64
			for m := range perCall {
				if op.Statements[m] == 0 && op.Tuples[m] > 0 {
					tuples[m] = 0
					if tupleOnly != nil {
						tuples[m] = tupleOnly[i][m]
					}
					perCall[m] = tuples[m]
					if tuples[m] > 0 {
						synthetic[m] = 1
						extra++
					}
				} else {
					perCall[m] = ratio(allTuples[m], allCalls[m])
				}
			}
			hash := op.Operation + " " + share.Table
			miss := func(text, why string) {
				notRun = append(notRun, neighbourNotRun{Hash: hash, Text: text, Error: truncText(why, 300), Share: part})
			}
			t := byName[share.Table]
			if t == nil {
				miss("", "the schema holds no such table")
				continue
			}
			hourPerCall := ratio(allTuples.sum(), allCalls.sum())
			if tupleOnly != nil {
				hourPerCall = ratio(tuples.sum(), calls.sum()+float64(extra))
			}
			w := &neighbourWrite{op: op.Operation, perCall: perCall, hourPerCall: hourPerCall}
			for m := range w.tupleOnly {
				w.tupleOnly[m] = op.Statements[m] == 0 && op.Tuples[m] > 0
			}
			var text, why string
			if by == "INSERT" {
				w.next = base
				text, why, err = neighbourWriteInsert(ctx, fill, t, deleted, w, pool)
			} else {
				text, why, err = neighbourWriteByKey(by, tables, t, inserted, keys[t.oid], w, pool)
				if by != "DELETE" {
					w.key.skewed(db.Distribution.DrawSkew)
				}
			}
			if err != nil {
				return nil, nil, err
			}
			if why != "" {
				miss(text, why)
				continue
			}
			if _, err := conn.Prepare(ctx, "", text); err != nil {
				miss(text, err.Error())
				continue
			}
			ds := &neighbourDrivenStatement{s: neighbourStatement{Hash: hash, Text: text, Origin: neighbourOriginWrites, Calls: calls, Share: part},
				write: w, calls: calls}
			ds.run = neighbourStatementRun{Hash: hash, Text: text, Origin: neighbourOriginWrites, Share: part, ProfileCalls: calls,
				SyntheticStatements: synthetic, ProductionTuples: &tuples, Tuples: &[60]int64{}, TuplesWritten: &[60]int64{}}
			out = append(out, ds)
		}
	}
	return out, notRun, nil
}

func neighbourWriteInsert(ctx context.Context, fill *neighbourFill, t *fillTable, deleted map[*fillTable]bool, w *neighbourWrite,
	pool func(*fillTable, []string) (neighbourPool, error)) (string, string, error) {
	var parents []fillFK
	param, once := 4, false
	text, _, why := fill.rowsSQL(t, func(_ int, fk fillFK, alias string, pcols []string) string {
		parents = append(parents, fk)
		params := make([]string, len(pcols))
		for j := range params {
			params[j] = fmt.Sprintf("$%d", param)
			param++
		}
		cols, half := strings.Join(pcols, ", "), ""
		if deleted[fk.parent] {
			half = " and " + neighbourKeyHalf(pcols) + " = 0"
		}
		if !once && slices.ContainsFunc(t.keys, func(key []string) bool {
			return !slices.ContainsFunc(key, func(name string) bool { return !slices.Contains(fk.cols, strings.Trim(name, `"`)) })
		}) {
			once = true
			var taken []string
			for j, c := range fk.cols {
				taken = append(taken, fmt.Sprintf("r.%s = p.%s", pgx.Identifier{c}.Sanitize(), pcols[j]))
			}
			return fmt.Sprintf(`join (select row_number() over () as j, %[1]s from (select %[1]s from %[2]s as p where (%[1]s) >= (%[3]s)%[4]s
				and not exists (select 1 from %[5]s as r where %[6]s) order by %[1]s limit $2::int8 - $1::int8 + 1) as free) as %[7]s on %[7]s.j = g - $1::int8 + 1`,
				cols, fk.parent.ident, strings.Join(params, ", "), half, t.ident, strings.Join(taken, " and "), alias)
		}
		return fmt.Sprintf("cross join (select %s from %s where (%s) >= (%s)%s order by %s limit 1) as %s",
			cols, fk.parent.ident, cols, strings.Join(params, ", "), half, cols, alias)
	})
	if why != "" {
		return text, why, nil
	}
	text += " limit $3::int8"
	for _, fk := range parents {
		p, err := pool(fk.parent, fk.parentCols)
		if err != nil {
			return "", "", err
		}
		if len(p.rows) == 0 {
			return text, fmt.Sprintf("%s, which its key %s refers to, holds no row", fk.parent.name, fk.name), nil
		}
		w.parents = append(w.parents, neighbourWriteParent{pool: p, cols: fk.parentCols})
	}
	w.kept = 1
	_, made, ok := strings.Cut(text, " overriding system value ")
	if !ok || len(t.checks) == 0 {
		return text, "", nil
	}
	args := []any{w.next, w.next + neighbourKeptProbe - 1, int64(neighbourKeptProbe)}
	for _, p := range w.parents {
		for _, c := range p.cols {
			args = append(args, p.pool.rows[0][slices.Index(p.pool.columns, c)])
		}
	}
	var kept int64
	if err := fill.conn.QueryRow(ctx, "select count(*) from ("+made+") as made", args...).Scan(&kept); err != nil {
		return text, err.Error(), nil
	}
	if kept == 0 {
		return text, fmt.Sprintf("none of %d rows made for it meets its checks", neighbourKeptProbe), nil
	}
	if !once {
		w.kept = float64(kept) / neighbourKeptProbe
	}
	return text, "", nil
}

func neighbourKeyHalf(cols []string) string {
	return fmt.Sprintf("(hashtext(row(%s)::text) & 1)", strings.Join(cols, ", "))
}

// neighbourRowsFrom picks $2 rows of a table along its key from $1 on, and on from its first row
// where the last comes before them. It passes over the rows that another write holds, and holds its own
// with lock: a write that waited for another one's rows finds them gone or in a new version, and writes none
// of them. In a table that is filled and emptied most calls start from one of a few rows, since the rows
// that their keys were read from are gone.
func neighbourRowsFrom(ident, key, free, lock string) string {
	return fmt.Sprintf(`ctid = any(array(select found.ctid from ((select held.ctid from (select w.ctid from %[1]s as w where w.%[2]s >= $1%[3]s order by w.%[2]s limit $2 for %[4]s of w skip locked) as held)
		union all (select held.ctid from (select w.ctid from %[1]s as w where w.%[2]s < $1%[3]s order by w.%[2]s limit $2 for %[4]s of w skip locked) as held)) as found limit $2))`, ident, key, free, lock)
}

func neighbourWriteByKey(op string, tables []*fillTable, t *fillTable, inserted map[*fillTable]bool, key string, w *neighbourWrite, pool func(*fillTable, []string) (neighbourPool, error)) (string, string, error) {
	if key == "" {
		return "", "it has no primary key to read its rows by", nil
	}
	p, err := pool(t, []string{key})
	if err != nil {
		return "", "", err
	}
	if len(p.rows) == 0 {
		return "", "it holds no row", nil
	}
	w.key = p
	k := pgx.Identifier{key}.Sanitize()
	if op == "UPDATE" {
		set := k
		for _, c := range t.cols {
			if !c.generated && !c.identity && !c.unique && c.name != key {
				set = pgx.Identifier{c.name}.Sanitize()
				break
			}
		}
		return fmt.Sprintf("update %s set %s = %s where %s", t.ident, set, set, neighbourRowsFrom(t.ident, k, "", "no key update")), "", nil
	}
	if op == neighbourUpsert {
		var cols, set []string
		for _, c := range t.cols {
			if c.generated {
				continue
			}
			col := pgx.Identifier{c.name}.Sanitize()
			cols = append(cols, col)
			if c.name != key {
				set = append(set, col+" = excluded."+col)
			}
		}
		return fmt.Sprintf("insert into %[1]s (%[2]s) overriding system value select %[2]s from %[1]s as w where w.%[3]s = $1 limit $2 on conflict (%[3]s) do update set %[4]s",
			t.ident, strings.Join(cols, ", "), k, strings.Join(set, ", ")), "", nil
	}
	var free []string
	for _, c := range tables {
		for _, fk := range c.fks {
			if fk.parent != t {
				continue
			}
			if c != t && inserted[c] {
				referred := make([]string, len(fk.parentCols))
				for j, col := range fk.parentCols {
					referred[j] = "w." + pgx.Identifier{col}.Sanitize()
				}
				free = append(free, " and "+neighbourKeyHalf(referred)+" = 1")
			}
			if fk.onDelete != "a" && fk.onDelete != "r" {
				continue
			}
			var on []string
			for j, col := range fk.cols {
				on = append(on, fmt.Sprintf("r.%s = w.%s", pgx.Identifier{col}.Sanitize(), pgx.Identifier{fk.parentCols[j]}.Sanitize()))
			}
			if c == t {
				on = append(on, "r.ctid <> w.ctid")
			}
			free = append(free, fmt.Sprintf(" and not exists (select 1 from %s as r where %s)", c.ident, strings.Join(on, " and ")))
		}
	}
	return fmt.Sprintf("delete from %s where %s", t.ident, neighbourRowsFrom(t.ident, k, strings.Join(free, ""), "update")), "", nil
}
