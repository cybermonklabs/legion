package onesource

import (
	"context"
	_ "embed"
	"strings"

	"github.com/jackc/pgx/v5"
)

//go:embed faults.sql
var faultsSQL string

// Faults counts the rows that no longer equal their facts in the graph, and says for each column how many.
func Faults(ctx context.Context, log *Log, config *pgx.ConnConfig) (int64, error) {
	db, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return 0, Fail("connecting for the comparison", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, Fail("the comparison", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		return 0, Fail("the comparison", err)
	}
	var faults int64
	lines := 0
	for statement := range strings.SplitSeq(faultsSQL, ";\n") {
		rows, err := tx.Query(ctx, statement, pgx.QueryExecModeExec)
		if err != nil {
			return 0, Fail("the comparison", err)
		}
		var item, what string
		var of, differ int64
		if len(rows.FieldDescriptions()) == 0 {
			rows.Close()
		} else if _, err := pgx.ForEachRow(rows, []any{&item, &what, &of, &differ}, func() error {
			lines++
			faults += differ
			log.Say("compared with the graph", Name("item", Word(item)), Name("check", Word(what)), Count("of", of), Count("differ", differ))
			return nil
		}); err != nil {
			return 0, Fail("the comparison", err)
		}
		if err := rows.Err(); err != nil {
			return 0, Fail("the comparison", err)
		}
	}
	if lines == 0 {
		return 0, Refuse("the comparison compared nothing")
	}
	return faults, nil
}

// StillGoing counts the short answers that the copy itself holds. The scrub and the shift of the
// times change such a row and not its node, so a migration would stop on it.
func StillGoing(ctx context.Context, db *pgx.Conn) (rows int64, err error) {
	if err := db.QueryRow(ctx, `select count(*) from `+runsTable).Scan(&rows); err != nil {
		return 0, Fail("the short answers of the copy", err)
	}
	return rows, nil
}
