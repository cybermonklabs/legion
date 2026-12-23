package main

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	mrand "math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// neighbourWriteOperations are the operations a database's synthetic writes run, in the order every
// file lists them, with the pg_stat_user_tables column that counts each one's tuples.
var neighbourWriteOperations = []struct{ op, column string }{
	{"INSERT", "n_tup_ins"}, {"UPDATE", "n_tup_upd"}, {"DELETE", "n_tup_del"},
}

// neighbourWritesRule says where each database's writes come from.
const neighbourWritesRule = "each database's INSERT, UPDATE and DELETE statements and tuples in each minute are its own " +
	"statements_executed_count and tuples_processed_count of that operation in the replayed hour, at the multiple; " +
	"-table-writes, two reads of pg_stat_user_tables, sets only how each operation divides across its tables " +
	"(n_tup_ins, n_tup_upd or n_tup_del between the reads), never a total; where an operation's tuples have no statements " +
	"in a minute, tuples decide: the integer tuple target is divided by largest remainder across those shares, " +
	"with one additional synthetic statement per table receiving tuples and the zero measured statement count preserved"

const neighbourTupleOnlyReason = "tuples with no statement of that operation; cause not measured"

// neighbourTableWritesHeader is the header of a -table-writes file, the controller's two reads of
// each database's pg_stat_user_tables an hour apart: one row a table, the two reads' times, its
// counters' increases between them (d_*) and its counters at each read.
var neighbourTableWritesHeader = []string{"datname", "schemaname", "relname", "read1_at", "read2_at", "d_ins", "d_upd", "d_del", "d_hot_upd", "d_writes",
	"read1_ins", "read1_upd", "read1_del", "read2_ins", "read2_upd", "read2_del"}

// neighbourTableWritesMinGap is the least time between a database's two reads: they stand for an
// hour of writes, as the series do, and a shorter one is dominated by whichever tables a few
// minutes happened to write.
const neighbourTableWritesMinGap = 55 * time.Minute

// neighbourReadAtLayouts are the forms a read's time takes: Postgres's text of a timestamptz,
// and RFC 3339.
var neighbourReadAtLayouts = []string{"2006-01-02 15:04:05.999999999-07", "2006-01-02 15:04:05.999999999-07:00", time.RFC3339Nano}

// neighbourTableWrites is one database's two reads: when they were made, and each operation's
// tuples by table between them.
type neighbourTableWrites struct {
	file          string
	first, second time.Time
	byOp          map[string]map[string]int64
}

