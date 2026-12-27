package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LeaveRowKeysEmpty gives database the state of a release's first minute: every row that the test writes from here on has
// empty key columns, as a row that the build before the migrations stored, and the key fill is paused. Call it before the
// first write. The old build's own writes during a release do get keys, since the triggers that are off here stamp them.
func LeaveRowKeysEmpty(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			do $$
			declare
				stamp record;
				stamps integer := 0;
			begin
				for stamp in
					select tgrelid::regclass as relation, tgname from pg_trigger
					where starts_with(tgname::text, 'zz_row_security') and not tgisinternal
				loop
					execute format('alter table %s disable trigger %I', stamp.relation, stamp.tgname);
					stamps := stamps + 1;
				end loop;
				if stamps = 0 then
					raise exception 'no trigger stamps the key of a row';
				end if;
			end
			$$`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update key_fill_control set paused = true`)
		return err
	}); err != nil {
		t.Fatalf("leave the keys of later rows empty: %v", err)
	}
	t.Cleanup(func() {
		var keyed int
		if err := database.Pool.QueryRow(ctx, `select count(subject_project) from events`).Scan(&keyed); err != nil {
			t.Errorf("read whether an event got a key: %v", err)
		} else if keyed != 0 {
			t.Errorf("%d events got a key, so the test did not run on rows with empty keys", keyed)
		}
	})
}
