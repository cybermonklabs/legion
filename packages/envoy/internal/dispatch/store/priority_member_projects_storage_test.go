package store_test

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pmNoise(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "%x", sha256.Sum256([]byte(fmt.Sprint(i))))
	}
	return b.String()[:size]
}

func pmLongKeys(t *testing.T) {
	for _, row := range []struct {
		name, key string
		all       bool
	}{
		{"compressed", strings.Repeat("x", 550000), true}, {"external", pmNoise(2600), true}, {"inline", pmNoise(900), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := store.OpenBeforePriorityMemberProjectsForTest(t)
			baseTx := pmBegin(t, base)
			pmExec(t, baseTx, `set local default_toast_compression='lz4'`)
			pmExec(t, baseTx, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain',$1,true,false)`, row.key)
			if err := baseTx.Commit(t.Context()); err != nil {
				t.Fatalf("the base refused its long key: %v", err)
			}
			db := pmOpen(t)
			tx := pmBegin(t, db)
			pmExec(t, tx, `set local default_toast_compression='lz4'`)
			pmExec(t, tx, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain',$1,true,false)`, row.key)
			var all bool
			if err := tx.QueryRow(t.Context(), `select issue_key is null from priority_member_projects_owed`).Scan(&all); err != nil {
				t.Fatal(err)
			}
			if all != row.all {
				t.Fatalf("all keys owed=%t, want %t", all, row.all)
			}
			var toastLocks int
			if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks where pid=pg_backend_pid() and relation in (
				select reltoastrelid from pg_class where oid='priority_member_projects_owed'::regclass
				union select indexrelid from pg_index where indrelid=(select reltoastrelid from pg_class where oid='priority_member_projects_owed'::regclass))`).Scan(&toastLocks); err != nil {
				t.Fatal(err)
			}
			if toastLocks != 0 {
				t.Fatal("the owed insert touched its TOAST relation")
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			pmDrain(t, db)
			pmWant(t, db, row.key)
		})
	}
}

func pmLongCursor(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `truncate priority_members,priority_member_projects_owed`)
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited)
		select 'chain','a'||lpad(n::text,5,'0'),true,false from generate_series(1,499) n`)
	long := strings.Repeat("x", 550000)
	tx := pmBegin(t, db)
	pmExec(t, tx, `set local default_toast_compression='lz4'`)
	pmExec(t, tx, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain',$1,true,false),('chain','zzzz',true,false)`, long)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmExec(t, db.Pool, `alter table priority_members disable trigger priority_members_copy;
		update priority_members set rule_projects=array['ACME'];
		alter table priority_members enable trigger priority_members_copy;
		truncate priority_member_projects_owed; select priority_members_owe(null)`)
	n, err := db.DrainPriorityMemberProjects(t.Context())
	if err != nil || n != 500 {
		t.Fatalf("first page rewritten=%d err=%v", n, err)
	}
	var cursor string
	if err := db.Pool.QueryRow(t.Context(), `select cursor_issue from priority_member_projects_owed order by owed_at,id limit 1`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if cursor != long {
		t.Fatalf("cursor bytes=%d, want the 550000-byte 500th key", len(cursor))
	}
	n, err = db.DrainPriorityMemberProjects(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("last page rewritten=%d err=%v", n, err)
	}
	pmDrain(t, db)
	pmWant(t, db, long)
	pmExec(t, db.Pool, `alter table priority_member_projects_owed alter column cursor_priority set storage plain, alter column cursor_issue set storage plain;
		alter table priority_members disable trigger priority_members_copy;
		update priority_members set rule_projects=array['ACME'];
		alter table priority_members enable trigger priority_members_copy;
		select priority_members_owe(null)`)
	if _, err := db.DrainPriorityMemberProjects(t.Context()); !isPGCode(err, "54000") {
		t.Fatalf("plain cursor storage control did not refuse the legal long key: %v", err)
	}
}

func pmToastCount(t *testing.T, tx pgx.Tx, table string) int64 {
	t.Helper()
	var count int64
	if err := tx.QueryRow(t.Context(), `select coalesce(pg_stat_get_xact_blocks_fetched(reltoastrelid),0) from pg_class where oid=$1::regclass`, table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func pmToastUpdates(t *testing.T) {
	for _, row := range []struct {
		name, set string
		empty     bool
	}{
		{"other_column", "own=true", false}, {"other_key", "priority_id=priority_id", false},
		{"same_external", "issue_key=issue_key", true}, {"same_length", "issue_key=$2", true}, {"different_length", "issue_key=$2||'q'", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var fetched [2]int64
			for control := range 2 {
				db := pmOpen(t)
				key := pmNoise(2600)
				pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain',$1,true,false)`, key)
				pmCorrupt(t, db, key, []string{"ACME"})
				pmExec(t, db.Pool, `truncate priority_member_projects_owed`)
				var external bool
				if err := db.Pool.QueryRow(t.Context(), `select pg_column_toast_chunk_id(issue_key) is not null from priority_members where issue_key=$1`, key).Scan(&external); err != nil {
					t.Fatal(err)
				}
				if !external {
					t.Fatal("fixture key is not stored out of line")
				}
				if control == 1 {
					pmExec(t, db.Pool, `alter table priority_members disable trigger priority_members_copy; alter table priority_members disable trigger priority_members_copy_issue; alter table priority_members disable trigger priority_members_copy_priority; alter table priority_members disable trigger priority_members_owed_issue; alter table priority_members disable trigger priority_members_owed_priority`)
				}
				tx := pmBegin(t, db)
				pmExec(t, tx, `set local plan_cache_mode=force_custom_plan`)
				before := pmToastCount(t, tx, "priority_members")
				args := []any{key}
				if strings.Contains(row.set, "$2") {
					args = append(args, strings.Repeat("z", 2600))
				}
				pmExec(t, tx, `update priority_members set `+row.set+` where issue_key=$1`, args...)
				fetched[control] = pmToastCount(t, tx, "priority_members") - before
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if control == 0 {
					actualKey := key
					if row.name == "same_length" {
						actualKey = strings.Repeat("z", 2600)
					}
					if row.name == "different_length" {
						actualKey = strings.Repeat("z", 2600) + "q"
					}
					if row.empty {
						pmWant(t, db, actualKey)
						if pmPending(t, db) == 0 {
							t.Fatal("external key update owed nothing")
						}
					} else {
						pmWant(t, db, actualKey, "ACME")
						if pmPending(t, db) != 0 {
							t.Fatal("an unnamed external key was compared")
						}
					}
				}
			}
			if fetched[0] != fetched[1] {
				t.Fatalf("TOAST blocks fetched head=%d no-trigger=%d", fetched[0], fetched[1])
			}
		})
	}
}