// readNeighbourTableWrites reads a -table-writes file into each database's reads, by datname. It
// refuses, naming the line, another header, a table named twice, a table in one read alone (its
// other read's fields empty), a read time that does not parse, a database whose tables were read
// at different times or under neighbourTableWritesMinGap apart, a counter that fell between the
// reads (its statistics were reset), and an increase that is not its second read less its first.
// A table outside public is named schema.table, as -sizes names it.
func readNeighbourTableWrites(path string) (map[string]*neighbourTableWrites, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-table-writes: %w", err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("-table-writes %s: %w", path, err)
	}
	if !slices.Equal(header, neighbourTableWritesHeader) {
		return nil, fmt.Errorf("-table-writes %s has header %q, want %q", path, strings.Join(header, ","), strings.Join(neighbourTableWritesHeader, ","))
	}
	field := map[string]int{}
	for i, name := range neighbourTableWritesHeader {
		field[name] = i
	}
	out := map[string]*neighbourTableWrites{}
	seen := map[[2]string]bool{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("-table-writes %s: %w", path, err)
		}
		line, _ := r.FieldPos(0)
		db, table := rec[field["datname"]], rec[field["relname"]]
		if schema := rec[field["schemaname"]]; schema != "public" {
			table = schema + "." + table
		}
		if seen[[2]string{db, table}] {
			return nil, fmt.Errorf("-table-writes %s line %d names %s's %s twice", path, line, db, table)
		}
		seen[[2]string{db, table}] = true
		for _, read := range []string{"read1", "read2"} {
			for _, name := range []string{read + "_at", read + "_ins", read + "_upd", read + "_del"} {
				if rec[field[name]] == "" {
					return nil, fmt.Errorf("-table-writes %s line %d: %s's %s holds no %s, so it is in one read alone", path, line, db, table, name)
				}
			}
		}
		var at [2]time.Time
		for i, name := range []string{"read1_at", "read2_at"} {
			for _, layout := range neighbourReadAtLayouts {
				if t, err := time.Parse(layout, rec[field[name]]); err == nil {
					at[i] = t.UTC()
					break
				}
			}
			if at[i].IsZero() {
				return nil, fmt.Errorf("-table-writes %s line %d: %s %q is no time", path, line, name, rec[field[name]])
			}
		}
		tw := out[db]
		switch {
		case tw == nil:
			if gap := at[1].Sub(at[0]); gap < neighbourTableWritesMinGap {
				return nil, fmt.Errorf("-table-writes %s line %d: %s's reads are %s apart, under %s: read its pg_stat_user_tables again an hour after the first",
					path, line, db, gap, neighbourTableWritesMinGap)
			}
			tw = &neighbourTableWrites{file: path, first: at[0], second: at[1], byOp: map[string]map[string]int64{}}
			out[db] = tw
		case !at[0].Equal(tw.first) || !at[1].Equal(tw.second):
			return nil, fmt.Errorf("-table-writes %s line %d: %s's %s was read at %s and %s, its other tables at %s and %s",
				path, line, db, table, at[0].Format(time.RFC3339Nano), at[1].Format(time.RFC3339Nano), tw.first.Format(time.RFC3339Nano), tw.second.Format(time.RFC3339Nano))
		}
		for _, w := range neighbourWriteOperations {
			suffix := strings.TrimPrefix(w.column, "n_tup")
			var n [3]int64
			for i, name := range []string{"read1" + suffix, "read2" + suffix, "d" + suffix} {
				if n[i], err = strconv.ParseInt(rec[field[name]], 10, 64); err != nil {
					return nil, fmt.Errorf("-table-writes %s line %d: %s %q is not a count", path, line, name, rec[field[name]])
				}
			}
			switch d := n[1] - n[0]; {
			case d < 0:
				return nil, fmt.Errorf("-table-writes %s line %d: %s's %s %s fell between the reads, so its statistics were reset: read both again", path, line, db, table, w.column)
			case d != n[2]:
				return nil, fmt.Errorf("-table-writes %s line %d: %s's %s d%s is %d, not its second read less its first, %d", path, line, db, table, suffix, n[2], d)
			case d > 0:
				if tw.byOp[w.op] == nil {
					tw.byOp[w.op] = map[string]int64{}
				}
				tw.byOp[w.op][table] = d
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("-table-writes %s holds no table", path)
	}
	return out, nil
}

// neighbourWritesOf is a database's writes: for each operation its series show, its statements
// and tuples in each minute at the multiple, divided across its tables by their shares in tw, the
// synthetic statements its tuple-only minutes take, and each gap named: an operation no table of
// tw counts, and no tw at all. It is nil for a database whose series show no write.
func neighbourWritesOf(f neighbourHourFigures, db string, multiple float64, tw *neighbourTableWrites) (*neighbourWrites, []string) {
	var gaps []string
	out := &neighbourWrites{}
	if tw != nil {
		out.File, out.FirstRead, out.SecondRead = tw.file, tw.first, tw.second
	}
	for _, w := range neighbourWriteOperations {
		statements, tuples := f.byOperation[db][w.op], f.tuplesByOperation[db][w.op]
		if statements.sum() == 0 && tuples.sum() == 0 {
			continue
		}
		op := neighbourWriteOp{Operation: w.op, Statements: statements.scaled(multiple), Tuples: tuples.scaled(multiple)}
		if tw != nil {
			counts := tw.byOp[w.op]
			var total int64
			for _, n := range counts {
				total += n
			}
			for _, table := range slices.Sorted(maps.Keys(counts)) {
				op.Tables = append(op.Tables, neighbourTableShare{Table: table, Tuples: counts[table], Share: float64(counts[table]) / float64(total)})
			}
			if total == 0 {
				gaps = append(gaps, fmt.Sprintf("%s: %s counts no table's %s between its reads, so its %g statements at the multiple run on no table",
					w.op, tw.file, w.column, op.Statements.sum()))
			}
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
		gaps = append(gaps, "-table-writes holds no read of it: nothing divides its writes across its tables, so none runs")
	}
	return out, gaps
}

// neighbourTupleOnlyTuples is each table's tuples in each minute in which op's tuples have no
// measured statement: the minute's rounded tuples divided by the tables' shares, the rest going to
// the largest remainders so the minute's total holds. It is nil where no minute needs it or no
// table holds a share.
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

// readNeighbourWritesWork reads -writes-work, the neighbour-cpu.json of a run of the writes alone
// (neighbour-drive -writes-only) of the same hour at the same multiple, into each database's W10:
// its writes' work in each minute of that run, at the multiple (µs), refusing any other file by
// name. With no path, no work is left out and the record says so.
func readNeighbourWritesWork(path string, hour time.Time, multiple float64) (map[string]neighbourMinutes, neighbourWritesWork, error) {
	if path == "" {
		return nil, neighbourWritesWork{Note: "none: each factor leaves out no writes' work; run the writes alone (neighbour-drive -writes-only), " +
			"read their work with neighbour-cpu and give its file as -writes-work"}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work: %w", err)
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s does not decode as a %s: %w", path, neighbourCPUFileName, err)
	}
	switch {
	case !f.WritesOnly:
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s is not of a run of the writes alone (neighbour-drive -writes-only)", path)
	case !f.Hour.Equal(hour):
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s is of the hour from %s, not %s", path, f.Hour.Format(time.RFC3339), hour.Format(time.RFC3339))
	case f.Multiple != multiple:
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s ran at multiple %g, not %g", path, f.Multiple, multiple)
	case len(f.Databases) == 0:
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s holds no database's work", path)
	}
	if err := checkNeighbourWindow(f.StartMinute, f.Minutes, true); err != nil {
		return nil, neighbourWritesWork{}, fmt.Errorf("-writes-work %s: %w", path, err)
	}
	out := map[string]neighbourMinutes{}
	for _, d := range f.Databases {
		out[d.Name] = d.WorkUs
	}
	sum := sha256.Sum256(b)
	return out, neighbourWritesWork{File: path, SHA256: hex.EncodeToString(sum[:]), ProfileSHA256: f.ProfileSHA256}, nil
}

// checkNeighbourWrites names, through add, each way a database's stored writes differ from the
// recomputed: an operation either lacks, its statements, tuples or synthetic statements in any
// minute (through minutes), and a table's share of it or its synthetic statements.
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
			delete(tables, t.Table)
		}
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			add(fmt.Sprintf("%s's %s share of %s is %g, recomputed none", db, table, w.op, tables[table].Share))
		}
	}
}

