//go:build testhooks

package asof_test

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var policiesWithoutARule = []string{"going_request_posts", "search_opened_hits", "search_records"}

var withAProjectAlways = strings.NewReplacer(
	"((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true)))))",
	"( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))",
	" OR ((project_key IS NULL) AND ( SELECT dispatch_viewer_open() AS dispatch_viewer_open))", "")

// PostgreSQL writes both conditions out of its own parse, so only a difference of meaning shows.
func TestEachRuleOfAPastReadIsThePolicyOfItsTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	written := func(table, condition string) (got string) {
		t.Helper()
		relation := pgx.Identifier{"public", table}.Sanitize()
		if _, err := tx.Exec(t.Context(), `create policy rule_of_a_past_read on `+relation+` using (`+condition+`)`); err != nil {
			t.Fatalf("make a policy of the rule of %s: %v", table, err)
		}
		if err := tx.QueryRow(t.Context(), `select pg_get_expr(polqual, polrelid) from pg_policy
			where polrelid = $1::regclass and polname = 'rule_of_a_past_read'`, relation).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `drop policy rule_of_a_past_read on `+relation); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, table := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		var exists bool
		var policies string
		if err := tx.QueryRow(t.Context(), `select to_regclass($1) is not null,
			coalesce((select string_agg('(' || pg_get_expr(p.polqual, p.polrelid) || ')', ' or ' order by p.polname desc) from pg_policy p
				where p.polrelid = to_regclass($1) and p.polpermissive and p.polcmd in ('*', 'r') and to_regrole($2)::oid = any(p.polroles)), '')`,
			pgx.Identifier{"public", table}.Sanitize(), store.RequestRole).Scan(&exists, &policies); err != nil {
			t.Fatal(err)
		}
		rule, ruled := store.RequestRule(table)
		switch {
		case !exists:
		case ruled && policies == "":
			t.Errorf("%s has a rule for a past read and no policy for requests", table)
		case ruled:
			got, want := written(table, rule), written(table, policies)
			if table == "issues" {
				got = withAProjectAlways.Replace(got)
			}
			if got != want {
				t.Errorf("a past read holds %s to\n%s\nand its policy is\n%s", table, got, want)
			}
		case store.RowSecurityClasses[table].Class == store.RowSecurityNone:
		case policies != "" && policies != "(false)" && !slices.Contains(policiesWithoutARule, table):
			t.Errorf("%s has a policy for requests, and a past read has no rule for it: %s", table, policies)
		}
	}
	for _, table := range asof.TablesUntilTheirPolicy() {
		if _, ruled := asof.RequestRules()[table]; ruled {
			t.Errorf("%s has a policy, so it reads under its rule and no list names it", table)
		}
	}
}

func TestARequestReadsAtAPastTimeNoRelationThatNothingHolds(t *testing.T) {
	t.Parallel()
	cut := mustCut(t, "2026-12-01T00:00:00Z")
	for name, c := range map[string]struct{ sql, names string }{
		"a table that no rule holds":                {"select 1 from search_items", "search_items"},
		"a table after a comma":                     {"select 1 from issues i, search_items d", "search_items"},
		"a table in the parentheses of a join":      {"select 1 from (issues i join search_items d on true)", "search_items"},
		"a table after only":                        {"select 1 from only search_items", "search_items"},
		"a table command":                           {"table search_items", "search_items"},
		"a table inside an argument":                {"select extract(epoch from (select max(r) from search_items r))", "search_items"},
		"a table in a member of the WITH list":      {"with a as (select 1), b as (select 1 from search_items) select 1 from b", "search_items"},
		"a table that no rule holds, with schema":   {"select 1 from public.search_items", "public.search_items"},
		"a table that no rule holds, quoted":        {`select 1 from "public"."search_items"`, "public.search_items"},
		"a table that no rule holds, with database": {"select 1 from envoy.public.search_items", "public.search_items"},
		"today's rows of a table that had none":     {"select 1 from public.workflow_task_slots", "public.workflow_task_slots"},
		"the row type of a table":                   {"select null::public.issues", "public.issues"},
		"a view":                                    {"select 1 from event_delivery", "event_delivery"},
		"a relation of the catalogue":               {"select relname from pg_class", "pg_class"},
		"a relation of the catalogue, with schema":  {"select relname from pg_catalog.pg_class", "pg_catalog.pg_class"},
		"a member with the name of a table":         {"with issues as (select 1) select 1 from issues", "issues"},
		"a function of the schema":                  {"select dispatch_session_recorded('a')", "dispatch_session_recorded"},
		"a function named with its schema":          {"select public.issue_search_vector('a')", "issue_search_vector"},
		"a function in the FROM list":               {"select 1 from unnest(array[1]) n, dispatch_session_recorded('a') m", "dispatch_session_recorded"},
		"a function that runs the text of a select": {"select query_to_xml('select key from issues', true, true, '')", "query_to_xml"},
	} {
		t.Run(name, func(t *testing.T) {
			bound, err := asof.BindForRequest(c.sql, cut)
			var refused *asof.RefusedError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.names) {
				t.Errorf("%s: %v, want a refusal that names %s; bound %q", c.sql, err, c.names, bound)
			}
			if _, err := asof.Bind(c.sql, cut); err != nil {
				t.Errorf("the server's own read %s: %v, want it bound", c.sql, err)
			}
		})
	}
}

