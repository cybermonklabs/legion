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
<<<<<<< 05a4f6ee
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

const (
	rowSecurityFile          = "91000000-0000-4000-8000-000000000001"
	rowSecurityAsk           = "91000000-0000-4000-8000-000000000002"
	rowSecurityDefinition    = "91000000-0000-4000-8000-000000000003"
	rowSecurityOwnerComment  = "91000000-0000-4000-8000-000000000004"
	rowSecurityQuote         = "91000000-0000-4000-8000-000000000005"
	rowSecurityCommentSource = "91000000-0000-4000-8000-000000000006"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	rowSecurityFile         = "91000000-0000-4000-8000-000000000001"
	rowSecurityAsk          = "91000000-0000-4000-8000-000000000002"
	rowSecurityDefinition   = "91000000-0000-4000-8000-000000000003"
	rowSecurityOwnerComment = "91000000-0000-4000-8000-000000000004"
	rowSecurityQuote        = "91000000-0000-4000-8000-000000000005"
	rowSecuritySource       = "91000000-0000-4000-8000-000000000006"
=======
	rowSecurityNewVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol"}]')`
	rowSecurityInsertRetirement = `insert into artifact_retirements (artifact_id) values ($1)`
	rowSecurityReadRetirement   = `select to_jsonb(t) from artifact_retirements t`
	rowSecurityInsertFileKey    = `insert into request_keys (login, idempotency_key, request_digest, method, path, source_relation, source_id)
		values ('carol', 'new-child-request', 'digest', 'POST', '/api/v2/artifacts', 'artifacts', $1)`
	rowSecurityReadFileKey = `select to_jsonb(t) from request_keys t`
>>>>>>> origin/legion/i19-e812
)

<<<<<<< 05a4f6ee
const rowSecurityInsertDefinition = `insert into definitions (id, person, ask_id, words)
	values ($1, 'carol', $2, '{word}')`

const rowSecurityInsertDefinitionKey = `insert into request_keys (login, idempotency_key, request_digest, method, path, source_relation, source_id)
	values ('carol', 'new-child-request', 'digest', 'POST', '/api/v2/definitions', 'definitions', $1)`

const rowSecurityEditAsk = `update asks set question = 'beta question', edited_at = now() where id = $1`

const rowSecurityInsertIntent = `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
	values ('comment', $1, 'person:dave', 1, 'person:dave', 'new-child-delivery', 'mention', 'btw')`

const rowSecurityInsertFallbackCopy = `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
	values ($1, 'new-child', 1, 'recipient')`

const rowSecurityEditSource = `update comments set body = 'beta source', edited_at = now() where id = $1`

const rowSecurityEditedAsk = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "question":"beta question",
	"project_key":"BETA", "writer_project":"BETA", "writer_person":"carol", "writer_recorded":true
}`

const rowSecurityAlphaDefinition = `{
	"person":"carol", "words":["word"], "project":"ALPHA", "owner":null, "parties":null,
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityBetaDefinition = `{
	"person":"carol", "words":["word"], "project":"BETA", "owner":null, "parties":null,
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityAlphaDefinitionKey = `{
	"source_relation":"definitions", "source_id":"` + rowSecurityDefinition + `",
	"subject_project":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":[], "target_owner_required":false, "target_parties":[],
	"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
}`

const rowSecurityAlphaCommentSource = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "body":"alpha source",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"],
	"writer_project":"ALPHA", "writer_person":"carol", "writer_recorded":false,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"legacy-actor", "recipient_project":null
}`

const rowSecurityBetaCommentSource = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "body":"beta source",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"],
	"writer_project":"BETA", "writer_person":"carol", "writer_recorded":true,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"credential", "recipient_project":null
}`

const rowSecurityAlphaIntent = `{
	"attempt":1, "delivery":"btw", "addressee":"person:dave", "state":"pending",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"]
}`

const rowSecurityBetaIntent = `{
	"attempt":1, "delivery":"btw", "addressee":"person:dave", "state":"pending",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"]
}`

const rowSecurityBetaFallbackCopy = `{
	"destination":"new-child", "session_id":"recipient", "project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
}`
||||||| d853902591c6066fe414bd7f2036c97f2a665487
const rowSecurityInsertDefinition = `insert into definitions (id, person, ask_id, words)
	values ($1, 'carol', $2, '{word}')`

const rowSecurityInsertDefinitionKey = `insert into request_keys (login, idempotency_key, request_digest, method, path, source_relation, source_id)
	values ('carol', 'new-child-request', 'digest', 'POST', '/api/v2/definitions', 'definitions', $1)`

const rowSecurityEditAsk = `update asks set question = 'beta question', edited_at = now() where id = $1`

const rowSecurityInsertIntent = `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
	values ('comment', $1, 'person:dave', 1, 'person:dave', 'new-child-delivery', 'mention', 'btw')`

const rowSecurityInsertFallbackCopy = `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
	values ($1, 'new-child', 1, 'recipient')`

const rowSecurityEditSource = `update comments set body = 'beta source', edited_at = now() where id = $1`

const rowSecurityEditedAsk = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "question":"beta question",
	"project_key":"BETA", "writer_project":"BETA", "writer_person":"carol", "writer_recorded":true
}`

