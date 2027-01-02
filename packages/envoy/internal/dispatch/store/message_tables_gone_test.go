//go:build testhooks

package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const recordsOfTheCopy = `select jsonb_build_object(
	'copy', (select jsonb_agg(r) from moved_posts_copy r),
	'parties', (select jsonb_agg(r) from comment_parties_cursor r),
	'builds', (select jsonb_agg(r order by seq) from server_build_announcements r),
	'fill', (select jsonb_agg(r order by table_name) from key_fills r),
	'migrations', (select jsonb_agg(version order by version) from schema_migrations))::text`

const recordsOfTheCopyLeft = `select concat_ws(', ', to_regclass('public.moved_posts_copy'), to_regclass('public.comment_parties_cursor'),
	(select attname from pg_attribute where attrelid = 'public.server_build_announcements'::regclass and attname = 'reads_no_message_table'),
	(select table_name from key_fills where table_name = 'moved_post_writers'))`

func dropMessageTablesAsAServer(t *testing.T, database *Store) {
	t.Helper()
	text, err := MigrationText(messageTablesGone)
	if err != nil {
		t.Fatal(err)
	}
	execScript(t, t.Context(), database, "drop the message tables", `delete from server_build_announcements;`+text+
		`insert into server_build_announcements (commit) values ('a-build')`)
	if stands := readText(t, database, `select coalesce(to_regclass('public.messages')::text, '')`); stands != "" {
		t.Fatalf("the table %s stands after the drop", stands)
	}
}

func TestTheRecordsOfTheCopyStayWhileAMessageTableStands(t *testing.T) {
	t.Parallel()
	served, unused := openStoreThatServed(t), openMigratedTestStore(t, messageTablesGone)
	changeRow(t, served, `update moved_posts_copy set windows_cursor = gen_random_uuid()`)
	before := readText(t, served, recordsOfTheCopy)
	err := served.Migrate(t.Context())
	for _, says := range []string{"nothing has changed", "First runs: the release directly before", "dispatch: the message tables are gone"} {
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("beside a message table the migration ends with %v, want it to say %q", err, says)
		}
	}
	if err == nil {
		t.FailNow()
	}
	if after := readText(t, served, recordsOfTheCopy); after != before {
		t.Errorf("the refused migration left\n%s\nwant\n%s", after, before)
	}

	dropMessageTablesAsAServer(t, served)
	for name, database := range map[string]*Store{"with windows that no pass has marked": served, "that never had a server": unused} {
		if err := database.Migrate(t.Context()); err != nil {
			t.Errorf("a database %s: %v", name, err)
		} else if left := readText(t, database, recordsOfTheCopyLeft); left != "" {
			t.Errorf("a database %s keeps %s", name, left)
		}
	}
}

func TestANewDatabaseHasTheSchemaThatTheStepLeaves(t *testing.T) {
	t.Parallel()
	served, unused := openStoreThatServed(t), openMigratedTestStore(t, messageTablesGone)
	dropMessageTablesAsAServer(t, served)
	var schemas []string
	for _, database := range []*Store{served, unused} {
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		schemas = append(schemas, pgmigrate.WithoutComments(schemaDump(t, database.Pool.Config().ConnString())))
	}
	if diff := dbcompare.SchemaDiff(schemas[0], schemas[1]); diff != "" {
		t.Errorf("the schema of a database whose server dropped the message tables (-) against that of a new database (+):\n%s", diff)
	}
}

