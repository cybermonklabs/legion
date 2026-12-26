package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	orderedFile        = "95000000-0000-4000-8000-000000000001"
	orderedComment     = "95000000-0000-4000-8000-000000000002"
	orderedFirstReply  = "95000000-0000-4000-8000-000000000012"
	orderedSecondReply = "95000000-0000-4000-8000-000000000011"
	orderedFirstBlock  = "comment/" + orderedComment + "#b1"
	orderedSecondBlock = "comment/" + orderedComment + "#b2"
)

func seedConversationComment(t *testing.T, database *Store, inKeyOrder bool) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'conversation', 'file', 'File', 'file', '{"kind":"user","id":"carol"}')`, orderedFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first block')`, orderedComment, orderedFile)
	blocks := []string{orderedFirstBlock, orderedSecondBlock}
	replies := []string{orderedFirstReply, orderedSecondReply}
	if !inKeyOrder {
		slices.Reverse(blocks)
		slices.Reverse(replies)
	}
	for _, block := range blocks {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment_block', $1, 'comment_block', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, block)
	}
	for _, reply := range replies {
		changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to, created_at)
			values ($1, $2, '{"kind":"user","id":"dave"}', 'a reply', $3, now() + case when $4 then interval '1 hour' else interval '2 hours' end)`,
			reply, orderedFile, orderedComment, reply == orderedFirstReply)
	}
	requireConversationComment(t, database, `{"project_key":"ALPHA", "owner":null, "parties":null}`,
		`{"subject_project":"ALPHA", "owner":null, "subject_parties":null}`,
		`{"project_key":null, "owner":"person:dave", "parties":["person:dave"]}`)
	if t.Failed() {
		t.FailNow()
	}
}

func requireConversationComment(t *testing.T, database *Store, comment, block, reply string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, orderedComment), comment)
	for _, id := range []string{orderedFirstBlock, orderedSecondBlock} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_nodes t where kind = 'comment_block' and id = $1`, id), block)
	}
	for _, id := range []string{orderedFirstReply, orderedSecondReply} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, id), reply)
	}
}

func TestAnEditUnderAnotherCredentialTakesTheRowsBelowItInTheirKeyOrder(t *testing.T) {
	t.Parallel()
	const statesAFact = `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, 'comment_block', $2, 'state', 'value', 'live', now(), '{"kind":"user","id":"dave"}', 0)`
	const follows = `insert into comment_thread_follows (comment_id, session_id, follows) values ($1, 'watcher', true)`
	type write struct {
		statement string
		args      []any
	}
	for _, other := range []struct {
		name                  string
		first, second         write
		heldTo                string
		comment, block, reply string
	}{
		{
			name:    "blocks",
			first:   write{statesAFact, []any{900000001, orderedFirstBlock}},
			second:  write{statesAFact, []any{900000002, orderedSecondBlock}},
			heldTo:  "BETA",
			comment: `{"project_key":"BETA", "owner":null, "parties":null}`,
			block:   `{"subject_project":"BETA", "owner":null, "subject_parties":null}`,
			reply:   `{"project_key":null, "owner":"person:dave", "parties":["person:dave"]}`,
		},
		{
			name:    "replies",
			first:   write{follows, []any{orderedFirstReply}},
			second:  write{follows, []any{orderedSecondReply}},
			comment: `{"project_key":null, "owner":"person:carol", "parties":["person:carol"]}`,
			block:   `{"subject_project":null, "owner":"person:carol", "subject_parties":["person:carol"]}`,
			reply:   `{"project_key":null, "owner":"person:dave", "parties":["person:carol","person:dave"]}`,
		},
	} {
		for _, inKeyOrder := range []bool{true, false} {
			t.Run(other.name+map[bool]string{true: "/stored in key order", false: "/stored against key order"}[inKeyOrder], func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
				seedConversationComment(t, database, inKeyOrder)

				holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := holder.Exec(ctx, other.first.statement, other.first.args...); err != nil {
					t.Fatal(err)
				}
				editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if err := SetViewer(ctx, editor, Viewer{Sees: []string{"ALPHA", "BETA"}, Person: "carol", HeldTo: other.heldTo, Open: true}); err != nil {
					t.Fatal(err)
				}
				for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
					"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
					if _, err := editor.Exec(ctx, setting); err != nil {
						t.Fatal(err)
					}
				}
				edited := startRowSecurityStatement(t, ctx, editor, `update comments set body = 'edited block', edited_at = now() where id = $1`, orderedComment)
				if err, early := awaitBlockedBy(t, database, holderPID, editorPID, edited); early {
					t.Fatalf("the edit did not wait for a row that the other request holds: %v", err)
				}
				_, holderErr := holder.Exec(ctx, other.second.statement, other.second.args...)
				if holderErr == nil {
					holderErr = holder.Commit(ctx)
				} else if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				editErr := testwait.Receive(t, "the edit after the other request ends", edited)
				if editErr == nil {
					editErr = editor.Commit(ctx)
				}
				if holderErr != nil || editErr != nil {
					t.Fatalf("two requests that take the same two rows cannot both commit: the other request %v, the edit %v", holderErr, editErr)
				}

				requireConversationComment(t, database, other.comment, other.block, other.reply)
			})
		}
	}
}

