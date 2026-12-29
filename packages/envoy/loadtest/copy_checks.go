package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const copyChecksKept = copyScratchSchema + ".checks"

// dropUnvalidatedChecks records and drops each check constraint that production added NOT VALID. A
// row stored before such a constraint may break it: a restore loads that row, but Postgres refuses
// every later update of it, the time shift's too, and every insert of its replicas.
func dropUnvalidatedChecks(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `create table `+copyChecksKept+` as
		select format('alter table %s add constraint %I %s', conrelid::regclass, conname, pg_get_constraintdef(oid)) as definition,
		       format('alter table %s drop constraint %I', conrelid::regclass, conname) as removal
		from pg_constraint
		where contype = 'c' and not convalidated and conislocal and coninhcount = 0 and connamespace = 'public'::regnamespace`); err != nil {
		return fmt.Errorf("record the unvalidated checks: %w", err)
	}
	return runEach(ctx, tx, "removal")
}

func (mp *copyMultiplier) restoreChecks(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepChecks, "", 0, func(tx pgx.Tx) error {
		var kept bool
		if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", copyChecksKept).Scan(&kept); err != nil || !kept {
			return err
		}
		return runEach(ctx, tx, "definition")
	})
	return err
}

func runEach(ctx context.Context, tx pgx.Tx, column string) error {
	rows, err := tx.Query(ctx, "select "+column+" from "+copyChecksKept+" order by 1")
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
