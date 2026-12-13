package store_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func pmOwedIndexWait(t *testing.T) {
	for _, write := range []struct{ name, sql string }{
		{"member", `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`},
		{"source", `update issues set project_key='ACME',number=9 where key='BETA-1'`},
		{"recompute", `select priority_members_recompute(array['GAMMA-1'])`},
	} {
		for _, timeout := range []bool{false, true} {
			t.Run(write.name+map[bool]string{false: "/wait", true: "/timeout"}[timeout], func(t *testing.T) {
				db := pmOpen(t)
				holder := pmBegin(t, db)
				pmExec(t, holder, `create index priority_debt_builder_control on priority_member_projects_owed(owed_at)`)
				writer := pmBegin(t, db)
				if timeout {
					pmExec(t, writer, `set local lock_timeout='100ms'`)
					if _, err := writer.Exec(t.Context(), write.sql); !isPGCode(err, "55P03") {
						t.Fatalf("owed-table timeout=%v", err)
					}
					_ = writer.Rollback(t.Context())
					if pmPending(t, db) != 0 {
						t.Fatal("failed write left debt")
					}
					if err := holder.Rollback(t.Context()); err != nil {
						t.Fatal(err)
					}
					return
				}
				pid := backendPID(t, t.Context(), writer)
				done := pmRun(t, func() error {
					_, err := writer.Exec(t.Context(), write.sql)
					if err != nil {
						return err
					}
					return writer.Commit(t.Context())
				})
				if _, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
					t.Fatal("owed insert did not wait behind its index build")
				}
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				pmReceive(t, done)
				if pmPending(t, db) == 0 {
					t.Fatal("committed write lost its debt")
				}
				pmDrain(t, db)
			})
		}
	}
	t.Run("a_waiting_index_builder_keeps_its_place", func(t *testing.T) {
		db := pmOpen(t)
		first := pmBegin(t, db)
		pmExec(t, first, `select priority_members_owe('first')`)
		builder := pmBegin(t, db)
		builderPID := backendPID(t, t.Context(), builder)
		built := pmRun(t, func() error {
			_, err := builder.Exec(t.Context(), `create index priority_debt_queued_control on priority_member_projects_owed(owed_at)`)
			if err != nil {
				return err
			}
			return builder.Commit(t.Context())
		})
		if _, early := storetest.WaitForQueuedBehind(t, first, builderPID, built); early {
			t.Fatal("index builder did not queue")
		}
		writer := pmBegin(t, db)
		pid := backendPID(t, t.Context(), writer)
		done := pmRun(t, func() error {
			_, err := writer.Exec(t.Context(), `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`)
			if err != nil {
				return err
			}
			return writer.Commit(t.Context())
		})
		pmWaitPID(t, db, pid, builderPID, done)
		if err := first.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		pmReceive(t, built)
		pmReceive(t, done)
		pmDrain(t, db)
	})
	t.Run("the_member_and_its_debt_roll_back_together", func(t *testing.T) {
		db := pmOpen(t)
		tx := pmBegin(t, db)
		pmExec(t, tx, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if pmPending(t, db) != 0 {
			t.Fatal("rollback kept an owed key")
		}
		var count int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from priority_members where issue_key='GAMMA-2'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("rollback kept its member")
		}
	})
	t.Run("an_owed_insert_meets_a_real_deadlock", pmOwedInsertDeadlock)
}

// The sampler's catalog-index locks must not become part of the writer's lock set.
func pmRelationLocks(t *testing.T, db *store.Store, pid uint32) []string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select distinct n.nspname||'.'||c.relname||' '||l.mode
		from pg_locks l join pg_class c on c.oid=l.relation join pg_namespace n on n.oid=c.relnamespace
		where l.pid=$1 and l.granted order by 1`, pid)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return locks
}

func pmOwedLockSet(t *testing.T) {
	for _, write := range []struct {
		name, sql string
		args      []any
	}{
		{"member", `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`, nil},
		{"external_member", `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain',$1,true,false)`, []any{pmNoise(2600)}},
		{"key", `update priority_members set issue_key='GAMMA-2' where issue_key='GAMMA-1'`, nil},
		{"source", `update issues set project_key='ACME',number=9 where key='BETA-1'`, nil},
		{"recompute", `select priority_members_recompute(array['GAMMA-1'])`, nil},
	} {
		t.Run(write.name, func(t *testing.T) {
			db := pmOpen(t)
			var actual, control []string
			for side := range 2 {
				if side == 1 {
					pmExec(t, db.Pool, `create or replace function public.priority_members_owe(p_key text) returns void language plpgsql security definer set search_path=pg_catalog,public set plan_cache_mode=force_generic_plan as $$begin return;end $$`)
				}
				tx := pmBegin(t, db)
				pid := backendPID(t, t.Context(), tx)
				pmExec(t, tx, write.sql, write.args...)
				pmExec(t, tx, `set constraints all immediate`)
				locks := pmRelationLocks(t, db, pid)
				if side == 0 {
					actual = locks
				} else {
					control = locks
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			want := append(slices.Clone(control), "public.priority_member_projects_owed RowExclusiveLock")
			slices.Sort(want)
			if !slices.Equal(actual, want) {
				t.Fatalf("owed insert relation locks:\nhead=%v\ncontrol plus owed ROW EXCLUSIVE=%v", actual, want)
			}
			var indexed, identity, sequence bool
			if err := db.Pool.QueryRow(t.Context(), `select
				exists(select from pg_index where indrelid='priority_member_projects_owed'::regclass),
				exists(select from pg_attribute where attrelid='priority_member_projects_owed'::regclass and attidentity<>''),
				exists(select from pg_attrdef where adrelid='priority_member_projects_owed'::regclass and pg_get_expr(adbin,adrelid) like '%nextval%')`).Scan(&indexed, &identity, &sequence); err != nil {
				t.Fatal(err)
			}
			if indexed || identity || sequence {
				t.Fatal("owed insert acquired an index or sequence dependency")
			}
		})
	}
}
