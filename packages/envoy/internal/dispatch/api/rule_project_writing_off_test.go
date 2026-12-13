package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copiedProjectChildTables = []string{
	"artifact_deletions",
	"artifact_retirements", "artifact_reviews", "artifact_versions", "artifacts", "ask_block_refs", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "block_refs", "check_result_retractions", "check_results", "comment_block_refs", "comment_block_state", "comment_block_texts", "comment_blocks", "comment_deliveries", "comment_fallback_copies", "comment_mentions", "comment_thread_follows", "comment_watermarks", "comments", "decision_keeps", "definitions", "delivery_pull_requests", "design_gates", "doc_ask_block_authors", "doc_checkpoints", "doc_closed_edit_sources", "doc_conditional_edit_queue", "doc_pending_authors", "doc_retired_clients", "doc_snapshots", "doc_updates", "document_block_texts", "document_block_versions", "document_blocks", "document_edit_notices", "document_indexed_versions", "document_search", "embedding_issue_sources", "embedding_window_states", "event_write_ids", "events", "going_events", "going_request_posts", "graph_nodes", "graph_tuples", "handoffs", "issue_components", "issue_external_links", "issue_links", "issue_role_holders", "issue_role_session_holders", "issue_sessions", "kept_delivery_expiries", "message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys", "messages", "outbox_role_copy_expiries", "outbox_role_undelivered_notes", "post_body_history", "priority_tuples", "project_access_changes", "pull_request_attribution_moves", "pull_request_heads", "pull_request_reads_owed", "pull_request_texts", "question_document_revisions", "question_owner_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed", "refs", "search_coverage_issues", "search_term_queue", "search_text_versions_spec", "user_agent_thread_dismissed", "user_ask_snooze", "user_document_reads", "user_issue_state", "workflow_nodes", "workflow_tuples", "write_suggestions",
}

const copiedFixtureArtifact = "00000000-0000-4000-8000-000000000031"
const copiedFixtureComment = "00000000-0000-4000-8000-000000000032"
const copiedFixtureAsk = "00000000-0000-4000-8000-000000000033"
const copiedFixtureMessage = "00000000-0000-4000-8000-000000000034"
const copiedFixtureResult = "00000000-0000-4000-8000-000000000035"
const copiedFixtureRequest = "00000000-0000-4000-8000-000000000036"

func init() {
	for _, table := range copiedProjectChildTables {
		writingOffDrives[table+".a_rule_project_copy"] = func(t *testing.T, database *store.Store, writing bool) {
			driveCopiedProjectChild(t, database, table, writing)
		}
	}
}

func seedCopiedTriggerSources(t *testing.T, database *store.Store) {
	t.Helper()
	seedCopiedProjectOwners(t, database)
	for _, sql := range []string{
		`insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values ('` + copiedFixtureArtifact + `','ACME-1','ACME','fixture','Fixture','doc','{}')`,
		`insert into comments(id,issue_key,author,body) values ('` + copiedFixtureComment + `','ACME-1','{}','fixture')`,
		`insert into asks(id,issue_key,author,question) values ('` + copiedFixtureAsk + `','ACME-1','{}','fixture?')`,
		`insert into messages(id,issue_key,author,body) values ('` + copiedFixtureMessage + `','ACME-1','{}','fixture')`,
		`insert into check_results(id,issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,check_sha256,role,commit_sha,verdict,actor) values ('` + copiedFixtureResult + `','ACME-1','ACME-1','` + copiedFixtureArtifact + `','check',1,'digest','tester',repeat('0',40),'pass','{}')`,
		`insert into going_requests(id,author,project,words,ends_at) values ('` + copiedFixtureRequest + `','{}','ACME','fixture',now()+interval '1 hour')`,
		`insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/fixture',1,repeat('0',40),'open','ACME-1')`,
		`insert into events(issue_key,seq,type,actor,payload,notify) values ('ACME-1',1,'fixture','{}','{}',false)`,
		`insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('issue','ACME-1','issue','project','live',now(),'{}',0,'ACME')`,
		`insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event) values ('step','fixture-step','step','project','live','{"issue":"ACME-1"}',now(),'{}',0)`,
	} {
		copiedProjectExec(t, database.Pool, sql)
	}
}

func copiedFixtureLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func copiedTriggerFixture(t *testing.T, database *store.Store, table string) string {
	t.Helper()
	values := map[string]string{
		"issue_key": "'ACME-1'", "key": "'ACME-1'", "issue": "'ACME-1'", "target_key": "'BETA-1'", "from_key": "'ACME-1'",
		"artifact_id": copiedFixtureLiteral(copiedFixtureArtifact), "check_artifact_id": copiedFixtureLiteral(copiedFixtureArtifact),
		"ask_id": copiedFixtureLiteral(copiedFixtureAsk), "comment_id": copiedFixtureLiteral(copiedFixtureComment),
		"message_id": copiedFixtureLiteral(copiedFixtureMessage), "result_id": copiedFixtureLiteral(copiedFixtureResult),
		"request_id": copiedFixtureLiteral(copiedFixtureRequest), "check_issue_key": "'ACME-1'",
		"event_id": "(select id from events where type='fixture')", "repo": "'acme/fixture'", "number": "1", "head_sha": "repeat('0',40)", "commit_sha": "repeat('0',40)",
		"source_issue_key": "'ACME-1'", "source_kind": "'issue'", "source_ask_id": "null", "source_artifact_id": "null",
		"kind": "'probe'", "from_kind": "'issue'", "from_id": "'ACME-1'", "to_kind": "'value'", "to_id": "'probe'",
		"actor_kind": "'user'", "actor_id": "'owner@example.com'", "person": "'owner@example.com'", "login": "'owner@example.com'",
		"session": "'fixture-session'", "session_id": "'fixture-session'", "role": "'implementer'", "delivery": "'btw'", "target": "'session:fixture-session'",
		"block_id": "'block'", "node_id": "'ACME-1/fixture#block'", "from_node": "'ACME-1/fixture#block'", "position": "1", "type": "'paragraph'",
		"url": "'https://example.com/fixture'", "verdict": "'pass'", "spec_vector": "'row'", "check_subject": "'issue'", "reason": "'expired'",
		"step": "'spec'", "mode": "'none'",
		"editors": "'[]'::jsonb", "post_kind": "'comment'", "post_id": copiedFixtureLiteral(copiedFixtureComment),
	}
	optional := map[string]bool{}
	add := func(names ...string) {
		for _, name := range names {
			optional[name] = true
		}
	}
	for _, key := range []string{"issue_key", "key", "issue", "target_key", "from_key", "source_issue_key"} {
		add(key)
	}
	for _, key := range []string{"artifact_id", "ask_id", "comment_id", "message_id", "result_id", "request_id", "event_id"} {
		add(key)
	}
	if slices.Contains([]string{"artifacts", "asks", "comments", "comment_watermarks", "question_owner_revisions", "events", "search_term_queue"}, table) {
		values["artifact_id"] = "null"
	}
	if table == "artifacts" {
		values["artifact_id"] = copiedFixtureLiteral(copiedFixtureArtifact)
		values["id"] = copiedFixtureLiteral(copiedFixtureArtifact)
		values["kind"] = "'doc'"
		values["slug"] = "'fixture'"
		values["project_key"] = "'ACME'"
		add("id", "project_key")
	}
	if table == "comments" {
		values["id"] = copiedFixtureLiteral(copiedFixtureComment)
		add("id")
	}
	if table == "asks" {
		values["id"] = copiedFixtureLiteral(copiedFixtureAsk)
		add("id")
	}
	if table == "messages" {
		values["id"] = copiedFixtureLiteral(copiedFixtureMessage)
		add("id")
	}
	if table == "check_results" {
		values["id"] = copiedFixtureLiteral(copiedFixtureResult)
		values["role"] = "'tester'"
		add("id")
	}
	if table == "definitions" {
		values["artifact_id"] = "null"
		values["comment_id"] = "null"
		values["message_id"] = "null"
	}
	if table == "post_body_history" || table == "going_request_posts" || table == "outbox_role_undelivered_notes" {
		values["message_id"] = "null"
	}
	if table == "comment_fallback_copies" {
		values["destination"] = "'notifications.agent.fixture-session'"
		add("session_id")
	}
	if table == "embedding_window_states" {
		values["kind"] = "'document_block'"
		values["owner_key"] = copiedFixtureLiteral(copiedFixtureArtifact)
	}
	if table == "search_term_queue" {
		values["kind"] = "'issue'"
	}
	if table == "search_text_versions_spec" {
		values["id"] = "'ACME-1'"
	}
	if table == "workflow_nodes" {
		values["id"] = "'fixture-step'"
		values["kind"] = "'step'"
		values["state"] = "'live'"
		values["attributes"] = "'{\"issue\":\"ACME-1\"}'::jsonb"
		add("attributes")
	}
	if table == "workflow_tuples" {
		values["from_kind"] = "'step'"
		values["from_id"] = "'fixture-step'"
	}
	if table == "graph_nodes" {
		values["id"] = copiedFixtureLiteral(copiedFixtureResult)
		values["kind"] = "'result'"
		values["state"] = "'live'"
	}
	if table == "refs" {
		values["from_kind"] = "'artifact'"
		values["from_id"] = copiedFixtureLiteral(copiedFixtureArtifact)
		values["to_kind"] = "'issue'"
		values["to_id"] = "'ACME-1'"
	}
	if table == "artifact_reviews" {
		values["state"] = "'approved'"
	}
	if table == "ask_rewrites" {
		values["state"] = "'rewriting'"
	}
	if table == "message_deliveries" || table == "comment_deliveries" {
		values["state"] = "'sent'"
	}
	if table == "pull_request_heads" {
		values["state"] = "'open'"
	}
	if table == "write_suggestions" {
		values["role"] = "'related'"
	}
	if table == "pull_request_reads_owed" {
		values["reason"] = "'failure'"
	}
	if table == "document_blocks" || table == "ask_blocks" || table == "comment_blocks" || table == "message_blocks" {
		add("position")
	}
	rows, err := database.Pool.Query(t.Context(), `select a.attname::text,format_type(a.atttypid,a.atttypmod),a.attnotnull,d.adbin is not null
		from pg_attribute a left join pg_attrdef d on d.adrelid=a.attrelid and d.adnum=a.attnum
		where a.attrelid=$1::regclass and a.attnum>0 and not a.attisdropped and a.attgenerated='' order by a.attnum`, "public."+table)
	if err != nil {
		t.Fatal(err)
	}
	var columns, expressions []string
	for rows.Next() {
		var name, typ string
		var required, defaulted bool
		if err := rows.Scan(&name, &typ, &required, &defaulted); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if (!required || defaulted) && !optional[name] {
			continue
		}
		expression, known := values[name]
		if !known {
			switch typ {
			case "text":
				expression = "'probe'"
			case "uuid":
				expression = "gen_random_uuid()"
			case "integer", "bigint", "smallint":
				expression = "1"
			case "boolean":
				expression = "false"
			case "jsonb":
				expression = "'{}'::jsonb"
			case "bytea":
				expression = "'\\x'::bytea"
			case "timestamp with time zone":
				expression = "now()"
			case "text[]":
				expression = "'{}'::text[]"
			case "tsvector":
				expression = "''::tsvector"
			case "xid8":
				expression = "pg_current_xact_id()"
			default:
				rows.Close()
				t.Fatalf("%s.%s has no fixture for %s", table, name, typ)
			}
		}
		columns = append(columns, pgx.Identifier{name}.Sanitize())
		expressions = append(expressions, expression)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var location string
	err = database.Pool.QueryRow(t.Context(), fmt.Sprintf("insert into public.%s(%s) values (%s) on conflict do nothing returning ctid::text", pgx.Identifier{table}.Sanitize(), strings.Join(columns, ","), strings.Join(expressions, ","))).Scan(&location)
	if errors.Is(err, pgx.ErrNoRows) {
		err = database.Pool.QueryRow(t.Context(), "select ctid::text from public."+pgx.Identifier{table}.Sanitize()+" order by ctid limit 1").Scan(&location)
	}
	if err != nil {
		t.Fatalf("seed %s: %v", table, err)
	}
	return location
}

func driveCopiedProjectChild(t *testing.T, database *store.Store, table string, writing bool) {
	t.Helper()
	seedCopiedTriggerSources(t, database)
	location := copiedTriggerFixture(t, database, table)
	var copies []string
	if err := database.Pool.QueryRow(t.Context(), `select dispatch_rule_project_columns($1)`, table).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	column := copies[0]
	name := pgx.Identifier{table}.Sanitize()
	copiedProjectExec(t, database.Pool, "alter table public."+name+" disable trigger a_rule_project_copy")
	if err := database.Pool.QueryRow(t.Context(), "update public."+name+" set "+pgx.Identifier{column}.Sanitize()+"=null where ctid=$1::tid returning ctid::text", location).Scan(&location); err != nil {
		t.Fatal(err)
	}
	copiedProjectExec(t, database.Pool, "alter table public."+name+" enable trigger a_rule_project_copy")
	lookup, parameters, typ, arguments := "dispatch_rule_project_of_issue", "issue_key text", "text", "$1"
	lock := `select from issues where key='ACME-1' for update`
	if table == "artifact_deletions" {
		lookup, parameters, typ = "dispatch_rule_project_of_document", "artifact_id uuid", "uuid"
		lock = `select from artifacts where id='` + copiedFixtureArtifact + `' for update`
	}
	if table == "going_events" || table == "going_request_posts" {
		lookup, parameters, typ = "dispatch_rule_project_of_going_request", "request_id uuid", "uuid"
		lock = `select from going_requests where id='` + copiedFixtureRequest + `' for update`
	}
	if table == "graph_tuples" {
		lookup, parameters, typ, arguments = "dispatch_rule_project_of_node", "node_kind text,node_id text", "text,text", "$1,$2"
		lock = `select from graph_nodes where kind='issue' and id='ACME-1' for update`
	}
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(($1||'('||$2||')')::regprocedure)`, lookup, typ).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	original := strings.Replace(definition, "public."+lookup, "public.copied_probe_original", 1)
	original = strings.ReplaceAll(original, lookup+".", "copied_probe_original.")
	copiedProjectExec(t, database.Pool, original)
	copiedProjectExec(t, database.Pool, `create sequence copied_probe_calls`)
	copiedProjectExec(t, database.Pool, fmt.Sprintf(`create or replace function public.%s(%s) returns text language plpgsql volatile security invoker set search_path=pg_catalog,public as $$begin perform nextval('public.copied_probe_calls');return public.copied_probe_original(%s);end$$`, lookup, parameters, arguments))
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, lock)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	if err := tx.QueryRow(t.Context(), "update public."+name+" set "+pgx.Identifier{column}.Sanitize()+"='BETA' where ctid=$1::tid returning ctid::text", location).Scan(&location); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	called := copiedProjectValue(t, database.Pool, `select is_called::text from copied_probe_calls`) == "true"
	if called != writing {
		t.Fatalf("%s writing=%t, lookup called=%t", table, writing, called)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if writing {
		got := copiedProjectValue(t, database.Pool, "update public."+name+" set "+pgx.Identifier{column}.Sanitize()+"='BETA' where ctid=$1::tid returning "+pgx.Identifier{column}.Sanitize(), location)
		if got != "ACME" {
			t.Fatalf("%s unlocked copy=%q, want ACME", table, got)
		}
	}
}

func anOffWriterBlocksNoArrival(t *testing.T) {
	t.Helper()
	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(isolation), func(t *testing.T) {
			t.Parallel()
			for _, control := range []bool{false, true} {
				t.Run(fmt.Sprintf("first_read_holds_share=%t", control), func(t *testing.T) {
					t.Parallel()
					database := storetest.OpenCopiesOff(t)
					seedCopiedTriggerSources(t, database)
					ctx := t.Context()
					before, writing, reading, err := markState(t, database)
					if err != nil || writing || reading {
						t.Fatalf("initial copied-project state: writing=%t reading=%t error=%v", writing, reading, err)
					}
					if control {
						var definition string
						if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.dispatch_rule_project_writing()'::regprocedure)`).Scan(&definition); err != nil {
							t.Fatal(err)
						}
						firstRead := "select mark.writing into writing from public.rule_project_earlier_mark mark where mark.singleton;"
						broken := strings.Replace(definition, firstRead, strings.TrimSuffix(firstRead, ";")+" for share;", 1)
						if broken == definition {
							t.Fatal("the control could not change the first writing read")
						}
						copiedProjectExec(t, database.Pool, broken)
					}
					writer, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
					if err != nil {
						t.Fatal(err)
					}
					defer writer.Rollback(context.WithoutCancel(ctx))
					if err := writer.QueryRow(ctx, `select public.dispatch_rule_project_writing()`).Scan(&writing); err != nil || writing {
						t.Fatalf("the child's first writing read: writing=%t error=%v", writing, err)
					}
					var child string
					var project *string
					if err := writer.QueryRow(ctx, `insert into comments(issue_key,author,body)
						values ('ACME-1','{}','off-state child') returning id::text,rule_project`).Scan(&child, &project); err != nil {
						t.Fatal(err)
					}
					if project != nil {
						t.Fatalf("the off-state child %s acquired a copied project: %s", child, *project)
					}
					arrival, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer arrival.Rollback(context.WithoutCancel(ctx))
					copiedProjectExec(t, arrival, `set local lock_timeout='1s'`)
					tag, arrivalErr := arrival.Exec(ctx, `insert into server_processes(instance,signing_keys,heartbeat_at,owner_lock_protocol)
						values (gen_random_uuid(),'{fingerprint}',now(),$1)`, store.OwnerLockProtocol)
					if control {
						var refused *pgconn.PgError
						if !errors.As(arrivalErr, &refused) || refused.Code != "55P03" {
							t.Fatalf("the FOR SHARE first-read control must block registration: %v", arrivalErr)
						}
						if err := arrival.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
					} else {
						if arrivalErr != nil {
							t.Fatalf("an off-state child writer blocked the earlier build's registration: %v", arrivalErr)
						}
						if tag.RowsAffected() != 1 {
							t.Fatalf("earlier registration wrote %d rows, want 1", tag.RowsAffected())
						}
						if err := arrival.Commit(ctx); err != nil {
							t.Fatal(err)
						}
					}
					after, writing, reading, err := markState(t, database)
					want := before + 1
					if control {
						want = before
					}
					if err != nil || after != want || writing || reading {
						t.Fatalf("registration with child transaction still open: generation=%d want=%d writing=%t reading=%t error=%v", after, want, writing, reading, err)
					}
				})
			}
		})
	}
}
