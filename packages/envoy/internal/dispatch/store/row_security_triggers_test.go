//go:build testhooks

package store

import (
	"cmp"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionTieOlderThanItsSessionTakesTheSessionsProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	changeRow(t, database, `insert into session_owners (session_id, login) values ('early', 'carol')`)
	const tie = `select to_jsonb(t) from session_owners t where session_id = 'early'`
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, tie), `{"login":"carol", "project_key":null, "owner":"session:early"}`)

	use := SessionUse{Session: "early", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true}
	if _, err := RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t where id = 'early'`), `{"project_key":"ALPHA"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, tie), `{"login":"carol", "project_key":"ALPHA", "owner":null, "parties":null}`)
}

const looserIndex = "another index serves only a part of a key that it looks up, and one plan can take that one"

// withoutOnePlan are the key functions that onePlanFunctions leaves out, by the reason why.
var withoutOnePlan = map[string][]string{
	looserIndex: {
		"going_plan_rows_row_security_stamp()",
		"search_text_versions_spec_row_security_stamp()",
	},
	"it writes, so its settings would reach the triggers of others": {
		"agent_sessions_row_security_propagate()",
		"artifact_versions_row_security_propagate()",
		"artifacts_row_security_propagate()",
		"asks_row_security_propagate()",
		"check_results_row_security_propagate()",
		"ci_workflow_runs_row_security_propagate()",
		"components_row_security_propagate()",
		"definitions_row_security_propagate()",
		"delivery_runs_row_security_propagate()",
		"deploys_row_security_propagate()",
		"events_row_security_propagate()",
		"going_plan_rows_row_security_propagate()",
		"going_plans_row_security_propagate()",
		"going_request_posts_row_security_propagate()",
		"going_request_sources_row_security_propagate()",
		"going_requests_row_security_propagate()",
		"going_runs_row_security_propagate()",
		"graph_nodes_row_security_propagate()",
		"handoffs_row_security_propagate()",
		"issues_row_security_propagate()",
		"merge_bot_stagings_row_security_propagate()",
		"merge_window_merge_groups_row_security_propagate()",
		"messages_row_security_propagate()",
		"priority_nodes_row_security_propagate()",
		"projects_row_security_propagate()",
		"pull_request_item_heads_row_security_propagate()",
		"pull_request_items_row_security_propagate()",
		"request_key_steps_row_security_propagate()",
		"search_text_versions_row_security_propagate()",
		"workflow_nodes_row_security_propagate()",
		"workflow_tuples_row_security_propagate()",
	},
	"it writes too, and has had the first setting alone since its first file, because a measurement required it": {
		"comments_row_security_propagate()",
	},
}

// comparedColumn finds the column of p that an index can serve in a condition. A cast of the column keeps an index out, so a
// key that is looked up with a cast is not judged, also where another index gives the order that the statement asks for.
var comparedColumn = regexp.MustCompile(`^\(?p\.(\w+) = | = p\.(\w+)\)?$`)

const looserIndexesOf = `with held as (
		select i.indexrelid, i.indisunique, array(
			select coalesce(a.attname::text, '') from unnest(i.indkey::int2[]) with ordinality k(number, place)
			left join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.number and k.number <> 0
			where k.place <= i.indnkeyatts order by k.place) as columns
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am m on m.oid = c.relam
		where i.indrelid = ('public.' || $1)::regclass and m.amname = 'btree' and i.indpred is null
	), served as (
		select *, columns[:coalesce((select min(place) from unnest(columns) with ordinality c(name, place) where name <> all($2::text[])), cardinality(columns) + 1) - 1] as serves
		from held
	), keys as (select columns from held where indisunique and columns <@ $2::text[])
	select array(select loose.indexrelid::regclass::text from served loose
		where cardinality(loose.serves) > 0 and exists (select from keys) and not exists (select from keys where keys.columns <@ loose.serves) order by 1)`

