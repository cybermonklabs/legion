package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rowSecurityNewMessage = "91000000-0000-4000-8000-000000000001"
	rowSecuritySource     = "91000000-0000-4000-8000-000000000002"
	rowSecurityAlphaQuote = "91000000-0000-4000-8000-000000000003"
	rowSecurityBetaQuote  = "91000000-0000-4000-8000-000000000004"
	rowSecurityAlphaOwner = "91000000-0000-4000-8000-000000000005"
	rowSecurityBetaOwner  = "91000000-0000-4000-8000-000000000006"
)

const rowSecurityInsertIssueMessage = `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
	values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'new child', $2, 'source')`

const rowSecurityInsertDelivery = `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
	values ($1, $2, 'btw', 'recipient', 'sent')`

const rowSecurityInsertSendKey = `insert into message_send_request_keys (message_id, send_request_key)
	values ($1, 'new-child-request')`

const rowSecurityMoveSource = `update messages
	set author = '{"kind":"session","id":"writer","project":"BETA"}', body = 'beta source',
		in_reply_to = $2, replies_to_quote = 'beta quote'
	where id = $1`

const rowSecurityAlphaIssueMessage = `{
	"issue_key":"ALPHA-1", "author":{"kind":"user","id":"carol"}, "body":"new child",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":false, "target_parties":[],
	"copied_project_keys":["ALPHA"], "copied_owner_required":false, "copied_parties":[],
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityBetaIssueMessage = `{
	"issue_key":"ALPHA-1", "author":{"kind":"user","id":"carol"}, "body":"new child",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":false, "target_parties":[],
	"copied_project_keys":["ALPHA"], "copied_owner_required":false, "copied_parties":[],
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityAlphaSource = `{
	"author":{"kind":"session","id":"writer","project":"ALPHA"}, "body":"alpha source", "target":"session:recipient",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"],
	"writer_project":"ALPHA", "writer_person":null, "writer_recorded":false,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"legacy-actor", "recipient_project":null
}`

const rowSecurityBetaSource = `{
	"author":{"kind":"session","id":"writer","project":"BETA"}, "body":"beta source", "target":"session:recipient",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA","BETA"], "target_owner_required":true, "target_parties":["person:carol"],
	"copied_project_keys":["ALPHA","BETA"], "copied_owner_required":true, "copied_parties":["person:carol"],
	"writer_project":"BETA", "writer_person":null, "writer_recorded":false,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"legacy-actor", "recipient_project":null
}`

const rowSecurityAlphaDelivery = `{
	"attempt":1, "delivery":"btw", "session_id":"recipient", "state":"sent",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"]
}`

const rowSecurityBetaDelivery = `{
	"delivery":"btw", "session_id":"recipient", "state":"sent",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA","BETA"], "target_owner_required":true, "target_parties":["person:carol"],
	"copied_project_keys":["ALPHA","BETA"], "copied_owner_required":true, "copied_parties":["person:carol"]
}`

const rowSecurityBetaSendKey = `{
	"send_request_key":"new-child-request", "project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA","BETA"], "target_owner_required":true, "target_parties":["person:carol"],
	"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
}`

func TestRowSecurityNewChildBeforeParentMove(t *testing.T) {
	for _, commitChild := range []bool{true, false} {
		name := "commit_child"
		if !commitChild {
			name = "rollback_child"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityIssueMove(t, database)
			child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := child.Exec(ctx, rowSecurityInsertIssueMessage, rowSecurityNewMessage, rowSecuritySource); err != nil {
				t.Fatalf("insert an uncommitted old-writer message: %v", err)
			}
			if _, err := child.Exec(ctx, rowSecurityInsertDelivery, rowSecurityNewMessage, 1); err != nil {
				t.Fatalf("copy the uncommitted message into a delivery: %v", err)
			}
			requireRowSecurityFields(t, child.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecurityNewMessage), rowSecurityAlphaIssueMessage)

			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			moved := startRowSecurityStatement(t, ctx, mover, `update issues set project_key = 'BETA' where key = 'ALPHA-1'`)
			moveErr, early := awaitBlockedBy(t, database, childPID, moverPID, moved)
			if early {
				t.Errorf("the issue move answered before the child transaction ended: %v", moveErr)
			}
			if commitChild {
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the new child: %v", err)
				}
			} else if err := child.Rollback(ctx); err != nil {
				t.Fatalf("roll back the new child: %v", err)
			}
			if !early {
				moveErr = testwait.Receive(t, "the issue move after the child transaction ends", moved)
			}
			if moveErr != nil {
				t.Fatalf("move the issue: %v", moveErr)
			}
			if err := mover.Commit(ctx); err != nil {
				t.Fatalf("commit the issue move: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from issues t where key = 'ALPHA-1'`), `{"project_key":"BETA"}`)
			if !commitChild {
				var childExists, deliveryExists bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from messages where id = $1),
					exists (select from message_deliveries where message_id = $1)`, rowSecurityNewMessage).Scan(&childExists, &deliveryExists); err != nil {
					t.Fatal(err)
				}
				if childExists || deliveryExists {
					t.Fatalf("rolled-back message exists=%t, delivery exists=%t", childExists, deliveryExists)
				}
				return
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecurityNewMessage), rowSecurityBetaIssueMessage)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_deliveries t where message_id = $1 and attempt = 1`, rowSecurityNewMessage), `{
				"project_key":"ALPHA", "owner":null, "parties":null,
				"target_project_keys":["ALPHA"], "target_owner_required":false, "target_parties":[],
				"copied_project_keys":["ALPHA"], "copied_owner_required":false, "copied_parties":[]
			}`)
		})
	}
}