const rowSecurityAlphaDefinition = `{
	"person":"carol", "words":["word"], "project":"ALPHA", "owner":null, "parties":null,
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityBetaDefinition = `{
	"person":"carol", "words":["word"], "project":"BETA", "owner":null, "parties":null,
	"writer_project":null, "writer_person":"carol", "writer_recorded":false,
	"writer_decides":false, "writer_project_known":true, "writer_origin":"parent", "recipient_project":null
}`

const rowSecurityAlphaDefinitionKey = `{
	"source_relation":"definitions", "source_id":"` + rowSecurityDefinition + `",
	"subject_project":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":[], "target_owner_required":false, "target_parties":[],
	"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
}`

const rowSecurityAlphaSource = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "body":"alpha source",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"],
	"writer_project":"ALPHA", "writer_person":"carol", "writer_recorded":false,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"legacy-actor", "recipient_project":null
}`

const rowSecurityBetaSource = `{
	"author":{"kind":"user","id":"carol","project":"ALPHA"}, "body":"beta source",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"],
	"writer_project":"BETA", "writer_person":"carol", "writer_recorded":true,
	"writer_decides":true, "writer_project_known":true, "writer_origin":"credential", "recipient_project":null
}`

const rowSecurityAlphaIntent = `{
	"attempt":1, "delivery":"btw", "addressee":"person:dave", "state":"pending",
	"project_key":"ALPHA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"]
}`

const rowSecurityBetaIntent = `{
	"attempt":1, "delivery":"btw", "addressee":"person:dave", "state":"pending",
	"project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":["ALPHA"], "copied_owner_required":true, "copied_parties":["person:carol","person:dave"]
}`

const rowSecurityBetaFallbackCopy = `{
	"destination":"new-child", "session_id":"recipient", "project_key":"BETA", "owner":null, "parties":null,
	"target_project_keys":["ALPHA"], "target_owner_required":true, "target_parties":["person:carol","person:dave"],
	"copied_project_keys":[], "copied_owner_required":false, "copied_parties":[]
}`
=======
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
>>>>>>> origin/legion/i19-e812

func TestRowSecurityNewChildBeforeCredentialAskEdit(t *testing.T) {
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

<<<<<<< 05a4f6ee
func TestRowSecurityNewChildAfterCredentialAskEdit(t *testing.T) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func TestRowSecurityNewChildAfterParentMove(t *testing.T) {
=======
func TestRowSecurityNewChildAfterParentMove(t *testing.T) {
	requireRowSecurityChildWaitsForMove(t, rowSecurityInsertRetirement, rowSecurityReadRetirement, rowSecurityBetaRetirement)
}

func TestRowSecurityCopiedProtectionIsFreshAfterParentWait(t *testing.T) {
	requireRowSecurityChildWaitsForMove(t, rowSecurityInsertFileKey, rowSecurityReadFileKey, rowSecurityBetaFileKey)
}

func requireRowSecurityChildWaitsForMove(t *testing.T, insert, read, want string) {
	t.Helper()
>>>>>>> origin/legion/i19-e812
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
<<<<<<< 05a4f6ee
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from asks t where id = $1`, rowSecurityAsk), rowSecurityEditedAsk)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from definitions t where id = $1`, rowSecurityDefinition), rowSecurityBetaDefinition)
}