// While an average value of the part has about one row, PostgreSQL prices both indexes alike, so which one the plan takes is
// chance. A count of what a plan reads finds the wrong one only in some runs.
func TestAFunctionWithOnePlanLooksUpNoKeyThatALooserIndexServes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var found []string
	for _, name := range stampedTables() {
		sources, err := RowSecurityClasses.stampSourcePlan(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			columns := []string{}
			for _, term := range conjuncts(source.Join) {
				if compared := comparedColumn.FindStringSubmatch(term); compared != nil && !strings.Contains(term, " or ") {
					columns = append(columns, cmp.Or(compared[1], compared[2]))
				}
			}
			var looser []string
			if err := database.Pool.QueryRow(t.Context(), looserIndexesOf, source.Table, columns).Scan(&looser); err != nil {
				t.Fatalf("the indexes of %s: %v", source.Table, err)
			}
			if len(looser) != 0 {
				t.Logf("%s looks up %s by %v, and %v serves a part of it", name, source.Table, columns, looser)
				found = append(found, name+"_row_security_stamp()")
			}
		}
	}
	slices.Sort(found)
	if found = slices.Compact(found); !slices.Equal(found, withoutOnePlan[looserIndex]) {
		t.Errorf("a looser index serves a part of a key that %v look up, want those that withoutOnePlan names for it: %v", found, withoutOnePlan[looserIndex])
	}
}

func TestTheOnePlanFilesPassOverAStampThatAServerDropped(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := onePlanSession(t, database).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, function := range droppedWhileServing {
		if _, err := tx.Exec(t.Context(), `drop function public.`+function+` cascade`); err != nil {
			t.Fatal(err)
		}
	}
	for _, render := range []func() (string, error){RowSecurityOnePlanDownSQL, RowSecurityOnePlanSQL} {
		sql, err := render()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Errorf("the file fails where a server has dropped %v: %v", droppedWhileServing, err)
		}
	}
}

// replacedBeforeOnePlan are the files that replace a function of onePlanFunctions without its settings, and that every
// database runs before 20261231060000_one_plan gives them.
var replacedBeforeOnePlan = []string{
	"20261229080205_content_writer_keys.up.sql",
	"20261229080210_content_row_security_functions.up.sql",
	"20261229080223_retained_document_revisions.up.sql",
	"20261229080224_retained_search_maintenance.up.sql",
	"20261229080225_issue_sessions_parent.up.sql",
	"20261229080235_issue_list_and_run_security.up.sql",
	"20261229080300_role_holder_revision_keys.up.sql",
	"20261229080306_doc_room_state_keys.up.sql",
	"20261230165500_node_changed_event_keys.up.sql",
}

type functionHead struct {
	name     string
	settings map[string]string
}

func sqlStatements(sql string) (statements [][]pgmigrate.Token) {
	reader := pgmigrate.Tokens(sql)
	var statement []pgmigrate.Token
	for token := reader.Next(); ; token = reader.Next() {
		if token.Kind != pgmigrate.TokenEnd && (token.Kind != pgmigrate.TokenSemicolon || token.Depth != 0) {
			statement = append(statement, token)
			continue
		}
		if len(statement) != 0 {
			statements = append(statements, statement)
		}
		if token.Kind == pgmigrate.TokenEnd {
			return statements
		}
		statement = nil
	}
}

func functionHeads(sql string) []functionHead {
	return readFunctionHeads(sql, false)
}

func readFunctionHeads(sql string, procedural bool) (heads []functionHead) {
	for _, statement := range sqlStatements(sql) {
		if head, ok := readFunctionHead(sql, statement); ok {
			heads = append(heads, head)
			continue
		}
		if !procedural && !statement[0].IsWord(sql, "do") {
			continue
		}
		for i, token := range statement {
			if head, ok := readFunctionHead(sql, statement[i:]); procedural && ok {
				heads = append(heads, head)
				break
			}
			if token.Kind == pgmigrate.TokenString {
				heads = append(heads, readFunctionHeads(literalText(sql, token), true)...)
			}
		}
	}
	return heads
}

