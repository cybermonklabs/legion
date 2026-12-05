package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// tableWalkRow is one row of a stored projection or of the walk it stores, as its census prints a
// difference: the row's fields after the side, as `name=value` pairs.
type tableWalkRow interface {
	censusFields() string
}

// tableWalkReport is the census of a stored projection, table, against the walk over its sources
// that it stores, taken in one read-only repeatable-read transaction so both sides read one
// snapshot (censusTableWalk). Each side holds one row per key, the table by its primary key and the
// walk by its group by, so two sides of which neither holds a row the other lacks hold the same
// rows, and both digests read them in the same order.
type tableWalkReport[R tableWalkRow] struct {
	table               string
	TableCount          int64
	WalkCount           int64
	TableDigest         string
	WalkDigest          string
	OnlyInTable         int64
	OnlyInWalk          int64
	ReportedOnlyInTable []R
	ReportedOnlyInWalk  []R
}

// Differences is the total number of disagreements in both directions.
func (r *tableWalkReport[R]) Differences() int64 {
	return r.OnlyInTable + r.OnlyInWalk
}

// Equal answers whether the table matches the walk: zero differences in either direction. That
// alone makes the two counts and the two digests equal; Write still prints both.
func (r *tableWalkReport[R]) Equal() bool {
	return r.Differences() == 0
}

// Write prints the census summary and up to reportedDifferences disagreements per direction.
func (r *tableWalkReport[R]) Write(w io.Writer) {
	fmt.Fprintf(w, "census: %s table=%s walk=%s table_md5=%s walk_md5=%s only_in_table=%s only_in_walk=%s\n",
		r.table, pgmigrate.Thousands(r.TableCount), pgmigrate.Thousands(r.WalkCount),
		r.TableDigest, r.WalkDigest,
		pgmigrate.Thousands(r.OnlyInTable), pgmigrate.Thousands(r.OnlyInWalk))
	r.writeDifferences(w, "only_in_table", r.OnlyInTable, r.ReportedOnlyInTable)
	r.writeDifferences(w, "only_in_walk", r.OnlyInWalk, r.ReportedOnlyInWalk)
	if r.Equal() {
		fmt.Fprintf(w, "census: %s ok\n", r.table)
	} else {
		fmt.Fprintf(w, "census: %s REFUSED (%s difference(s))\n", r.table, pgmigrate.Thousands(r.Differences()))
	}
}

// writeDifferences prints the differences found of one side, and how many more of that side's
// total it does not print.
func (r *tableWalkReport[R]) writeDifferences(w io.Writer, side string, total int64, found []R) {
	for _, d := range found {
		fmt.Fprintf(w, "census: %s %s %s\n", r.table, side, d.censusFields())
	}
	if total > int64(len(found)) {
		fmt.Fprintf(w, "census: %s and %s more %s not printed\n", r.table, pgmigrate.Thousands(total-int64(len(found))), side)
	}
}

// censusTableWalk takes the census of table against its walk on database, in one repeatable-read
// read-only transaction. terms is the `with` list that defines `tbl` and `walk`, each side's rows,
// and `only_tbl` and `only_walk`, the rows each side holds that the other does not hold with the
// same values; summary(name, from) writes the term name, a count and a digest of the term from, in
// one order. sample is the select list a difference's row is read with, in R's order, and order
// the order the report prints them in. The census counts the differences from those two terms and
// takes its samples from them, so the counts and the samples read one predicate.
func censusTableWalk[R tableWalkRow](ctx context.Context, database *store.Store, table, terms string, summary func(name, from string) string, sample, order string) (*tableWalkReport[R], error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin %s census transaction: %w", table, err)
	}
	defer tx.Rollback(ctx)
	report := tableWalkReport[R]{table: table}
	if err := tx.QueryRow(ctx, terms+`,
		`+summary("tbl_summary", "tbl")+`,
		`+summary("walk_summary", "walk")+`
		select (select cnt from tbl_summary),
		       (select digest from tbl_summary),
		       (select cnt from walk_summary),
		       (select digest from walk_summary),
		       (select count(*) from only_tbl),
		       (select count(*) from only_walk)
	`).Scan(
		&report.TableCount,
		&report.TableDigest,
		&report.WalkCount,
		&report.WalkDigest,
		&report.OnlyInTable,
		&report.OnlyInWalk,
	); err != nil {
		return nil, fmt.Errorf("read %s census summary: %w", table, err)
	}

	read := func(term string) ([]R, error) {
		rows, err := tx.Query(ctx, terms+`
		select `+sample+`
		from `+term+`
		order by `+order+`
		limit `+strconv.Itoa(reportedDifferences))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[R])
	}
	if report.OnlyInTable > 0 {
		diffs, err := read("only_tbl")
		if err != nil {
			return nil, fmt.Errorf("read %s only_in_table samples: %w", table, err)
		}
		report.ReportedOnlyInTable = diffs
	}
	if report.OnlyInWalk > 0 {
		diffs, err := read("only_walk")
		if err != nil {
			return nil, fmt.Errorf("read %s only_in_walk samples: %w", table, err)
		}
		report.ReportedOnlyInWalk = diffs
	}
	return &report, nil
}
