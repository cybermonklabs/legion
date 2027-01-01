package store_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var messageTables = []string{
	"message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys", "messages", "user_agent_thread_dismissed",
}

const (
	messageTableName   = `"?(?:messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys|user_agent_thread_dismissed)\b"?`
	messageColumnTable = `"?(?:post_body_history|going_request_posts|ask_rewrites|outbox_role_undelivered_notes|item_person_mentions)\b"?`
)

var (
	namesMessageTable = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using|on)\s(?:only\s)?(?:"?public"?\.)?` + messageTableName +
		`|\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+(?:"?public"?\.)?` + messageTableName +
		`|(?:^|[^\w/.'])"?(?:messages|message_deliveries)"?\.\w+|'(?:public\.)?"?(?:messages|message_deliveries)"?'::regclass`)
	namesMessageColumn = regexp.MustCompile(`(?:^|[^\w'])(?:message_id|question_message)(?:$|[^\w'])`)
	namesColumnTable   = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?(?:"?public"?\.)?` + messageColumnTable)
	sqlComment         = regexp.MustCompile(`--[^\n]*`)
)

type catalogObject struct{ Kind, Name, Text string }

func catalogObjects(t *testing.T, database *store.Store) []catalogObject {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with ours as (
			select c.oid, c.relname::text as name, c.relkind, c.relname = any($1::text[]) as goes from pg_class c where c.relnamespace = 'public'::regnamespace
		)
		select 'table', name, '' from ours where goes
		union all select 'function', p.oid::regprocedure::text, p.prosrc from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
		union all select 'view', name, pg_get_viewdef(oid) from ours where relkind in ('v', 'm')
		union all select 'policy', o.name || '.' || p.polname, concat_ws(' ', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)) from pg_policy p join ours o on o.oid = p.polrelid where not o.goes
		union all select 'trigger', o.name || '.' || t.tgname, pg_get_triggerdef(t.oid) from pg_trigger t join ours o on o.oid = t.tgrelid where not o.goes and not t.tgisinternal
		union all select 'column', o.name || '.' || a.attname, a.attname::text from pg_attribute a join ours o on o.oid = a.attrelid where not o.goes and o.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
		union all select 'constraint', o.name || '.' || c.conname, pg_get_constraintdef(c.oid) from pg_constraint c join ours o on o.oid = c.conrelid where not o.goes
		union all select 'index', o.name, pg_get_indexdef(i.indexrelid) from pg_index i join ours o on o.oid = i.indexrelid join ours t on t.oid = i.indrelid where not t.goes
		union all select 'default', o.name || '.' || a.attname, pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d join ours o on o.oid = d.adrelid join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum where not o.goes`, messageTables)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogObject])
	if err != nil {
		t.Fatal(err)
	}
	return objects
}

func (o catalogObject) namesAMessageTable() bool {
	if o.Kind == "table" {
		return true
	}
	text := strings.Join(strings.Fields(strings.ToLower(sqlComment.ReplaceAllString(o.Text, ""))), " ")
	if namesMessageTable.MatchString(text) {
		return true
	}
	if o.Kind == "function" && !namesColumnTable.MatchString(text) {
		return false
	}
	return namesMessageColumn.MatchString(text)
}

