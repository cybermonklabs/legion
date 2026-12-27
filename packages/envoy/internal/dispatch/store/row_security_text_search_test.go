package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type textSearchTable struct {
	name, function, key, index, insert string
	reserves, targets                  bool
}

var textSearchTables = []textSearchTable{
	{name: "asks", function: "dispatch_ask_search_keys", key: "id", index: "asks_search", reserves: true,
		insert: `insert into asks (id, issue_key, author, question, search)
			select md5($1::text || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A question?', to_tsvector('english', $2::text)
			from generate_series(1, $3::int) n`},
	{name: "comments", function: "dispatch_comment_search_keys", key: "id", index: "comments_search", reserves: true, targets: true,
		insert: `insert into comments (id, issue_key, author, body, search)
			select md5($1::text || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A comment', to_tsvector('english', $2::text)
			from generate_series(1, $3::int) n`},
	{name: "document_search", function: "dispatch_document_search_keys", key: "artifact_id", index: "document_search_vector",
		insert: `insert into document_search (artifact_id, number, created_at, search)
			select md5($1::text || n)::uuid, 1, now(), to_tsvector('english', $2::text) from generate_series(1, $3::int) n`},
	{name: "messages", function: "dispatch_message_search_keys", key: "id", index: "messages_search", targets: true,
		insert: `insert into messages (id, issue_key, author, body, search)
			select md5($1::text || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A message', to_tsvector('english', $2::text)
			from generate_series(1, $3::int) n`},
	{name: "search_text_versions", function: "dispatch_text_version_search_keys", key: "id", index: "search_text_versions_search",
		insert: `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'comment', md5($1::text || n)::uuid::text, 'SEEDA', 1, 1, now(), 'A version', 'row', to_tsvector('english', $2::text)
			from generate_series(1, $3::int) n`},
}

type textSearchProtection struct {
	label, home string
	targets     []string
	held        func(textSearchTable) bool
}

var textSearchProtections = []textSearchProtection{
	{"copied", "project_key = 'SEEDA'", []string{"SEEDB"}, func(table textSearchTable) bool { return table.targets }},
	{"hidden", "project_key = 'SEEDB'", []string{}, func(textSearchTable) bool { return true }},
	{"open", "project_key = 'SEEDA'", []string{}, func(textSearchTable) bool { return true }},
	{"owned", "project_key = null, owner = 'person:carol', parties = '{person:carol}'", []string{},
		func(table textSearchTable) bool { return table.name != "search_text_versions" }},
	{"reserved", "project_key = 'SEEDA', reader_person = 'carol'", []string{}, func(table textSearchTable) bool { return table.reserves }},
	{"unfilled", "project_key = null", nil, func(table textSearchTable) bool { return table.name != "search_text_versions" }},
}

func (table textSearchTable) write(t *testing.T, database *Store, label, text, home string, targets []string, rows int) {
	t.Helper()
	written := " where " + table.key + "::text in (select md5($1::text || n)::uuid::text from generate_series(1, $2::int) n)"
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "alter table public."+table.name+" disable trigger user"); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), table.insert, label, text, rows); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), "update public."+table.name+" set "+home+written, label, rows); err != nil {
			return err
		}
		if table.targets {
			if _, err := tx.Exec(t.Context(), "update public."+table.name+` set target_project_keys = $3::text[],
				target_owner_required = case when $3::text[] is not null then false end,
				target_parties = case when $3::text[] is not null then '{}'::text[] end`+written, label, rows, targets); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), "alter table public."+table.name+" enable trigger user")
		return err
	}); err != nil {
		t.Fatalf("write the %s rows of %s: %v", label, table.name, err)
	}
}

func (table textSearchTable) labels(t *testing.T, tx pgx.Tx, keys string) []string {
	t.Helper()
	var known []string
	for _, protection := range textSearchProtections {
		known = append(known, protection.label)
	}
	rows, err := tx.Query(t.Context(), `select label from unnest($1::text[]) label
		where md5(label || '1')::uuid::text in (select found.`+table.key+`::text from `+keys+` found) order by label`, known)
	if err != nil {
		t.Fatalf("read the keys of %s: %v", table.name, err)
	}
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys of %s: %v", table.name, err)
	}
	return labels
}