func TestRowSecurityCopiedProtectionIsFreshAfterCredentialSourceEdit(t *testing.T) {
	for _, childFirst := range []bool{true, false} {
		name := "parent_first"
		if childFirst {
			name = "child_first"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRowSecurityCopiedCommentSource(t, database)
			child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			mover, moverPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
			wantIntent := rowSecurityBetaIntent
			if childFirst {
				if _, err := child.Exec(ctx, rowSecurityInsertIntent, rowSecurityCommentSource); err != nil {
					t.Fatalf("insert an uncommitted copied delivery intent: %v", err)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertFallbackCopy, rowSecurityCommentSource); err != nil {
					t.Fatalf("insert an uncommitted live fallback copy: %v", err)
				}
				requireRowSecurityFields(t, child.QueryRow(ctx, `select to_jsonb(t) from delivery_intents t where post_id = $1`, rowSecurityCommentSource), rowSecurityAlphaIntent)
				moved := startRowSecurityStatement(t, ctx, mover, rowSecurityEditSource, rowSecurityCommentSource)
				moveErr, early := awaitBlockedBy(t, database, childPID, moverPID, moved)
				if early {
					t.Errorf("the source edit answered before the child transaction ended: %v", moveErr)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the delivery intent and live fallback copy: %v", err)
				}
				if !early {
					moveErr = testwait.Receive(t, "the source edit after the children commit", moved)
				}
				if moveErr != nil {
					t.Fatalf("edit the source: %v", moveErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source edit: %v", err)
				}
				wantIntent = rowSecurityAlphaIntent
			} else {
				if _, err := mover.Exec(ctx, rowSecurityEditSource, rowSecurityCommentSource); err != nil {
					t.Fatalf("edit the source without committing: %v", err)
				}
				inserted := startRowSecurityStatement(t, ctx, child, rowSecurityInsertIntent, rowSecurityCommentSource)
				insertErr, early := awaitBlockedBy(t, database, moverPID, childPID, inserted)
				if early {
					t.Errorf("the copied insert answered before the source edit committed: %v", insertErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source edit: %v", err)
				}
				if !early {
					insertErr = testwait.Receive(t, "the copied insert after the source edit commits", inserted)
				}
				if insertErr != nil {
					t.Fatalf("insert the late copied delivery intent: %v", insertErr)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertFallbackCopy, rowSecurityCommentSource); err != nil {
					t.Fatalf("insert the live fallback copy after the source wait: %v", err)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the late children: %v", err)
				}
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, rowSecurityCommentSource), rowSecurityBetaCommentSource)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from delivery_intents t where post_id = $1`, rowSecurityCommentSource), wantIntent)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comment_fallback_copies t where comment_id = $1`, rowSecurityCommentSource), rowSecurityBetaFallbackCopy)
		})
	}
}

func seedRowSecurityAsk(t *testing.T, database *Store) {
	t.Helper()
	seedRowSecurityFile(t, database)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha question')`, rowSecurityAsk, rowSecurityFile)
}

