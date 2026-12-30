package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCopyRecursivePrivateOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedCopyRecursiveOwnership(t, ctx, database)
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	owned := readOwnedSchema(t, ctx, database)
	t.Run("owned table membership", func(t *testing.T) {
		var inherited func(string, map[string]bool) bool
		inherited = func(table string, seen map[string]bool) bool {
			if len(schema.projectCols[table])+len(schema.issueCols[table]) > 0 || schema.nodes[table] != "" || copyRules[table].ValueTuplesOf != "" {
				return true
			}
			if seen[table] {
				return false
			}
			next := make(map[string]bool, len(seen)+1)
			for name := range seen {
				next[name] = true
			}
			next[table] = true
			for _, fk := range schema.fks[table] {
				if fk.ref != table && inherited(fk.ref, next) {
					return true
				}
			}
			return false
		}
		var before []string
		for _, table := range owned.tables {
			rule := copyRules[table]
			if (rule.Table == copyRuleReplicate || rule.Table == copyRuleGlobal) && inherited(table, nil) {
				before = append(before, table)
			}
		}
		after := owned.keptOwnedTables()
		slices.Sort(before)
		slices.Sort(after)
		var added, removed []string
		for _, table := range after {
			if !slices.Contains(before, table) {
				added = append(added, table)
			}
		}
		for _, table := range before {
			if !slices.Contains(after, table) {
				removed = append(removed, table)
			}
		}
		t.Logf("owned tables before (%d): %q", len(before), before)
		t.Logf("owned tables after (%d): %q", len(after), after)
		t.Logf("owned tables added: %q; removed: %q", added, removed)
		if len(removed) != 0 || !slices.Equal(added, []string{"artifact_version_forms", "broadcasts", "doc_room_state", "refs", "search_opened_hits", "search_records", "session_titles", "workflow_merge_inclusions"}) {
			t.Errorf("owned-table membership changed unexpectedly: added=%v removed=%v", added, removed)
		}
	})
	tables := copyIDTables(schema, byTable)
	for _, name := range []string{"comment_mentions", "ask_followers", "block_refs", "search_records", "search_opened_hits", "refs", "session_titles", "artifact_version_forms"} {
		t.Run("ownership/"+name, func(t *testing.T) {
			i := slices.IndexFunc(tables, func(table copyIDTable) bool { return table.name == name })
			if i < 0 || !tables[i].holds {
				t.Errorf("%s is not treated as a private-row owner", name)
				return
			}
			table := tables[i]
			var count int
			if err := database.Pool.QueryRow(ctx, "select count(*) from "+quoteIdent(name)+" t where "+table.private, []string{"RPRIV"}).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := map[string]int{"comment_mentions": 3, "ask_followers": 2, "block_refs": 2, "search_records": 1, "search_opened_hits": 1, "refs": 1, "session_titles": 1, "artifact_version_forms": 1}[name]
			if count != want {
				t.Errorf("selected %d private rows, want %d", count, want)
			}
			t.Run("fixture helper", func(t *testing.T) {
				var selected int
				where := owned.privateWhere(name, "fixture", 10)
				if err := database.Pool.QueryRow(ctx, "select count(*) from "+quoteIdent(name)+" fixture where "+where, []string{"RPRIV"}).Scan(&selected); err != nil {
					t.Fatal(err)
				}
				if selected != want {
					t.Errorf("fixture helper selected %d private rows, want %d", selected, want)
				}
			})
		})
	}
	_, _, err = scrubPrivateData(ctx, database, nil, 7, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	for _, check := range []struct {
		name, query, original string
		keep                  bool
	}{
		{"author comment child", `select resolved_session_id from comment_mentions where comment_id = '10000000-0000-4000-8000-000000000001' and target <> 'session:gullshared'`, "wrenrecursive", false},
		{"public comment child", `select resolved_session_id from comment_mentions where comment_id = '10000000-0000-4000-8000-000000000002' and target = 'session:gullpublic'`, "gullpublic", true},
		{"shared private child word", `select resolved_session_id from comment_mentions where comment_id = '10000000-0000-4000-8000-000000000001' and target = 'session:gullshared'`, "gullshared", true},
		{"private project child", `select resolved_session_id from comment_mentions where comment_id = '10000000-0000-4000-8000-000000000003'`, "ternproject", false},
		{"author ask child", `select session_id from ask_followers where ask_id = '20000000-0000-4000-8000-000000000001'`, "wrenrecursive", false},
		{"public ask child", `select session_id from ask_followers where ask_id = '20000000-0000-4000-8000-000000000002'`, "gullpublic", true},
		{"author artifact child", `select block_id from block_refs where artifact_id = '30000000-0000-4000-8000-000000000001'`, "wrenblock", false},
		{"public artifact child", `select block_id from block_refs where artifact_id = '30000000-0000-4000-8000-000000000002'`, "gullblock", true},
		{"private project artifact child", `select block_id from block_refs where artifact_id = '30000000-0000-4000-8000-000000000003'`, "ternblock", false},
		{"custom root", `select caller_id from search_records where id = '40000000-0000-4000-8000-000000000001'`, "ternsearch", false},
		{"public custom root", `select caller_id from search_records where id = '40000000-0000-4000-8000-000000000002'`, "gullsearch", true},
		{"shared custom root word", `select client from search_records where id = '40000000-0000-4000-8000-000000000001'`, "gullsearchshared", true},
		{"custom root child", `select item_id from search_opened_hits where search_id = '40000000-0000-4000-8000-000000000001'`, "ternhit", false},
		{"public custom root child", `select item_id from search_opened_hits where search_id = '40000000-0000-4000-8000-000000000002'`, "gullhit", true},
		{"author reference", `select to_id from refs where from_id = '10000000-0000-4000-8000-000000000001'`, "wrenref", false},
		{"public reference", `select to_id from refs where from_id = '10000000-0000-4000-8000-000000000002'`, "gullref", true},
		{"private answerer", `select answer->>'user' from asks where id = '20000000-0000-4000-8000-000000000003'`, "ternanswerer", false},
		{"public answerer", `select answer->>'user' from asks where id = '20000000-0000-4000-8000-000000000002'`, "gullanswerer", true},
		{"public answerer on private ask", `select answer->>'user' from asks where id = '20000000-0000-4000-8000-000000000004'`, "gullanswerer", true},
		{"private event answerer", `select payload #>> '{answer,user}' from events where type = 'ask.answered' and payload->>'id' = '20000000-0000-4000-8000-000000000003'`, "ternanswerer", false},
		{"public event answerer", `select payload #>> '{answer,user}' from events where type = 'ask.answered' and payload->>'id' = '20000000-0000-4000-8000-000000000002'`, "gullanswerer", true},
		{"public event answerer on private ask", `select payload #>> '{answer,user}' from events where type = 'ask.answered' and payload->>'id' = '20000000-0000-4000-8000-000000000004'`, "gullanswerer", true},
		{"author version form", `select jsonb_object_keys(task_run_starts) from artifact_version_forms where version_id = '50000000-0000-4000-8000-000000000001'`, "wrenform", false},
		{"public version form", `select jsonb_object_keys(task_run_starts) from artifact_version_forms where version_id = '50000000-0000-4000-8000-000000000002'`, "gullform", true},
		{"public session title identity", `select session_id from session_titles where title = 'Public title'`, "gullsession", true},
		{"private session identity", `select session_id from session_projects where project_key <> 'RPUB'`, "ternsession", false},
	} {
		t.Run(check.name, func(t *testing.T) {
			var got string
			if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if (got == check.original) != check.keep {
				t.Errorf("stored %q; original %q, preserve=%v", got, check.original, check.keep)
			}
		})
	}
	t.Run("reference equality", func(t *testing.T) {
		var child, follower, block, from, answerer, eventAnswerer, actor string
		for _, read := range []struct {
			query string
			into  []any
		}{
			{`select resolved_session_id from comment_mentions where comment_id = '10000000-0000-4000-8000-000000000001' and target <> 'session:gullshared'`, []any{&child}},
			{`select session_id from ask_followers where ask_id = '20000000-0000-4000-8000-000000000001'`, []any{&follower}},
			{`select block_id, from_node from block_refs where artifact_id = '30000000-0000-4000-8000-000000000001'`, []any{&block, &from}},
			{`select answer->>'user' from asks where id = '20000000-0000-4000-8000-000000000003'`, []any{&answerer}},
			{`select payload #>> '{answer,user}', actor->>'id' from events where type = 'ask.answered' and payload->>'id' = '20000000-0000-4000-8000-000000000003'`, []any{&eventAnswerer, &actor}},
		} {
			if err := database.Pool.QueryRow(ctx, read.query).Scan(read.into...); err != nil {
				t.Fatal(err)
			}
		}
		if child != follower || block != from || answerer != eventAnswerer || answerer != actor {
			t.Errorf("references differ: comment=%q follower=%q block=%q from=%q ask=%q event=%q actor=%q", child, follower, block, from, answerer, eventAnswerer, actor)
		}
	})
	t.Run("direct text policy", func(t *testing.T) {
		var private, public string
		if err := database.Pool.QueryRow(ctx, `select (select body from comments where id = '10000000-0000-4000-8000-000000000001'), (select body from comments where id = '10000000-0000-4000-8000-000000000002')`).Scan(&private, &public); err != nil {
			t.Fatal(err)
		}
		if private == "Author text" || len(private) != len("Author text") || public != "Public text" {
			t.Errorf("direct text policy: private=%q public=%q", private, public)
		}
	})
}

func TestCopyPrivatePredicateBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	tables := copyIDTables(schema, byTable)
	for _, table := range tables {
		if !table.holds {
			continue
		}
		t.Run(table.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, fmt.Sprintf("select distinct %s from %s t where %s", table.text(), quoteIdent(table.name), table.private), []string(nil)); err != nil {
				t.Fatal(err)
			}
			if _, err := table.publicWords(ctx, tx, []string{"wrenbinding"}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, table.rewritten(), []string(nil)); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "select count(*) from "+quoteIdent(table.name)+" t where "+table.public, []string(nil)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("every table, filled or empty", func(t *testing.T) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		ids := &copyPrivateIDs{seed: 7, words: map[string]string{"wrenbinding": "gullbinding"}, logins: map[string]string{"wren@example.com": "gull@example.com"}, taken: map[string]bool{}}
		if _, err := ids.readLogins(ctx, tx, tables, nil, map[string]bool{}); err != nil {
			t.Fatal(err)
		}
		if err := ids.avoidHeld(ctx, tx, slices.Concat(tables, copyHeldTables(schema, byTable))); err != nil {
			t.Fatal(err)
		}
		if err := ids.rewriteRows(ctx, tx, tables, nil, []string{"wrenbinding"}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("constant ownership", func(t *testing.T) {
		synthetic := &copyIDSchema{}
		table := copyIDTable{name: "going_requests", columns: []copyRepoColumn{{name: "author", typ: "jsonb"}}, holds: true,
			private: synthetic.private("going_requests", "t", 0, nil)}
		table.public = "not coalesce(" + table.private + ", false)"
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, fmt.Sprintf("select distinct %s from %s t where %s", table.text(), quoteIdent(table.name), table.private), []string(nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := table.publicWords(ctx, tx, []string{"wrenbinding"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, table.rewritten(), []string(nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "select count(*) from going_requests t where "+table.public, []string(nil)); err != nil {
			t.Fatal(err)
		}
		var private, public bool
		if err := tx.QueryRow(ctx, "select "+table.private+", "+table.public, []string(nil)).Scan(&private, &public); err != nil {
			t.Fatal(err)
		}
		if !private || public {
			t.Errorf("constant rule selected private=%v public=%v", private, public)
		}
		helper := &ownedSchema{ids: synthetic}
		var helperPrivate bool
		if err := tx.QueryRow(ctx, "select "+helper.privateWhere("going_requests", "fixture", 10)+" from (select 1) fixture", []string(nil)).Scan(&helperPrivate); err != nil || !helperPrivate {
			t.Errorf("constant helper selected private=%v: %v", helperPrivate, err)
		}
		var helperUnowned bool
		if err := tx.QueryRow(ctx, "select "+helper.privateWhere("session_titles_unowned", "fixture", 10), []string(nil)).Scan(&helperUnowned); err != nil || helperUnowned {
			t.Errorf("unowned helper selected private=%v: %v", helperUnowned, err)
		}
	})
	t.Run("unowned selection", func(t *testing.T) {
		table := copyIDTable{name: "session_titles", columns: []copyRepoColumn{{name: "session_id", typ: "text"}}}
		if _, err := database.Pool.Exec(ctx, table.rewritten(), []string{"wrenbinding"}, []string{"wrenbinding@example.com"}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCopyPrivateOwnershipBeyondTwoParents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('DPUB', 'Public', 'alice', 'public')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('DPUB-1', 'DPUB', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into comments (id, issue_key, author, body) values ('60000000-0000-4000-8000-000000000001', 'DPUB-1', '{"kind":"user","id":"alice"}', ''), ('60000000-0000-4000-8000-000000000002', 'DPUB-1', '{"kind":"user","id":"alice"}', '')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values ('comment', '60000000-0000-4000-8000-000000000001', 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'DPUB')`,
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '60000000-0000-4000-8000-000000000001', 'session', 'wrendepth'), ('comment', '60000000-0000-4000-8000-000000000002', 'session', 'gulldepth')`,
		`create table copy_depth_middle (id integer primary key, from_kind text, from_id text, to_kind text, to_id text, leaf_id integer, foreign key (from_kind, from_id, to_kind, to_id) references refs(from_kind, from_id, to_kind, to_id))`,
		`create table copy_depth_near (id integer primary key, middle_id integer references copy_depth_middle(id))`,
		`create table copy_depth_leaf (id integer primary key, near_id integer references copy_depth_near(id), project_key text references projects(key), identity text)`,
		`create table copy_depth_two_paths (id integer primary key, first_id integer references copy_depth_near(id), second_id integer references copy_depth_near(id))`,
		`alter table copy_depth_middle add foreign key (leaf_id) references copy_depth_leaf(id)`,
		`insert into copy_depth_middle (id, from_kind, from_id, to_kind, to_id) select row_number() over (order by from_id), from_kind, from_id, to_kind, to_id from refs`,
		`insert into copy_depth_near values (1, 1), (2, 2)`,
		`insert into copy_depth_leaf values (1, 1, 'DPUB', 'wrendepth'), (2, 2, 'DPUB', 'gulldepth')`,
		`insert into copy_depth_two_paths values (1, 2, 1), (2, 2, 2)`,
		`update copy_depth_middle set leaf_id = id`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("fixture: %s: %v", statement, err)
		}
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.validateOwnership(ctx, database.Pool, nil); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"copy_depth_near", "copy_depth_leaf", "copy_depth_two_paths"} {
		t.Run(table, func(t *testing.T) {
			predicate := schema.private(table, "t", 0, nil)
			var private, public []int
			rows, err := database.Pool.Query(ctx, "select id from "+quoteIdent(table)+" t where "+predicate+" order by id", []string(nil))
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id int
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				private = append(private, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			rows, err = database.Pool.Query(ctx, "select id from "+quoteIdent(table)+" t where not coalesce("+predicate+", false) order by id", []string(nil))
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id int
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				public = append(public, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(private, []int{1}) || !slices.Equal(public, []int{2}) {
				t.Errorf("selected private=%v public=%v, want private=[1] public=[2]", private, public)
			}
			t.Logf("predicate bytes=%d: %s", len(predicate), predicate)
		})
	}
}

func TestCopyRefusesUnclosedPrivateOwnership(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name       string
		statements []string
		refusal    string
	}{
		{"public reply", []string{`update comments set reply_to = '70000000-0000-4000-8000-000000000001' where id = '70000000-0000-4000-8000-000000000002'`}, `comments(reply_to) -> comments(id): 1 candidate-public rows`},
		{"different comment through ask", []string{
			`insert into asks (id, issue_key, author, question, state, kind, approval, handed_back_reply_id) values ('71000000-0000-4000-8000-000000000001', 'CPUB-1', '{"kind":"user","id":"alice"}', '', 'open', 'approval', '{"artifact_id":"72000000-0000-4000-8000-000000000001","name":"Spec","version":1,"requested_version":1,"documents":[{"artifact_id":"72000000-0000-4000-8000-000000000001","name":"Spec","version":1,"requested_version":1}]}', '70000000-0000-4000-8000-000000000001')`,
			`update comments set ask_id = '71000000-0000-4000-8000-000000000001' where id = '70000000-0000-4000-8000-000000000002'`,
		}, `comments(ask_id) -> asks(id): 1 candidate-public rows`},
		{"public issue parent", []string{`update issues set parent_key = 'CPRIV-1' where key = 'CPUB-1'`}, `issues(parent_key) -> issues(key): 1 candidate-public rows`},
		{"issue column with no foreign key under a private parent", []string{
			`create table copy_logical_owner (id integer primary key, comment_id uuid references comments(id))`,
			`insert into copy_logical_owner values (1, '70000000-0000-4000-8000-000000000001')`,
			`alter table issues add column copy_owner_id integer references copy_logical_owner(id)`,
			`update issues set copy_owner_id = 1 where key = 'CPUB-1'`,
			`create table copy_logical_child (id integer primary key, issue_key text)`,
			`insert into copy_logical_child values (1, 'CPUB-1')`,
		}, `copy_logical_child(issue_key) -> issues(key): 1 candidate-public rows`},
		{"foreign key of one partition", []string{
			`create table copy_parted (id integer, comment_id uuid) partition by list (id)`,
			`create table copy_parted_one partition of copy_parted for values in (1)`,
			`alter table copy_parted_one add foreign key (comment_id) references comments(id)`,
		}, `copy_parted_one(comment_id) -> comments(id): partition-local ownership is unsupported`},
		{"closure query that fails", []string{`create table copy_typed_owner (id integer primary key, issue_key integer)`},
			`copy_typed_owner(issue_key) -> issues(key): closure query failed: SQLSTATE 42883`},
	} {
		if !t.Run(check.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			for _, statement := range append([]string{
				`insert into projects (key, name, default_assignee, visibility) values ('CPUB', 'Public', 'alice', 'public'), ('CPRIV', 'Private', 'alice', 'private')`,
				`insert into issues (key, project_key, number, title, status, created_by, rank) values ('CPUB-1', 'CPUB', 1, '', 'todo', '{"kind":"user","id":"alice"}', 'a'), ('CPRIV-1', 'CPRIV', 1, '', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
				`insert into comments (id, issue_key, author, body) values ('70000000-0000-4000-8000-000000000001', 'CPUB-1', '{"kind":"user","id":"alice"}', ''), ('70000000-0000-4000-8000-000000000002', 'CPUB-1', '{"kind":"user","id":"alice"}', '')`,
				`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values ('comment', '70000000-0000-4000-8000-000000000001', 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'CPUB')`,
			}, check.statements...) {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("fixture: %v", err)
				}
			}
			_, err := scrubPrivateIDs(ctx, database, []string{"CPRIV"}, nil, 7, nil)
			if err == nil || !strings.Contains(err.Error(), check.refusal) {
				t.Fatalf("ownership refusal: got %v, want %s", err, check.refusal)
			}
			var count int
			if err := database.Pool.QueryRow(ctx, `select count(*) from projects where key = 'CPRIV'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("refusal wrote private keys: count=%d err=%v", count, err)
			}
		}) {
			return
		}
	}
}

func TestCopyPrivateOwnershipClosureCensus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	start := time.Now()
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	tables := copyIDTables(schema, byTable)
	var predicateBytes, predicateCount, maxBytes int
	var largest string
	for _, table := range tables {
		if table.holds {
			predicateCount++
			predicateBytes += len(table.private)
			if len(table.private) > maxBytes {
				maxBytes, largest = len(table.private), table.name
			}
		}
	}
	t.Logf("candidate count=%d bytes=%d max_bytes=%d largest=%s construction=%s", predicateCount, predicateBytes, maxBytes, largest, time.Since(start))
	edges := schema.ownershipEdges()
	start = time.Now()
	var queryBytes, queryCount int
	for _, edge := range edges {
		if !schema.needsOwnershipCheck(edge) {
			t.Logf("closure edge=%s: complete acyclic candidate arm", edge.name)
			continue
		}
		queryCount++
		query := schema.ownershipQuery(edge)
		queryBytes += len(query)
		begin := time.Now()
		var count int64
		if err := database.Pool.QueryRow(ctx, query, []string(nil)).Scan(&count); err != nil {
			t.Fatalf("%s: %v", edge.name, err)
		}
		t.Logf("closure edge=%s bytes=%d count=%d duration=%s", edge.name, len(query), count, time.Since(begin))
		if count != 0 {
			t.Errorf("%s: %d unclosed rows in empty fixture", edge.name, count)
		}
	}
	t.Logf("closure edges=%d queries=%d bytes=%d duration=%s", len(edges), queryCount, queryBytes, time.Since(start))
}

func TestCopyClosedPrivateOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('VPUB', 'Public', 'alice', 'public'), ('VPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('VPUB-1', 'VPUB', 1, '', 'todo', '{"kind":"user","id":"alice"}', 'a'), ('VPRIV-1', 'VPRIV', 1, '', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into comments (id, issue_key, author, body) values ('80000000-0000-4000-8000-000000000001', 'VPRIV-1', '{"kind":"user","id":"alice"}', ''), ('80000000-0000-4000-8000-000000000002', 'VPUB-1', '{"kind":"user","id":"alice"}', ''), ('80000000-0000-4000-8000-000000000003', 'VPRIV-1', '{"kind":"user","id":"alice"}', '')`,
		`update comments set reply_to = '80000000-0000-4000-8000-000000000001' where id = '80000000-0000-4000-8000-000000000003'`,
		`insert into asks (id, issue_key, author, question, state, kind, approval, handed_back_reply_id) values ('81000000-0000-4000-8000-000000000001', 'VPUB-1', '{"kind":"user","id":"alice"}', '', 'open', 'approval', '{"artifact_id":"82000000-0000-4000-8000-000000000001","name":"Spec","version":1,"requested_version":1,"documents":[{"artifact_id":"82000000-0000-4000-8000-000000000001","name":"Spec","version":1,"requested_version":1}]}', '80000000-0000-4000-8000-000000000002')`,
		`update comments set ask_id = '81000000-0000-4000-8000-000000000001' where id = '80000000-0000-4000-8000-000000000002'`,
		`create table copy_closed_parted (id integer, comment_id uuid references comments(id)) partition by list (id)`,
		`create table copy_closed_parted_one partition of copy_closed_parted for values in (1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.validateOwnership(ctx, database.Pool, []string{"VPRIV"}); err != nil {
		t.Fatal(err)
	}
	var private, public int
	if err := database.Pool.QueryRow(ctx, "select count(*) filter (where "+schema.private("comments", "t", 0, nil)+"), count(*) filter (where not coalesce("+schema.private("comments", "t", 0, nil)+", false)) from comments t", []string{"VPRIV"}).Scan(&private, &public); err != nil || private != 2 || public != 1 {
		t.Fatalf("closed ownership membership: private=%d public=%d err=%v", private, public, err)
	}
}

func TestCopyOwnershipChecksIncludeLogicalReturnPaths(t *testing.T) {
	t.Parallel()
	schema := &copyIDSchema{
		projectCols: map[string][]string{"projects": {"key"}},
		issueCols:   map[string][]string{"logical_parent": {"issue_key"}, "issues": {"key"}},
		fks: map[string][]copyForeignKey{
			"physical_child": {{table: "physical_child", cols: []string{"parent_id"}, ref: "logical_parent", refs: []string{"id"}}},
			"issues":         {{table: "issues", cols: []string{"child_id"}, ref: "physical_child", refs: []string{"id"}}},
		},
	}
	for _, edge := range schema.ownershipEdges() {
		if edge.name == "physical_child(parent_id) -> logical_parent(id)" {
			if !schema.needsOwnershipCheck(edge) {
				t.Fatal("logical issue return path bypassed ownership closure")
			}
			return
		}
	}
	t.Fatal("physical ownership edge missing")
}

func TestCopyOwnershipMetadataNamesOnlyPresentColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			database := schema.open(t)
			if _, err := readCopyIDSchema(ctx, database.Pool); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("absent table", func(t *testing.T) {
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `drop table architecture_snapshots cascade`); err != nil {
			t.Fatal(err)
		}
		schema, err := readCopyIDSchema(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		for _, edge := range schema.ownershipEdges() {
			if edge.table == "architecture_snapshots" {
				t.Errorf("absent table became a logical edge: %s", edge.name)
			}
		}
	})
	for _, owner := range []struct{ table, column string }{
		{"legion_event_cursors", "project"},
		{"project_controllers", "project_key"},
		{"asks", "issue_key"},
	} {
		t.Run(owner.table+"."+owner.column, func(t *testing.T) {
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, "alter table "+quoteIdent(owner.table)+" drop column "+quoteIdent(owner.column)+" cascade"); err != nil {
				t.Fatal(err)
			}
			_, err := readCopyIDSchema(ctx, database.Pool)
			if err == nil || !strings.Contains(err.Error(), owner.table+"."+owner.column) {
				t.Errorf("missing declared owner %s.%s: %v", owner.table, owner.column, err)
			}
		})
	}
}