func literalText(sql string, token pgmigrate.Token) string {
	literal := sql[token.Start:token.End]
	if token.DollarString {
		tag := literal[:strings.Index(literal[1:], "$")+2]
		return strings.TrimSuffix(strings.TrimPrefix(literal, tag), tag)
	}
	_, quoted, _ := strings.Cut(literal, "'")
	return strings.ReplaceAll(strings.TrimSuffix(quoted, "'"), "''", "'")
}

func doBodies(sql string) (bodies []string) {
	for _, statement := range sqlStatements(sql) {
		if !statement[0].IsWord(sql, "do") {
			continue
		}
		for _, token := range statement[1:] {
			if token.Kind == pgmigrate.TokenString {
				bodies = append(bodies, sql[token.Start:token.End])
			}
		}
	}
	return bodies
}

func readFunctionHead(sql string, statement []pgmigrate.Token) (functionHead, bool) {
	at := func(i int) pgmigrate.Token {
		if i < len(statement) {
			return statement[i]
		}
		return pgmigrate.Token{Kind: pgmigrate.TokenEnd}
	}
	i := 1
	if at(1).IsWord(sql, "or") && at(2).IsWord(sql, "replace") {
		i = 3
	}
	if !at(0).IsWord(sql, "create") || !at(i).IsWord(sql, "function") {
		return functionHead{}, false
	}
	name, named := at(i + 1).Name(sql)
	i += 2
	if dot := at(i); dot.Kind == pgmigrate.TokenOther && sql[dot.Start:dot.End] == "." {
		if name != "public" {
			return functionHead{}, false
		}
		name, named = at(i + 1).Name(sql)
		i += 2
	}
	if !named || at(i).Kind != pgmigrate.TokenOpen {
		return functionHead{}, false
	}
	for depth := at(i).Depth; i < len(statement) && (at(i).Kind != pgmigrate.TokenClose || at(i).Depth != depth); {
		i++
	}
	head := functionHead{name: name, settings: map[string]string{}}
	for ; i < len(statement); i++ {
		setting, ok := at(i + 1).Name(sql)
		if !at(i).IsWord(sql, "set") || !ok {
			continue
		}
		value := at(i + 2)
		if value.IsWord(sql, "to") || value.Kind == pgmigrate.TokenOther && sql[value.Start:value.End] == "=" {
			value = at(i + 3)
		}
		if word, isName := value.Name(sql); isName {
			head.settings[setting] = word
		} else if value.Kind == pgmigrate.TokenString && strings.HasPrefix(sql[value.Start:value.End], "'") {
			head.settings[setting] = literalText(sql, value)
		}
	}
	return head, true
}

func (head functionHead) holds(settings map[string]string) bool {
	for setting, value := range settings {
		if head.settings[setting] != value {
			return false
		}
	}
	return true
}

const primaryKeyReadVersion = "20261231231143"

var earlierPrimaryKeyStampDefinitions = []string{
	"20261229080210_content_row_security_functions.up.sql",
	"20261229080223_retained_document_revisions.up.sql",
	"20261229080306_doc_room_state_keys.up.sql",
}

