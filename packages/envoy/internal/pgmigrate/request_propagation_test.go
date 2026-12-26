package pgmigrate

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestRequestTimeoutPropagationHandlers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, handlers string
		want           bool
	}{
		{"ordinary", "", true},
		{"irrelevant", "exception when unique_violation then null;", true},
		{"irrelevant_category", "exception when integrity_constraint_violation then null;", true},
		{"lock_rethrow", "exception when lock_not_available then raise;", true},
		{"cancel_rethrow", "exception when query_canceled then raise;", true},
		{"others_rethrow", "exception when others then raise;", true},
		{"both_rethrow", "exception when lock_not_available or query_canceled then raise;", true},
		{"lock_caught", "exception when lock_not_available then null;", false},
		{"cancel_caught", "exception when query_canceled then null;", false},
		{"others_catches_lock", "exception when others then null;", false},
		{"fresh_raise", "exception when lock_not_available then raise exception 'replacement' using errcode='55P03';", false},
		{"work_before_raise", "exception when lock_not_available then perform 1; raise;", false},
		{"work_after_raise", "exception when lock_not_available then raise; perform 1;", false},
		{"nested_raise", "exception when lock_not_available then begin raise; end;", false},
		{"lock_category", "exception when object_not_in_prerequisite_state then null;", false},
		{"cancel_category", "exception when operator_intervention then null;", false},
		{"raw_lock", "exception when sqlstate '55P03' then null;", false},
		{"raw_cancel", "exception when sqlstate '57014' then null;", false},
		{"raw_lock_category", "exception when sqlstate '55000' then null;", false},
		{"raw_cancel_category", "exception when sqlstate '57000' then null;", false},
		{"raw_zero_unresolved", "exception when sqlstate '00000' then raise;", false},
		{"raw_irrelevant", "exception when sqlstate '23505' then null;", true},
		{"raw_category_rethrow", "exception when sqlstate '55000' or sqlstate '57000' then raise;", true},
		{"first_lock_rethrows", "exception when lock_not_available then raise; when others then null;", true},
		{"first_lock_swallows", "exception when lock_not_available then null; when others then raise;", false},
		{"others_does_not_catch_cancel", "exception when others then raise; when query_canceled then null;", false},
		{"cancel_before_category", "exception when query_canceled then raise; when operator_intervention then null;", true},
		{"category_before_cancel", "exception when operator_intervention then null; when query_canceled then raise;", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(context.Background(), nil,
				"do $$ begin perform 1 from source; "+tc.handlers+" end $$", 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			_, request, found := matchStatementLock(statements, "source", "AccessShareLock")
			if !found || request.TimeoutEscapes != tc.want {
				t.Fatalf("source request = %+v, found=%t; want timeout escape=%t", request, found, tc.want)
			}
		})
	}
}

func TestRequestTimeoutPropagationBlockBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       []bool
	}{
		{"nested_catch_then_later", "begin perform 1 from caught; exception when lock_not_available then null; end; perform 1 from later;", []bool{false, true}},
		{"outer_catch", "begin perform 1 from caught; exception when lock_not_available then raise; end; perform 1 from later; exception when query_canceled then null;", []bool{false, false}},
		{"handler_action_escapes_own_handler", "perform 1 from caught; exception when lock_not_available then perform 1 from later;", []bool{false, true}},
		{"declaration_outside_own_handler", "declare n integer := (select 1 from caught); begin perform 1 from later; exception when lock_not_available then null; end;", []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(context.Background(), nil, "do $$ begin "+tc.body+" end $$", 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			var got []bool
			for _, relation := range []string{"caught", "later"} {
				_, request, found := matchStatementLock(statements, relation, "AccessShareLock")
				if !found {
					t.Fatalf("no %s request: %+v", relation, statements)
				}
				got = append(got, request.TimeoutEscapes)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("timeout escape = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequestTimeoutPropagationRejectsUnresolvedConditions(t *testing.T) {
	t.Parallel()
	for _, value := range []any{nil, []any{}, []any{nil},
		[]any{map[string]any{"PLpgSQL_condition": map[string]any{"condname": ""}}},
		[]any{map[string]any{"PLpgSQL_condition": map[string]any{"condname": 55}}},
		[]any{map[string]any{"PLpgSQL_condition": map[string]any{"condname": "00000"}}},
	} {
		if _, resolved := handlerMatches(value, timeoutConditions[0]); resolved {
			t.Errorf("unresolved condition %+v was treated as known", value)
		}
	}
}

func TestRequestTimeoutPropagationNormalizationVeto(t *testing.T) {
	t.Parallel()
	request := RelationLockRequest{Relation: "source", Mode: "AccessShareLock", Timeout: EffectiveLockTimeout{Known: true, Duration: 100 * time.Millisecond}, TimeoutEscapes: true}
	for _, tc := range []struct {
		name string
		edit func(*RelationLockRequest)
		want bool
	}{
		{"same", func(*RelationLockRequest) {}, true},
		{"unproved", func(r *RelationLockRequest) { r.TimeoutEscapes = false }, false},
		{"conflicting_bound", func(r *RelationLockRequest) { r.Timeout.Duration = 300 * time.Millisecond }, false},
		{"unknown_bound", func(r *RelationLockRequest) { r.Timeout.Known = false }, false},
		{"inactive_unproved", func(r *RelationLockRequest) { r.Inactive, r.TimeoutEscapes = true, false }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := request
			tc.edit(&other)
			for _, requests := range [][]RelationLockRequest{{request, other}, {other, request}} {
				statement := StatementLock{Requests: requests}
				normalizeStatementLock(&statement)
				if len(statement.Requests) != 1 || statement.Requests[0].TimeoutEscapes != tc.want {
					t.Fatalf("normalized requests = %+v, want timeout escape=%t", statement.Requests, tc.want)
				}
			}
		})
	}
	statement := StatementLock{Requests: []RelationLockRequest{{Relation: "source", Mode: "AccessShareLock"}}}
	normalizeStatementLock(&statement)
	if statement.Requests[0].TimeoutEscapes {
		t.Error("missing metadata became proved")
	}
}

func TestRequestTimeoutPropagationThroughCallsDefaultsAndTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer); create table sink(id integer);
		create function leaf() returns integer language plpgsql as $$ begin perform 1 from sink; return 1; end $$;
		create function sql_leaf() returns integer language sql as $$ select leaf() $$;
		create function catches() returns integer language plpgsql as $$ begin return leaf(); exception when query_canceled then return 0; end $$;
		create function with_default(n integer default leaf()) returns integer language sql as $$ select n $$;
		create function triggered() returns trigger language plpgsql as $$ begin perform leaf(); return new; end $$;
		create trigger source_trigger after insert on source for each row execute function triggered();
		create table default_source(id integer default leaf());
		create function descend() returns integer language plpgsql as $$
		begin perform 1 from sink; begin perform descend(); exception when lock_not_available then null; end; return 1; end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      bool
	}{
		{"sql_call", "select sql_leaf()", true},
		{"callee_catches", "select catches()", false},
		{"caller_catches", "do $$ begin perform sql_leaf(); exception when lock_not_available then null; end $$", false},
		{"argument_default", "select with_default()", true},
		{"caught_argument_default", "do $$ begin perform with_default(); exception when query_canceled then null; end $$", false},
		{"column_default", "insert into default_source default values", true},
		{"caught_column_default", "do $$ begin insert into default_source default values; exception when lock_not_available then null; end $$", false},
		{"trigger", "insert into source values(1)", true},
		{"caught_trigger", "do $$ begin insert into source values(1); exception when query_canceled then null; end $$", false},
		{"same_callee_both_contexts", "do $$ begin perform leaf(); begin perform leaf(); exception when lock_not_available then null; end; end $$", false},
		{"recursive_catching_context", "select descend()", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			_, request, found := matchStatementLock(statements, "sink", "AccessShareLock")
			if !found || request.TimeoutEscapes != tc.want {
				t.Fatalf("sink request = %+v, found=%t; want timeout escape=%t", request, found, tc.want)
			}
		})
	}
}

func TestRequestTimeoutPropagationOpaqueCodeVetoesMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, "create table source(id integer)"); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"select * from source; do $$ begin execute 'select 1'; end $$; set local lock_timeout='100ms'; select * from source",
		"savepoint before_opaque; do $$ begin execute 'select 1'; end $$; rollback to before_opaque; set local lock_timeout='100ms'; select * from source",
		"do $$ begin perform 1 from source; exception when not_a_condition then null; end $$; set local lock_timeout='100ms'; select * from source",
		"do $$ declare c refcursor; begin open c for execute 'select 1'; end $$; set local lock_timeout='100ms'; select * from source",
	} {
		statements, err := StatementLocks(ctx, conn, sql, 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, statement := range statements {
			for _, request := range statement.Requests {
				found = true
				if request.TimeoutEscapes {
					t.Fatalf("opaque code left a proved request: %+v", request)
				}
			}
		}
		if !found {
			t.Fatal("opaque fallback lost the relation inventory")
		}
	}
}
