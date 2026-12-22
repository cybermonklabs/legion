package main

import (
	"context"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// neighbourPoolRows is how many rows of a table a statement's parameters are drawn from.
const neighbourPoolRows = 2000

// neighbourArrayValues is how many values a parameter compared with = any() takes.
const neighbourArrayValues = 3

// The ways a statement's parameter is drawn.
const (
	paramColumn = "column"
	paramType   = "type"
	paramLimit  = "limit"
	paramOffset = "offset"
)

// neighbourParam is how one parameter of a statement is drawn: from a column of the synthetic
// data, as an array of such values, by its type alone, or as a limit or offset.
type neighbourParam struct {
	N      int    `json:"n"`
	Kind   string `json:"kind"`
	Table  string `json:"table,omitempty"`
	Column string `json:"column,omitempty"`
	Array  bool   `json:"array,omitempty"`
	Type   string `json:"type"`
	oid    uint32
}

// neighbourSQLKeywords are words the statement reader never takes for an alias or a column.
var neighbourSQLKeywords = map[string]bool{}

func init() {
	for w := range strings.FieldsSeq(`select from where and or not on join left right inner outer full cross using group order by having
		limit offset as set values into update delete insert returning case when then else end is null true false any all in exists
		distinct union except intersect with recursive lateral natural asc desc nulls first last for share nowait skip locked
		coalesce greatest least between like ilike similar to array cast interval row conflict do nothing over partition window
		filter within`) {
		neighbourSQLKeywords[w] = true
	}
}

var (
	paramTableRef     = regexp.MustCompile(`\b(?:from|join|update|into)\s+((?:"?\w+"?\.)?"?\w+"?)(?:\s+(?:as\s+)?("?\w+"?))?`)
	paramCompareAfter = regexp.MustCompile(`(?:\b(\w+)\.)?\b(\w+)\s*(?:=|<>|!=|<=|>=|<|>|\bis\s+not\s+distinct\s+from\b|\bis\s+distinct\s+from\b|\blike\b|\bilike\b)\s*\$(\d+)\b`)
	paramCompareFirst = regexp.MustCompile(`\$(\d+)(?:::[\w\[\] ]+)?\s*(?:=|<>|!=|<=|>=|<|>)\s*(?:(\w+)\.)?(\w+)\b`)
	paramAny          = regexp.MustCompile(`(?:\b(\w+)\.)?\b(\w+)\s*(?:=|<>)\s*(?:any|all)\s*\(\s*\$(\d+)`)
	paramIn           = regexp.MustCompile(`(?:\b(\w+)\.)?\b(\w+)\s+in\s*\(([^()]*\$\d+[^()]*)\)`)
	paramInsert       = regexp.MustCompile(`\binsert\s+into\s+((?:\w+\.)?\w+)\s*\(([^)]*)\)\s*values\s*\(([^)]*)\)`)
	paramSet          = regexp.MustCompile(`\bset\s+(\w+)\s*=\s*\$(\d+)\b|,\s*(\w+)\s*=\s*\$(\d+)\b`)
	paramLimitRef     = regexp.MustCompile(`\blimit\s+\$(\d+)\b`)
	paramOffsetRef    = regexp.MustCompile(`\boffset\s+\$(\d+)\b`)
	paramNumber       = regexp.MustCompile(`\$(\d+)`)
)

// neighbourColumns is each table's columns in the database, by table name (and schema.name).
type neighbourColumns map[string]map[string]bool

// readNeighbourColumns reads every table's columns of conn's database.
func readNeighbourColumns(ctx context.Context, conn *pgx.Conn) (neighbourColumns, error) {
	rows, err := conn.Query(ctx, `select n.nspname, c.relname, a.attname from pg_attribute a join pg_class c on c.oid = a.attrelid
		join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('r', 'p', 'v', 'm') and a.attnum > 0 and not a.attisdropped
		and n.nspname not in ('pg_catalog', 'information_schema')`)
	if err != nil {
		return nil, fmt.Errorf("read the columns: %w", err)
	}
	out := neighbourColumns{}
	var schema, table, col string
	_, err = pgx.ForEachRow(rows, []any{&schema, &table, &col}, func() error {
		for _, name := range []string{schema + "." + table, table} {
			if out[name] == nil {
				out[name] = map[string]bool{}
			}
			out[name][col] = true
		}
		return nil
	})
	return out, err
}

// inferNeighbourParams reads, from a statement's text, the column each of its parameters is
// compared with, inserted into or set to, where the text shows one that the database holds, and
// which are a limit or an offset; every other parameter is drawn by the type Postgres's
// description of the prepared statement gives it.
func inferNeighbourParams(text string, oids []uint32, cols neighbourColumns) []neighbourParam {
	lower := strings.ToLower(text)
	aliases := map[string]string{}
	var tables []string
	for _, m := range paramTableRef.FindAllStringSubmatch(lower, -1) {
		table := strings.ReplaceAll(m[1], `"`, "")
		if cols[table] == nil {
			continue
		}
		tables = append(tables, table)
		aliases[table] = table
		if alias := strings.Trim(m[2], `"`); alias != "" && !neighbourSQLKeywords[alias] {
			aliases[alias] = table
		}
	}
	resolve := func(alias, col string) (string, bool) {
		if neighbourSQLKeywords[col] {
			return "", false
		}
		if alias != "" {
			t, ok := aliases[alias]
			return t, ok && cols[t][col]
		}
		for _, t := range tables {
			if cols[t][col] {
				return t, true
			}
		}
		return "", false
	}
	params := make([]neighbourParam, len(oids))
	for i, oid := range oids {
		params[i] = neighbourParam{N: i + 1, Kind: paramType, oid: oid, Type: neighbourTypeName(oid)}
	}
	set := func(n int, p neighbourParam) {
		if n < 1 || n > len(params) || params[n-1].Kind != paramType {
			return
		}
		p.N, p.oid, p.Type = n, params[n-1].oid, params[n-1].Type
		params[n-1] = p
	}
	column := func(alias, col string, n int, array bool) {
		if t, ok := resolve(alias, col); ok {
			set(n, neighbourParam{Kind: paramColumn, Table: t, Column: col, Array: array})
		}
	}
	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	for _, m := range paramLimitRef.FindAllStringSubmatch(lower, -1) {
		set(atoi(m[1]), neighbourParam{Kind: paramLimit})
	}
	for _, m := range paramOffsetRef.FindAllStringSubmatch(lower, -1) {
		set(atoi(m[1]), neighbourParam{Kind: paramOffset})
	}
	for _, m := range paramAny.FindAllStringSubmatch(lower, -1) {
		column(m[1], m[2], atoi(m[3]), true)
	}
	for _, m := range paramCompareAfter.FindAllStringSubmatch(lower, -1) {
		column(m[1], m[2], atoi(m[3]), false)
	}
	for _, m := range paramCompareFirst.FindAllStringSubmatch(lower, -1) {
		column(m[2], m[3], atoi(m[1]), false)
	}
	for _, m := range paramIn.FindAllStringSubmatch(lower, -1) {
		for _, p := range paramNumber.FindAllStringSubmatch(m[3], -1) {
			column(m[1], m[2], atoi(p[1]), false)
		}
	}
	for _, m := range paramInsert.FindAllStringSubmatch(lower, -1) {
		names, values := strings.Split(m[2], ","), strings.Split(m[3], ",")
		for i := range min(len(names), len(values)) {
			if p := paramNumber.FindStringSubmatch(strings.TrimSpace(values[i])); p != nil && strings.HasPrefix(strings.TrimSpace(values[i]), "$") {
				if t := m[1]; cols[t][strings.TrimSpace(names[i])] {
					set(atoi(p[1]), neighbourParam{Kind: paramColumn, Table: t, Column: strings.TrimSpace(names[i])})
				}
			}
		}
	}
	for _, m := range paramSet.FindAllStringSubmatch(lower, -1) {
		col, n := m[1], m[2]
		if col == "" {
			col, n = m[3], m[4]
		}
		column("", col, atoi(n), false)
	}
	return params
}

// neighbourTypeName is the name of a parameter's type, for the record.
func neighbourTypeName(oid uint32) string {
	if t, ok := pgtype.NewMap().TypeForOID(oid); ok {
		return t.Name
	}
	return strconv.FormatUint(uint64(oid), 10)
}

// neighbourPool is a sample of one table's rows, the columns its statements draw.
type neighbourPool struct {
	columns []string
	rows    [][]any
	// cum is the cumulative Zipf weight of each row's rank, where the draws are skewed.
	cum []float64
}

// skewed gives the pool the cumulative weights of a Zipf law of exponent 1+skew over its rows.
func (p *neighbourPool) skewed(skew float64) {
	if skew <= 0 {
		return
	}
	p.cum = make([]float64, len(p.rows))
	acc := 0.0
	for k := range p.rows {
		acc += 1 / math.Pow(float64(k+1), 1+skew)
		p.cum[k] = acc
	}
}

// readNeighbourPool samples up to neighbourPoolRows rows of table's columns.
func readNeighbourPool(ctx context.Context, conn interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, table string, columns []string) (neighbourPool, error) {
	slices.Sort(columns)
	columns = slices.Compact(columns)
	pool := neighbourPool{columns: columns}
	idents := make([]string, len(columns))
	for i, c := range columns {
		idents[i] = pgx.Identifier{c}.Sanitize()
	}
	ident := pgx.Identifier(strings.Split(table, ".")).Sanitize()
	rows, err := conn.Query(ctx, fmt.Sprintf(`select %s from %s tablesample system (least(100, greatest(0.01,
		100.0 * %d / greatest((select reltuples from pg_class where oid = '%s'::regclass), 1)))) limit %d`,
		strings.Join(idents, ", "), ident, 4*neighbourPoolRows, strings.ReplaceAll(ident, "'", "''"), neighbourPoolRows))
	if err != nil {
		return pool, fmt.Errorf("sample %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			return pool, fmt.Errorf("sample %s: %w", table, err)
		}
		pool.rows = append(pool.rows, v)
	}
	if err := rows.Err(); err != nil {
		return pool, fmt.Errorf("sample %s: %w", table, err)
	}
	if len(pool.rows) == 0 {
		rows, err := conn.Query(ctx, fmt.Sprintf("select %s from %s limit %d", strings.Join(idents, ", "), ident, neighbourPoolRows))
		if err != nil {
			return pool, fmt.Errorf("sample %s: %w", table, err)
		}
		defer rows.Close()
		for rows.Next() {
			v, err := rows.Values()
			if err != nil {
				return pool, err
			}
			pool.rows = append(pool.rows, v)
		}
	}
	return pool, rows.Err()
}

// neighbourDraw draws one call's parameters: each column parameter from one row of its table's
// pool, the row drawn uniformly or, with a skew, by Zipf's law over the pool, so that a call's
// parameters on one table come from one row as production's do; the rest by type.
type neighbourDraw struct {
	params []neighbourParam
	pools  map[string]neighbourPool
	skew   float64
	limit  int64
}

func (d neighbourDraw) row(r *mrand.Rand, pool neighbourPool) []any {
	if len(pool.cum) == 0 {
		return pool.rows[r.IntN(len(pool.rows))]
	}
	k, _ := slices.BinarySearch(pool.cum, r.Float64()*pool.cum[len(pool.cum)-1])
	return pool.rows[min(k, len(pool.rows)-1)]
}

func (d neighbourDraw) args(r *mrand.Rand) []any {
	out := make([]any, len(d.params))
	rows := map[string][]any{}
	for i, p := range d.params {
		switch p.Kind {
		case paramLimit:
			out[i] = d.limit
		case paramOffset:
			out[i] = int64(0)
		case paramColumn:
			pool := d.pools[p.Table]
			at := slices.Index(pool.columns, p.Column)
			if len(pool.rows) == 0 || at < 0 {
				out[i] = neighbourValueOfType(r, p.oid, p.Array)
				continue
			}
			if p.Array {
				vals := make([]any, neighbourArrayValues)
				for j := range vals {
					vals[j] = d.row(r, pool)[at]
				}
				out[i] = neighbourArrayOf(vals)
				continue
			}
			if rows[p.Table] == nil {
				rows[p.Table] = d.row(r, pool)
			}
			out[i] = rows[p.Table][at]
		default:
			out[i] = neighbourValueOfType(r, p.oid, false)
		}
	}
	return out
}

// neighbourArrayOf is vals as a slice of their one Go type, which pgx encodes as an array of the
// parameter's type.
func neighbourArrayOf(vals []any) any {
	switch vals[0].(type) {
	case string:
		return castAll[string](vals)
	case int64:
		return castAll[int64](vals)
	case int32:
		return castAll[int32](vals)
	case int16:
		return castAll[int16](vals)
	case [16]uint8:
		return castAll[[16]uint8](vals)
	case time.Time:
		return castAll[time.Time](vals)
	case bool:
		return castAll[bool](vals)
	}
	return vals
}

func castAll[T any](vals []any) []T {
	out := make([]T, 0, len(vals))
	for _, v := range vals {
		if t, ok := v.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// neighbourValueOfType is a value of the type oid names: a small number, a short text, a time of
// the last day, a fresh UUID, an empty object; an array of three where array is set or oid names
// an array type.
func neighbourValueOfType(r *mrand.Rand, oid uint32, array bool) any {
	elem := map[uint32]uint32{pgtype.TextArrayOID: pgtype.TextOID, pgtype.VarcharArrayOID: pgtype.VarcharOID, pgtype.Int8ArrayOID: pgtype.Int8OID,
		pgtype.Int4ArrayOID: pgtype.Int4OID, pgtype.Int2ArrayOID: pgtype.Int2OID, pgtype.UUIDArrayOID: pgtype.UUIDOID,
		pgtype.TimestamptzArrayOID: pgtype.TimestamptzOID, pgtype.BoolArrayOID: pgtype.BoolOID}
	if e, ok := elem[oid]; ok || array {
		if !ok {
			e = oid
		}
		vals := make([]any, neighbourArrayValues)
		for i := range vals {
			vals[i] = neighbourValueOfType(r, e, false)
		}
		return neighbourArrayOf(vals)
	}
	switch oid {
	case pgtype.Int2OID:
		return int16(1 + r.IntN(1000))
	case pgtype.Int4OID, pgtype.OIDOID:
		return int32(1 + r.IntN(1000))
	case pgtype.Int8OID:
		return int64(1 + r.IntN(1000))
	case pgtype.Float4OID, pgtype.Float8OID, pgtype.NumericOID:
		return float64(r.IntN(1000))
	case pgtype.BoolOID:
		return r.IntN(2) == 0
	case pgtype.UUIDOID:
		var u [16]uint8
		for i := range u {
			u[i] = uint8(r.UintN(256))
		}
		return u
	case pgtype.TimestamptzOID, pgtype.TimestampOID, pgtype.DateOID:
		return time.Now().Add(-time.Duration(r.Int64N(int64(24 * time.Hour))))
	case pgtype.IntervalOID:
		return time.Duration(r.IntN(3600)) * time.Second
	case pgtype.JSONOID, pgtype.JSONBOID:
		return map[string]any{}
	case pgtype.ByteaOID:
		return []byte{uint8(r.UintN(256))}
	}
	return fmt.Sprintf("v-%d", r.IntN(1000))
}