func TestRowSecurityNewChildAfterParentMove(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedRowSecurityIssueMove(t, database)
	mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := mover.Exec(ctx, `update issues set project_key = 'BETA' where key = 'ALPHA-1'`); err != nil {
		t.Fatalf("move the issue without committing: %v", err)
	}
	child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	inserted := startRowSecurityStatement(t, ctx, child, rowSecurityInsertIssueMessage, rowSecurityNewMessage, rowSecuritySource)
	insertErr, early := awaitBlockedBy(t, database, moverPID, childPID, inserted)
	if early {
		t.Errorf("the child insert answered before the issue move committed: %v", insertErr)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatalf("commit the issue move: %v", err)
	}
	if !early {
		insertErr = testwait.Receive(t, "the child insert after the issue move commits", inserted)
	}
	if insertErr != nil {
		t.Fatalf("insert the late child: %v", insertErr)
	}
	if err := child.Commit(ctx); err != nil {
		t.Fatalf("commit the late child: %v", err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from issues t where key = 'ALPHA-1'`), `{"project_key":"BETA"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecurityNewMessage), rowSecurityBetaIssueMessage)
}

func TestRowSecurityCopiedProtectionIsFreshAfterParentWait(t *testing.T) {
	for _, childFirst := range []bool{true, false} {
		name := "parent_first"
		if childFirst {
			name = "child_first"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityCopiedSource(t, database)
			child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			wantDelivery := rowSecurityBetaDelivery
			if childFirst {
				if _, err := child.Exec(ctx, rowSecurityInsertDelivery, rowSecuritySource, 1); err != nil {
					t.Fatalf("insert an uncommitted copied delivery: %v", err)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertSendKey, rowSecuritySource); err != nil {
					t.Fatalf("insert an uncommitted live request key: %v", err)
				}
				requireRowSecurityFields(t, child.QueryRow(ctx, `select to_jsonb(t) from message_deliveries t where message_id = $1 and attempt = 1`, rowSecuritySource), rowSecurityAlphaDelivery)
				moved := startRowSecurityStatement(t, ctx, mover, rowSecurityMoveSource, rowSecuritySource, rowSecurityBetaQuote)
				moveErr, early := awaitBlockedBy(t, database, childPID, moverPID, moved)
				if early {
					t.Errorf("the non-key source move answered before the child transaction ended: %v", moveErr)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the delivery and live request key: %v", err)
				}
				if !early {
					moveErr = testwait.Receive(t, "the source move after the children commit", moved)
				}
				if moveErr != nil {
					t.Fatalf("move the source: %v", moveErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source move: %v", err)
				}
				wantDelivery = rowSecurityAlphaDelivery
			} else {
				if _, err := mover.Exec(ctx, rowSecurityMoveSource, rowSecuritySource, rowSecurityBetaQuote); err != nil {
					t.Fatalf("move the source without committing: %v", err)
				}
				inserted := startRowSecurityStatement(t, ctx, child, rowSecurityInsertDelivery, rowSecuritySource, 1)
				insertErr, early := awaitBlockedBy(t, database, moverPID, childPID, inserted)
				if early {
					t.Errorf("the copied insert answered before the source move committed: %v", insertErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source move: %v", err)
				}
				if !early {
					insertErr = testwait.Receive(t, "the copied insert after the source move commits", inserted)
				}
				if insertErr != nil {
					t.Fatalf("insert the late copied delivery: %v", insertErr)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertSendKey, rowSecuritySource); err != nil {
					t.Fatalf("insert the live request key after the source wait: %v", err)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the late children: %v", err)
				}
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityBetaSource)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_deliveries t where message_id = $1 and attempt = 1`, rowSecuritySource), wantDelivery)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_send_request_keys t where message_id = $1`, rowSecuritySource), rowSecurityBetaSendKey)
		})
	}
}