func orderedItemClasses(shared string) RowSecurityList {
	return RowSecurityList{
		"order_roots": {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 100},
		"order_items": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Parents: from{rowOf("order_roots", "p.id = t.first_root")},
			Targets: from{rowOf("order_roots", "p.id = t.second_root")}},
		shared: {Class: RowSecurityLink, Key: "subject_project", Parties: "subject_parties", EachTarget: true,
			KeyOrder: []string{"kind", "id"}, LockOrder: 300,
			Parents: from{rowOf("order_items", "t.kind = 'order_item' and p.id = t.id")},
			Targets: from{rowOf("order_roots", "t.kind = 'order_item' and p.id = t.attributes ->> 'root'")}},
	}
}

func TestAPropagationTakesAnItemBeforeTheRowThatTheItemPassesItsKeysTo(t *testing.T) {
	t.Parallel()
	for _, shared := range []string{"graph_nodes", "order_facts"} {
		t.Run(shared, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), orderedItemClasses(shared)
			changeRow(t, database, `create table order_roots (id text primary key, project_key text, owner text, parties text[]);
				create table order_items (id text primary key, first_root text, second_root text);
				create table order_facts (kind text, id text, attributes jsonb, primary key (kind, id))`)
			names := []string{"order_roots", "order_items", shared}
			statements, err := rowSecuritySQL(classes, names)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				changeRow(t, database, statements.Columns[name])
			}
			changeRow(t, database, statements.Stamps)
			changeRow(t, database, `insert into order_roots values ('first', null, 'session:first', '{}'), ('second', null, 'session:second', '{}');
				insert into order_items (id, first_root, second_root) values ('item', 'first', 'second')`)
			if shared == "graph_nodes" {
				changeRow(t, database, `insert into graph_nodes (kind, id, attributes, supertag, visibility, state, made_at, made_by, source_event)
					values ('order_item', 'item', '{"root":"first"}', 'order_item', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
			} else {
				changeRow(t, database, `insert into order_facts (kind, id, attributes) values ('order_item', 'item', '{"root":"first"}')`)
			}
			changeRow(t, database, `create function order_gate() returns trigger language plpgsql as $$
				begin
				  if current_setting('order_test.gate', true) = 'on' then perform pg_advisory_xact_lock(95); end if;
				  return null;
				end $$;
				create trigger zzz_order_gate after update on `+shared+` for each row execute function order_gate()`)

			gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(95)`); err != nil {
				t.Fatal(err)
			}
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, `select set_config('order_test.gate', 'on', true)`); err != nil {
				t.Fatal(err)
			}
			const placed = `update order_roots set project_key = $1, owner = null, parties = null where id = $2`
			firstAnswered := startRowSecurityStatement(t, ctx, first, placed, "ALPHA", "first")
			if err, early := awaitBlockedBy(t, database, gatePID, firstPID, firstAnswered); early {
				t.Fatalf("the first request did not stop after it wrote the shared row: %v", err)
			}
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			secondAnswered := startRowSecurityStatement(t, ctx, second, placed, "BETA", "second")
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, secondAnswered); early {
				t.Fatalf("the second request did not wait for the first: %v", err)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish := func(request string, tx pgx.Tx, answered <-chan error) error {
				err := testwait.Receive(t, "the "+request+" request after the gate opens", answered)
				if err == nil {
					return tx.Commit(ctx)
				}
				if rolled := tx.Rollback(ctx); rolled != nil {
					t.Fatal(rolled)
				}
				return fmt.Errorf("the %s request: %w", request, err)
			}
			firstErr := finish("first", first, firstAnswered)
			secondErr := finish("second", second, secondAnswered)
			if firstErr != nil || secondErr != nil {
				t.Fatalf("a source and an item of it cannot both pass their keys on: %v, %v", firstErr, secondErr)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from order_items t`),
				`{"project_key":"ALPHA", "target_project_keys":["BETA"]}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from `+shared+` t where id = 'item'`),
				`{"subject_project":"ALPHA", "target_project_keys":["ALPHA"]}`)
		})
	}
}
