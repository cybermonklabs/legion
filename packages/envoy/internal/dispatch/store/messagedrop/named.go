package messagedrop

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var tables = []string{
	"message_block_refs", "message_block_state", "message_blocks", "message_send_request_keys", "user_agent_thread_dismissed", "message_deliveries", "messages",
	"comment_block_texts_owed",
}

var (
	columns = []string{"message_id", "question_message"}
	holders = []string{"outbox_role_undelivered_notes", "ask_rewrites", "going_request_posts", "item_person_mentions", "post_body_history"}
	brokers = []string{"ci_repair_outbox"}

	tableName = `"?(?:` + strings.Join(tables, "|") + `)\b"?`

	namesTable = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using|on)\s(?:only\s)?(?:"?public"?\.)?` + tableName +
		`|\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+(?:"?public"?\.)?` + tableName +
		`|(?:^|[^\w/.'])"?(?:messages|message_deliveries)"?\.\w+|'(?:public\.)?"?(?:messages|message_deliveries)"?'::regclass`)
	namesColumn = regexp.MustCompile(`(?:^|[^\w'])(?:` + strings.Join(columns, "|") + `)(?:$|[^\w'])`)
	namesHolder = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?(?:"?public"?\.)?"?(?:` + strings.Join(holders, "|") + `)\b"?`)
	namesBroker = regexp.MustCompile(`\b(?:` + strings.Join(brokers, "|") + `)\b`)
	sqlComment  = regexp.MustCompile(`--[^\n]*`)
)

const catalog = `
	with ours as (
		select c.oid, c.relname::text as name, c.relkind, c.relname = any($1::text[]) as goes from pg_class c where c.relnamespace = 'public'::regnamespace
	)
	select 'table', name, '' from ours where goes and relkind in ('r', 'p')
	union all select 'function', p.oid::regprocedure::text, p.prosrc from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
	union all select 'view', name, pg_get_viewdef(oid) from ours where relkind in ('v', 'm')
	union all select 'policy', o.name || '.' || p.polname, concat_ws(' ', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)) from pg_policy p join ours o on o.oid = p.polrelid where not o.goes
	union all select 'trigger', o.name || '.' || t.tgname, pg_get_triggerdef(t.oid) from pg_trigger t join ours o on o.oid = t.tgrelid where not o.goes and not t.tgisinternal
	union all select 'column', o.name || '.' || a.attname, a.attname::text from pg_attribute a join ours o on o.oid = a.attrelid where not o.goes and o.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
	union all select 'constraint', o.name || '.' || c.conname, pg_get_constraintdef(c.oid) from pg_constraint c join ours o on o.oid = c.conrelid where not o.goes
	union all select 'index', o.name, pg_get_indexdef(i.indexrelid) from pg_index i join ours o on o.oid = i.indexrelid join ours t on t.oid = i.indrelid where not t.goes
	union all select 'default', o.name || '.' || a.attname, pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d join ours o on o.oid = d.adrelid join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum where not o.goes`

type catalogObject struct{ Kind, Name, Text string }

func (o catalogObject) names() bool {
	if o.Kind == "table" {
		return true
	}
	text := strings.Join(strings.Fields(strings.ToLower(sqlComment.ReplaceAllString(o.Text, ""))), " ")
	if namesTable.MatchString(text) {
		return true
	}
	if o.Kind == "function" {
		return namesHolder.MatchString(text) && namesColumn.MatchString(text)
	}
	return namesColumn.MatchString(text) && !namesBroker.MatchString(o.Name+" "+text)
}

func (o catalogObject) goes() bool {
	name, _, _ := strings.Cut(o.Name, "(")
	if table, part, of := strings.Cut(name, "."); of {
		if !slices.Contains(holders, table) {
			return false
		}
		name = part
	}
	return o.Kind == "index" || regexp.MustCompile(`\b`+regexp.QuoteMeta(name)+`\b`).MatchString(dropSQL)
}

func named(ctx context.Context, q store.Queryer) ([]catalogObject, error) {
	rows, err := q.Query(ctx, catalog, tables)
	if err != nil {
		return nil, err
	}
	objects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogObject])
	return slices.DeleteFunc(objects, func(object catalogObject) bool { return !object.names() }), err
}

// Named lists each object of the catalog that is a message table, or that names one or a column which names a message. What
// belongs to a message table goes with it, so only the table is listed. The list is empty once the tables are gone.
func Named(ctx context.Context, q store.Queryer) ([]string, error) {
	objects, err := named(ctx, q)
	return sorted(objects), err
}

func sorted(objects []catalogObject) []string {
	names := make([]string, len(objects))
	for index, object := range objects {
		names[index] = fmt.Sprintf("%s %s", object.Kind, object.Name)
	}
	slices.Sort(names)
	return names
}
