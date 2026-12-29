package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const copyConstraintsKept = copyScratchSchema + ".constraints"

// setConstraintsAside records and drops the constraints that would refuse a right row while the
// multiply writes. A row stored before a check that production added NOT VALID may break it: a
// restore loads that row, but Postgres refuses every later update of it, the time shift's too, and
// every insert of its replicas. A key into its own table names a row that another connection may
// not have written yet.
func setConstraintsAside(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `create table `+copyConstraintsKept+` as
		select format('alter table %s add constraint %I %s', conrelid::regclass, conname, pg_get_constraintdef(oid)) as definition,
		       format('alter table %s drop constraint %I', conrelid::regclass, conname) as removal
		from pg_constraint
		where (contype = 'c' and not convalidated or contype = 'f' and conrelid = confrelid)
			and conislocal and coninhcount = 0 and connamespace = 'public'::regnamespace`); err != nil {
		return fmt.Errorf("record the constraints the multiply sets aside: %w", err)
	}
	return runEach(ctx, tx, "removal")
}

// restoreConstraints adds them back as they were recorded, so Postgres checks every row of the copy
// against each of the keys.
func (mp *copyMultiplier) restoreConstraints(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepConstraints, "", 0, func(tx pgx.Tx) error {
		var kept bool
		if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", copyConstraintsKept).Scan(&kept); err != nil || !kept {
			return err
		}
		return runEach(ctx, tx, "definition")
	})
	return err
}

func runEach(ctx context.Context, tx pgx.Tx, column string) error {
	rows, err := tx.Query(ctx, "select "+column+" from "+copyConstraintsKept+" order by 1")
	if err != nil {
		return err
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}
