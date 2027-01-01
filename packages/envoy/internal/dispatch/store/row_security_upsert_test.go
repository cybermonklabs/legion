//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func upsertedRows() map[string]struct{ insert, where, update, changed, same string } {
	head := func(number int) string { return fmt.Sprintf("'%040x'", number) }
	return map[string]struct{ insert, where, update, changed, same string }{
		"pull_request_heads": {
			insert: `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
				values ('acme/free', 11, ` + head(11) + `, 'work', 'open', 'VISA-1', 'title_body') on conflict (repo, number) `,
			where: "repo = 'acme/free' and number = 11", update: "state = excluded.state",
			changed: "issue_key = excluded.issue_key, attribution_source = excluded.attribution_source",
		},
		"pull_request_window_facts": {
			insert: `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/free', 11, ` + head(12) + `) on conflict (repo, number) `,
			where:  "repo = 'acme/free' and number = 11", update: "updated_at = clock_timestamp()",
			same: "its keys come from the primary key alone",
		},
		"ci_workflow_runs": {
			insert: `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
				values (7, 1, 'acme/free', ` + head(12) + `, now(), now(), 1, 1, 'again', true) on conflict (run_id, run_attempt) `,
			where: "run_id = 7", update: "last_message_at = now()", changed: "head_sha = excluded.head_sha",
		},
	}
}

