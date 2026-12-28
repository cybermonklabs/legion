package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const neighbourLeastRows = 1000

const neighbourMaxBatchRows = 200000

const neighbourIndexFloor = 0.9

const neighbourTableFloor = 0.95

const (
	neighbourSpreads      = 40
	neighbourRewrites     = 200
	neighbourRewriteBatch = 5000
	neighbourDeadRowsFrom = 1_000_000_000
	// neighbourWideChurn is the churn under which a table's size is the width of its rows: tables of
	// few updates hold the same bytes a row in every daemon's database, whatever their updates.
	neighbourWideChurn = 100
	// neighbourWideBlocks is the least a returned row costs whose width is read: the width's own index
	// and its page. A statement of fewer blocks a row reads none of it.
	neighbourWideBlocks = 2
	// neighbourRareBytes is the bytes a table's row takes of an index on a column's rows that are not
	// null under which few rows have the column. neighbourRareRows is how many rows hold one that does,
	// and how many hold one whose flag is not its default: nobody reads how many of production's are.
	// A flag of which a check asks the other value holds both, since the check can refuse each row of one.
	neighbourRareBytes = 32
	neighbourRareRows  = 199
)

type fillTable struct {
	oid         uint32
	schema      string
	name        string
	ident       string
	cols        []*fillColumn
	fks         []fillFK
	checks      map[string]fillCheck
	target      int64
	least       int64
	leastReason string
	rows        int64
	next        int64
	bytes       int64
	unfilled    string
	k           int64
	keys        [][]string
	live        int64
	churn       float64
	pad         int64
	rewritten   bool
	// skip passes over each made row whose key another row has.
	skip bool
	// dropped names the constraints that no row the fill makes can meet.
	dropped []string
}

type fillColumn struct {
	name      string
	typ       string
	typOID    uint32
	notNull   bool
	hasDef    bool
	def       string
	generated bool
	identity  bool
	unique    bool
	indexed   bool
	wide      bool
	rare      bool
	values    []string
	floor     *int64
	null      bool
	useDef    bool
	prime     int64
	turn      int64
}

type fillFK struct {
	name       string
	cols       []string
	parent     *fillTable
	parentCols []string
	onDelete   string
	// turns gives each of the parent's rows its next generation once every one is referred to.
	turns bool
	// perIssue is the parent's column that names an issue, where the rows that refer to it go to each
	// issue's latest row first, as an issue's work belongs to its latest plan.
	perIssue string
	// among is how many of the parent's rows are referred to, where not all are.
	among int64
}

func (fk fillFK) rows() int64 {
	if fk.among > 0 {
		return min(fk.among, fk.parent.rows)
	}
	return fk.parent.rows
}

type fillCheck struct {
	cols []string
	def  string
}

// asksOtherFlag is whether a check of t asks for the value of flag c that is not its default, as
// "known or rank is null" does of one that is false; "not moved or place > 1" asks nothing of its default.
func (t *fillTable) asksOtherFlag(c *fillColumn) bool {
	read := regexp.MustCompile(`(?i)(\bnot )?\(*"?\b` + regexp.QuoteMeta(c.name) + `\b`)
	for _, k := range t.checks {
		if !slices.Contains(k.cols, c.name) {
			continue
		}
		for _, m := range read.FindAllStringSubmatch(k.def, -1) {
			if (m[1] == "") == (c.def == "false") {
				return true
			}
		}
	}
	return false
}

type fillType struct {
	name     string
	typtype  string
	category string
	base     uint32
	elem     uint32
}

type neighbourFillReport struct {
	Table       string `json:"table"`
	Rows        int64  `json:"rows"`
	TargetBytes *int64 `json:"target_bytes,omitempty"`
	Bytes       int64  `json:"bytes"`
	LeastSize   string `json:"least_size,omitempty"`
	Unfilled    string `json:"unfilled,omitempty"`
	Short       bool   `json:"short,omitempty"`
	LiveRows    int64  `json:"production_rows,omitempty"`
	Rewritten   bool   `json:"rewritten,omitempty"`
	// Wide is the column that holds the width of production's rows, where it had few updates.
	Wide      string   `json:"wide,omitempty"`
	Nulled    []string `json:"nulled,omitempty"`
	Defaulted []string `json:"defaulted,omitempty"`
	Dropped   []string `json:"dropped_constraints,omitempty"`
}

type neighbourIndexReport struct {
	Index       string `json:"index"`
	TargetBytes int64  `json:"target_bytes"`
	Bytes       int64  `json:"bytes"`
	Fillfactor  int    `json:"fillfactor,omitempty"`
	Note        string `json:"note,omitempty"`
}

type neighbourFill struct {
	conn         *pgx.Conn
	db           neighbourDatabase
	statements   []neighbourStatement
	schemaReads  []neighbourStatement
	batchRows    int64
	logger       *log.Logger
	types        map[uint32]fillType
	versionTable string
}

