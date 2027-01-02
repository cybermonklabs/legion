//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	orderedRequest = "97000000-0000-4000-8000-000000000001"
	orderedMessage = "97000000-0000-4000-8000-000000000002"
)

func seedPropagationRequest(t *testing.T, database *Store) {
	t.Helper()
	installPropagation(t, database, graphPropagationClasses(),
		append(slices.Clone(graphRowSecurityTables), "going_requests", "going_request_posts", "going_events", "going_request_sources")...)
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into messages (id, target, author, body)
		values ($1, 'person:dave', '{"kind":"user","id":"carol","project":"ALPHA"}', 'a source')`, orderedMessage)
	facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at)
		values ($1, '{"kind":"user","id":"carol"}', 'ALPHA', 'question', now() + interval '1 hour')`, orderedRequest)
	changeRow(t, database, `insert into going_request_posts (request_id, message_id) values ($1, $2)`, orderedRequest, orderedMessage)
	changeRow(t, database, `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', jsonb_build_object('kind', 'message', 'id', $2::text))`, orderedRequest, orderedMessage)
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'message', $2)`, orderedRequest, orderedMessage)
}

func finishPropagationRequest(t *testing.T, tx pgx.Tx, answered <-chan error, name string) error {
	t.Helper()
	if err := testwait.Receive(t, name, answered); err != nil {
		if rolled := tx.Rollback(t.Context()); rolled != nil {
			t.Fatal(rolled)
		}
		return err
	}
	return tx.Commit(t.Context())
}

// TestAMessageTakesItsRequestsBeforeAnyOfTheRowsThatThoseRequestsChange: no request changes a post's keys, but a fill
// that reaches a quoted message late adds its project, as the update of the message does here.
func TestAMessageTakesItsRequestsBeforeAnyOfTheRowsThatThoseRequestsChange(t *testing.T) {
	t.Parallel()
	for _, editFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "the message first", false: "the request first"}[editFirst], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			messagesAlone(t, database)
			seedPropagationRequest(t, database)
			changeRow(t, database, `create function propagation_upper_gate() returns trigger language plpgsql as $$
				begin
				  if current_setting('propagation_test.gate', true) = 'on' then perform pg_advisory_xact_lock(9701); end if;
				  return null;
				end $$;
				create trigger zzz_propagation_upper_gate after update on going_events for each row execute function propagation_upper_gate()`)
			gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(9701)`); err != nil {
				t.Fatal(err)
			}
			editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			request, requestPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			first, firstPID, second, secondPID := editor, editorPID, request, requestPID
			edit := `update messages set copied_project_keys = array_append(copied_project_keys, 'BETA') where id = $1`
			retain := `update going_requests set copied_project_keys = array_append(copied_project_keys, 'GAMMA') where id = $1`
			firstSQL, firstArg, secondSQL, secondArg := edit, orderedMessage, retain, orderedRequest
			if !editFirst {
				first, firstPID, second, secondPID = request, requestPID, editor, editorPID
				firstSQL, firstArg, secondSQL, secondArg = retain, orderedRequest, edit, orderedMessage
			}
			if _, err := first.Exec(ctx, `select set_config('propagation_test.gate', 'on', true)`); err != nil {
				t.Fatal(err)
			}
			firstAnswered := startRowSecurityStatement(t, ctx, first, firstSQL, firstArg)
			if err, early := awaitBlockedBy(t, database, gatePID, firstPID, firstAnswered); early {
				t.Fatalf("the first writer did not stop after writing the event: %v", err)
			}
			secondAnswered := startRowSecurityStatement(t, ctx, second, secondSQL, secondArg)
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, secondAnswered); early {
				t.Fatalf("the other writer did not queue behind the first: %v", err)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			firstErr := finishPropagationRequest(t, first, firstAnswered, "the first writer after its event is free")
			secondErr := finishPropagationRequest(t, second, secondAnswered, "the second writer after the first ends")
			if firstErr != nil || secondErr != nil {
				t.Fatalf("a message's late copy and its request's retained protection cannot both commit: first %v; second %v", firstErr, secondErr)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, orderedMessage), `{"project_key":"ALPHA", "target_project_keys":["BETA"]}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from going_requests t where id = $1`, orderedRequest),
				`{"project_key":"ALPHA", "target_project_keys":["ALPHA","BETA","GAMMA"]}`)
			requireRowSecurityExpectedKeys(t, database, []string{"going_requests", "going_request_posts", "going_events", "going_request_sources"})
		})
	}
}

func TestARequestReadsItsPostsWithoutLockingThem(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	messagesAlone(t, database)
	seedPropagationRequest(t, database)
	for _, postFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("post first %t", postFirst), func(t *testing.T) {
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			const hold = `select from going_request_posts where request_id = $1 for update`
			const replace = `update going_requests set words = words || ' again' where id = $1`
			if postFirst {
				if _, err := holder.Exec(ctx, hold, orderedRequest); err != nil {
					t.Fatal(err)
				}
				answered := startRowSecurityStatement(t, ctx, writer, replace, orderedRequest)
				err, early := awaitBlockedBy(t, database, holderPID, writerPID, answered)
				if !early {
					t.Error("a request replacement locks a post that it only reads")
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if !early {
					err = testwait.Receive(t, "the request after its post is free", answered)
				}
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := writer.Exec(ctx, replace, orderedRequest); err != nil {
					t.Fatal(err)
				}
				answered := startRowSecurityStatement(t, ctx, holder, hold, orderedRequest)
				err, early := awaitBlockedBy(t, database, writerPID, holderPID, answered)
				if !early {
					t.Error("a request replacement keeps a key share on its posts")
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if !early {
					err = testwait.Receive(t, "the post after its request commits", answered)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"going_requests", "going_request_posts", "going_events", "going_request_sources"})
}

func TestABlockAddressWithAnotherSlashFollowsItsComment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
	markPropagationFill(t, database, "graph_tuples", "done")
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const comment = "97000000-0000-4000-8000-000000000003"
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "ALPHA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	changeRow(t, database, `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values (970000001, 'person', 'carol', 'invented_links', 'comment_block', $1, now(), '{"kind":"user","id":"carol"}', 0)`, "comment/"+comment+"/tail#block")
	want := func(target string) {
		t.Helper()
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where seq = 970000001`),
			`{"project_key":null, "owner":"person:carol", "target_project_keys":`+target+`}`)
	}
	want(`null`)
	changeRow(t, database, `update comments set body = 'an edit that gives the comment its keys' where id = $1`, comment)
	want(`["ALPHA"]`)
}