func (table textSearchTable) matching(project, most string) string {
	return "public." + table.function + "(plainto_tsquery('english', 'astrolabium'), " + project + ", " + most + ")"
}

func readAsTextSearcher(t *testing.T, database *Store, viewer Viewer, read func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	read(tx)
}

func openTextSearchStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, table := range textSearchTables {
		for _, protection := range textSearchProtections {
			if protection.held(table) {
				table.write(t, database, protection.label, "astrolabium notes", protection.home, protection.targets, 1)
			}
		}
	}
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	return database
}

func TestATextSearchFunctionGivesTheKeysItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	type searchReader struct {
		name   string
		viewer Viewer
		want   []string
	}
	gives := func(reader searchReader) {
		for _, table := range textSearchTables {
			t.Run(reader.name+"/"+table.name, func(t *testing.T) {
				want := slices.DeleteFunc(slices.Clone(reader.want), func(label string) bool {
					return !slices.ContainsFunc(textSearchProtections, func(protection textSearchProtection) bool {
						return protection.label == label && protection.held(table)
					})
				})
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					if got := table.labels(t, tx, table.matching("null", "null")); !slices.Equal(got, want) {
						t.Errorf("%s gives %v, want %v", table.function, got, want)
					}
					policed := "(select " + table.key + " from public." + table.name + " where search @@ plainto_tsquery('english', 'astrolabium'))"
					if got := table.labels(t, tx, policed); !slices.Equal(got, want) {
						t.Errorf("the same search of %s under its policy gives %v, want %v", table.name, got, want)
					}
				})
			})
		}
	}
	everyProject := Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}
	unreserved := []string{"copied", "hidden", "open", "owned", "unfilled"}
	for _, reader := range []searchReader{
		{"a full member of the private project", everyProject, unreserved},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []string{"open", "owned", "unfilled"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, []string{"open"}},
		{"a person who is a party of a row with no project", Viewer{Person: "carol"}, []string{"owned"}},
		{"the reader of a reserved item", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, []string{"open", "owned", "reserved"}},
		{"a session of one project", Viewer{Sees: []string{"SEEDB"}, Session: "text-search-session"}, []string{"hidden"}},
		{"no viewer", Viewer{}, nil},
	} {
		gives(reader)
	}
	changeRow(t, database, `update projects set visibility = 'public' where key = 'SEEDB'`)
	gives(searchReader{"a full member while everything is public", everyProject, unreserved})
}

func TestATextSearchFunctionTakesItsLimitAfterThePolicy(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	for _, table := range textSearchTables {
		t.Run(table.name, func(t *testing.T) {
			table.write(t, database, "ranked", strings.Repeat("astrolabium ", 30), "project_key = 'SEEDB'", []string{}, 5)
			readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, func(tx pgx.Tx) {
				if got := table.labels(t, tx, table.matching("null", "1")); !slices.Equal(got, []string{"open"}) {
					t.Errorf("one key behind five hidden matches of a higher rank: %v, want the readable one", got)
				}
			})
			readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
				var every, ranked, limited, unranked int
				if err := tx.QueryRow(t.Context(), "select (select count(*) from "+table.matching("null", "null")+"), (select count(rank) from "+table.matching("null", "null")+
					"), (select count(*) from "+table.matching("null", "5")+" m join public."+table.name+" t on t."+table.key+" = m."+table.key+
					" where ts_rank_cd(t.search, plainto_tsquery('english', 'astrolabium'), 32) = m.rank and m.rank > 0.5), (select count(*) filter (where rank is null) from "+
					table.matching("null", "5")+")").Scan(&every, &ranked, &limited, &unranked); err != nil {
					t.Fatal(err)
				}
				if every < 7 || ranked != 0 || limited != 5 || unranked != 0 {
					t.Errorf("no limit gives %d keys and %d ranks, a limit of 5 gives the 5 of the highest rank %d times and %d without a rank; want every key, no rank, 5, 0",
						every, ranked, limited, unranked)
				}
			})
		})
	}
}

