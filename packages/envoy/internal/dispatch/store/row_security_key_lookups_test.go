package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

type keyLookupCase struct {
	table, function, arguments, result string
	index, searched, rowIndex          string
	key, insert                        string
	direct, call, rows                 string
	held                               []string
}

const (
	keyLookupOwner    = "looked-up"
	keyLookupLabels   = `unnest('{copied,hidden,open,owned,unfilled}'::text[]) label`
	keyLookupDocument = `md5($1::text)::uuid`
	keyLookupWholeDoc = `md5('the document of every block ask')::uuid`
	keyLookupBlocks   = `array(select $1::text || label || 1 from ` + keyLookupLabels + `)`
	keyLookupLinks    = `array(select 'https://prs.test/' || $1::text || label || 1 from ` + keyLookupLabels + `)`
	keyLookupAgents   = `array(select 'agent ' || label from ` + keyLookupLabels + `)`
	keyLookupNodes    = `array['SEEDA/' || $1::text, 'SEEDB/' || $1::text]`
)

var keyLookupCases = []keyLookupCase{
	{
		table: "messages", function: "dispatch_direct_message_keys", arguments: "text", result: "TABLE(id uuid)",
		index: "messages_direct_roots", searched: "lower(", rowIndex: "messages_pkey",
		key: "id::text",
		insert: `insert into messages (author, body, target)
			select jsonb_build_object('kind', 'user', 'id', upper($1::text)), $2::text, 'session:worker' from generate_series(1, $3::int)`,
		direct: `issue_key is null and in_reply_to is null and target like 'session:%'
			and author->>'kind' = 'user' and lower(author->>'id') = $1`,
		call: "public.dispatch_direct_message_keys($1)",
		rows: "select id::text from public.messages where id = any(array(select found.id from public.dispatch_direct_message_keys($1) found))",
		held: []string{"copied", "hidden", "open", "owned", "unfilled"},
	},
	{
		table: "asks", function: "dispatch_session_ask_keys", arguments: "text[]", result: "TABLE(id uuid)",
		index: "asks_session_author_created_at_id_idx", searched: "'id'::text)", rowIndex: "asks_pkey",
		key: "id::text",
		insert: `insert into asks (issue_key, author, question)
			select 'KEYCASE-1', jsonb_build_object('kind', 'session', 'id', $1::text)
				|| case $2::text when 'open' then '{"project":"SEEDA"}' when 'hidden' then '{"project":"SEEDB"}' else '{}' end::jsonb, $2::text from generate_series(1, $3::int)`,
		direct: `author->>'kind' = 'session' and author->>'id' = $1`,
		call:   "public.dispatch_session_ask_keys(array[$1::text])",
		rows:   "select id::text from public.asks where id = any(array(select found.id from public.dispatch_session_ask_keys(array[$1::text]) found))",
		held:   []string{"hidden", "open", "unfilled"},
	},
	{
		table: "asks", function: "dispatch_ask_block_keys", arguments: "uuid[], text[]", result: "TABLE(id uuid)",
		index: "asks_block_id_unique", searched: "sha256(", rowIndex: "asks_pkey",
		key: "id::text",
		insert: `insert into asks (issue_key, author, question, block_artifact_id, block_id)
			select 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A question?', ` + keyLookupWholeDoc + `, $1::text || $2::text || n from generate_series(1, $3::int) n`,
		direct: `block_id is not null and block_artifact_id = ` + keyLookupWholeDoc + `
			and block_id_key(block_id) = any(array(select block_id_key(named.id) from unnest(` + keyLookupBlocks + `) named(id)))
			and block_id = any(` + keyLookupBlocks + `)`,
		call: "public.dispatch_ask_block_keys(array[" + keyLookupWholeDoc + "], " + keyLookupBlocks + ")",
		rows: `select id::text from public.asks where id = any(array(
			select found.id from public.dispatch_ask_block_keys(array[` + keyLookupWholeDoc + `], ` + keyLookupBlocks + `) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "asks", function: "dispatch_ask_anchor_keys", arguments: "uuid[]", result: "TABLE(id uuid)",
		index: "asks_anchor_artifact", searched: "COALESCE(", rowIndex: "asks_pkey",
		key: "id::text",
		insert: `insert into asks (issue_key, author, question, anchor)
			select 'KEYCASE-1', '{"kind":"user","id":"carol"}', $2::text, jsonb_build_object('artifact_id', ` + keyLookupDocument + `) from generate_series(1, $3::int)`,
		direct: `coalesce(block_artifact_id, (anchor->>'artifact_id')::uuid) = ` + keyLookupDocument,
		call:   "public.dispatch_ask_anchor_keys(array[" + keyLookupDocument + "])",
		rows: `select id::text from public.asks where id = any(array(
			select found.id from public.dispatch_ask_anchor_keys(array[` + keyLookupDocument + `]) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "comments", function: "dispatch_comment_anchor_keys", arguments: "uuid[]", result: "TABLE(id uuid)",
		index: "comments_anchor_artifact", searched: "'artifact_id'::text)", rowIndex: "comments_pkey",
		key: "id::text",
		insert: `insert into comments (issue_key, author, body, anchor)
			select 'KEYCASE-1', '{"kind":"user","id":"carol"}', $2::text, jsonb_build_object('artifact_id', ` + keyLookupDocument + `) from generate_series(1, $3::int)`,
		direct: `(anchor->>'artifact_id')::uuid = ` + keyLookupDocument,
		call:   "public.dispatch_comment_anchor_keys(array[" + keyLookupDocument + "])",
		rows: `select id::text from public.comments where id = any(array(
			select found.id from public.dispatch_comment_anchor_keys(array[` + keyLookupDocument + `]) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "comments", function: "dispatch_direct_root_keys", arguments: "text, text[]", result: "TABLE(id uuid)",
		index: "comments_direct_roots", searched: "lower(", rowIndex: "comments_pkey",
		key: "id::text",
		insert: `insert into comments (author, body, direct_session_id)
			select jsonb_build_object('kind', 'user', 'id', upper($1::text)), $2::text, 'agent ' || $2::text from generate_series(1, $3::int)`,
		direct: `direct_session_id is not null and reply_to is null and author->>'kind' = 'user' and lower(author->>'id') = $1
			and direct_session_id = any(` + keyLookupAgents + `)`,
		call: "public.dispatch_direct_root_keys($1, " + keyLookupAgents + ")",
		rows: `select id::text from public.comments where id = any(array(
			select found.id from public.dispatch_direct_root_keys($1, ` + keyLookupAgents + `) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "comments", function: "dispatch_direct_root_sessions", arguments: "text, text[]", result: "TABLE(direct_session_id text)",
		index: "comments_direct_roots", searched: "lower(", rowIndex: "comments_pkey",
		key: "direct_session_id",
		insert: `insert into comments (author, body, direct_session_id)
			select jsonb_build_object('kind', 'user', 'id', upper($1::text || ' to all')), $2::text, 'agent ' || $2::text || n from generate_series(1, $3::int) n`,
		direct: `direct_session_id is not null and reply_to is null and author->>'kind' = 'user' and lower(author->>'id') = $1 || ' to all'`,
		call:   "public.dispatch_direct_root_sessions($1 || ' to all', null)",
		rows: `select direct_session_id from public.comments where id = any(array(select found.id from public.dispatch_direct_root_keys($1 || ' to all',
			array(select named.direct_session_id from public.dispatch_direct_root_sessions($1 || ' to all', null) named)) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "embeddings", function: "dispatch_embedding_window_keys", arguments: "text, text[]", result: "TABLE(id text)",
		index: "embeddings_window_owner", searched: "split_part(", rowIndex: "embeddings_pkey",
		key: "id",
		insert: `insert into embeddings (kind, id, text_snapshot, content_hash)
			select 'message_block', $1::text || '#' || $2::text || n, 'A window', 'hash' from generate_series(1, $3::int) n`,
		direct: `kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
			and kind = 'message_block' and split_part(id, '#', 1) = $1`,
		call: "public.dispatch_embedding_window_keys('message_block', array[$1::text])",
		rows: `select id from public.embeddings where kind = 'message_block' and id = any(array(
			select found.id from public.dispatch_embedding_window_keys('message_block', array[$1::text]) found))`,
		held: []string{"copied", "hidden", "open", "owned", "unfilled"},
	},
	{
		table: "issue_external_links", function: "dispatch_external_link_keys", arguments: "text[]", result: "TABLE(url text)",
		index: "issue_external_links_url_lower", searched: "lower(url)", rowIndex: "issue_external_links_url",
		key: "url",
		insert: `insert into issue_external_links (issue_key, url, kind)
			select 'KEYCASE-1', 'HTTPS://PRS.TEST/' || $1::text || $2::text || n, 'url' from generate_series(1, $3::int) n`,
		direct: `lower(url) = any(` + keyLookupLinks + `)`,
		call:   "public.dispatch_external_link_keys(" + keyLookupLinks + ")",
		rows: `select url from public.issue_external_links where url = any(array(
			select found.url from public.dispatch_external_link_keys(` + keyLookupLinks + `) found))`,
		held: []string{"hidden", "open", "unfilled"},
	},
	{
		table: "components", function: "dispatch_component_child_keys", arguments: "text[]", result: "TABLE(project_key text, id text)",
		index: "components_parent_node", searched: "|| parent)", rowIndex: "components_pkey",
		key: "project_key || '/' || id",
		insert: `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select 'SEEDA', $1::text || $2::text || n, 'A part', 'Prose', $1::text, 1, 1 from generate_series(1, $3::int) n`,
		direct: `parent is not null and project_key || '/' || parent = any(` + keyLookupNodes + `)`,
		call:   "public.dispatch_component_child_keys(" + keyLookupNodes + ")",
		rows: `select held.project_key || '/' || held.id from public.dispatch_component_child_keys(` + keyLookupNodes + `) found
			cross join lateral (select * from public.components c where c.project_key = found.project_key and c.id = found.id offset 0) held`,
		held: []string{"hidden", "open"},
	},
	{
		table: "component_depends", function: "dispatch_component_dependent_keys", arguments: "text[]", result: "TABLE(project_key text, from_id text, to_id text)",
		index: "component_depends_to_node", searched: "|| to_id)", rowIndex: "component_depends_pkey",
		key: "project_key || '/' || from_id || '/' || to_id",
		insert: `insert into component_depends (project_key, from_id, to_id)
			select 'SEEDA', $1::text || $2::text || n, $1::text from generate_series(1, $3::int) n`,
		direct: `project_key || '/' || to_id = any(` + keyLookupNodes + `)`,
		call:   "public.dispatch_component_dependent_keys(" + keyLookupNodes + ")",
		rows: `select held.project_key || '/' || held.from_id || '/' || held.to_id from public.dispatch_component_dependent_keys(` + keyLookupNodes + `) found
			cross join lateral (select * from public.component_depends d
				where d.project_key = found.project_key and d.from_id = found.from_id and d.to_id = found.to_id offset 0) held`,
		held: []string{"hidden", "open"},
	},
	{
		table: "issue_component_members", function: "dispatch_component_member_keys", arguments: "text[]", result: "TABLE(issue_key text, component_id text)",
		index: "issue_component_members_node", searched: "|| component_id)", rowIndex: "issue_component_members_pkey",
		key: "issue_key || '/' || component_id",
		insert: `insert into issue_component_members (issue_key, project_key, component_id)
			select $2::text || n, 'SEEDA', $1::text from generate_series(1, $3::int) n`,
		direct: `project_key || '/' || component_id = any(` + keyLookupNodes + `)`,
		call:   "public.dispatch_component_member_keys(" + keyLookupNodes + ")",
		rows: `select held.issue_key || '/' || held.component_id from public.dispatch_component_member_keys(` + keyLookupNodes + `) found
			cross join lateral (select * from public.issue_component_members m where m.issue_key = found.issue_key and m.component_id = found.component_id offset 0) held`,
		held: []string{"hidden", "open"},
	},
}

func (lookup keyLookupCase) protection(label string) string {
	columns := RowSecurityClasses[lookup.table].KeyColumn() + map[string]string{
		"copied":   " = 'SEEDA'",
		"hidden":   " = 'SEEDB'",
		"open":     " = 'SEEDA'",
		"owned":    " = null, owner = 'person:carol', parties = '{person:carol}'",
		"unfilled": " = null",
	}[label]
	if label == "unfilled" || !slices.Contains(lookup.held, "copied") {
		return columns
	}
	targets := "{}"
	if label == "copied" {
		targets = "{SEEDB}"
	}
	return columns + ", target_project_keys = '" + targets + "', target_owner_required = false, target_parties = '{}'"
}

func (lookup keyLookupCase) write(t *testing.T, database *Store, owner, label string, count int) []string {
	t.Helper()
	var keys []string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "set local session_replication_role = replica"); err != nil {
			return err
		}
		collect := func(statement string, args ...any) error {
			rows, err := tx.Query(t.Context(), statement+" returning "+lookup.key, args...)
			if err != nil {
				return err
			}
			keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}
		if err := collect(lookup.insert, owner, label, count); err != nil {
			return err
		}
		return collect("update public."+lookup.table+" set "+lookup.protection(label)+" where "+lookup.key+" = any($1)", keys)
	}); err != nil {
		t.Fatalf("write the %s rows of %s for %s: %v", label, lookup.table, lookup.function, err)
	}
	return keys
}

func (lookup keyLookupCase) read(t *testing.T, tx pgx.Tx, statement, owner string, written map[string]string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), statement, owner)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	labels := make([]string, len(keys))
	for index, key := range keys {
		labels[index] = written[key]
	}
	slices.Sort(labels)
	return labels
}

func TestAKeyLookupFunctionGivesTheKeysItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	written := map[string]map[string]string{}
	for _, lookup := range keyLookupCases {
		labels := map[string]string{}
		for _, label := range lookup.held {
			labels[lookup.write(t, database, keyLookupOwner, label, 1)[0]] = label
		}
		lookup.write(t, database, "another", "open", 1)
		written[lookup.function] = labels
	}
	outsider := Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}
	every := []string{"copied", "hidden", "open", "owned", "unfilled"}
	for _, reader := range []struct {
		name    string
		viewer  Viewer
		asOwner bool
		want    []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, false, []string{"copied", "hidden", "open", "owned", "unfilled"}},
		{"a full member outside it", outsider, false, []string{"open", "owned", "unfilled"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, false, []string{"open"}},
		{"a limited member who is a party of a row with no project", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, false, []string{"open", "owned"}},
		{"a session of the private project", Viewer{Sees: []string{"SEEDB"}, Session: "key-lookup-session"}, false, []string{"hidden"}},
		{"no viewer", Viewer{}, false, nil},
		{"the owner's work inside a request with a viewer", outsider, true, every},
		{"the owner's work with no viewer", Viewer{}, true, every},
	} {
		for _, lookup := range keyLookupCases {
			t.Run(reader.name+"/"+lookup.function, func(t *testing.T) {
				want := slices.DeleteFunc(slices.Clone(reader.want), func(label string) bool { return !slices.Contains(lookup.held, label) })
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					if reader.asOwner {
						if _, err := tx.Exec(t.Context(), switchToOwnerSQL); err != nil {
							t.Fatal(err)
						}
					}
					called := "select " + lookup.key + " from " + lookup.call
					for _, statement := range []string{
						called,
						"select " + lookup.key + " from public." + lookup.table + " where " + lookup.direct,
						lookup.rows,
					} {
						if got := lookup.read(t, tx, statement, keyLookupOwner, written[lookup.function]); !slices.Equal(got, want) {
							t.Errorf("%s gives %v, want %v", statement, got, want)
						}
					}
					if stray := lookup.read(t, tx, called, "nobody", nil); len(stray) != 0 {
						t.Errorf("%s gives %d keys for a value that no row holds, want none", called, len(stray))
					}
				})
			})
		}
	}
}

type keyLookupRead struct {
	textSearchReads
	searches, byKey bool
}

func (lookup keyLookupCase) reads(t *testing.T, database *Store, asRequest bool, statement string) keyLookupRead {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0"} {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	start := readsOfTable(t, tx, lookup.table, lookup.index)
	if asRequest {
		if _, err := tx.Exec(t.Context(), "set local role "+RequestRole); err != nil {
			t.Fatal(err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement, keyLookupOwner).Scan(&raw); err != nil {
		t.Fatalf("explain %s as a request %t: %v", statement, asRequest, err)
	}
	if _, err := tx.Exec(t.Context(), "reset role"); err != nil {
		t.Fatal(err)
	}
	end := readsOfTable(t, tx, lookup.table, lookup.index)
	read := keyLookupRead{textSearchReads: textSearchReads{end.whole - start.whole, end.index - start.index, end.indexRows - start.indexRows}}
	for _, scan := range explaintest.IndexScans(t, explaintest.OnePlan(t, raw)) {
		read.searches = read.searches || scan.Index == lookup.index && strings.Contains(scan.Cond, lookup.searched)
		read.byKey = read.byKey || scan.Index == lookup.rowIndex && scan.Cond != ""
	}
	return read
}

func TestAKeyLookupKeepsTheIndexThatThePolicyTakesFromTheDirectCondition(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const others = 2000
	for _, lookup := range keyLookupCases {
		for _, label := range lookup.held {
			lookup.write(t, database, keyLookupOwner, label, 1)
		}
		lookup.write(t, database, "another", "open", others)
	}
	for _, lookup := range keyLookupCases {
		t.Run(lookup.function, func(t *testing.T) {
			changeRow(t, database, "vacuum (analyze) public."+lookup.table)
			own := int64(len(lookup.held))
			few := 2 * own

			direct := "select " + lookup.key + " from public." + lookup.table + " where " + lookup.direct
			if owner := lookup.reads(t, database, false, direct); !owner.searches || owner.whole != 0 || owner.indexRows > few {
				t.Fatalf("the owner's direct read = %+v, want a search of %s and at most %d rows", owner, lookup.index, few)
			}
			if request := lookup.reads(t, database, true, direct); request.searches || request.whole == 0 && request.indexRows < others {
				t.Fatalf("the same read sent by a request = %+v, want no search of %s and every row, or the function serves no need", request, lookup.index)
			}
			called := "select " + lookup.key + " from " + lookup.call
			for _, asRequest := range []bool{false, true} {
				if got := lookup.reads(t, database, asRequest, called); got.whole != 0 || got.index == 0 || got.indexRows != own {
					t.Errorf("%s, called by a request %t, = %+v, want a search of %s that reads its %d rows and no other", lookup.function, asRequest, got, lookup.index, own)
				}
				if got := lookup.reads(t, database, asRequest, lookup.rows); !got.byKey || got.whole != 0 || got.index == 0 || got.indexRows > few {
					t.Errorf("the rows that %s names, read by a request %t, = %+v, want a search of %s, then of %s, no whole read and at most %d rows",
						lookup.function, asRequest, got, lookup.index, lookup.rowIndex, few)
				}
			}
		})
	}
}

func TestTheAgentsThatAPersonWroteToAreEachGivenOnce(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	index := slices.IndexFunc(keyLookupCases, func(lookup keyLookupCase) bool { return lookup.function == "dispatch_direct_root_sessions" })
	posts := keyLookupCases[index]
	posts.key = "id::text"
	write := func(agent, label string, count int) {
		posts.insert = `insert into comments (author, body, direct_session_id)
			select jsonb_build_object('kind', 'user', 'id', $1::text), $2::text, ` + agent + ` from generate_series(1, $3::int) n`
		posts.write(t, database, keyLookupOwner, label, count)
	}
	const agents, long = 150, 1000
	write("'agent ' || to_char(n, 'FM000')", "open", agents)
	write("'agent 070'", "open", long)
	write("'agent 070 in secret'", "hidden", 100)
	changeRow(t, database, "vacuum (analyze) public.comments")
	all := make([]string, agents)
	for n := range all {
		all[n] = fmt.Sprintf("agent %03d", n+1)
	}
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
		for named, want := range map[string][]string{
			"null": all,
			"array['agent 150', 'agent 070', 'agent 070', 'agent 070 in secret', 'agent nobody wrote to', null]": {"agent 070", "agent 150"},
			"'{}'": nil,
		} {
			rows, err := tx.Query(t.Context(), "select * from public.dispatch_direct_root_sessions($1, "+named+") order by 1", keyLookupOwner)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("of the agents %s the person wrote to %q, want %q", named, got, want)
			}
		}
	})
	if read := posts.reads(t, database, true, "select * from public.dispatch_direct_root_sessions($1, null)"); read.whole != 0 || read.indexRows >= long {
		t.Errorf("the agents of %d posts are found by %+v, want a walk that passes over most posts of a long conversation", agents+long, read)
	}
}

func TestOnlyARequestAndTheOwnerRunTheKeyLookupFunctions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, lookup := range keyLookupCases {
		var definer, stable, parallel, pinned, public, limited, request bool
		var result string
		var grantees []string
		settings := []string{"search_path=pg_catalog, public, pg_temp"}
		if lookup.function == keyLookupOfEachItem {
			settings = append(settings, "plan_cache_mode=force_generic_plan")
		}
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's', p.proparallel = 's',
			coalesce(p.proconfig = $4::text[], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'), has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE'), pg_get_function_result(p.oid),
			array(select distinct granted.grantee::regrole::text from aclexplode(p.proacl) granted where granted.grantee <> p.proowner order by 1)
			from pg_catalog.pg_proc p where p.oid = ($1::text)::regprocedure`, "public."+lookup.function+"("+lookup.arguments+")", LimitedReaderRole, RequestRole, settings).
			Scan(&definer, &stable, &parallel, &pinned, &public, &limited, &request, &result, &grantees); err != nil {
			t.Fatalf("%s: %v", lookup.function, err)
		}
		if !definer || !stable || !parallel || !pinned || public || limited || !request || !slices.Equal(grantees, []string{RequestRole, OpenRole}) {
			t.Errorf("%s: owner-run %t, stable %t, parallel safe %t, its settings alone %t, PUBLIC %t, read login %t, request %t, granted to %v; want true, true, true, true, false, false, true and the two request roles alone",
				lookup.function, definer, stable, parallel, pinned, public, limited, request, grantees)
		}
		if result != lookup.result {
			t.Errorf("%s returns %s, want %s", lookup.function, result, lookup.result)
		}
	}
}
