package store_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func pmReadOnlyPolicy(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `update projects set visibility='private' where key='ACME'`)
	request := storetest.Request(t, db)
	ctx := store.WithViewer(t.Context(), model.Viewer{Person: "reader", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA", "GAMMA"}})
	var visible int
	if err := request.Pool.QueryRow(ctx, `select count(*) from priority_members where issue_key='GAMMA-1'`).Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible != 1 {
		t.Fatal("the read policy did not admit the fixture")
	}
	for _, sql := range []string{
		`update priority_members set own=true where issue_key='GAMMA-1'`,
		`delete from priority_members where issue_key='GAMMA-1'`,
		`insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`,
		`insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-1',true,false) on conflict do nothing`,
		`insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-1',true,false) on conflict(priority_id,issue_key) do update set own=excluded.own`,
		`update priority_members set own=(select own from priority_members where issue_key='ACME-1') where issue_key='GAMMA-1'`,
		`delete from priority_members where issue_key='GAMMA-1' and exists(select from priority_members where issue_key='ACME-1')`,
	} {
		tag, err := request.Pool.Exec(ctx, sql)
		if err != nil && !isPGCode(err, "42501") {
			t.Fatal(err)
		}
		if err == nil && tag.RowsAffected() != 0 {
			t.Fatalf("a read permission became a write permission: %s", sql)
		}
		if base := pmBasePolicyOutcome(t, db, sql); base != pmOutcome(tag, err) {
			t.Fatalf("ordinary write differs from the base policy: %s head=%+v base=%+v", sql, pmOutcome(tag, err), base)
		}
	}
	rows, err := request.Pool.Query(ctx, `select own from priority_members where issue_key='GAMMA-1' for update`)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil || len(locked) != 0 {
		t.Fatalf("SELECT FOR UPDATE read writable rows=%v err=%v", locked, err)
	}
	if base := pmBasePolicyOutcome(t, db, `select own from priority_members where issue_key='GAMMA-1' for update`); base != (pmPolicyOutcome{}) {
		t.Fatalf("base SELECT FOR UPDATE=%+v", base)
	}
	for _, action := range []struct {
		sql                      string
		headRefused, baseRefused bool
	}{
		{`when matched then update set own=true`, true, false},
		{`when matched then delete`, true, false},
		{`when not matched then insert(priority_id,issue_key,own,inherited) values(s.priority_id,s.issue_key,true,false)`, false, true},
		{`when matched then update set own=true when not matched then insert(priority_id,issue_key,own,inherited) values(s.priority_id,s.issue_key,true,false)`, true, true},
	} {
		sql := `merge into priority_members m using (values ('chain','GAMMA-1')) s(priority_id,issue_key) on (m.priority_id,m.issue_key)=(s.priority_id,s.issue_key) ` + action.sql
		tag, err := request.Pool.Exec(ctx, sql)
		if action.headRefused {
			if !isPGCode(err, "42501") {
				t.Fatalf("MERGE expected 42501: %v", err)
			}
		} else if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("unmatched-only MERGE=%s %v", tag, err)
		}
		base := pmBasePolicyOutcome(t, db, sql)
		if action.baseRefused {
			if base.code != "42501" {
				t.Fatalf("base MERGE=%+v", base)
			}
		} else if base != (pmPolicyOutcome{}) {
			t.Fatalf("base MERGE changed rows: %+v", base)
		}
	}
	_, err = request.Pool.Exec(ctx, `insert into priority_members(priority_id,issue_key,own,inherited) select 'other',issue_key,own,inherited from priority_members where issue_key='GAMMA-1'`)
	if !isPGCode(err, "42501") {
		t.Fatalf("insert-select expected 42501: %v", err)
	}
	if base := pmBasePolicyOutcome(t, db, `insert into priority_members(priority_id,issue_key,own,inherited) select 'other',issue_key,own,inherited from priority_members where issue_key='GAMMA-1'`); base != (pmPolicyOutcome{}) {
		t.Fatalf("base insert-select=%+v", base)
	}
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	pmExec(t, db.Pool, `drop policy viewer_project on priority_members;
		create policy viewer_project on priority_members for all to public using ((select dispatch_viewer_open()) and cardinality(rule_projects)>0 and (select dispatch_viewer_project_keys()) @> rule_projects)`)
	tag, err := request.Pool.Exec(ctx, `update priority_members set own=true where issue_key='GAMMA-1'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("FOR ALL control did not enable the forbidden write: %s %v", tag, err)
	}
}

func pmHiddenAncestor(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `update projects set visibility='private' where key='ACME'`)
	request := storetest.Request(t, db)
	ctx := store.WithViewer(t.Context(), model.Viewer{Person: "outsider", Open: true, AnyPrivate: true, Sees: []string{"BETA", "GAMMA"}})
	var count int
	if err := request.Pool.QueryRow(ctx, `select count(*) from priority_members where issue_key='GAMMA-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("a hidden chain's membership reached its reader")
	}
	_, err := request.Pool.Exec(ctx, `select public.priority_members_copy()`)
	if !isPGCode(err, "0A000") {
		t.Fatalf("direct trigger call=%v, want 0A000", err)
	}
	judge := func() []string {
		rows, err := db.Pool.Query(t.Context(), `select proname::text from pg_proc where pronamespace='public'::regnamespace and prosecdef
			and prorettype in ('text'::regtype,'text[]'::regtype)
			and proname in ('priority_members_owe','issues_priority_members_owe','priority_tuples_priority_members_owe',
			 'priority_members_copy','priority_members_copy_key','priority_members_owed','priority_members_chain_projects','priority_copy_leak_control')`)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if got := judge(); len(got) != 0 {
		t.Fatalf("new definer returns a project: %v", got)
	}
	pmExec(t, db.Pool, `create function priority_copy_leak_control() returns text[] language sql security definer as $$ select array['ACME']::text[] $$`)
	if got := judge(); !slices.Contains(got, "priority_copy_leak_control") {
		t.Fatal("definer inventory missed its leaking control")
	}
}