func TestATextSearchFunctionHeldToAProjectKeepsTheRowsWithNoKeysYet(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	for _, table := range textSearchTables {
		readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
			want := []string{"open"}
			if table.targets {
				want = append([]string{"copied"}, want...)
			}
			if table.name != "search_text_versions" {
				want = append(want, "unfilled")
			}
			if got := table.labels(t, tx, table.matching("'SEEDA'", "null")); !slices.Equal(got, want) {
				t.Errorf("%s held to SEEDA gives %v, want %v", table.function, got, want)
			}
		})
	}
}

func TestTheIssueSearchGivesTheIssuesItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('SEEDA-901', 'SEEDA', 901, 'Astrolabium notes', '00000000000000000901', '{"kind":"user","id":"carol"}'),
		('SEEDB-902', 'SEEDB', 902, 'Astrolabium astrolabium', '00000000000000000902', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	for _, reader := range []struct {
		name          string
		viewer        Viewer
		project, most string
		want          []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, "null", "null", []string{"SEEDA-901", "SEEDB-902"}},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, "null", "null", []string{"SEEDA-901"}},
		{"a limit behind a hidden match of a higher rank", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, "null", "1", []string{"SEEDA-901"}},
		{"the hidden project by its name", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, "'SEEDB'", "null", nil},
		{"one of two projects", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave"}, "'SEEDB'", "null", []string{"SEEDB-902"}},
		{"no viewer", Viewer{}, "null", "null", nil},
	} {
		t.Run(reader.name, func(t *testing.T) {
			readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
				got := readNames(t, tx, `select key from public.dispatch_issue_search_keys(plainto_tsquery('english', 'astrolabium'), `+reader.project+`, `+reader.most+`)`)
				if !slices.Equal(got, reader.want) {
					t.Errorf("the search gives %v, want %v", got, reader.want)
				}
			})
		})
	}
}

func TestTheCommentSearchLeavesOutAStatusCommentThatCanNameAHiddenIssue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values (md5('open1')::uuid, 'KEYCASE-1', '{"kind":"system","id":"parent-status-rule"}', 'Astrolabium moved')`)
	table := textSearchTables[1]
	for _, reader := range []struct {
		sees []string
		want []string
	}{{[]string{"SEEDA"}, nil}, {[]string{"ALPHA", "BETA", "GAMMA", "SEEDA", "SEEDB"}, []string{"open"}}} {
		readAsTextSearcher(t, database, Viewer{Sees: reader.sees, Person: "dave", Open: true}, func(tx pgx.Tx) {
			if got := table.labels(t, tx, table.matching("null", "null")); !slices.Equal(got, reader.want) {
				t.Errorf("a reader of %v gets %v, want %v", reader.sees, got, reader.want)
			}
		})
	}
}

type textSearchReads struct{ whole, index, indexRows int64 }

func readsOfTable(t *testing.T, tx pgx.Tx, table, index string) textSearchReads {
	t.Helper()
	var reads textSearchReads
	if err := tx.QueryRow(t.Context(), `select pg_stat_get_xact_numscans(('public.' || $1)::regclass), pg_stat_get_xact_numscans(('public.' || $2)::regclass),
		(select sum(pg_stat_get_xact_tuples_returned(i.indexrelid))::bigint from pg_index i where i.indrelid = ('public.' || $1)::regclass)`, table, index).
		Scan(&reads.whole, &reads.index, &reads.indexRows); err != nil {
		t.Fatalf("read what the transaction read of %s: %v", table, err)
	}
	return reads
}

func readsInside(t *testing.T, database *Store, statement, table, index string, before ...string) textSearchReads {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}); err != nil {
		t.Fatal(err)
	}
	for _, setting := range append(before, "set local enable_seqscan = off") {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	start := readsOfTable(t, tx, table, index)
	if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(t.Context(), statement)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("%s gives nothing, so its reads decide nothing", statement)
	}
	if _, err := tx.Exec(t.Context(), "reset role"); err != nil {
		t.Fatal(err)
	}
	end := readsOfTable(t, tx, table, index)
	return textSearchReads{end.whole - start.whole, end.index - start.index, end.indexRows - start.indexRows}
}

func TestATextSearchFunctionSearchesItsIndex(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	const others = 2000
	for _, table := range textSearchTables {
		t.Run(table.name, func(t *testing.T) {
			table.write(t, database, "other", "routine survey notes", "project_key = 'SEEDA'", []string{}, others)
			statement := "select * from " + table.matching("'SEEDA'", "null")
			if got := readsInside(t, database, statement, table.name, table.index); got.whole != 0 || got.index != 1 || got.indexRows > others/10 {
				t.Errorf("%s read the table whole %d times, scanned %s %d times and took %d rows from the table's indexes; want 0, 1 and few",
					table.function, got.whole, table.index, got.index, got.indexRows)
			}
			var definition string
			if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::text::regprocedure)`, "public."+table.function+"(tsquery, text, integer)").Scan(&definition); err != nil {
				t.Fatal(err)
			}
			unindexed := strings.Replace(definition, "t.search @@ condition", "strip(t.search) @@ condition", 1)
			if unindexed == definition {
				t.Fatalf("%s does not match t.search, so the control changes nothing:\n%s", table.function, definition)
			}
			if got := readsInside(t, database, statement, table.name, table.index, unindexed); got.whole == 0 || got.index != 0 {
				t.Errorf("the control, whose match no index serves, read the table whole %d times and scanned %s %d times; want a whole read and no scan",
					got.whole, table.index, got.index)
			}
		})
	}
}