func TestRowSecurityFixedSnapshotChildIsFreshOrAborted(t *testing.T) {
	for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(isolation), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityCopiedSource(t, database)
			var protectionIsUnique bool
			if err := database.Pool.QueryRow(ctx, `select exists (
				select from pg_index i
				cross join lateral unnest(i.indkey) with ordinality k(attnum, position)
				join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
				where i.indrelid = 'public.messages'::regclass and i.indisunique and k.position <= i.indnkeyatts
					and a.attname <> 'id')`).Scan(&protectionIsUnique); err != nil {
				t.Fatalf("inspect the fixed-snapshot source's unique keys: %v", err)
			}
			if protectionIsUnique {
				t.Fatal("fixture requires messages protection to change without changing a unique key")
			}
			snapshot, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{IsoLevel: isolation})
			requireRowSecurityFields(t, snapshot.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityAlphaSource)
			changeRow(t, database, rowSecurityMoveSource, rowSecuritySource, rowSecurityBetaQuote)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityBetaSource)

			_, insertErr := snapshot.Exec(ctx, rowSecurityInsertDelivery, rowSecuritySource, 1)
			if insertErr == nil {
				insertErr = snapshot.Commit(ctx)
			} else if err := snapshot.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the refused fixed-snapshot child: %v", err)
			}
			if insertErr != nil {
				if !ReadSQLState(insertErr).Is("40001") {
					t.Errorf("fixed-snapshot fixture returned %v; only SQLSTATE 40001 proves a safe serialization abort", insertErr)
				}
				var committed bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from message_deliveries where message_id = $1 and attempt = 1)`, rowSecuritySource).Scan(&committed); err != nil {
					t.Fatal(err)
				}
				if committed {
					t.Error("the aborted fixed-snapshot insertion left a committed delivery")
				}
			} else {
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_deliveries t where message_id = $1 and attempt = 1`, rowSecuritySource), rowSecurityBetaDelivery)
			}
			changeRow(t, database, rowSecurityInsertDelivery, rowSecuritySource, 2)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_deliveries t where message_id = $1 and attempt = 2`, rowSecuritySource), rowSecurityBetaDelivery)
		})
		t.Run("mover_"+string(isolation), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityCopiedSource(t, database)
			mover, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{IsoLevel: isolation})
			requireRowSecurityFields(t, mover.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityAlphaSource)
			child, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := child.Exec(ctx, rowSecurityInsertSendKey, rowSecuritySource); err != nil {
				t.Fatalf("insert a live request key after the mover's snapshot: %v", err)
			}
			if err := child.Commit(ctx); err != nil {
				t.Fatalf("commit the live request key after the mover's snapshot: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_send_request_keys t where message_id = $1`, rowSecuritySource), `{
				"send_request_key":"new-child-request", "project_key":"ALPHA", "owner":null, "parties":null,
				"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
				"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
			}`)
			_, moveErr := mover.Exec(ctx, rowSecurityMoveSource, rowSecuritySource, rowSecurityBetaQuote)
			if moveErr == nil {
				moveErr = mover.Commit(ctx)
			} else if err := mover.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the refused fixed-snapshot move: %v", err)
			}
			if moveErr != nil {
				if !ReadSQLState(moveErr).Is("40001") {
					t.Errorf("fixed-snapshot mover fixture returned %v; only SQLSTATE 40001 proves a safe serialization abort", moveErr)
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityAlphaSource)
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_send_request_keys t where message_id = $1`, rowSecuritySource), `{
					"send_request_key":"new-child-request", "project_key":"ALPHA", "owner":null, "parties":null,
					"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
					"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
				}`)
			} else {
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityBetaSource)
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from message_send_request_keys t where message_id = $1`, rowSecuritySource), rowSecurityBetaSendKey)
			}
		})
	}
}

func seedRowSecurityIssueMove(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	changeRow(t, database, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'source')`, rowSecuritySource)
}

func seedRowSecurityCopiedSource(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'alpha owner')`, rowSecurityAlphaOwner)
	changeRow(t, database, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"carol"}', 'person:erin', 'beta owner')`, rowSecurityBetaOwner)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'alpha quote', $2, 'alpha owner')`, rowSecurityAlphaQuote, rowSecurityAlphaOwner)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"session","id":"writer","project":"BETA"}', 'session:recipient', 'beta quote', $2, 'beta owner')`, rowSecurityBetaQuote, rowSecurityBetaOwner)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'alpha source', $2, 'alpha quote')`, rowSecuritySource, rowSecurityAlphaQuote)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, rowSecuritySource), rowSecurityAlphaSource)
}

func beginRowSecurityTransaction(t *testing.T, ctx context.Context, database *Store, options pgx.TxOptions) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, options)
	if err != nil {
		t.Fatalf("begin a row-security transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, tx.Conn().PgConn().PID()
}

func startRowSecurityStatement(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, args ...any) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := tx.Exec(ctx, statement, args...)
		answered <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the row-security statement worker to return before transaction cleanup", joined)
	})
	return answered
}

func requireRowSecurityFields(t *testing.T, row pgx.Row, expected string) {
	t.Helper()
	var got, want map[string]any
	if err := row.Scan(&got); err != nil {
		t.Fatalf("read the stored row's protection: %v", err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatalf("decode the expected protection: %v", err)
	}
	for column, value := range want {
		if held, found := got[column]; !found || !reflect.DeepEqual(held, value) {
			t.Errorf("stored %s = %#v (present %t), want %#v", column, held, found, value)
		}
	}
}
