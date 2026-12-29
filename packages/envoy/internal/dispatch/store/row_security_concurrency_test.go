package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const rowSecurityFile = "91000000-0000-4000-8000-000000000001"

const (
	rowSecurityNewVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol"}]')`
	rowSecurityInsertRetirement = `insert into artifact_retirements (artifact_id) values ($1)`
	rowSecurityReadRetirement   = `select to_jsonb(t) from artifact_retirements t`
	rowSecurityInsertFileKey    = `insert into request_keys (login, idempotency_key, request_digest, method, path, source_relation, source_id)
		values ('carol', 'new-child-request', 'digest', 'POST', '/api/v2/artifacts', 'artifacts', $1)`
	rowSecurityReadFileKey = `select to_jsonb(t) from request_keys t`
)

const (
	rowSecurityAlphaRetirement = `{"project_key":"ALPHA", "owner":null, "parties":null}`
	rowSecurityBetaRetirement  = `{"project_key":"BETA", "owner":null, "parties":null}`
	rowSecurityMovedFile       = `{"name":"File", "subject_project":"BETA", "owner":null, "parties":null}`
	rowSecurityAlphaFileKey    = `{"source_id":"` + rowSecurityFile + `", "subject_project":"ALPHA", "owner":null, "parties":null,
		"target_project_keys":[], "target_owner_required":false, "target_parties":[],
		"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]}`
	rowSecurityBetaFileKey = `{"source_id":"` + rowSecurityFile + `", "subject_project":"BETA", "owner":null, "parties":null,
		"target_project_keys":[], "target_owner_required":false, "target_parties":[],
		"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]}`
)

func TestRowSecurityNewChildBeforeParentMove(t *testing.T) {
	for _, commitChild := range []bool{true, false} {
		name := "commit_child"
		if !commitChild {
			name = "rollback_child"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityFile(t, database)
			child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := child.Exec(ctx, rowSecurityInsertRetirement, rowSecurityFile); err != nil {
				t.Fatalf("insert an uncommitted child of the file: %v", err)
			}
			if _, err := child.Exec(ctx, rowSecurityInsertFileKey, rowSecurityFile); err != nil {
				t.Fatalf("copy the file into an uncommitted keyed answer: %v", err)
			}
			requireRowSecurityFields(t, child.QueryRow(ctx, rowSecurityReadRetirement), rowSecurityAlphaRetirement)
			requireRowSecurityFields(t, child.QueryRow(ctx, rowSecurityReadFileKey), rowSecurityAlphaFileKey)

			mover, moverPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
			moved := startRowSecurityStatement(t, ctx, mover, rowSecurityNewVersion, rowSecurityFile)
			moveErr, early := awaitBlockedBy(t, database, childPID, moverPID, moved)
			if early {
				t.Errorf("the new version answered before the child transaction ended: %v", moveErr)
			}
			if commitChild {
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the new child: %v", err)
				}
			} else if err := child.Rollback(ctx); err != nil {
				t.Fatalf("roll back the new child: %v", err)
			}
			if !early {
				moveErr = testwait.Receive(t, "the new version after the child transaction ends", moved)
			}
			if moveErr != nil {
				t.Fatalf("write the new version: %v", moveErr)
			}
			if err := mover.Commit(ctx); err != nil {
				t.Fatalf("commit the new version: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t`), rowSecurityMovedFile)
			if !commitChild {
				var childExists, copyExists bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from artifact_retirements), exists (select from request_keys)`).Scan(&childExists, &copyExists); err != nil {
					t.Fatal(err)
				}
				if childExists || copyExists {
					t.Fatalf("rolled-back child exists=%t, keyed answer exists=%t", childExists, copyExists)
				}
				return
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, rowSecurityReadRetirement), rowSecurityBetaRetirement)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, rowSecurityReadFileKey), rowSecurityAlphaFileKey)
		})
	}
}

func TestRowSecurityNewChildAfterParentMove(t *testing.T) {
	requireRowSecurityChildWaitsForMove(t, rowSecurityInsertRetirement, rowSecurityReadRetirement, rowSecurityBetaRetirement)
}

func TestRowSecurityCopiedProtectionIsFreshAfterParentWait(t *testing.T) {
	requireRowSecurityChildWaitsForMove(t, rowSecurityInsertFileKey, rowSecurityReadFileKey, rowSecurityBetaFileKey)
}

func requireRowSecurityChildWaitsForMove(t *testing.T, insert, read, want string) {
	t.Helper()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedRowSecurityFile(t, database)
	mover, moverPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
	if _, err := mover.Exec(ctx, rowSecurityNewVersion, rowSecurityFile); err != nil {
		t.Fatalf("write the new version without committing: %v", err)
	}
	child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	inserted := startRowSecurityStatement(t, ctx, child, insert, rowSecurityFile)
	insertErr, early := awaitBlockedBy(t, database, moverPID, childPID, inserted)
	if early {
		t.Errorf("the child insert answered before the new version committed: %v", insertErr)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatalf("commit the new version: %v", err)
	}
	if !early {
		insertErr = testwait.Receive(t, "the child insert after the new version commits", inserted)
	}
	if insertErr != nil {
		t.Fatalf("insert the late child: %v", insertErr)
	}
	if err := child.Commit(ctx); err != nil {
		t.Fatalf("commit the late child: %v", err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t`), rowSecurityMovedFile)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, read), want)
}

const (
	rowSecuritySource     = "91000000-0000-4000-8000-000000000002"
	rowSecurityAlphaQuote = "91000000-0000-4000-8000-000000000003"
	rowSecurityBetaQuote  = "91000000-0000-4000-8000-000000000004"
	rowSecurityAlphaOwner = "91000000-0000-4000-8000-000000000005"
	rowSecurityBetaOwner  = "91000000-0000-4000-8000-000000000006"
)

const rowSecurityInsertDelivery = `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
	values ($1, $2, 'btw', 'recipient', 'sent')`

const rowSecurityInsertSendKey = `insert into message_send_request_keys (message_id, send_request_key)
	values ($1, 'new-child-request')`

const rowSecurityMoveSource = `update messages
	set author = '{"kind":"session","id":"writer","project":"BETA"}', body = 'beta source',
		in_reply_to = $2, replies_to_quote = 'beta quote'
	where id = $1`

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

func TestRowSecurityCopiedMessageProtectionIsFreshAfterParentWait(t *testing.T) {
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

func seedRowSecurityFile(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, rowSecurityFile)
}

func beginCredentialTransaction(t *testing.T, ctx context.Context, database *Store, person, project string) (pgx.Tx, uint32) {
	t.Helper()
	tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := asCredential(ctx, tx, person, project); err != nil {
		t.Fatalf("take the credential of %s for %s: %v", person, project, err)
	}
	return tx, pid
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