var (
	columnsOfMessages = []string{"message_id", "question_message"}
	holdersOfMessages = []string{"outbox_role_undelivered_notes", "ask_rewrites", "going_request_posts", "item_person_mentions", "post_body_history"}

	nameOfMessageTable = `"?(?:` + strings.Join(messageTables, "|") + `)\b"?`

	namesMessageTable = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using|on)\s(?:only\s)?(?:"?public"?\.)?` + nameOfMessageTable +
		`|\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+(?:"?public"?\.)?` + nameOfMessageTable +
		`|(?:^|[^\w/.'])"?(?:messages|message_deliveries)"?\.\w+|'(?:public\.)?"?(?:messages|message_deliveries)"?'::regclass`)
	namesMessageColumn  = regexp.MustCompile(`(?:^|[^\w'])(?:` + strings.Join(columnsOfMessages, "|") + `)(?:$|[^\w'])`)
	namesMessageHolder  = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?(?:"?public"?\.)?"?(?:` + strings.Join(holdersOfMessages, "|") + `)\b"?`)
	namesCIRepairOutbox = regexp.MustCompile(`\bci_repair_outbox\b`)
	commentInSQL        = regexp.MustCompile(`--[^\n]*`)
)

const catalogBesideMessages = `
	with ours as (
		select c.oid, c.relname::text as name, c.relkind, c.relname = any($1::text[]) as goes from pg_class c where c.relnamespace = 'public'::regnamespace
	)
	select 'table', name, '' from ours where goes and relkind in ('r', 'p')
	union all select 'function', p.oid::regprocedure::text, coalesce(pg_get_function_sqlbody(p.oid), p.prosrc) from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
	union all select 'view', name, pg_get_viewdef(oid) from ours where relkind in ('v', 'm')
	union all select 'policy', o.name || '.' || p.polname, concat_ws(' ', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)) from pg_policy p join ours o on o.oid = p.polrelid where not o.goes
	union all select 'trigger', o.name || '.' || t.tgname, pg_get_triggerdef(t.oid) from pg_trigger t join ours o on o.oid = t.tgrelid where not o.goes and not t.tgisinternal
	union all select 'column', o.name || '.' || a.attname, a.attname::text from pg_attribute a join ours o on o.oid = a.attrelid where not o.goes and o.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
	union all select 'constraint', o.name || '.' || c.conname, pg_get_constraintdef(c.oid) from pg_constraint c join ours o on o.oid = c.conrelid where not o.goes
	union all select 'index', o.name, pg_get_indexdef(i.indexrelid) from pg_index i join ours o on o.oid = i.indexrelid join ours t on t.oid = i.indrelid where not t.goes
	union all select 'default', o.name || '.' || a.attname, pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d join ours o on o.oid = d.adrelid join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum where not o.goes`

func objectsThatNameAMessage(t *testing.T, database *Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), catalogBesideMessages, messageTables)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Kind, Name, Text string }])
	if err != nil {
		t.Fatal(err)
	}
	var naming []string
	for _, object := range objects {
		text := strings.Join(strings.Fields(strings.ToLower(commentInSQL.ReplaceAllString(object.Text, ""))), " ")
		names := object.Kind == "table" || namesMessageTable.MatchString(text)
		if object.Kind == "function" {
			names = names || namesMessageHolder.MatchString(text) && namesMessageColumn.MatchString(text)
		} else {
			names = names || namesMessageColumn.MatchString(text) && !namesCIRepairOutbox.MatchString(object.Name+" "+text)
		}
		if names {
			naming = append(naming, fmt.Sprintf("%s %s", object.Kind, object.Name))
		}
	}
	return naming
}

func TestNoDatabaseObjectNamesAMessageTable(t *testing.T) {
	t.Parallel()
	before := objectsThatNameAMessage(t, openTestStoreWithMessages(t))
	for _, name := range []string{"table messages", "column post_body_history.message_id", "function messages_row_security_stamp()", "index item_person_mentions_message"} {
		if !slices.Contains(before, name) {
			t.Errorf("before the drop, the search does not find the %s", name)
		}
	}
	for _, name := range objectsThatNameAMessage(t, openTestStore(t)) {
		t.Errorf("the %s names a message table, or a column that names a message, and these are gone", name)
	}
}

func TestNoIndexIsOwedOnATableThatIsGone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	owed, err := database.OwableIndexes()
	if err != nil || len(owed) == 0 {
		t.Fatalf("read the owed indexes: %d, %v", len(owed), err)
	}
	for _, index := range owed {
		var stands bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, index.Schema+"."+index.Table).Scan(&stands); err != nil || !stands {
			t.Errorf("%s is owed, and its table %s stands: %t (%v)", index.Name(), index.Table, stands, err)
		}
	}
}