func openUpserted(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storePullRequest(t, database, "acme/free", 12, "VISA-1", false)
	head := fmt.Sprintf("%040x", 11)
	changeRow(t, database, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/free', 11, $1)`, head)
	changeRow(t, database, `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
		values (7, 1, 'acme/free', $1, now(), now(), 1, 1, 'first', true)`, head)
	return database
}

// TestAnUpsertTakesTheKeysOfTheStoredRow marks the stored row, so that the keys of the row which the insert proposes say
// where they come from. A trigger that sorts after the stamp keeps them.
func TestAnUpsertTakesTheKeysOfTheStoredRow(t *testing.T) {
	t.Parallel()
	database := openUpserted(t)
	rows := upsertedRows()
	changeRow(t, database, `create table proposed (keys text[]);
		create function keep_proposed() returns trigger language plpgsql as $$ begin insert into proposed values (new.target_project_keys); return new; end $$`)
	for name, table := range RowSecurityClasses {
		if len(table.Upserted) == 0 {
			continue
		}
		row, listed := rows[name]
		if !listed {
			t.Errorf("%s is Upserted and this test has no row of it", name)
			continue
		}
		unique := readNames(t, database.Pool, `select distinct (select string_agg(regexp_replace(pg_get_indexdef(i.indexrelid, place, true), '^lower\((\w+)\)$', '\1'), ',' order by place)
			from generate_series(1, i.indnkeyatts) place) from pg_index i where i.indisunique and i.indrelid = '`+name+`'::regclass`)
		if !slices.Equal(unique, []string{strings.Join(table.Upserted, ",")}) {
			t.Errorf("the unique keys of %s are %q, want its primary key %q, in any spelling of the repository, or an insert could meet another row", name, unique, table.Upserted)
		}
		changeRow(t, database, `create trigger zzz_keep_proposed before insert on `+name+` for each row execute function keep_proposed()`)
		const marked = "{MARK}"
		for _, upsert := range []struct {
			name, stored, conflict string
			isolation              pgx.TxIsoLevel
			short                  bool
		}{
			{"an update", "", "do update set " + row.update, pgx.ReadCommitted, true},
			{"nothing to do", "", "do nothing", pgx.ReadCommitted, true},
			{"a row without its source rule", ", words_unread = null", "do update set " + row.update, pgx.ReadCommitted, false},
			{"a row with an unknown project", ", copied_project_keys = '{NULL}'", "do update set " + row.update, pgx.ReadCommitted, false},
			{"repeatable read", "", "do nothing", pgx.RepeatableRead, false},
		} {
			tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: upsert.isolation})
			if err != nil {
				t.Fatal(err)
			}
			ownerExec(t, tx, `set local session_replication_role = replica; delete from proposed; update `+name+` set target_project_keys = '`+marked+`'`+upsert.stored+
				` where `+row.where+`; set local session_replication_role = origin`)
			ownerExec(t, tx, row.insert+upsert.conflict)
			var proposed string
			if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(keys::text, ' '), 'none') from proposed`).Scan(&proposed); err != nil {
				t.Fatal(err)
			}
			if (proposed == marked) != upsert.short || proposed == "none" {
				t.Errorf("%s, %s: the insert proposes the keys %s, want those of the stored row: %t", name, upsert.name, proposed, upsert.short)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		changeRow(t, database, `drop trigger zzz_keep_proposed on `+name)
		if row.changed == "" {
			t.Logf("%s: no update changes what its keys come from, since %s", name, row.same)
			continue
		}
		for _, stamps := range []bool{false, true} {
			inRolledBack(t, database, func(tx pgx.Tx) {
				if !stamps {
					ownerExec(t, tx, `alter table `+name+` disable trigger zz_row_security_stamp`)
				}
				ownerExec(t, tx, row.insert+"do update set "+row.changed)
				var visible bool
				if err := tx.QueryRow(t.Context(), `select 'VISA' = any(target_project_keys) from `+name+` where `+row.where).Scan(&visible); err != nil {
					t.Fatal(err)
				}
				if visible != stamps {
					t.Errorf("%s with its stamp %t: an upsert that changes the issue or the commit gives the row the new project: %t, want %t", name, stamps, visible, stamps)
				}
			})
		}
	}
}

func ownTitle(t *testing.T, tx pgx.Tx, repo string, number int, issue string) {
	t.Helper()
	ownerExec(t, tx, `update delivery_pull_requests set attribution_title_keys = array['`+issue+`'] where repo = '`+repo+`' and number = `+strconv.Itoa(number))
	ownerExec(t, tx, `update pull_request_items set own_inputs = jsonb_set(own_inputs, '{inputs,TitleKeys}', '["`+issue+`"]') where repo = '`+repo+`' and number = `+strconv.Itoa(number))
	ownerExec(t, tx, `select public.refresh_pull_request_item_claims('`+repo+`', `+strconv.Itoa(number)+`)`)
}

// TestAnUpsertBesideTheDeleteOfItsRowWorksTheKeysOut: the delete and a move of the pull request commit while the insert
// waits. The control takes the lock out of the stamp, and the new row then holds the keys of the deleted one.
func TestAnUpsertBesideTheDeleteOfItsRowWorksTheKeysOut(t *testing.T) {
	t.Parallel()
	database := openUpserted(t)
	ctx := testwait.Context(t)
	row := upsertedRows()["pull_request_window_facts"]
	var function string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.pull_request_window_facts_row_security_stamp()'::regprocedure)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	unlocked := strings.Replace(function, " for key share;", ";", 1)
	if unlocked == function {
		t.Fatal("the stamp locks no stored row")
	}
	for _, control := range []struct{ name, function, want string }{
		{"with the lock", function, "{VISA}"},
		{"control: without the lock", unlocked, "{HIDE}"},
	} {
		changeRow(t, database, control.function)
		changeRow(t, database, `delete from pull_request_window_facts where `+row.where)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			ownTitle(t, tx, "acme/free", 11, "HIDE-1")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		settleItems(t, database)
		changeRow(t, database, row.insert+"do nothing")
		begin := func() pgx.Tx {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			return tx
		}
		deleting, inserting := begin(), begin()
		ownerExec(t, deleting, `delete from pull_request_window_facts where `+row.where)
		ownTitle(t, deleting, "acme/free", 11, "VISA-1")
		ownerExec(t, deleting, `select public.settle_pull_request_item_claim_marks('acme/free', 11)`)
		inserted := make(chan error, 1)
		go func() {
			_, err := inserting.Exec(ctx, row.insert+"do update set "+row.update)
			inserted <- err
		}()
		if err, answered := awaitBlockedBy(t, database, deleting.Conn().PgConn().PID(), inserting.Conn().PgConn().PID(), inserted); answered {
			t.Fatalf("%s: the insert did not wait for the delete: %v", control.name, err)
		}
		if err := deleting.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the insert after the delete", inserted); err != nil {
			t.Fatal(err)
		}
		if err := inserting.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		contentWant(t, database, `select target_project_keys::text from pull_request_window_facts where `+row.where, control.want)
	}
}

func TestTwoUpsertsOfOneRowWaitForEachOtherOnce(t *testing.T) {
	t.Parallel()
	database := openUpserted(t)
	ctx := testwait.Context(t)
	for name, row := range upsertedRows() {
		first, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer first.Rollback(context.Background())
		second, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer second.Rollback(context.Background())
		ownerExec(t, second, `select from `+name+` where `+row.where+` for key share`)
		ownerExec(t, first, row.insert+"do update set "+row.update)
		done := make(chan error, 1)
		go func() {
			_, err := second.Exec(ctx, row.insert+"do update set "+row.update)
			done <- err
		}()
		if err, answered := awaitBlockedBy(t, database, first.Conn().PgConn().PID(), second.Conn().PgConn().PID(), done); answered {
			t.Fatalf("%s: the second upsert did not wait for the first: %v", name, err)
		}
		if err := first.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the second upsert", done); err != nil {
			t.Fatalf("%s: the second upsert after the first: %v", name, err)
		}
		if err := second.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"ci_workflow_runs", "pull_request_heads", "pull_request_window_facts"})
}
