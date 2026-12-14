package storetest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CheckRow compares a row with its Go mirror. Clause, when set, gives the expected answer for
// a row decided by a clause that has no Go mirror. Listed, when set, gives the expected answer for
// a row that the kind table lists as a case no Go code mirrors, with its reason. The Go answer is
// still logged in both cases; a row sets at most one of them.
type CheckRow struct {
	Name   string
	Values map[string]any
	Go     bool
	Clause *bool
	Listed *bool
}

// StringCheckRows makes one row of column for each value, its Go answer what accepts says.
func StringCheckRows(column string, accepts func(string) bool, values ...string) []CheckRow {
	rows := make([]CheckRow, 0, len(values))
	for _, value := range values {
		rows = append(rows, CheckRow{Name: strconv.Quote(value), Values: map[string]any{column: value}, Go: accepts(value)})
	}
	return rows
}

// HoldCheckRows exercises the named CHECK from db without requiring the real table's other
// columns, constraints or related rows. Neither the probe table nor its rows are committed.
func HoldCheckRows(t testing.TB, db *store.Store, constraint string, rows []CheckRow) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("check %s: begin: %v", constraint, err)
	}
	defer func() {
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("check %s: roll back probe table: %v", constraint, err)
		}
	}()

	var definition string
	var columns, types []string
	err = tx.QueryRow(ctx, `
		select pg_get_constraintdef(c.oid),
		       array_agg(a.attname::text order by k.pos),
		       array_agg(format_type(a.atttypid, a.atttypmod) order by k.pos)
		from pg_constraint c
		cross join lateral unnest(c.conkey) with ordinality k(attnum, pos)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum
		where c.oid = (
			select oid from pg_constraint
			where contype = 'c' and connamespace = 'public'::regnamespace
			  and conname = case when strpos($1, '.') > 0 then split_part($1, '.', 2) else $1 end
			  and case when strpos($1, '.') > 0
			           then conrelid = to_regclass('public.' || split_part($1, '.', 1))
			           else coninhcount = 0 end
		)
		group by c.oid
	`, constraint).Scan(&definition, &columns, &types)
	if err != nil {
		t.Fatalf("check %s: read constraint: %v", constraint, err)
	}
	if len(columns) == 0 {
		t.Fatalf("check %s: no column references", constraint)
	}

	// A table-qualified identifier names the constraint of one table; the probe's own constraint
	// takes the bare name, since a dotted one would pass PostgreSQL's 63-byte identifier limit.
	name := constraint
	if _, bare, qualified := strings.Cut(constraint, "."); qualified {
		name = bare
	}
	fields, quoted, params := make([]string, len(columns)+1), make([]string, len(columns)), make([]string, len(columns))
	for i, column := range columns {
		quoted[i] = pgx.Identifier{column}.Sanitize()
		fields[i] = quoted[i] + " " + types[i]
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	fields[len(columns)] = "constraint " + pgx.Identifier{name}.Sanitize() + " " + strings.TrimSuffix(definition, " NOT VALID")
	if _, err := tx.Exec(ctx, "create temporary table check_row_probe ("+strings.Join(fields, ", ")+")"); err != nil {
		t.Fatalf("check %s: create probe table: %v", constraint, err)
	}
	insert := "insert into pg_temp.check_row_probe (" + strings.Join(quoted, ", ") + ") values (" + strings.Join(params, ", ") + ")"
	values := make([]any, len(columns))
	for _, row := range rows {
		if len(row.Values) != len(columns) {
			t.Fatalf("check %s %s: want values for %v, got %v", constraint, row.Name, columns, row.Values)
		}
		for i, column := range columns {
			value, ok := row.Values[column]
			if !ok {
				t.Fatalf("check %s %s: no value for %s", constraint, row.Name, column)
			}
			values[i] = value
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("check %s %s: savepoint: %v", constraint, row.Name, err)
		}
		_, insertErr := savepoint.Exec(ctx, insert, values...)
		if err := savepoint.Rollback(ctx); err != nil {
			t.Fatalf("check %s %s: roll back savepoint: %v", constraint, row.Name, err)
		}
		accepted := insertErr == nil
		if !accepted {
			var pgErr *pgconn.PgError
			if !errors.As(insertErr, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != name {
				t.Fatalf("check %s %s: unexpected insert error: %v", constraint, row.Name, insertErr)
			}
		}
		want := row.Go
		switch {
		case row.Clause != nil && row.Listed != nil:
			t.Fatalf("check %s %s: a row is decided by a clause or listed, not both", constraint, row.Name)
		case row.Clause != nil:
			want = *row.Clause
			t.Logf("check %s %s: postgres=%s clause=%s go=%s", constraint, row.Name, checkAnswer(accepted), checkAnswer(want), checkAnswer(row.Go))
		case row.Listed != nil:
			want = *row.Listed
			t.Logf("check %s %s: postgres=%s listed=%s go=%s", constraint, row.Name, checkAnswer(accepted), checkAnswer(want), checkAnswer(row.Go))
		default:
			t.Logf("check %s %s: postgres=%s go=%s", constraint, row.Name, checkAnswer(accepted), checkAnswer(row.Go))
		}
		if accepted != want {
			t.Errorf("check %s %s disagrees: postgres=%s want=%s", constraint, row.Name, checkAnswer(accepted), checkAnswer(want))
		}
	}
}

func checkAnswer(accepted bool) string {
	if accepted {
		return "accepted"
	}
	return "refused"
}