func TestARequestReadsAtAPastTimeWhatARuleOrAListHolds(t *testing.T) {
	t.Parallel()
	cut := mustCut(t, "2026-12-01T00:00:00Z")
	for _, sql := range []string{
		"select i.key, i.refs, e.graph_nodes from issues i left join events e on e.issue_key = i.key and i.title is distinct from e.type",
		"with recursive chain(key, depth) as (select key, 0 from issues union all select i.parent_key, 1 from issues i join chain using (key)) select * from chain",
		"with a as materialized (select 1), b as not materialized (select * from a) select (select count(*) from b), b.* from b",
		"select extract(epoch from created_at), substring(title from 2), trim(both from title) from issues",
		"select n, v from unnest($1::text[], $2::text[]) with ordinality as t(n, v, place), lateral (select t.n) again, (values (1), (2)) as two(x)",
		"select (select max(id) from public.events), h.body from public.post_body_history h",
		"select issues.key from issues where exists (select from public.issues where public.issues.key = issues.key) order by issues.key limit 1",
		"select 1 from graph_tuples t join graph_nodes n on n.id = t.to_id, refs",
		"select '(select 1 from search_items)' -- from search_items",
		"select set_config('statement_timeout', '5s', true), public.vector_norm(null)",
	} {
		if _, err := asof.BindForRequest(sql, cut); err != nil {
			t.Errorf("%s: %v, want it bound", sql, err)
		}
	}
}