// A deployed database runs a file with a lower number after the higher ones that it has already, and the function then loses
// the settings. A test database runs the files in the order of their numbers, so only the text shows it.
func TestNoLaterFileTakesTheSettingsOfAKeyFunction(t *testing.T) {
	t.Parallel()
	ours := map[string]bool{}
	for _, function := range onePlanFunctions {
		name, _, _ := strings.Cut(function, "(")
		ours[name] = true
	}
	shortReads := map[string]bool{}
	for _, head := range functionHeads(heldMigration(t, "migrations/"+primaryKeyReadVersion+"_primary_key_stamp_read.up.sql")) {
		shortReads[head.name] = true
	}
	if len(shortReads) != 72 {
		t.Fatalf("found %d stamps in the primary-key read migration, want 72", len(shortReads))
	}
	onePlan := functionHeads("create function settings() " + planOnceSetting + " " + searchIndexSetting + " as $$ $$;")
	if len(onePlan) != 1 || len(onePlan[0].settings) != 2 {
		t.Fatalf("read the settings %q and %q as %+v, want two", planOnceSetting, searchIndexSetting, onePlan)
	}
	without := func(sql string) (names []string) {
		for _, head := range functionHeads(sql) {
			if ours[head.name] && !head.holds(onePlan[0].settings) {
				names = append(names, head.name)
			}
		}
		return names
	}
	restores := func(sql string) (names []string) {
		for _, head := range functionHeads(sql) {
			if shortReads[head.name] {
				names = append(names, head.name)
			}
		}
		for _, body := range doBodies(sql) {
			for name := range shortReads {
				if strings.Contains(strings.ToLower(body), name) {
					names = append(names, name)
				}
			}
		}
		slices.Sort(names)
		return names
	}
	files, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := path.Base(file)
		if strings.HasSuffix(name, "_baseline.up.sql") {
			continue
		}
		sql, err := migrationFiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if name < primaryKeyReadVersion && !slices.Contains(earlierPrimaryKeyStampDefinitions, name) {
			for _, function := range restores(string(sql)) {
				t.Errorf("%s can replace %s after the primary-key read migration has run", name, function)
			}
		}
		if slices.Contains(replacedBeforeOnePlan, name) {
			continue
		}
		if names := without(string(sql)); len(names) != 0 {
			t.Errorf("%s replaces %v without `%s %s`: a database that has 20261231060000_one_plan loses the settings", name, names, planOnceSetting, searchIndexSetting)
		}
	}
	const head = "create or replace function public.issue_facts_row_security_stamp() returns trigger language plpgsql set search_path = public"
	if got := without(head + " as $$ begin return new; end $$;"); !slices.Equal(got, []string{"issue_facts_row_security_stamp"}) {
		t.Errorf("control: a file that drops the settings is not found: %v", got)
	}
	if got := without(head + " " + planOnceSetting + " " + searchIndexSetting + " as $$ begin return new; end $$;"); len(got) != 0 {
		t.Errorf("control: a file that names both settings is refused: %v", got)
	}
	if got := without(head + " as $$ begin perform '" + planOnceSetting + " " + searchIndexSetting + "'; end $$;"); !slices.Equal(got, []string{"issue_facts_row_security_stamp"}) {
		t.Errorf("control: a file whose body alone names the settings is not found: %v", got)
	}
	for _, control := range []struct {
		sql     string
		without bool
	}{
		{"do $restore$ begin execute $function$" + head + " as $$ begin return new; end $$$function$; end $restore$;", true},
		{"do $$ begin execute '" + head + " as ''begin return new; end'''; end $$;", true},
		{"do $outer$ begin " + head + " as $$ begin return new; end $$; end $outer$;", true},
		{"do $outer$ declare found boolean; begin if true then " + head + " as $$ begin return new; end $$; end if; end $outer$;", true},
		{"do $outer$ begin " + head + " " + planOnceSetting + " " + searchIndexSetting + " as $$ begin return new; end $$; end $outer$;", false},
		{"do $restore$ begin execute $function$" + head + " " + planOnceSetting + " " + searchIndexSetting + " as $$ begin return new; end $$$function$; end $restore$;", false},
	} {
		if got := without(control.sql); slices.Equal(got, []string{"issue_facts_row_security_stamp"}) != control.without {
			t.Errorf("control: %q is found without the settings as %v, want %t", control.sql, got, control.without)
		}
	}
	const stamp, rest = "public.comment_blocks_row_security_stamp", "() returns trigger language plpgsql as $$ begin return new; end $$;"
	for _, control := range []struct {
		sql   string
		found bool
	}{
		{"create or replace\nfunction " + stamp + rest, true},
		{"create or replace function /* restored */ " + stamp + rest, true},
		{"create or replace function -- restored\n" + stamp + rest, true},
		{"create or replace function /* restored /* twice */ still restored */ " + stamp + rest, true},
		{`create or replace function "public" . COMMENT_BLOCKS_ROW_SECURITY_STAMP` + rest, true},
		{`create or replace function "comment_blocks_row_security_stamp"` + rest, true},
		{"create or replace function " + stamp + "() returns trigger language plpgsql as 'begin return new; end';", true},
		{"select 1; create function " + stamp + "(integer) returns trigger language plpgsql as $f$ begin return new; end $f$;", true},
		{"do $$ begin execute format('create or replace function %s() returns trigger language plpgsql as $f$ begin return new; end $f$', 'public.COMMENT_BLOCKS_ROW_SECURITY_STAMP'); end $$;", true},
		{"do $$ begin raise notice 'no stamp here'; end $$;", false},
		{`create or replace function "PUBLIC".comment_blocks_row_security_stamp` + rest, false},
		{`create or replace function "COMMENT_BLOCKS_ROW_SECURITY_STAMP"` + rest, false},
		{"create or replace function other." + strings.TrimPrefix(stamp, "public.") + rest, false},
		{"select 'create or replace function " + stamp + "() returns trigger language plpgsql as $$ begin return new; end $$';", false},
		{"create or replace function public.other_row_security_stamp() returns trigger language plpgsql as $$ begin perform 'create function " + stamp + "()'; end $$;", false},
	} {
		if got := restores(control.sql); (len(got) != 0) != control.found {
			t.Errorf("control: %q restores %v, want a primary-key read stamp found %t", control.sql, got, control.found)
		}
	}
}