func seedTextSearchCounts(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into search_term_totals (project_key, items, refreshed_at) values ('SEEDA', 50, now())`)
	changeRow(t, database, `insert into search_term_stats (project_key, lexeme, ndoc) values ('SEEDA', 'astrolabium', 9), ('SEEDA', 'survey', 4)`)
}

func textSearchCounts(t *testing.T, database *Store, viewer Viewer) []string {
	t.Helper()
	var counts []string
	readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
		rows, err := tx.Query(t.Context(), `select word || ' ' || ndoc || ' of ' || items
			from public.dispatch_search_term_counts('SEEDA', '{astrolabium,survey,absent}') order by word`)
		if err != nil {
			t.Fatal(err)
		}
		if counts, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	})
	return counts
}

func TestTheWordCountsLeaveOutWhatTheirReaderMayNotRead(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	seedTextSearchCounts(t, database)
	limited := Viewer{Sees: []string{"SEEDA"}, Person: "dave"}
	if got := textSearchCounts(t, database, limited); len(got) != 0 {
		t.Errorf("before the key fills end, which leave rows that a limited member may not read, that member gets %v, want nothing", got)
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at)
		select name, now(), now() from unnest(array['asks', 'comments', 'document_search', 'messages']) name`)
	kept := []string{"absent 0 of 50", "astrolabium 9 of 50", "survey 4 of 50"}
	without := func(hidden int) []string {
		return []string{fmt.Sprintf("absent 0 of %d", 50-hidden), fmt.Sprintf("astrolabium %d of %d", 9-hidden, 50-hidden), fmt.Sprintf("survey 4 of %d", 50-hidden)}
	}
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a reader of every item", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "carol", Open: true}, kept},
		{"a full member who is not the reader of the two reserved items", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, without(2)},
		{"a full member who may not read the two copies either", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, without(4)},
		{"a limited member", limited, without(4)},
		{"a member who may not read the project", Viewer{Sees: []string{"SEEDB"}, Person: "carol", Open: true}, nil},
		{"no viewer", Viewer{}, nil},
	} {
		if got := textSearchCounts(t, database, reader.viewer); !slices.Equal(got, reader.want) {
			t.Errorf("%s gets %v, want %v", reader.name, got, reader.want)
		}
	}
}

func TestTheWordCountsReadNoTableWhole(t *testing.T) {
	t.Parallel()
	database := openTextSearchStore(t)
	seedTextSearchCounts(t, database)
	for _, counted := range []struct{ table, index string }{
		{"asks", "asks_reader_person"}, {"comments", "comments_beyond_project"}, {"messages", "messages_beyond_project"},
	} {
		at := slices.IndexFunc(textSearchTables, func(table textSearchTable) bool { return table.name == counted.table })
		textSearchTables[at].write(t, database, "other", "routine survey notes", "project_key = 'SEEDA'", []string{}, 2000)
		changeRow(t, database, "analyze public."+counted.table)
		got := readsInside(t, database, `select * from public.dispatch_search_term_counts('SEEDA', '{astrolabium}')`, counted.table, counted.index)
		if got.whole != 0 || got.index == 0 || got.indexRows > 200 {
			t.Errorf("the counts read %s whole %d times, scanned %s %d times and took %d rows from the table's indexes; want 0, a scan and few",
				counted.table, got.whole, counted.index, got.index, got.indexRows)
		}
	}
}

func TestEverySearchItemIsReadableWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	require := func(state string, want bool) {
		t.Helper()
		readAsTextSearcher(t, database, Viewer{}, func(tx pgx.Tx) {
			var got bool
			if err := tx.QueryRow(t.Context(), `select public.dispatch_every_search_item_readable()`).Scan(&got); err != nil || got != want {
				t.Errorf("%s: every item readable %t (%v), want %t", state, got, err, want)
			}
		})
	}
	require("public projects alone", true)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	require("a private project", false)
	changeRow(t, database, `update projects set visibility = 'public' where key = 'SEEDB'`)
	changeRow(t, database, `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
	require("a limited member", false)
	changeRow(t, database, `delete from people where email = 'limited@example.com'`)
	require("public projects again", true)
	for _, table := range textSearchTables[:2] {
		table.write(t, database, "reserved", "astrolabium", "project_key = 'SEEDA', reader_person = 'carol'", []string{}, 1)
		require("a row of "+table.name+" reserved for its author", false)
		changeRow(t, database, "alter table public."+table.name+" disable trigger user; update public."+table.name+" set reader_person = null; alter table public."+table.name+" enable trigger user")
	}
	require("no row reserved any longer", true)
}

func TestOnlyARequestAndTheOwnerRunTheTextSearchFunctions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	returns := map[string]string{
		"dispatch_search_term_counts(text,text[])": "TABLE(word text, ndoc integer, items integer, refreshed_at timestamp with time zone)",
		"dispatch_every_search_item_readable()":    "boolean",
	}
	for _, table := range textSearchTables {
		key := table.key + " uuid"
		if table.name == "search_text_versions" {
			key = "kind text, id text, event_seq integer"
		}
		returns[table.function+"(tsquery,text,integer)"] = "TABLE(" + key + ", rank real)"
	}
	for function, want := range returns {
		var definer, stable, safe, pinned, public, limited, request bool
		var result string
		var grantees []string
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's', p.proparallel = 's',
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'), has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE'), pg_get_function_result(p.oid),
			array(select distinct granted.grantee::regrole::text from aclexplode(p.proacl) granted where granted.grantee <> p.proowner)
			from pg_catalog.pg_proc p where p.oid = ('public.' || $1)::regprocedure`, function, LimitedReaderRole, RequestRole).
			Scan(&definer, &stable, &safe, &pinned, &public, &limited, &request, &result, &grantees); err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		if !definer || !stable || !safe || !pinned || public || limited || !request || !slices.Equal(grantees, []string{RequestRole}) {
			t.Errorf("%s: owner-run %t, stable %t, parallel safe %t, pinned %t, PUBLIC %t, read login %t, request %t, granted to %v; want true, true, true, true, false, false, true and the request role alone",
				function, definer, stable, safe, pinned, public, limited, request, grantees)
		}
		if result != want {
			t.Errorf("%s returns %s, want %s", function, result, want)
		}
	}
}

func TestTextSearchMigrationsMatchTheirGenerator(t *testing.T) {
	up, err := RowSecurityTextSearchSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261227044000_text_search_keys.up.sql", up)
	matchContentMigration(t, "migrations/20261227044000_text_search_keys.down.sql", RowSecurityTextSearchDownSQL())
	for stage, table := range map[string]string{"20261227044001": "comments", "20261227044002": "messages"} {
		up, down, err := RowSecurityBeyondProjectIndexSQL(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		matchContentMigration(t, "migrations/"+stage+"_"+table+"_beyond_project.up.sql", up)
		matchContentMigration(t, "migrations/"+stage+"_"+table+"_beyond_project.down.sql", down)
	}
}