func (f *neighbourFill) run(ctx context.Context) ([]neighbourFillReport, []neighbourIndexReport, []string, error) {
	f.types = map[uint32]fillType{}
	tables, err := f.readTables(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	sized, catalogOnly := neighbourMatchSizes(f.db.Relations, tables)
	for _, t := range tables {
		t.target = -1
		if r, ok := sized[t.oid]; ok {
			t.target, t.live, t.churn = r.Bytes, r.Rows, r.Churn
		}
	}
	f.leastRows(tables)
	for _, t := range tables {
		if _, err := f.conn.Exec(ctx, "alter table "+t.ident+" disable trigger user"); err != nil {
			return nil, nil, nil, fmt.Errorf("disable %s's triggers: %w", t.ident, err)
		}
	}
	for _, t := range fillOrder(tables) {
		if err := f.fillTable(ctx, t); err != nil {
			return nil, nil, nil, err
		}
	}
	var reports []neighbourFillReport
	for _, t := range tables {
		if _, err := f.conn.Exec(ctx, "alter table "+t.ident+" enable trigger user"); err != nil {
			return nil, nil, nil, fmt.Errorf("enable %s's triggers: %w", t.ident, err)
		}
		if err := f.setSequences(ctx, t); err != nil {
			return nil, nil, nil, err
		}
		r := neighbourFillReport{Table: t.schema + "." + t.name, Rows: t.rows, Bytes: t.bytes, LeastSize: t.leastReason, Unfilled: t.unfilled, Dropped: t.dropped}
		if t.target >= 0 {
			r.TargetBytes = new(t.target)
			r.Short = float64(t.bytes) < neighbourTableFloor*float64(t.target)
			r.LiveRows, r.Rewritten = t.live, t.rewritten
		}
		for _, c := range t.cols {
			if c.wide {
				r.Wide = c.name
			}
			if c.null {
				r.Nulled = append(r.Nulled, c.name)
			}
			if c.useDef {
				r.Defaulted = append(r.Defaulted, c.name)
			}
		}
		reports = append(reports, r)
	}
	if _, err := f.conn.Exec(ctx, "analyze"); err != nil {
		return nil, nil, nil, err
	}
	indexes, err := f.sizeIndexes(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return reports, indexes, catalogOnly, nil
}

func neighbourMatchSizes(rels []neighbourRelation, tables []*fillTable) (map[uint32]neighbourRelation, []string) {
	byName := map[string]*fillTable{}
	for _, t := range tables {
		byName[t.schema+"."+t.name] = t
		if t.schema == "public" {
			byName[t.name] = t
		}
	}
	sized := map[uint32]neighbourRelation{}
	var missing []string
	for _, r := range rels {
		if r.Kind != "table" {
			continue
		}
		if t, ok := byName[r.Name]; ok {
			sized[t.oid] = r
		} else {
			missing = append(missing, r.Name)
		}
	}
	return sized, missing
}

func (f *neighbourFill) leastRows(tables []*fillTable) {
	for _, t := range tables {
		if t.target >= 0 {
			continue
		}
		word := regexp.MustCompile(`\b` + regexp.QuoteMeta(t.name) + `\b`)
		for _, s := range f.statements {
			if word.MatchString(s.Text) {
				t.least, t.leastReason = neighbourLeastRows, "the sizes hold none of it, and a statement reads it"
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, t := range tables {
			if t.target <= 0 && t.least == 0 {
				continue
			}
			for _, fk := range t.fks {
				p := fk.parent
				if p == t || p.target > 0 || p.least > 0 || !t.fkRequired(fk) {
					continue
				}
				p.least, p.leastReason = neighbourLeastRows, "the sizes hold none of it, and "+t.name+" refers to it"
				changed = true
			}
		}
	}
}

func (t *fillTable) fkRequired(fk fillFK) bool {
	for _, name := range fk.cols {
		if c := t.col(name); c != nil && c.notNull {
			return true
		}
	}
	return false
}

func (t *fillTable) col(name string) *fillColumn {
	for _, c := range t.cols {
		if c.name == name {
			return c
		}
	}
	return nil
}

func fillOrder(tables []*fillTable) []*fillTable {
	var out []*fillTable
	done := map[*fillTable]bool{}
	var visit func(t *fillTable, path map[*fillTable]bool)
	visit = func(t *fillTable, path map[*fillTable]bool) {
		if done[t] || path[t] {
			return
		}
		path[t] = true
		for _, fk := range t.fks {
			visit(fk.parent, path)
		}
		delete(path, t)
		done[t] = true
		out = append(out, t)
	}
	for _, t := range tables {
		visit(t, map[*fillTable]bool{})
	}
	return out
}

func (f *neighbourFill) readTables(ctx context.Context) ([]*fillTable, error) {
	rows, err := f.conn.Query(ctx, `select c.oid, n.nspname, c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and not c.relispartition and n.nspname not in ('pg_catalog', 'information_schema')
		and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%' and c.relname <> $1
		and not exists (select 1 from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		order by n.nspname, c.relname`, f.versionTable)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	var tables []*fillTable
	byOID := map[uint32]*fillTable{}
	var t fillTable
	if _, err := pgx.ForEachRow(rows, []any{&t.oid, &t.schema, &t.name}, func() error {
		nt := &fillTable{oid: t.oid, schema: t.schema, name: t.name, ident: pgx.Identifier{t.schema, t.name}.Sanitize(), checks: map[string]fillCheck{}}
		tables = append(tables, nt)
		byOID[nt.oid] = nt
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	oids := make([]uint32, 0, len(tables))
	for _, t := range tables {
		oids = append(oids, t.oid)
	}
	rows, err = f.conn.Query(ctx, `select a.attrelid, a.attname, a.atttypid, format_type(a.atttypid, a.atttypmod), a.attnotnull, a.atthasdef,
		a.attgenerated <> '', a.attidentity <> '', coalesce(pg_get_expr(d.adbin, d.adrelid), '')
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum where a.attrelid = any($1) and a.attnum > 0 and not a.attisdropped order by a.attrelid, a.attnum`, oids)
	if err != nil {
		return nil, fmt.Errorf("list the columns: %w", err)
	}
	var rel uint32
	var c fillColumn
	if _, err := pgx.ForEachRow(rows, []any{&rel, &c.name, &c.typOID, &c.typ, &c.notNull, &c.hasDef, &c.generated, &c.identity, &c.def}, func() error {
		nc := c
		t := byOID[rel]
		nc.prime = []int64{7919, 104729, 1299709, 15485863, 179424673, 2147483647}[len(t.cols)%6]
		if f.db.Schema == neighbourSchemaDaemon && nc.name == "project" {
			nc.values = []string{neighbourDaemonProject}
		}
		t.cols = append(t.cols, &nc)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the columns: %w", err)
	}
	rows, err = f.conn.Query(ctx, `select conrelid, conname, contype::text, conkey, confrelid, confkey, confdeltype::text, pg_get_constraintdef(oid)
		from pg_constraint where conrelid = any($1) and contype in ('p', 'u', 'f', 'c') order by conrelid, conname`, oids)
	if err != nil {
		return nil, fmt.Errorf("list the constraints: %w", err)
	}
	type constraint struct {
		rel, parent  uint32
		name, kind   string
		keys, refers []int16
		onDelete     string
		def          string
	}
	var cons []constraint
	var con constraint
	if _, err := pgx.ForEachRow(rows, []any{&con.rel, &con.name, &con.kind, &con.keys, &con.parent, &con.refers, &con.onDelete, &con.def}, func() error {
		cons = append(cons, con)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the constraints: %w", err)
	}
	nums, err := f.attNums(ctx, oids)
	if err != nil {
		return nil, err
	}
	name := func(rel uint32, num int16) string { return nums[rel][num] }
	for _, c := range cons {
		t := byOID[c.rel]
		var cols []string
		for _, k := range c.keys {
			cols = append(cols, name(c.rel, k))
		}
		switch c.kind {
		case "p", "u":
			t.keys = append(t.keys, cols)
			for _, n := range cols {
				if col := t.col(n); col != nil {
					col.unique = true
				}
			}
		case "f":
			parent := byOID[c.parent]
			if parent == nil {
				continue
			}
			var pcols []string
			for _, k := range c.refers {
				pcols = append(pcols, name(c.parent, k))
			}
			t.fks = append(t.fks, fillFK{name: c.name, cols: cols, parent: parent, parentCols: pcols, onDelete: c.onDelete})
			for _, n := range pcols {
				if col := parent.col(n); col != nil {
					col.unique = true
				}
			}
		case "c":
			t.checks[c.name] = fillCheck{cols: cols, def: c.def}
			if len(cols) == 1 {
				if col := t.col(cols[0]); col != nil {
					applyCheck(col, c.def)
				}
			}
		}
	}
	if err := f.readIndexes(ctx, oids, byOID); err != nil {
		return nil, err
	}
	if f.db.Schema == neighbourSchemaDaemon {
		f.daemonKeys(tables)
	}
	for _, t := range tables {
		for _, c := range t.cols {
			if err := f.readType(ctx, c.typOID); err != nil {
				return nil, err
			}
		}
	}
	return tables, nil
}

func (f *neighbourFill) attNums(ctx context.Context, oids []uint32) (map[uint32]map[int16]string, error) {
	rows, err := f.conn.Query(ctx, `select attrelid, attnum, attname from pg_attribute where attrelid = any($1) and attnum > 0`, oids)
	if err != nil {
		return nil, fmt.Errorf("list the columns' numbers: %w", err)
	}
	out := map[uint32]map[int16]string{}
	var rel uint32
	var num int16
	var name string
	_, err = pgx.ForEachRow(rows, []any{&rel, &num, &name}, func() error {
		if out[rel] == nil {
			out[rel] = map[int16]string{}
		}
		out[rel][num] = name
		return nil
	})
	return out, err
}

func (f *neighbourFill) readIndexes(ctx context.Context, oids []uint32, byOID map[uint32]*fillTable) error {
	rows, err := f.conn.Query(ctx, `select i.indrelid, i.indisunique, c.relname, pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = any($1)`, oids)
	if err != nil {
		return fmt.Errorf("list the indexes: %w", err)
	}
	var rel uint32
	var unique bool
	var name, def string
	bytes, live := map[string]int64{}, map[string]int64{}
	for _, r := range f.db.Relations {
		if r.Kind == "index" {
			bytes[r.Name] = r.Bytes
		} else {
			live[r.Name] = r.Rows
		}
	}
	_, err = pgx.ForEachRow(rows, []any{&rel, &unique, &name, &def}, func() error {
		t := byOID[rel]
		if m := indexNotNull.FindStringSubmatch(def); m != nil && t.schema == "public" && bytes[name] > 0 && bytes[name] < neighbourRareBytes*live[t.name] {
			if c := t.col(m[1]); c != nil {
				c.rare = true
			}
		}
		_, keys, _ := strings.Cut(def, " USING ")
		for _, c := range t.cols {
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(c.name) + `\b`).MatchString(keys) {
				c.indexed = true
			}
		}
		if !unique {
			return nil
		}
		if i := strings.Index(keys, " WHERE "); i >= 0 {
			keys = keys[:i]
		} else if _, list, ok := strings.Cut(strings.TrimSuffix(keys, ")"), "("); ok {
			t.keys = append(t.keys, strings.Split(list, ", "))
		}
		for _, c := range t.cols {
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(c.name) + `\b`).MatchString(keys) {
				c.unique = true
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("list the indexes: %w", err)
	}
	return nil
}

// keyRows is how many rows t can hold before one of its keys repeats, 0 for no bound. A key of
// references alone takes one row for each row referred to, and a column of a few values beside them
// takes its next value once each of those rows is used.
func (f *neighbourFill) keyRows(t *fillTable) int64 {
	var most int64
	for _, key := range t.keys {
		var refers int64
		var few *fillColumn
		bounded := true
		for _, name := range key {
			c := t.col(strings.Trim(name, `"`))
			if c == nil {
				bounded = false
				break
			}
			i := slices.IndexFunc(t.fks, func(fk fillFK) bool { return fk.parent != t && fk.parent.rows > 0 && slices.Contains(fk.cols, c.name) })
			switch {
			case i >= 0 && t.fks[i].turns && c.name == daemonGeneration:
				bounded = false
			case i >= 0:
				refers = max(refers, t.fks[i].parent.rows)
			case len(c.values) > 0 && few == nil:
				few = c
			default:
				bounded = false
			}
		}
		if !bounded || refers == 0 {
			continue
		}
		takes := refers
		if few != nil {
			few.turn, takes = refers, refers*int64(len(few.values))
		}
		if most == 0 || takes < most {
			most = takes
		}
	}
	return most
}

func (f *neighbourFill) readType(ctx context.Context, oid uint32) error {
	if _, ok := f.types[oid]; ok || oid == 0 {
		return nil
	}
	var t fillType
	if err := f.conn.QueryRow(ctx, `select typname, typtype::text, typcategory::text, typbasetype, typelem from pg_type where oid = $1`, oid).
		Scan(&t.name, &t.typtype, &t.category, &t.base, &t.elem); err != nil {
		return fmt.Errorf("read type %d: %w", oid, err)
	}
	f.types[oid] = t
	if err := f.readType(ctx, t.base); err != nil {
		return err
	}
	if t.category == "A" {
		return f.readType(ctx, t.elem)
	}
	return nil
}

// neighbourDaemonProject is the project of each row of a daemon's database: production's hold one
// project each, so a read by project reads the whole table there.
const neighbourDaemonProject = "NBR"

const (
	daemonIssue      = "issue"
	daemonGeneration = "generation"
)

// timeAhead names a time that most rows have not reached: a row past it is one a statement deletes.
var timeAhead = regexp.MustCompile(`(^|_)(expires|expiry|until|deadline|revoked)(_|$)`)

// daemonKeys has each row that names an issue name one of issues, at its generation, where the schema
// holds no foreign key that says so: a statement that joins the two finds no row otherwise.
func (f *neighbourFill) daemonKeys(tables []*fillTable) {
	i := slices.IndexFunc(tables, func(t *fillTable) bool { return t.schema == "public" && t.name == "issues" })
	if i < 0 || tables[i].col("key") == nil {
		return
	}
	issues := tables[i]
	for _, t := range tables {
		issue := t.col(daemonIssue)
		if t == issues || issue == nil || issue.typ != issues.col("key").typ {
			continue
		}
		at := slices.IndexFunc(t.fks, func(fk fillFK) bool { return slices.Contains(fk.cols, daemonIssue) })
		if at < 0 {
			at = len(t.fks)
			t.fks = append(t.fks, fillFK{cols: []string{daemonIssue}, parent: issues, parentCols: []string{"key"}})
		}
		if t.name == "issue_plans" {
			t.fks[at].among = f.plannedIssues()
		}
		for i := range t.fks {
			if fk := &t.fks[i]; fk.parent != issues && fk.parent != t {
				if c := slices.Index(fk.cols, daemonIssue); c >= 0 {
					fk.perIssue = fk.parentCols[c]
				}
			}
		}
		fk := &t.fks[at]
		own, of := t.col(daemonGeneration), issues.col(daemonGeneration)
		if fk.parent != issues || own == nil || of == nil || own.typ != of.typ || slices.Contains(fk.cols, daemonGeneration) {
			continue
		}
		fk.cols, fk.parentCols = append(fk.cols, daemonGeneration), append(fk.parentCols, daemonGeneration)
		fk.turns = slices.ContainsFunc(t.keys, func(key []string) bool {
			return slices.Contains(key, daemonGeneration) && !slices.ContainsFunc(key, func(name string) bool { return !slices.Contains(fk.cols, strings.Trim(name, `"`)) })
		})
	}
}

var readsPlannedIssues = regexp.MustCompile(`from issues (\w+) where \w+\.project = \$\d+ and exists \( ?select \S+ from plan_tasks`)

// plannedIssues is how many issues have a plan whose tasks run, 0 for not known: as many as production's
// statement for them returns. An issue older than plans has none.
func (f *neighbourFill) plannedIssues() int64 {
	for _, s := range f.statements {
		if s.Origin == neighbourSourceOwn && s.MeanRows >= 1 && readsPlannedIssues.MatchString(strings.Join(strings.Fields(s.Text), " ")) {
			return int64(math.Round(s.MeanRows))
		}
	}
	return 0
}

// markWide marks the column that holds the width of t's rows: text that no index, key or check reads
// and no statement compares, and of it the first that the fewest statements name, where they name any.
// A JSON column holds it only where no other can: the server prints each document that a statement returns,
// which costs far more for each block than production's reads take.
// One column holds it, since production's read of whole plans touches the blocks of one stored value a row.
// The statements are those of every database of the schema, whose rows hold their width alike: Query
// Insights holds so few of one database's that they can name a short column alone.
func (f *neighbourFill) markWide(t *fillTable) bool {
	table := regexp.MustCompile(`\b` + regexp.QuoteMeta(t.name) + `\b`)
	var reads, narrow []string
	for _, s := range f.schemaReads {
		switch {
		case !table.MatchString(s.Text):
		case s.Origin == neighbourSourceOwn && s.MeanBlocks > 0 && s.MeanBlocks < neighbourWideBlocks*s.MeanRows:
			narrow = append(narrow, s.Text)
			fallthrough
		default:
			reads = append(reads, s.Text)
		}
	}
	var wide *fillColumn
	wideJSON, fewest := false, math.MaxInt
	for _, c := range t.cols {
		typ := f.resolved(c.typOID)
		if c.generated || c.identity || c.unique || c.indexed || c.null || c.useDef || len(c.values) > 0 || typmodOf(c.typ) > 0 ||
			!slices.Contains([]string{"text", "varchar", "json", "jsonb", "bytea"}, typ.name) ||
			slices.ContainsFunc(t.fks, func(fk fillFK) bool { return slices.Contains(fk.cols, c.name) }) ||
			slices.ContainsFunc(slices.Collect(maps.Values(t.checks)), func(k fillCheck) bool { return slices.Contains(k.cols, c.name) }) {
			continue
		}
		word := `\b` + regexp.QuoteMeta(c.name) + `\b`
		compared := regexp.MustCompile(word + `\s*(=|<|>|!=|in\b|is\b|like\b)`)
		readBy := regexp.MustCompile(word)
		if slices.ContainsFunc(reads, compared.MatchString) || slices.ContainsFunc(narrow, readBy.MatchString) {
			continue
		}
		readers := 0
		for _, text := range reads {
			if readBy.MatchString(text) {
				readers++
			}
		}
		json := typ.name == "json" || typ.name == "jsonb"
		if readers == 0 {
			readers = math.MaxInt
		}
		if wide == nil || wideJSON && !json || wideJSON == json && readers < fewest {
			wide, wideJSON, fewest = c, json, readers
		}
	}
	if wide != nil {
		wide.wide = true
	}
	return wide != nil
}

// neighbourPadRepeats is how many times neighbourPadFixed follows each 32 bytes of a pad that no
// compression takes away. Nobody reads production's rows, so how well they compress is an assumption:
// of 1, 2 and 4, this is the one at which Cloud SQL returns a wide row in the time nearest production's.
const neighbourPadRepeats = 2

const neighbourPadFixed = `{"state":"done","by":"session"},`

// padded is expr with n bytes of text behind it. Postgres stores a row of more than 2 kB compressed,
// and a statement that returns it unpacks and sends the whole text, so a pad that did not compress
// would cost a read less than production's rows of the same stored size do.
func (f *neighbourFill) padded(c *fillColumn, expr string, n int64) string {
	pad := func(chars int64, fixed string) string {
		part := int64(32 + len(fixed))
		return fmt.Sprintf("(select left(string_agg(md5('%s' || g || '.' || i) || '%s', ''), %d) from generate_series(1, %d) as i)",
			strings.ReplaceAll(c.name, "'", ""), fixed, chars, (chars+part-1)/part)
	}
	fixed := strings.Repeat(neighbourPadFixed, neighbourPadRepeats)
	switch f.resolved(c.typOID).name {
	case "json", "jsonb":
		return fmt.Sprintf("jsonb_build_object('v', %s, 'w', %s)::%s", expr, pad(n, fixed), c.typ)
	case "bytea":
		return fmt.Sprintf("(%s || decode(%s, 'hex'))", expr, pad(2*n, hex.EncodeToString([]byte(fixed))))
	}
	return fmt.Sprintf("((%s) || %s)::%s", expr, pad(n, fixed), c.typ)
}

var (
	checkAnyPattern   = regexp.MustCompile(`^CHECK \(+\(?"?(\w+)"?\)?(?:::[\w ]+)? = ANY \(+ARRAY\[(.+?)\]`)
	checkEqualPattern = regexp.MustCompile(`^CHECK \(+\(?"?(\w+)"?\)?(?:::[\w ]+)? = ('(?:[^']|'')*')(?:::[\w ]+)?\)+$`)
	checkFloorPattern = regexp.MustCompile(`^CHECK \(+"?(\w+)"? (>=|>) \(?'?(-?\d+)'?(?:::\w+)?\)?\)+$`)
	checkLiteral      = regexp.MustCompile(`'((?:[^']|'')*)'`)
	indexNotNull      = regexp.MustCompile(` WHERE \("?(\w+)"? IS NOT NULL\)$`)
)

func applyCheck(c *fillColumn, def string) {
	if m := checkAnyPattern.FindStringSubmatch(def); m != nil && m[1] == c.name {
		for _, lit := range checkLiteral.FindAllStringSubmatch(m[2], -1) {
			c.values = append(c.values, strings.ReplaceAll(lit[1], "''", "'"))
		}
		return
	}
	if m := checkEqualPattern.FindStringSubmatch(def); m != nil && m[1] == c.name {
		c.values = []string{strings.ReplaceAll(strings.Trim(m[2], "'"), "''", "'")}
		return
	}
	if m := checkFloorPattern.FindStringSubmatch(def); m != nil && m[1] == c.name {
		n, err := strconv.ParseInt(m[3], 10, 64)
		if err == nil {
			if m[2] == ">" {
				n++
			}
			c.floor = &n
		}
	}
}

func (f *neighbourFill) resolved(oid uint32) fillType {
	t := f.types[oid]
	for t.typtype == "d" {
		t = f.types[t.base]
	}
	return t
}

func (f *neighbourFill) valueExpr(t *fillTable, c *fillColumn, x string) (string, bool) {
	if len(c.values) > 0 {
		lits := make([]string, len(c.values))
		for i, v := range c.values {
			lits[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
		}
		return fmt.Sprintf("((array[%s])[1 + ((%s) %% %d)])::%s", strings.Join(lits, ", "), x, len(lits), c.typ), true
	}
	if c.floor != nil {
		x = fmt.Sprintf("((%s) + %d)", x, *c.floor)
	}
	typ := f.resolved(c.typOID)
	if typ.category == "A" {
		elem := f.resolved(typ.elem)
		e, ok := f.scalarExpr(t, c, elem, f.types[typ.elem].name, x, -1)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("array[%s]::%s", e, c.typ), true
	}
	return f.scalarExpr(t, c, typ, c.typ, x, typmodOf(c.typ))
}

func typmodOf(formatted string) int {
	open, close := strings.IndexByte(formatted, '('), strings.IndexByte(formatted, ')')
	if open < 0 || close < open {
		return -1
	}
	n, err := strconv.Atoi(strings.SplitN(formatted[open+1:close], ",", 2)[0])
	if err != nil {
		return -1
	}
	return n
}

func (f *neighbourFill) scalarExpr(t *fillTable, c *fillColumn, typ fillType, formatted string, x string, mod int) (string, bool) {
	switch typ.name {
	case "int2":
		return fmt.Sprintf("((%s) %% 32767)::int2", x), true
	case "int4", "oid":
		return fmt.Sprintf("((%s) %% 2147483647)::int4", x), true
	case "int8":
		return fmt.Sprintf("(%s)::int8", x), true
	case "numeric", "float4", "float8", "money":
		return fmt.Sprintf("(%s)::%s", x, formatted), true
	case "bool":
		return fmt.Sprintf("((%s) %% 2 = 0)", x), true
	case "text", "varchar", "bpchar", "citext", "name":
		v := fmt.Sprintf("case when ((%s) / 2) %% 2 = 0 then '%s-' || (%s) else 'X' || (%s) end", x, strings.ReplaceAll(c.name, "'", ""), x, x)
		if mod > 0 {
			v = fmt.Sprintf("right(%s, %d)", v, mod)
		}
		return fmt.Sprintf("(%s)::%s", v, formatted), true
	case "uuid":
		return fmt.Sprintf("md5('%s.%s:' || (%s))::uuid", strings.ReplaceAll(t.name, "'", ""), strings.ReplaceAll(c.name, "'", ""), x), true
	case "timestamptz", "timestamp":
		from := "2026-01-01"
		if timeAhead.MatchString(c.name) {
			from = "2100-01-01"
		}
		return fmt.Sprintf("(timestamptz '%s 00:00:00+00' + (%s) * interval '1 second')::%s", from, x, formatted), true
	case "date":
		return fmt.Sprintf("(date '2000-01-01' + ((%s) %% 3000000)::int4)", x), true
	case "time", "timetz":
		return fmt.Sprintf("(time '00:00' + ((%s) %% 86400) * interval '1 second')::%s", x, formatted), true
	case "interval":
		return fmt.Sprintf("((%s) * interval '1 second')", x), true
	case "json", "jsonb":
		return fmt.Sprintf("jsonb_build_object('v', %s)::%s", x, formatted), true
	case "bytea":
		return fmt.Sprintf("decode(md5((%s)::text), 'hex')", x), true
	case "inet":
		return fmt.Sprintf("('10.0.0.0'::inet + ((%s) %% 16000000))", x), true
	case "tsvector":
		return fmt.Sprintf("to_tsvector('simple', 'w' || (%s))", x), true
	case "vector":
		if mod <= 0 {
			return "", false
		}
		return fmt.Sprintf("array_fill((((%s) %% 1000) + 1)::real / 1000, array[%d])::vector", x, mod), true
	}
	if typ.typtype == "e" {
		return fmt.Sprintf("(enum_range(null::%s))[1 + ((%s) %% array_length(enum_range(null::%s), 1))]", formatted, x, formatted), true
	}
	return "", false
}

const rowExpr = "g"

func nullRows(prime int64) string {
	return fmt.Sprintf("(g %% 4 = 0 or (g %% 4 >= 2 and ((g * %d) / 7) %% 2 = 0))", prime)
}

func distinctValues(rows int64, ratio float64) int64 {
	return max(1, int64(float64(rows)*ratio)) | 1
}

func checkExpr(def string) string {
	return "(" + strings.TrimSuffix(strings.TrimPrefix(def, "CHECK "), " NOT VALID") + ") is not false"
}

// insertSQL inserts, of the candidates $1 to $2, at most $3 rows.
func (f *neighbourFill) insertSQL(t *fillTable) (string, string, string) {
	sql, from, why := f.rowsSQL(t, func(i int, fk fillFK, alias string, pcols []string) string {
		if fk.perIssue != "" {
			cols, issue := strings.Join(pcols, ", "), pgx.Identifier{fk.perIssue}.Sanitize()
			return fmt.Sprintf(`join (select row_number() over (order by turn, %[1]s) as j, %[2]s from (select %[2]s,
				row_number() over (partition by %[1]s order by %[3]s desc) as turn from %[4]s) as ranked) as %[5]s on %[5]s.j = (g - 1) %% %[6]d + 1`,
				issue, cols, strings.Join(pcols, " desc, "), fk.parent.ident, alias, fk.parent.rows)
		}
		return fmt.Sprintf("join (select row_number() over () as j, %s from %s) as %s on %s.j = ((g * %d) %% %d) + 1",
			strings.Join(pcols, ", "), fk.parent.ident, alias, alias, t.cols[i%len(t.cols)].prime, fk.rows())
	})
	sql += " limit $3::int8"
	if t.skip {
		sql += " on conflict do nothing"
	}
	return sql, from, why
}

func (f *neighbourFill) rowsSQL(t *fillTable, join func(i int, fk fillFK, alias string, pcols []string) string) (string, string, string) {
	fkOf := map[string]struct {
		fk    fillFK
		col   int
		alias string
	}{}
	var joins []string
	for i, fk := range t.fks {
		alias := fmt.Sprintf("fk%d", i)
		for j, c := range fk.cols {
			fkOf[c] = struct {
				fk    fillFK
				col   int
				alias string
			}{fk, j, alias}
		}
		if fk.parent == t || fk.parent.rows == 0 {
			continue
		}
		pcols := make([]string, len(fk.parentCols))
		for j, c := range fk.parentCols {
			pcols[j] = pgx.Identifier{c}.Sanitize()
		}
		joins = append(joins, join(i, fk, alias, pcols))
	}
	var cols, inner []string
	for _, c := range t.cols {
		if c.generated {
			continue
		}
		ident := pgx.Identifier{c.name}.Sanitize()
		var expr string
		ok := !c.null && !c.useDef
		if ok {
			if ref, isFK := fkOf[c.name]; isFK {
				switch p := ref.fk.parent; {
				case p == t:
					expr, ok = f.valueExpr(t, t.col(ref.fk.parentCols[ref.col]), rowExpr)
				case p.rows == 0 && c.notNull:
					return "", "", fmt.Sprintf("column %s refers to %s, which holds no row", c.name, p.name)
				case p.rows == 0:
					ok = false
				default:
					expr = ref.alias + "." + pgx.Identifier{ref.fk.parentCols[ref.col]}.Sanitize()
					if ref.fk.turns && c.name == daemonGeneration {
						expr = fmt.Sprintf("(%s + (g - 1) / %d)", expr, p.rows)
					}
				}
			} else {
				x := rowExpr
				if c.turn > 0 {
					x = fmt.Sprintf("((g - 1) / %d)", c.turn)
				} else if !c.unique {
					// The rows of one value of any other column hold both true and false.
					x = fmt.Sprintf("((g * %d) %% %d)", c.prime, t.k)
					if f.resolved(c.typOID).name == "bool" {
						x = fmt.Sprintf("((g * %d) / 7)", c.prime)
					}
				}
				expr, ok = f.valueExpr(t, c, x)
				if ok && (c.def == "true" || c.def == "false") && !t.asksOtherFlag(c) {
					expr = fmt.Sprintf("(((g + %d) %% %d = 0) <> %s)", c.prime, neighbourRareRows, c.def)
				}
				if ok && c.wide && t.pad > 0 {
					expr = f.padded(c, expr, t.pad)
				}
			}
		}
		if !ok {
			if c.notNull && !c.hasDef && !c.useDef {
				return "", "", fmt.Sprintf("column %s of type %s has no default and no value the fill makes", c.name, c.typ)
			}
			inner = append(inner, fmt.Sprintf("null::%s as %s", c.typ, ident))
			continue
		}
		if !c.notNull && !c.wide {
			null := nullRows(c.prime)
			if c.rare {
				null = fmt.Sprintf("g %% %d <> 0", neighbourRareRows)
			}
			expr = fmt.Sprintf("case when %s then null else %s end", null, expr)
		}
		cols = append(cols, ident)
		inner = append(inner, expr+" as "+ident)
	}
	if len(cols) == 0 {
		return "insert into " + t.ident + " select from generate_series($1::int8, $2::int8) as g", "", ""
	}
	where := "true"
	if len(t.checks) > 0 {
		var exprs []string
		for _, name := range slices.Sorted(maps.Keys(t.checks)) {
			exprs = append(exprs, checkExpr(t.checks[name].def))
		}
		where = strings.Join(exprs, " and ")
	}
	from := fmt.Sprintf("(select %s from generate_series($1::int8, $2::int8) as g %s) as fill_row", strings.Join(inner, ", "), strings.Join(joins, " "))
	return fmt.Sprintf("insert into %s (%s) overriding system value select %s from %s where %s",
		t.ident, strings.Join(cols, ", "), strings.Join(cols, ", "), from, where), from, ""
}

// brokenKey is the foreign key a made row breaks and no null can satisfy.
func brokenKey(t *fillTable, err error) (string, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		return "", false
	}
	return pgErr.ConstraintName, slices.ContainsFunc(t.fks, func(fk fillFK) bool {
		return fk.name == pgErr.ConstraintName && !slices.ContainsFunc(fk.cols, func(name string) bool {
			c := t.col(name)
			return c != nil && !c.notNull && !c.null
		})
	})
}

// drop takes a constraint no made row can meet off t: it costs a write next to nothing and a
// statement that reads t nothing, where a table left empty would take its whole work away.
func (f *neighbourFill) drop(ctx context.Context, t *fillTable, name string) error {
	if _, err := f.conn.Exec(ctx, "alter table "+t.ident+" drop constraint "+pgx.Identifier{name}.Sanitize()); err != nil {
		return fmt.Errorf("drop %s's constraint %s: %w", t.ident, name, err)
	}
	delete(t.checks, name)
	t.fks = slices.DeleteFunc(t.fks, func(fk fillFK) bool { return fk.name == name })
	t.dropped = append(t.dropped, name)
	return nil
}

func (f *neighbourFill) unmetChecks(ctx context.Context, t *fillTable, from string) ([]string, error) {
	names := slices.Sorted(maps.Keys(t.checks))
	counts := make([]string, len(names))
	for i, name := range names {
		counts[i] = fmt.Sprintf("count(*) filter (where %s)", checkExpr(t.checks[name].def))
	}
	met := make([]int64, len(names))
	dest := make([]any, len(names))
	for i := range met {
		dest[i] = &met[i]
	}
	if err := f.conn.QueryRow(ctx, "select "+strings.Join(counts, ", ")+" from "+from, 1, neighbourLeastRows).Scan(dest...); err != nil {
		return nil, err
	}
	var out []string
	for i, n := range met {
		if n == 0 {
			out = append(out, names[i])
		}
	}
	return out, nil
}

const neighbourFillTries = 8

// fillTable gives t production's live rows, and its size where those rows alone do not reach it by
// dead space, as production's updates leave it: a scan passes that space, and a statement that
// returns every row returns no more of them than production's does.
func (f *neighbourFill) fillTable(ctx context.Context, t *fillTable) error {
	if err := f.conn.QueryRow(ctx, "select count(*) from "+t.ident).Scan(&t.rows); err != nil {
		return fmt.Errorf("count the rows %s's migrations left: %w", t.ident, err)
	}
	if t.target <= 0 && t.least == 0 {
		return nil
	}
	ratio := f.db.Distribution.DistinctRatio
	t.k = distinctValues(max(t.least, neighbourLeastRows), ratio)
	keyed := f.keyRows(t)
	most := keyed
	if t.live > 0 && (most == 0 || t.live < most) {
		most = t.live
	}
	more := func() bool { return t.unfilled == "" && (most == 0 || t.rows < most) }
	kept, empty := 1.0, 0
	// insert makes up to n rows of the candidates past at, and returns how many it made and the last
	// candidate it took. Once it drops a check that no row met, kept, the share of candidates that
	// become rows, starts again, and so do the candidates where the table has no row yet.
	insert := func(n, at int64) (int64, int64, error) {
		for range neighbourFillTries {
			candidates := min(f.batchRows, max(1, int64(math.Ceil(float64(n)/kept))))
			sql, from, why := f.insertSQL(t)
			if why != "" {
				t.unfilled = why
				return 0, at, nil
			}
			if _, err := f.conn.Exec(ctx, "savepoint fill"); err != nil {
				return 0, 0, err
			}
			tag, err := f.conn.Exec(ctx, sql, at+1, at+candidates, max(1, n))
			if err == nil {
				if tag.RowsAffected() == 0 {
					if empty++; empty >= neighbourFillTries && t.skip && t.rows > 0 {
						most, keyed = t.rows, t.rows
					} else if empty >= neighbourFillTries {
						unmet, err := f.unmetChecks(ctx, t, from)
						if err != nil {
							return 0, 0, err
						}
						if len(unmet) == 0 {
							unmet = slices.Sorted(maps.Keys(t.checks))
						}
						if len(unmet) == 0 {
							t.unfilled = fmt.Sprintf("the %d candidates the fill made gave it no row, and it has no check to drop", at+candidates)
						}
						if _, err := f.conn.Exec(ctx, "rollback to savepoint fill"); err != nil {
							return 0, 0, err
						}
						for _, name := range unmet {
							if err := f.drop(ctx, t, name); err != nil {
								return 0, 0, err
							}
						}
						if empty = 0; len(unmet) > 0 {
							if kept = 1; t.rows == 0 {
								at = 0
							}
							continue
						}
						return 0, at, nil
					}
				}
				kept = max(0.01, float64(tag.RowsAffected())/float64(candidates))
				return tag.RowsAffected(), at + candidates, nil
			}
			if _, rbErr := f.conn.Exec(ctx, "rollback to savepoint fill"); rbErr != nil {
				return 0, 0, rbErr
			}
			if key, ok := brokenKey(t, err); ok {
				if err := f.drop(ctx, t, key); err != nil {
					return 0, 0, err
				}
				continue
			}
			if !t.repair(err) {
				t.unfilled = truncText(err.Error(), 300)
				return 0, at, nil
			}
		}
		t.unfilled = "the fill's repairs of its constraints did not make a row it could write"
		return 0, at, nil
	}
	live := func(n int64) error {
		if !more() {
			return nil
		}
		if most > 0 {
			n = min(n, most-t.rows)
		}
		rows, next, err := insert(n, t.next)
		if err != nil || t.unfilled != "" {
			return err
		}
		if _, err := f.conn.Exec(ctx, "release savepoint fill"); err != nil {
			return err
		}
		t.next, t.rows = next, t.rows+rows
		return nil
	}
	if _, err := f.conn.Exec(ctx, "begin"); err != nil {
		return err
	}
	open := true
	defer func() {
		if open {
			_, _ = f.conn.Exec(context.WithoutCancel(ctx), "commit")
		}
	}()
	commit := func() error {
		if _, err := f.conn.Exec(ctx, "commit"); err != nil {
			return err
		}
		_, err := f.conn.Exec(ctx, "begin")
		return err
	}
	size := func() (int64, error) {
		var b int64
		err := f.conn.QueryRow(ctx, "select pg_table_size($1::oid)", t.oid).Scan(&b)
		return b, err
	}
	want := t.least
	if most > 0 {
		want = min(want, most)
	}
	if t.target < 0 {
		for t.rows < want && more() {
			if err := live(want - t.rows); err != nil {
				return fmt.Errorf("fill %s: %w", t.ident, err)
			}
		}
		var err error
		t.bytes, err = size()
		return err
	}
	first := min(neighbourLeastRows, f.batchRows)
	if most > 0 {
		first = min(first, max(100, most/neighbourSpreads))
	}
	for held := t.rows; t.rows == held && more(); {
		if err := live(first); err != nil {
			return fmt.Errorf("fill %s: %w", t.ident, err)
		}
	}
	if t.unfilled != "" {
		return nil
	}
	have, err := size()
	if err != nil {
		return err
	}
	perRow := max(1, have/t.rows)
	rows := t.target/perRow + 1
	if most > 0 {
		rows = min(rows, most)
	}
	t.k = distinctValues(rows, ratio)
	full := func() bool {
		return have >= t.target || t.unfilled != "" || t.pad > 0 && float64(have) >= neighbourTableFloor*float64(t.target)
	}
	step := func(what func() error) error {
		if err := what(); err != nil {
			return fmt.Errorf("fill %s: %w", t.ident, err)
		}
		if err := commit(); err != nil {
			return err
		}
		if have, err = size(); err != nil {
			return err
		}
		f.logger.Printf("%s: %s: %d rows, %d of %d bytes", f.db.Name, t.ident, t.rows, have, t.target)
		return nil
	}
	if most > 0 && t.churn < neighbourWideChurn && t.target-have-(rows-t.rows)*perRow > t.target/20 {
		if f.markWide(t) {
			from, held, asked, taken := have, t.rows, 0.0, 1.0
			for t.rows < rows && t.unfilled == "" {
				want := (t.target-have)/(rows-t.rows) - perRow
				t.pad = int64(float64(max(0, want)) / taken)
				before := t.rows
				if err := step(func() error { return live(min(rows-t.rows, max(100, rows/neighbourSpreads))) }); err != nil {
					return err
				}
				if most > 0 {
					rows = min(rows, most)
				}
				if asked += float64(t.pad * (t.rows - before)); asked > 0 {
					taken = min(2, max(0.1, float64(have-from-perRow*(t.rows-held))/asked))
				}
			}
		}
	}
	spare := max(0, t.target-have-(rows-t.rows)*perRow)
	if spare > t.target/20 {
		t.rewritten = true
		if _, err := f.conn.Exec(ctx, "alter table "+t.ident+" set (autovacuum_enabled = false)"); err != nil {
			return err
		}
	}
	if t.rewritten && keyed == 0 {
		dead, deadRow := int64(neighbourDeadRowsFrom), perRow
		share := max(1, (rows-t.rows+neighbourSpreads-1)/neighbourSpreads)
		taken := false
		for part := int64(1); part <= neighbourSpreads && !full(); part++ {
			if t.rows < rows {
				if err := step(func() error { return live(min(share, rows-t.rows)) }); err != nil {
					return err
				}
				if most > 0 {
					rows = min(rows, most)
				}
			}
			until := t.target - spare*(neighbourSpreads-part)/neighbourSpreads - (rows-t.rows)*perRow
			for have < until && !full() && !taken {
				before, sent := have, int64(1)
				if err := step(func() error {
					made, next, err := insert((until-have)/deadRow+1, dead)
					if err != nil || t.unfilled != "" {
						return err
					}
					taken = made == 0
					dead, sent = next, max(1, next-dead)
					_, err = f.conn.Exec(ctx, "rollback to savepoint fill")
					return err
				}); err != nil {
					return err
				}
				deadRow = max(1, deadRow/2, min(deadRow*2, (have-before)/sent))
			}
		}
	}
	for !full() && more() {
		if err := step(func() error { return live((t.target-have)/perRow + 1) }); err != nil {
			return err
		}
		perRow = max(1, have/max(1, t.rows))
	}
	if !full() {
		t.rewritten = true
		if err := f.rewrite(ctx, t, size); err != nil {
			return fmt.Errorf("rewrite %s: %w", t.ident, err)
		}
	}
	if _, err := f.conn.Exec(ctx, "commit"); err != nil {
		return err
	}
	open = false
	if t.rewritten {
		for _, sql := range []string{"vacuum (truncate off) %s", "reindex table %s", "alter table %s reset (autovacuum_enabled)"} {
			if _, err := f.conn.Exec(ctx, fmt.Sprintf(sql, t.ident)); err != nil {
				return fmt.Errorf(sql+": %w", t.ident, err)
			}
		}
	}
	t.bytes, err = size()
	return err
}

// rewrite brings a table whose keys take no more rows to its size by updating every row to itself,
// again and again in one transaction: the versions that its own transaction leaves stay until it
// ends, where another's would be pruned and their space used again. Each row takes its
// rewrites in one run, which leaves most versions on the page of the one before and so out of the
// indexes: a unique index reads every version of a key that it holds at each new one.
func (f *neighbourFill) rewrite(ctx context.Context, t *fillTable, size func() (int64, error)) error {
	i := slices.IndexFunc(t.cols, func(c *fillColumn) bool { return !c.generated && !c.identity })
	if i < 0 {
		t.unfilled = "its key takes no more rows, and it has no column to rewrite"
		return nil
	}
	set := pgx.Identifier{t.cols[i].name}.Sanitize()
	have, err := size()
	if err != nil {
		return err
	}
	rows, times := min(t.rows, max(1, (t.target-have)*t.rows/max(1, have)+1)), int64(1)
	for range neighbourRewrites {
		if have >= t.target {
			return nil
		}
		if _, err := f.conn.Exec(ctx, fmt.Sprintf(`do $fill$ declare fill_from tid; fill_at tid;
			begin for fill_from in select ctid from %[1]s limit %[4]d loop fill_at := fill_from; for i in 1..%[3]d loop
			update %[1]s set %[2]s = %[2]s where ctid = fill_at returning ctid into fill_at; end loop; end loop; end $fill$`, t.ident, set, times, rows)); err != nil {
			return err
		}
		now, err := size()
		if err != nil {
			return err
		}
		left := rows * times * 2
		if grown := now - have; grown > 0 {
			left = (t.target-now)*rows*times/grown + 1
		}
		rows = min(t.rows, max(1, left))
		times, have = min(neighbourRewriteBatch, max(1, left/rows)), now
	}
	t.unfilled = fmt.Sprintf("its key takes no more than its %d rows, and %d batches of their rewrites did not reach its size", t.rows, neighbourRewrites)
	return nil
}

func (t *fillTable) repair(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "23514":
		check, ok := t.checks[pgErr.ConstraintName]
		if !ok {
			return false
		}
		for _, name := range check.cols {
			if c := t.col(name); c != nil && !c.notNull && !c.null && !c.unique {
				c.null = true
				return true
			}
		}
		for _, name := range check.cols {
			if c := t.col(name); c != nil && c.hasDef && !c.useDef {
				c.useDef, c.null = true, false
				return true
			}
		}
	case "23505":
		key, _, _ := strings.Cut(strings.TrimPrefix(pgErr.Detail, "Key ("), ")=")
		changed := false
		for name := range strings.SplitSeq(key, ", ") {
			if c := t.col(strings.Trim(name, `"`)); c != nil && !c.unique {
				c.unique, changed = true, true
			}
		}
		if !changed && !t.skip {
			t.skip, changed = true, true
		}
		return changed
	case "23503":
		for _, fk := range t.fks {
			if fk.name != pgErr.ConstraintName {
				continue
			}
			for _, name := range fk.cols {
				if c := t.col(name); c != nil && !c.notNull && !c.null {
					c.null = true
					return true
				}
			}
		}
	case "23502":
		if c := t.col(pgErr.ColumnName); c != nil && c.null {
			c.null = false
			return true
		}
	}
	return false
}

func (f *neighbourFill) setSequences(ctx context.Context, t *fillTable) error {
	if t.rows == 0 {
		return nil
	}
	for _, c := range t.cols {
		var seq *string
		if err := f.conn.QueryRow(ctx, "select pg_get_serial_sequence($1, $2)", t.ident, c.name).Scan(&seq); err != nil {
			return fmt.Errorf("read %s.%s's sequence: %w", t.ident, c.name, err)
		}
		if seq == nil {
			continue
		}
		if _, err := f.conn.Exec(ctx, fmt.Sprintf("select setval($1, greatest((select max(%s) from %s)::int8, 1))", pgx.Identifier{c.name}.Sanitize(), t.ident), *seq); err != nil {
			return fmt.Errorf("move %s past the fill's rows: %w", *seq, err)
		}
	}
	return nil
}

func (f *neighbourFill) sizeIndexes(ctx context.Context) ([]neighbourIndexReport, error) {
	var out []neighbourIndexReport
	for _, r := range f.db.Relations {
		if r.Kind != "index" {
			continue
		}
		rep := neighbourIndexReport{Index: r.Name, TargetBytes: r.Bytes}
		var oid *uint32
		if err := f.conn.QueryRow(ctx, "select to_regclass($1)::oid", r.Name).Scan(&oid); err != nil {
			return nil, err
		}
		if oid == nil {
			rep.Note = "the schema holds no such index, so it takes no load"
			out = append(out, rep)
			continue
		}
		var am string
		var ff *string
		var filled bool
		if err := f.conn.QueryRow(ctx, `select pg_relation_size(c.oid), a.amname, (select option_value from pg_options_to_table(c.reloptions) where option_name = 'fillfactor'),
			(select reltuples > 0 from pg_class where oid = i.indrelid)
			from pg_class c join pg_am a on a.oid = c.relam join pg_index i on i.indexrelid = c.oid where c.oid = $1`, *oid).Scan(&rep.Bytes, &am, &ff, &filled); err != nil {
			return nil, err
		}
		if !filled {
			rep.Note = "its table holds no row, so it stays empty"
		} else if float64(rep.Bytes) < neighbourIndexFloor*float64(r.Bytes) {
			current := map[string]int{"btree": 90, "hash": 75, "gist": 90, "spgist": 80}[am]
			if ff != nil {
				current, _ = strconv.Atoi(*ff)
			}
			if current == 0 {
				rep.Note = "its access method " + am + " takes no fillfactor, so it stays under its size"
			} else {
				rep.Fillfactor = max(10, int(float64(current)*float64(rep.Bytes)/float64(r.Bytes)))
				ident := pgx.Identifier{r.Name}.Sanitize()
				if _, err := f.conn.Exec(ctx, fmt.Sprintf("alter index %s set (fillfactor = %d)", ident, rep.Fillfactor)); err != nil {
					return nil, fmt.Errorf("set %s's fillfactor: %w", r.Name, err)
				}
				if _, err := f.conn.Exec(ctx, "reindex index "+ident); err != nil {
					return nil, fmt.Errorf("rebuild %s: %w", r.Name, err)
				}
				if err := f.conn.QueryRow(ctx, "select pg_relation_size($1::oid)", *oid).Scan(&rep.Bytes); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, rep)
	}
	return out, nil
}
