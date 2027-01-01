package onesource

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

const onceTable = "_repair"

// Waiting is a table whose rows wait for a build's own work.
type Waiting struct {
	Table string
	Rows  int64
}

// Behind gives the tables whose rows wait for a build's own work, such as what it does once for its
// release.
func Behind(ctx context.Context, db *pgx.Conn) (all []Waiting, err error) {
	const step = "the rows that wait for a build's own work"
	tables, err := column(ctx, db, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and (c.relname ~ '_owed$'
		or c.relname ~ '_repair$' and exists (select from pg_attribute a where a.attrelid = c.oid and a.attname = 'completed_at' and not a.attisdropped)
		or c.relname ~ '_block_state$' and exists (select from pg_attribute a where a.attrelid = c.oid and a.attname = 'owed_at' and not a.attisdropped)) order by 1`)
	if err != nil {
		return nil, Fail(step, err)
	}
	for _, table := range tables {
		open := ""
		switch {
		case strings.HasSuffix(table, onceTable):
			open = " where completed_at is null"
		case strings.HasSuffix(table, "_block_state"):
			open = " where owed_at is not null"
		}
		one := Waiting{Table: table}
		if err := db.QueryRow(ctx, `select count(*) from public.`+pgx.Identifier{table}.Sanitize()+open).Scan(&one.Rows); err != nil {
			return nil, Fail(step, err)
		}
		if one.Rows > 0 {
			all = append(all, one)
		}
	}
	return all, nil
}

const closeRepair = `
	update public.embedding_window_membership_repair set writers_drained_at = coalesce(writers_drained_at, clock_timestamp()), seed_kind = 4, after_id = null where id and completed_at is null;
	delete from public.embedding_window_membership_owed;
	update public.embedding_window_membership_repair set completed_at = clock_timestamp() where id and completed_at is null`

// CloseRepair ends the repair of the windows of the meanings on a clone of an older copy of production,
// where it would begin anew and work beside the later build alone. Production has ended it.
func CloseRepair(ctx context.Context, log *Log, db *pgx.Conn) error {
	done, left, err := rewritten(ctx, db)
	if err != nil {
		return Fail("the repair of the windows", err)
	}
	if done {
		return nil
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, closeRepair); return err }); err != nil {
		return Fail("closing the repair of the windows", err)
	}
	log.Say("the repair of the windows is closed by this program, since production has ended it", Count("windows", left))
	return nil
}
