package api

import "context"

func addKept(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "insert into kept_rows (key) values ($1)", key)
	return keepGate(err)
}

func dropKept(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "delete from kept_rows where key = $1", key)
	return keepGate(err)
}

func strayKept(ctx context.Context, key string) error {
	if _, err := rowPool.Exec(ctx, "insert into kept_rows (key) values ($1)", key); err != nil {
		return err
	}
	_, err := rowPool.Exec(ctx, "truncate kept_rows")
	return keepGate(err)
}

func dropAsk(ctx context.Context, id string) error {
	_, err := rowPool.Exec(ctx, "delete from asks where id = $1", id)
	return err
}

func keepGate(err error) error { return err }

var sweptTables = []string{"kept_rows"}

func sweepKept(ctx context.Context) error {
	for _, table := range sweptTables {
		if _, err := rowPool.Exec(ctx, "delete from "+table); err != nil {
			return err
		}
	}
	return nil
}

func sweepAny(ctx context.Context, table string) error {
	_, err := rowPool.Exec(ctx, "delete from "+table+" where key = $1", "")
	return err
}

func writeOtherDatabases(ctx context.Context, table string) {
	rowPool.Exec(ctx, "truncate table asks.timeline_changes sync")
	rowPool.Exec(ctx, "truncate table asks."+table+" sync")
	rowPool.Exec(ctx, "truncate table kept_rows.timeline_changes sync")
	rowPool.Exec(ctx, "truncate table kept_rows."+table+" sync")
	rowPool.Exec(ctx, "insert into kept_rows.git_merges (key) values ($1)", "")
	rowPool.Exec(ctx, "insert into kept_rows."+table+" (key) values ($1)", "")
	rowPool.Exec(ctx, `truncate table "asks".timeline_changes sync`)
	rowPool.Exec(ctx, `truncate table "kept_rows".timeline_changes sync`)
	rowPool.Exec(ctx, `insert into "kept_rows".git_merges (key) values ($1)`, "")
}

func writeClaimedTables(ctx context.Context, id string) {
	rowPool.Exec(ctx, "truncate table public.asks")
	rowPool.Exec(ctx, `truncate "asks"`)
	rowPool.Exec(ctx, `truncate table "public"."asks"`)
	rowPool.Exec(ctx, "delete from only asks where id = $1", id)
	rowPool.Exec(ctx, "truncate kept_rows, asks")
	rowPool.Exec(ctx, "insert into public.kept_rows (key) values ($1)", id)
	rowPool.Exec(ctx, `insert into "kept_rows" (key) values ($1)`, id)
	rowPool.Exec(ctx, `insert into "public"."kept_rows" (key) values ($1)`, id)
}