func pmSourceToast(t *testing.T) {
	for _, operation := range []string{"tuple_changed", "tuple_kept", "issue_changed"} {
		t.Run(operation, func(t *testing.T) {
			var fetched [2]int64
			for control := range 2 {
				db := store.OpenMigratedForTest(t)
				pmSeed(t, db)
				key := pmNoise(2600)
				var sql, table string
				if operation == "issue_changed" {
					pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,created_by,rank) values ($1,'ACME',50,'Long source','{"kind":"user","id":"reader"}','a0')`, key)
					pmExec(t, db.Pool, `delete from issue_resolved where issue_key=$1`, key)
					table = "issues"
					sql = `update issues set key=$2 where key=$1`
				} else {
					pmExec(t, db.Pool, `insert into priority_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('issue',$1,'advances','priority','chain',now(),'{}',0)`, key)
					table = "priority_tuples"
					sql = `update priority_tuples set from_id=$2 where from_id=$1`
					if operation == "tuple_kept" {
						sql = `update priority_tuples set from_id=from_id where from_id=$1`
					}
				}
				pmExec(t, db.Pool, `truncate priority_member_projects_owed`)
				if control == 1 {
					for _, name := range []string{"issues_priority_members_project", "issues_priority_members_key", "issues_priority_members_deleted", "issues_priority_members_truncated", "issues_priority_members_inserted"} {
						pmExec(t, db.Pool, `alter table issues disable trigger `+name)
					}
					for _, name := range []string{"priority_tuples_priority_members_changed", "priority_tuples_priority_members_deleted", "priority_tuples_priority_members_truncated"} {
						pmExec(t, db.Pool, `alter table priority_tuples disable trigger `+name)
					}
				}
				tx := pmBegin(t, db)
				pmExec(t, tx, `set local plan_cache_mode=force_custom_plan`)
				before := pmToastCount(t, tx, table)
				args := []any{key}
				if strings.Contains(sql, "$2") {
					args = append(args, pmNoise(2599)+"z")
				}
				pmExec(t, tx, sql, args...)
				fetched[control] = pmToastCount(t, tx, table) - before
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if control == 0 && pmPending(t, db) == 0 {
					t.Fatal("source trigger lost the external key's debt")
				}
			}
			if fetched[0] != fetched[1] {
				t.Fatalf("source TOAST fetches head=%d control=%d", fetched[0], fetched[1])
			}
		})
	}
}

func pmWiderDelete(t *testing.T) {
	head := pmOpen(t)
	base := store.OpenBeforePriorityMemberProjectsForTest(t)
	pmSeed(t, base)
	priority := pmNoise(1950)
	for _, db := range []*store.Store{base, head} {
		pmExec(t, db.Pool, `insert into projects(key,name,default_assignee) select 'P'||lpad(n::text,9,'0'),'Wide chain '||n,'owner@example.com' from generate_series(1,33)n;
			insert into issues(key,project_key,number,title,parent_key,created_by,rank)
			select 'WIDE-'||n,'P'||lpad(n::text,9,'0'),1,'Wide chain',
				case when n>1 then 'WIDE-'||(n-1) end,'{"kind":"user","id":"reader"}'::jsonb,'a0'
			from generate_series(1,33)n order by n`)
		pmExec(t, db.Pool, `insert into priority_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
			values ('issue','WIDE-1','advances','priority',$1,now(),'{}',0)`, priority)
		pmExec(t, db.Pool, `delete from priority_members where priority_id=$1`, priority)
		pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ($1,'WIDE-33',false,true)`, priority)
	}
	pmDrain(t, head)
	var baseExternal, headExternal bool
	for i, db := range []*store.Store{base, head} {
		var external bool
		if err := db.Pool.QueryRow(t.Context(), `select pg_column_toast_chunk_id(priority_id) is not null from priority_members where priority_id=$1`, priority).Scan(&external); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			baseExternal = external
		} else {
			headExternal = external
		}
	}
	if baseExternal || !headExternal {
		t.Fatalf("fixture key storage: base_external=%t head_external=%t", baseExternal, headExternal)
	}
	for _, db := range []*store.Store{base, head} {
		tx := pmBegin(t, db)
		tag := pmExec(t, tx, `delete from priority_members where priority_id=$1`, priority)
		if tag.RowsAffected() != 1 {
			t.Fatalf("delete changed %d rows", tag.RowsAffected())
		}
		var sourceLocks int
		if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks where pid=pg_backend_pid() and relation in ('issues'::regclass,'priority_tuples'::regclass)`).Scan(&sourceLocks); err != nil {
			t.Fatal(err)
		}
		if sourceLocks != 0 {
			t.Fatal("deleting a wider row read a chain")
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := pmDrain(t, head); n != 0 {
		t.Fatalf("delete left %d copies to repair", n)
	}
}

func pmMigrationBoundaries(t *testing.T) {
	db := store.OpenEmptyTestStore(t)
	if err := db.MigrateThrough(t.Context(), 20261212195500); err != nil {
		t.Fatal(err)
	}
	pmSeed(t, db)
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`)
	pmExec(t, db.Pool, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
	if pmPending(t, db) == 0 {
		t.Fatal("pre-copy issue change was not owed")
	}
	if err := db.MigrateThrough(t.Context(), 20261212195501); err != nil {
		t.Fatal(err)
	}
	pmExec(t, db.Pool, `update priority_tuples set asserted=false where from_id='ACME-1'; delete from issue_resolved where issue_key='GAMMA-2'; update issues set key='RENAMED-2' where key='GAMMA-2'`)
	if err := db.MigrateThrough(t.Context(), 20261212195502); err != nil {
		t.Fatal(err)
	}
	pmDrain(t, db)
	pmWant(t, db, "GAMMA-2")
	pmAdvance(t, db, "ACME-1", true)
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
	if err := db.MigrateThrough(t.Context(), 20261212195503); err != nil {
		t.Fatal(err)
	}
	var done bool
	if err := db.Pool.QueryRow(t.Context(), `select done from priority_member_projects_fill`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("copy progress started done")
	}
	pmDrain(t, db)
	pmExec(t, db.Pool, `alter table issues disable trigger issues_priority_members_project`)
	pmExec(t, db.Pool, `update issues set project_key='BETA',number=9 where key='ACME-1'`)
	pmExec(t, db.Pool, `alter table issues enable trigger issues_priority_members_project`)
	pmDrain(t, db)
	var expected []string
	if err := db.Pool.QueryRow(t.Context(), `select priority_members_chain_projects('chain','GAMMA-1')`).Scan(&expected); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(pmCopy(t, db, "GAMMA-1"), expected) {
		t.Fatal("missing project trigger control unexpectedly repaired its chain")
	}
}

func pmTriggerCoverage(t *testing.T) {
	db := pmOpen(t)
	wanted := map[string]string{
		"issues_priority_members_insert": "INSERT", "issues_priority_members_parent": "UPDATE OF parent_key",
		"issues_priority_members_project": "UPDATE OF project_key", "issues_priority_members_key": "UPDATE OF key",
		"issues_priority_members_deleted": "DELETE", "issues_priority_members_truncated": "TRUNCATE", "issues_priority_members_inserted": "INSERT",
		"priority_tuples_priority_members": "INSERT", "priority_tuples_priority_members_changed": "UPDATE OF",
		"priority_tuples_priority_members_deleted": "DELETE", "priority_tuples_priority_members_truncated": "TRUNCATE",
	}
	judge := func() []string {
		rows, err := db.Pool.Query(t.Context(), `select tgname::text,pg_get_triggerdef(oid) from pg_trigger where not tgisinternal and tgenabled<>'D' and tgrelid in ('issues'::regclass,'priority_tuples'::regclass)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[string]string{}
		for rows.Next() {
			var name, def string
			if err := rows.Scan(&name, &def); err != nil {
				t.Fatal(err)
			}
			found[name] = def
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		var missing []string
		for name, event := range wanted {
			if !strings.Contains(found[name], event) {
				missing = append(missing, name)
			}
		}
		return missing
	}
	if missing := judge(); len(missing) > 0 {
		t.Fatal(missing)
	}
	pmExec(t, db.Pool, `drop trigger priority_tuples_priority_members_deleted on priority_tuples`)
	if missing := judge(); !slices.Contains(missing, "priority_tuples_priority_members_deleted") {
		t.Fatal("inventory did not name deleted-tuple control")
	}
}

func pmCopyWithoutColumns(t *testing.T) {
	base := store.OpenBeforePriorityMemberProjectsForTest(t)
	conn, err := base.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input := "copy-p\tcopy-i\tt\tf\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\n"
	tag, err := conn.Conn().PgConn().CopyFrom(t.Context(), strings.NewReader(input), `copy priority_members from stdin`)
	conn.Release()
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the current base's columnless copy=%s %v", tag, err)
	}
	db := pmOpen(t)
	conn, err = db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Conn().PgConn().CopyFrom(t.Context(), strings.NewReader(input), `copy priority_members from stdin`)
	conn.Release()
	if !isPGCode(err, "22P04") {
		t.Fatalf("columnless current-base input: %v, want missing rule_projects", err)
	}
	for _, database := range []*store.Store{base, db} {
		tag := pmExec(t, database.Pool, `insert into priority_members values ('copy-p','copy-j',true,false)`)
		if tag.RowsAffected() != 1 {
			t.Fatalf("short INSERT wrote %d rows", tag.RowsAffected())
		}
	}
}