// neighbourOriginWrites is the origin of a database's synthetic writes in neighbour.json.
const neighbourOriginWrites = "writes"

// neighbourWriteBase is the first row number a drive's inserts take: past every row number the
// seed's fill used (it counts from 1, far under 1e9), and low enough that the fill's value
// expressions keep it in their types (a column that is no key takes g times a prime up to 2^31,
// which int8 holds while g stays under 4.29e9; an int4 key takes g modulo 2^31-1, which does not
// wrap while g stays under 2^31). Each second of the drive's start moves it 1,000 rows on, more
// than a table's inserts take a second, so a later drive on the same database numbers past an
// earlier one's rows.
func neighbourWriteBase(start time.Time) int64 { return 1_000_000_000 + start.Unix()%1_000_000*1000 }

// neighbourWrite makes a write's arguments. perCall is its operation's tuples a statement in each
// minute and hourPerCall the hour's, for a call outside the measured hour; carry is the part of a
// tuple one call leaves the next, except in a tupleOnly minute, whose one call asks for its table's
// whole allocation. An insert numbers its rows from next and takes each foreign key's row from
// parents; an update or a delete reads its rows from a key drawn from key, the leading column of
// its table's primary key.
type neighbourWrite struct {
	op          string
	perCall     neighbourMinutes
	tupleOnly   [60]bool
	hourPerCall float64
	carry       float64
	next        int64
	parents     []neighbourWriteParent
	key         neighbourPool
}

// neighbourWriteParent is the rows one foreign key of an insert draws from: its table's referred
// columns.
type neighbourWriteParent struct {
	pool neighbourPool
	cols []string
}

// args is one call's arguments and the tuples it asks for: in measured minute m, or outside the
// measured hour.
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
	if w.op != "INSERT" {
		return []any{neighbourDraw{}.row(r, w.key)[0], n}, n
	}
	args := []any{w.next, w.next + n - 1}
	w.next += n
	for _, p := range w.parents {
		row := neighbourDraw{}.row(r, p.pool)
		for _, c := range p.cols {
			args = append(args, row[slices.Index(p.pool.columns, c)])
		}
	}
	return args, n
}