func TestAPastReadOfARequestHoldsEachTableToItsRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPastIssues(t, database)
	for _, seed := range []string{
		`insert into project_rank_orders (project_key, rank_order) values ('PUB', 'board_rank_alone'), ('PRIV', 'board_rank_alone')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
			select md5(key)::uuid, project_key, 'notes', 'Notes', 'doc', created_by, created_at from issues where number = 1`,
		`insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'Words' from artifacts`,
		`insert into document_block_texts (artifact_id, block_id, version, text) select md5(key)::uuid, 'b1', 1, key from issues where number = 1`,
	} {
		if _, err := database.Pool.Exec(t.Context(), seed); err != nil {
			t.Fatal(err)
		}
	}
	request := storetest.Request(t, database).Pool
	past := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	reads := map[string]string{
		"a table with a past form":    `select array_agg(issue_key order by issue_key) from events`,
		"a table without a past form": `select array_agg(project_key || '-1' order by project_key) from project_rank_orders`,
		"the words of a document":     `select array_agg(text order by text) from document_block_history`,
		"the rows of today":           `select array_agg(key order by key) filter (where key <> 'PUB-2') from public.issues`,
		"the rows of today, by alias": `select array_agg(today.key order by today.key) from issues join "public"."issues" as today using (key)`,
		"the rows of today, by name":  `select array_agg(public.issues.key order by issues.key) from public.issues where public.issues.key <> 'PUB-2'`,
		"both, in one list":           `select array_agg(today.key order by past.key) from issues past, public.issues today where today.key = past.key`,
		"a table through an alias":    `select array_agg(o.project_key || '-1' order by o.project_key) from issues i join project_rank_orders as o using (project_key)`,
	}
	for who, reader := range map[string]struct {
		viewer store.Viewer
		want   []string
	}{
		"an outsider":    {store.Viewer{Person: "reader@example.com", Sees: []string{"PUB"}}, []string{"PUB-1"}},
		"a named member": {store.Viewer{Person: "reader@example.com", Sees: []string{"PRIV", "PUB"}}, []string{"PRIV-1", "PUB-1"}},
	} {
		ctx := store.WithViewer(past, reader.viewer)
		for what, sql := range reads {
			var got []string
			if err := request.QueryRow(ctx, sql).Scan(&got); err != nil || !slices.Equal(got, reader.want) {
				t.Errorf("%s reads %v from %s at the cut (%v), want %v", who, got, what, err, reader.want)
			}
		}
		tx, err := request.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var refused *asof.RefusedError
		if err := tx.QueryRow(ctx, `select count(*) from search_items`).Scan(new(int)); !errors.As(err, &refused) {
			t.Errorf("%s reads a table that no rule holds at the cut: %v, want it refused", who, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}
}

func TestAPastReadOfARequestGivesAReplyItsWordsAndHidesWhatItAnswers(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	seedPastIssues(t, w.database)
	const question, answer = "00000000-0000-4000-8000-0000000000d1", "00000000-0000-4000-8000-0000000000d2"
	made, edited := when(t, "2026-11-05T00:00:00Z"), when(t, "2026-11-15T00:00:00Z")
	w.exec(`update schema_migrations set applied_at = $1 where version = 20261110224508`, made.Add(-time.Hour))
	w.exec(`update issues set last_seq = 1`)
	message := func(id, issue, body string, answers *string) model.Message {
		written := model.Message{ID: id, IssueKey: &issue, Author: alice, Body: body, CreatedAt: made, Deliveries: []model.MessageDelivery{}}
		w.exec(`insert into messages (id, issue_key, author, body, in_reply_to, created_at) values ($1, $2, $3, $4, $5, $6)`,
			id, issue, w.encode(alice), body, answers, made)
		w.event(issueOwned(issue), "message.created", alice, messagePayload(written), made)
		return written
	}
	message(question, "PRIV-1", "A question", nil)
	asked := question
	replied := message(answer, "PUB-1", "An early answer", &asked)
	w.keepReplacedBody("message_id", answer, replied.Body, edited)
	replied.Body, replied.EditedAt = "A later answer", &edited
	w.exec(`update messages set body = $2, edited_at = $3 where id = $1`, answer, replied.Body, edited)
	w.event(issueOwned("PUB-1"), "message.edited", alice, messagePayload(replied), edited)

	request := storetest.Request(t, w.database).Pool
	for who, reader := range map[string]struct {
		sees            []string
		seesTheQuestion bool
	}{
		"an outsider":    {[]string{"PUB"}, false},
		"a named member": {[]string{"PRIV", "PUB"}, true},
	} {
		ctx := store.WithViewer(atCut(t, "2026-11-10T00:00:00Z"), store.Viewer{Person: "reader@example.com", Sees: reader.sees})
		var atTheCut, today string
		var seen bool
		if err := request.QueryRow(ctx, `select c.body, today.body, asked.id is not null from comments c
			join public.comments today on today.id = c.id left join comments asked on asked.id = c.answers
			where c.id = $1`, answer).Scan(&atTheCut, &today, &seen); err != nil {
			t.Errorf("%s reads the answer at the cut: %v", who, err)
			continue
		}
		if atTheCut != "An early answer" || today != "A later answer" || seen != reader.seesTheQuestion {
			t.Errorf("%s reads %q at the cut and %q today, and the question: %t, want the early and the later answer, and the question: %t",
				who, atTheCut, today, seen, reader.seesTheQuestion)
		}
	}
}

func TestEachFunctionOfTheSchemaWithoutThePrefixIsListed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rows, err := database.Pool.Query(t.Context(), `select distinct p.proname::text from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname not like 'dispatch\_%'
			and p.prorettype not in ('trigger'::regtype, 'event_trigger'::regtype)
			and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if !asof.IsListedFunction(name) {
			t.Errorf("add the function %s to asof's schemaFunctions, which keeps a request from calling it at a past time", name)
		}
	}
}

const (
	pastValuesOfARow = "the row's past values"
	ownersOfARow     = "the row's own issue, question or document"
)

var shadowReads = map[string]map[string]string{
	"issues":                        {"events": pastValuesOfARow, "artifacts": "the issue's document of decisions", "artifact_versions": "the words of that document"},
	"delivery_rank_issue_revisions": {"issues": ownersOfARow, "events": pastValuesOfARow},
	"issue_links":                   {"issues": ownersOfARow, "events": pastValuesOfARow},
	"issue_external_links":          {"issues": ownersOfARow, "events": pastValuesOfARow},
	"issue_components":              {"issues": ownersOfARow, "events": pastValuesOfARow},
	"projects":                      {"events": pastValuesOfARow, "schema_migrations": "when the record of a project's repository began"},
	"asks":                          {"events": pastValuesOfARow, "comments": "the reply by which a person handed the question back"},
	"ask_followers":                 {"asks": ownersOfARow, "events": pastValuesOfARow, "comments": "who replied in the thread and so follows it"},
	"comments":                      {"events": pastValuesOfARow, "post_body_history": pastValuesOfARow, "schema_migrations": "when that history began"},
	"comment_deliveries": {"events": pastValuesOfARow, "comments": "how the attempt's post was written, and when the reply to it came",
		"comment_mentions": "the one agent that the attempt's post names"},
	"artifacts": {"events": pastValuesOfARow, "artifact_versions": "when the document's first version came",
		"artifact_retirements": pastValuesOfARow},
	"artifact_retirements": {"artifacts": ownersOfARow, "events": pastValuesOfARow},
	"artifact_deletions":   {"events": pastValuesOfARow},
	"workflow_nodes":       {"workflow_tuples": pastValuesOfARow},
}

var relationOfTheSchema = regexp.MustCompile(`\b(?:from|join|,)\s+public\.(\w+)(\(?)`)

func TestEachRelationThatAShadowReadsBesideItsTableIsListed(t *testing.T) {
	t.Parallel()
	for table, definitions := range asof.ShadowDefinitions(mustCut(t, "2026-12-01T00:00:00Z")) {
		read := map[string]bool{}
		for _, definition := range definitions {
			for _, found := range relationOfTheSchema.FindAllStringSubmatch(definition, -1) {
				if name := found[1]; name != table && found[2] == "" {
					read[name] = true
				}
			}
		}
		if got, want := slices.Sorted(maps.Keys(read)), slices.Sorted(maps.Keys(shadowReads[table])); !slices.Equal(got, want) {
			t.Errorf("the past form of %s reads %v beside it, and the list names %v", table, got, want)
		}
	}
}
