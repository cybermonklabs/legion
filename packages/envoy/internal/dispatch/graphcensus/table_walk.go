package graphcensus

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

type tableWalkRow interface {
	censusFields() string
}

type tableWalkReport[R tableWalkRow] struct {
	table               string
	TableCount          int64
	WalkCount           int64
	TableDigest         string
	WalkDigest          string
	OnlyInTable         int64
	OnlyInWalk          int64
	Missing             int64
	ReportedOnlyInTable []R
	ReportedOnlyInWalk  []R
}

func (r *tableWalkReport[R]) Differences() int64 {
	return r.OnlyInTable + r.OnlyInWalk
}

func (r *tableWalkReport[R]) Differing() int64 {
	return r.OnlyInWalk - r.Missing
}

func (r *tableWalkReport[R]) Unexpected() int64 {
	return r.OnlyInTable - r.Differing()
}

func (r *tableWalkReport[R]) Equal() bool {
	return r.Differences() == 0
}

func (r *tableWalkReport[R]) Write(w io.Writer) {
	r.writeSides(w)
	r.writeVerdict(w, r.Differences())
}

func (r *tableWalkReport[R]) writeSides(w io.Writer) {
	fmt.Fprintf(w, "census: %s table=%s walk=%s table_md5=%s walk_md5=%s only_in_table=%s only_in_walk=%s\n",
		r.table, pgmigrate.Thousands(r.TableCount), pgmigrate.Thousands(r.WalkCount),
		r.TableDigest, r.WalkDigest,
		pgmigrate.Thousands(r.OnlyInTable), pgmigrate.Thousands(r.OnlyInWalk))
	_, _ = fmt.Fprintf(w, "census: %s missing=%s differing=%s unexpected=%s\n", r.table,
		pgmigrate.Thousands(r.Missing), pgmigrate.Thousands(r.Differing()), pgmigrate.Thousands(r.Unexpected()))
	r.writeDifferences(w, "only_in_table", r.OnlyInTable, r.ReportedOnlyInTable)
	r.writeDifferences(w, "only_in_walk", r.OnlyInWalk, r.ReportedOnlyInWalk)
}

func (r *tableWalkReport[R]) writeVerdict(w io.Writer, differences int64) {
	if differences == 0 {
		fmt.Fprintf(w, "census: %s ok\n", r.table)
	} else {
		fmt.Fprintf(w, "census: %s REFUSED (%s difference(s))\n", r.table, pgmigrate.Thousands(differences))
	}
}

func (r *tableWalkReport[R]) writeDifferences(w io.Writer, side string, total int64, found []R) {
	for _, d := range found {
		fmt.Fprintf(w, "census: %s %s %s\n", r.table, side, d.censusFields())
	}
	r.writeNotPrinted(w, side, total, len(found))
}

func (r *tableWalkReport[R]) writeNotPrinted(w io.Writer, side string, total int64, printed int) {
	if total > int64(printed) {
		fmt.Fprintf(w, "census: %s and %s more %s not printed\n", r.table, pgmigrate.Thousands(total-int64(printed)), side)
	}
}

const (
	walkTerm        = "walk"
	tableTerm       = "tbl"
	onlyInTableTerm = "only_tbl"
	onlyInWalkTerm  = "only_walk"
)

type tableWalkCensus struct {
	table          string
	terms, walk    string
	keys, values   []string
	digest, sample string
}

func (c tableWalkCensus) with() string {
	columns := slices.Concat(c.keys, c.values)
	return `with recursive ` + c.terms + `,
` + walkTerm + ` as materialized (
	` + c.walk + `
),
` + tableTerm + ` as materialized (
	select ` + strings.Join(columns, ", ") + ` from ` + c.table + `
),
` + onlyInTableTerm + ` as (` + c.onlyIn(tableTerm, walkTerm, columns) + `),
` + onlyInWalkTerm + ` as (` + c.onlyIn(walkTerm, tableTerm, columns) + `)`
}