func TestEachKeyFunctionHasOnePlanOrAReason(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var want []string
	for reason, functions := range withoutOnePlan {
		if reason == "" {
			t.Errorf("%v have no reason", functions)
		}
		want = append(want, functions...)
	}
	slices.Sort(want)
	without := func(q Queryer) []string {
		return readNames(t, q, `select p.oid::regprocedure::text from pg_proc p where `+keyFunctionsHeld+`
			and not coalesce(p.proconfig, '{}') @> array['enable_seqscan=off', 'plan_cache_mode=force_generic_plan']`)
	}
	writing := func(q Queryer) []string {
		return readNames(t, q, `select p.oid::regprocedure::text from pg_proc p where `+keyFunctionsHeld+`
			and 'enable_seqscan=off' = any(p.proconfig)
			and p.prosrc ~* '\m(insert\s+into|delete\s+from|merge\s+into|update\s+(only\s+)?[a-z_.]+(\s+[a-z_]+)?\s+set)\M'`)
	}
	got := without(database.Pool)
	for _, function := range got {
		if !slices.Contains(want, function) {
			t.Errorf("%s lacks a setting of `%s`: give it both in a migration and add it to onePlanFunctions, or add it to withoutOnePlan with the reason", function, strings.TrimSpace(onePlanSettings))
		}
	}
	for _, function := range want {
		if !slices.Contains(got, function) {
			t.Errorf("%s has both settings or is gone: take it out of withoutOnePlan", function)
		}
	}
	if got := writing(database.Pool); len(got) != 0 {
		t.Errorf("%v write under settings that the triggers of others would inherit", got)
	}

	for _, function := range onePlanFunctions {
		name, stamp := tableOfStamp(function)
		if !stamp {
			continue
		}
		rendered, err := RowSecurityClasses.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(rendered, onePlanSettings+" as $$") != strings.Count(rendered, "_row_security_stamp() returns trigger") {
			t.Errorf("the generator renders %s without its settings, so a migration that replaces it would lose them", function)
		}
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `create function public.newcomers_row_security_stamp() returns trigger language plpgsql as $$ begin return new; end $$;
		create function public.writers_row_security_stamp() returns trigger language plpgsql set enable_seqscan = off as $$
			begin update public.issues held set title = held.title where held.key = new.key; return new; end $$`); err != nil {
		t.Fatal(err)
	}
	if got := without(tx); !slices.Contains(got, "newcomers_row_security_stamp()") {
		t.Error("control: a new key function without the settings is not found")
	}
	if got := writing(tx); !slices.Equal(got, []string{"writers_row_security_stamp()"}) {
		t.Errorf("control: the functions that write under the settings are %v, want the planted one", got)
	}
}