var stillNamesAMessageTable = []string{
	"column ask_rewrites.question_message",
	"column going_request_posts.message_id",
	"column item_person_mentions.message_id",
	"column outbox_role_undelivered_notes.message_id",
	"column post_body_history.message_id",
	"constraint going_request_posts.going_request_posts_one_post",
	"constraint item_person_mentions.item_person_mentions_check",
	"constraint item_person_mentions.item_person_mentions_message_id_fkey",
	"constraint outbox_role_undelivered_notes.outbox_role_undelivered_notes_posted_check",
	"constraint post_body_history.post_body_history_message_id_fkey",
	"constraint post_body_history.post_body_history_one_owner",
	"function broadcasts_row_security_stamp()",
	"function comment_deliveries_row_security_stamp()",
	"function comment_list_mark_document(uuid,text)",
	"function comment_message_delete(uuid,timestamp with time zone,jsonb)",
	"function comments_direct_row_security_stamp()",
	"function delivery_intents_row_security_stamp()",
	"function dispatch_direct_message_keys(text)",
	"function dispatch_lock_going_inputs(uuid,text[],text[],uuid[],uuid[])",
	"function dispatch_message_search_keys(tsquery,text,integer)",
	"function dispatch_search_items_statement(text,text,boolean,boolean)",
	"function dispatch_search_items_terms(tid[],text,jsonb)",
	"function embedding_window_states_row_security_stamp()",
	"function embeddings_owner_project_key(text,text)",
	"function embeddings_row_security_stamp()",
	"function events_row_security_stamp()",
	"function going_events_row_security_stamp()",
	"function going_request_posts_row_security_stamp()",
	"function going_request_sources_row_security_stamp()",
	"function graph_nodes_question_revisions()",
	"function item_blocks_owe()",
	"function item_person_mentions_row_security_stamp()",
	"function kept_delivery_expiries_row_security_stamp()",
	"function meaning_vectors_owner(text,text)",
	"function meaning_vectors_owner_changed()",
	"function message_block_state_row_security_stamp()",
	"function message_blocks_row_security_stamp()",
	"function message_comments_make(uuid[])",
	"function message_deliveries_row_security_stamp()",
	"function message_send_request_keys_row_security_stamp()",
	"function message_thread_head(uuid)",
	"function message_thread_session(uuid)",
	"function messages_row_security_propagate()",
	"function messages_row_security_stamp()",
	"function post_body_history_row_security_stamp()",
	"function refs_decisions_forms_owe_inserted_message_block_refs()",
	"function refs_decisions_forms_relay()",
	"function refs_forms_owe_deleted_message_block_refs()",
	"function refs_one_source_relay()",
	"function refs_result_forms_relay()",
	"function refs_store_forms_relay()",
	"function request_keys_row_security_stamp()",
	"function search_items_row_security_stamp()",
	"function search_text_versions_row_security_stamp()",
	"function user_agent_thread_dismissed_clear()",
	"function user_agent_thread_dismissed_row_security_stamp()",
	"function user_threads_row_security_stamp()",
	"function write_comment_attempt_of_message()",
	"function write_comment_dismissal_of_message()",
	"function write_comment_history_of_message()",
	"function write_comment_person_of_message()",
	"function write_comment_source_of_message()",
	"function write_message_attempt_of_comment()",
	"function write_suggestions_row_security_stamp()",
	"index going_request_posts_message",
	"index item_person_mentions_message",
	"index post_body_history_message",
	"table message_block_refs",
	"table message_block_state",
	"table message_blocks",
	"table message_deliveries",
	"table message_send_request_keys",
	"table messages",
	"table user_agent_thread_dismissed",
	"trigger ask_rewrites.name_question_comment_of_message",
	"trigger going_request_posts.write_comment_source_of_message",
	"trigger going_request_posts.zz_row_security_stamp",
	"trigger item_person_mentions.write_comment_person_of_message",
	"trigger item_person_mentions.zz_row_security_stamp",
	"trigger post_body_history.write_comment_history_of_message",
	"trigger post_body_history.zz_row_security_stamp",
	"view graph_edges",
}

// TestNoDatabaseObjectNamesAMessageTable reads the whole catalog of a migrated database. What belongs to a message table itself
// goes with it, so only the table is named. The list holds what still names one.
func TestNoDatabaseObjectNamesAMessageTable(t *testing.T) {
	t.Parallel()
	named := []string{}
	for _, object := range catalogObjects(t, storetest.Open(t)) {
		if object.namesAMessageTable() {
			named = append(named, fmt.Sprintf("%s %s", object.Kind, object.Name))
		}
	}
	slices.Sort(named)
	for _, name := range named {
		if !slices.Contains(stillNamesAMessageTable, name) {
			t.Errorf("the %s names a message table or its column, which the drop takes away", name)
		}
	}
	for _, name := range stillNamesAMessageTable {
		if !slices.Contains(named, name) {
			t.Errorf("the %s names no message table any more: take it from the list", name)
		}
	}
}