func seedRowSecurityCopiedCommentSource(t *testing.T, database *Store) {
	t.Helper()
	seedRowSecurityFile(t, database)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"dave"}', 'owner question')`, rowSecurityAsk, rowSecurityFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, ask_id)
		values ($1, $2, '{"kind":"user","id":"carol"}', 'alpha owner', $3)`, rowSecurityOwnerComment, rowSecurityFile, rowSecurityAsk)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to, replies_to_quote)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha quote', $3, 'alpha owner')`, rowSecurityQuote, rowSecurityFile, rowSecurityOwnerComment)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to, replies_to_quote)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha source', $3, 'alpha quote')`, rowSecurityCommentSource, rowSecurityFile, rowSecurityQuote)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, rowSecurityCommentSource), rowSecurityAlphaCommentSource)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from asks t where id = $1`, rowSecurityAsk), rowSecurityEditedAsk)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from definitions t where id = $1`, rowSecurityDefinition), rowSecurityBetaDefinition)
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
			mover, moverPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
			wantIntent := rowSecurityBetaIntent
			if childFirst {
				if _, err := child.Exec(ctx, rowSecurityInsertIntent, rowSecuritySource); err != nil {
					t.Fatalf("insert an uncommitted copied delivery intent: %v", err)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertFallbackCopy, rowSecuritySource); err != nil {
					t.Fatalf("insert an uncommitted live fallback copy: %v", err)
				}
				requireRowSecurityFields(t, child.QueryRow(ctx, `select to_jsonb(t) from delivery_intents t where post_id = $1`, rowSecuritySource), rowSecurityAlphaIntent)
				moved := startRowSecurityStatement(t, ctx, mover, rowSecurityEditSource, rowSecuritySource)
				moveErr, early := awaitBlockedBy(t, database, childPID, moverPID, moved)
				if early {
					t.Errorf("the source edit answered before the child transaction ended: %v", moveErr)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the delivery intent and live fallback copy: %v", err)
				}
				if !early {
					moveErr = testwait.Receive(t, "the source edit after the children commit", moved)
				}
				if moveErr != nil {
					t.Fatalf("edit the source: %v", moveErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source edit: %v", err)
				}
				wantIntent = rowSecurityAlphaIntent
			} else {
				if _, err := mover.Exec(ctx, rowSecurityEditSource, rowSecuritySource); err != nil {
					t.Fatalf("edit the source without committing: %v", err)
				}
				inserted := startRowSecurityStatement(t, ctx, child, rowSecurityInsertIntent, rowSecuritySource)
				insertErr, early := awaitBlockedBy(t, database, moverPID, childPID, inserted)
				if early {
					t.Errorf("the copied insert answered before the source edit committed: %v", insertErr)
				}
				if err := mover.Commit(ctx); err != nil {
					t.Fatalf("commit the source edit: %v", err)
				}
				if !early {
					insertErr = testwait.Receive(t, "the copied insert after the source edit commits", inserted)
				}
				if insertErr != nil {
					t.Fatalf("insert the late copied delivery intent: %v", insertErr)
				}
				if _, err := child.Exec(ctx, rowSecurityInsertFallbackCopy, rowSecuritySource); err != nil {
					t.Fatalf("insert the live fallback copy after the source wait: %v", err)
				}
				if err := child.Commit(ctx); err != nil {
					t.Fatalf("commit the late children: %v", err)
				}
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, rowSecuritySource), rowSecurityBetaSource)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from delivery_intents t where post_id = $1`, rowSecuritySource), wantIntent)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comment_fallback_copies t where comment_id = $1`, rowSecuritySource), rowSecurityBetaFallbackCopy)
		})
	}
}

func seedRowSecurityAsk(t *testing.T, database *Store) {
	t.Helper()
	seedRowSecurityFile(t, database)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha question')`, rowSecurityAsk, rowSecurityFile)
}

func seedRowSecurityCopiedSource(t *testing.T, database *Store) {
	t.Helper()
	seedRowSecurityFile(t, database)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"dave"}', 'owner question')`, rowSecurityAsk, rowSecurityFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, ask_id)
		values ($1, $2, '{"kind":"user","id":"carol"}', 'alpha owner', $3)`, rowSecurityOwnerComment, rowSecurityFile, rowSecurityAsk)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to, replies_to_quote)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha quote', $3, 'alpha owner')`, rowSecurityQuote, rowSecurityFile, rowSecurityOwnerComment)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to, replies_to_quote)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'alpha source', $3, 'alpha quote')`, rowSecuritySource, rowSecurityFile, rowSecurityQuote)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, rowSecuritySource), rowSecurityAlphaSource)
=======
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t`), rowSecurityMovedFile)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, read), want)
>>>>>>> origin/legion/i19-e812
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