func (c tableWalkCensus) sameKey() string {
	on := make([]string, len(c.keys))
	for i, key := range c.keys {
		on[i] = "o." + key + " = s." + key
	}
	return strings.Join(on, " and ")
}

func (c tableWalkCensus) onlyIn(side, other string, columns []string) string {
	return `
	select ` + qualifiedColumns("s", columns) + `
	from ` + side + ` s
	left join ` + other + ` o on ` + c.sameKey() + `
	where o.` + c.keys[0] + ` is null
	   or (` + qualifiedColumns("s", c.values) + `) is distinct from (` + qualifiedColumns("o", c.values) + `)
`
}

func qualifiedColumns(alias string, columns []string) string {
	qualified := make([]string, len(columns))
	for i, column := range columns {
		qualified[i] = alias + "." + column
	}
	return strings.Join(qualified, ", ")
}

type Snapshots interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

func beginCensus(ctx context.Context, database Snapshots, table string) (pgx.Tx, error) {
	tx, err := database.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin %s census transaction: %w", table, err)
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true), set_config('jit', 'off', true)`); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("turn statement_timeout and JIT off for the %s census: %w", table, err)
	}
	if err := store.AllowIdle(ctx, tx, store.CommandReadIdle); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func censusTableWalk[R tableWalkRow](ctx context.Context, database Snapshots, census tableWalkCensus) (*tableWalkReport[R], error) {
	tx, err := beginCensus(ctx, database, census.table)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	return censusTableWalkIn[R](ctx, tx, census)
}

func censusTableWalkIn[R tableWalkRow](ctx context.Context, tx pgx.Tx, census tableWalkCensus) (*tableWalkReport[R], error) {
	table := census.table
	byKey := make([]string, len(census.keys))
	for i, key := range census.keys {
		byKey[i] = key + ` collate "C"`
	}
	order := strings.Join(byKey, ", ")
	with := census.with()
	report := tableWalkReport[R]{table: table}
	if err := tx.QueryRow(ctx, with+`,
		`+tableWalkSummary(tableTerm+"_summary", tableTerm, census.digest, order)+`,
		`+tableWalkSummary(walkTerm+"_summary", walkTerm, census.digest, order)+`
		select (select cnt from `+tableTerm+`_summary),
		       (select digest from `+tableTerm+`_summary),
		       (select cnt from `+walkTerm+`_summary),
		       (select digest from `+walkTerm+`_summary),
		       (select count(*) from `+onlyInTableTerm+`),
		       (select count(*) from `+onlyInWalkTerm+`),
		       (select count(*) from `+onlyInWalkTerm+` s where not exists (select from `+tableTerm+` o where `+census.sameKey()+`))
	`).Scan(
		&report.TableCount,
		&report.TableDigest,
		&report.WalkCount,
		&report.WalkDigest,
		&report.OnlyInTable,
		&report.OnlyInWalk,
		&report.Missing,
	); err != nil {
		return nil, fmt.Errorf("read %s census summary: %w", table, err)
	}

	read := func(term string) ([]R, error) {
		rows, err := tx.Query(ctx, with+`
		select `+census.sample+`
		from `+term+`
		order by `+order+`
		limit `+strconv.Itoa(reportedDifferences))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[R])
	}
	if report.OnlyInTable > 0 {
		diffs, err := read(onlyInTableTerm)
		if err != nil {
			return nil, fmt.Errorf("read %s only_in_table samples: %w", table, err)
		}
		report.ReportedOnlyInTable = diffs
	}
	if report.OnlyInWalk > 0 {
		diffs, err := read(onlyInWalkTerm)
		if err != nil {
			return nil, fmt.Errorf("read %s only_in_walk samples: %w", table, err)
		}
		report.ReportedOnlyInWalk = diffs
	}
	return &report, nil
}

func tableWalkSummary(name, from, fields, order string) string {
	return name + ` as (
			select count(*) as cnt,
			       coalesce(
			         md5(string_agg(
			           md5(concat_ws(E'\x1f', ` + fields + `)),
			           ','
			           order by ` + order + `
			         )),
			         md5('')
			       ) as digest
			from ` + from + `
		)`
}