// neighbourWriteStatements makes db's writes on conn, one statement for each operation and table
// of its share, at that share of the operation's statements in each minute, and names each it
// cannot make with its share: a table the schema lacks, an insert of a column the fill makes no
// value of or of a key to a table that holds no row, an update or delete of a table with no
// primary key or no row, and a statement that does not prepare.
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
		p, err := readNeighbourPool(ctx, conn, t.schema+"."+t.name, slices.Clone(cols))
		p.skewed(db.Distribution.DrawSkew)
		return p, err
	}
	var out []*neighbourDrivenStatement
	var notRun []neighbourNotRun
	for _, op := range db.Writes.Operations {
		tupleOnly := neighbourTupleOnlyTuples(op)
		for i, share := range op.Tables {
			calls, tuples := op.Statements.scaled(share.Share), op.Tuples.scaled(share.Share)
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
					perCall[m] = ratio(op.Tuples[m], op.Statements[m])
				}
			}
			hash := op.Operation + " " + share.Table
			miss := func(text, why string) {
				notRun = append(notRun, neighbourNotRun{Hash: hash, Text: text, Error: truncText(why, 300), Share: share.Share})
			}
			t := byName[share.Table]
			if t == nil {
				miss("", "the schema holds no such table")
				continue
			}
			hourPerCall := ratio(op.Tuples.sum(), op.Statements.sum())
			if tupleOnly != nil {
				hourPerCall = ratio(tuples.sum(), calls.sum()+float64(extra))
			}
			w := &neighbourWrite{op: op.Operation, perCall: perCall, hourPerCall: hourPerCall}
			for m := range w.tupleOnly {
				w.tupleOnly[m] = op.Statements[m] == 0 && op.Tuples[m] > 0
			}
			var text, why string
			if op.Operation == "INSERT" {
				w.next = base
				text, why, err = neighbourWriteInsert(fill, t, w, pool)
			} else {
				text, why, err = neighbourWriteByKey(op.Operation, tables, t, keys[t.oid], w, pool)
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
			ds := &neighbourDrivenStatement{s: neighbourStatement{Hash: hash, Text: text, Origin: neighbourOriginWrites, Calls: calls, Share: share.Share},
				write: w, calls: calls}
			ds.run = neighbourStatementRun{Hash: hash, Text: text, Origin: neighbourOriginWrites, Share: share.Share, ProductionCalls: calls,
				SyntheticStatements: synthetic, ProductionTuples: &tuples, Tuples: &[60]int64{}, TuplesWritten: &[60]int64{}}
			out = append(out, ds)
		}
	}
	return out, notRun, nil
}

// neighbourWriteInsert is an insert of rows $1 to $2 of t as the fill makes them, each foreign key
// taking the first row of its table from a row drawn from it ($3 on), and why where it cannot be made.
func neighbourWriteInsert(fill *neighbourFill, t *fillTable, w *neighbourWrite, pool func(*fillTable, []string) (neighbourPool, error)) (string, string, error) {
	var parents []fillFK
	param := 3
	text, _, why := fill.rowsSQL(t, func(_ int, fk fillFK, alias string, pcols []string) string {
		parents = append(parents, fk)
		params := make([]string, len(pcols))
		for j := range params {
			params[j] = fmt.Sprintf("$%d", param)
			param++
		}
		cols := strings.Join(pcols, ", ")
		return fmt.Sprintf("cross join (select %s from %s where (%s) >= (%s) and %s = 0 order by %s limit 1) as %s",
			cols, fk.parent.ident, cols, strings.Join(params, ", "), neighbourKeyHalf(pcols), cols, alias)
	})
	if why != "" {
		return text, why, nil
	}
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
	return text, "", nil
}

// neighbourKeyHalf is the SQL of the half of a table's rows a key's referred columns cols put a row
// in: an insert refers only to rows of half 0 and a delete takes only rows of half 1, so no delete
// takes the row a concurrent insert refers to, which would fail one of the two on the key.
func neighbourKeyHalf(cols []string) string {
	return fmt.Sprintf("(hashtext(row(%s)::text) & 1)", strings.Join(cols, ", "))
}

// neighbourWriteByKey is an update or a delete of $2 rows of t read along its primary key's
// leading column from $1, drawn from t: an update sets t's first column that is no key, is not
// generated and takes no identity to itself (its key where it has none); a delete takes no row
// that a foreign key refusing the delete refers to, and, of a table another's key refers to, only
// rows of half 1 of that key (neighbourKeyHalf). It answers why where t has no primary key or no
// row.
func neighbourWriteByKey(op string, tables []*fillTable, t *fillTable, key string, w *neighbourWrite, pool func(*fillTable, []string) (neighbourPool, error)) (string, string, error) {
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
		return fmt.Sprintf("update %s set %s = %s where ctid = any(array(select ctid from %s where %s >= $1 order by %s limit $2))",
			t.ident, set, set, t.ident, k, k), "", nil
	}
	var free []string
	for _, c := range tables {
		for _, fk := range c.fks {
			if fk.parent != t {
				continue
			}
			if c != t {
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
	return fmt.Sprintf("delete from %s where ctid = any(array(select w.ctid from %s as w where w.%s >= $1%s order by w.%s limit $2))",
		t.ident, t.ident, k, strings.Join(free, ""), k), "", nil
}
