//go:build testhooks

package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheWordsOfDocumentsAreShownAsTheirDocumentsAre(t *testing.T) {
	t.Parallel()
	for name, rows := range map[string]bool{"from their rows": true, "from their own list": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWordsShownAsTheirDocuments(t, rows)
		})
	}
}

func requireWordsShownAsTheirDocuments(t *testing.T, rows bool) {
	t.Helper()
	ctx := t.Context()
	database := openTestStore(t)
	seedContentProjects(t, database)
	documents := textSearchTables[slices.IndexFunc(textSearchTables, func(table textSearchTable) bool { return table.name == "document_search" })]
	for number, protection := range []textSearchProtection{
		{label: "hidden", home: "project_key = 'SEEDB'"},
		{label: "open", home: "project_key = 'SEEDA'"},
		{label: "owned", home: "project_key = null, owner = 'person:carol', parties = '{person:carol}'"},
		{label: "unfilled", home: "project_key = null"},
	} {
		documents.write(t, database, protection.label, "astrolabium notes", protection.home, nil, 1)
		if !rows {
			continue
		}
		asReplica(t, database, `with named as (
			  update document_search set words_no = $2, words_version = number where artifact_id = md5($1::text || 1)::uuid returning words_no, search)
			insert into document_words (word, no, places) select u.lexeme, n.words_no, array_to_string(u.positions, ',') from named n cross join lateral unnest(n.search) u`, protection.label, number+1)
	}
	const words, table = `dispatch_document_words('{astrolabium}', 'astrolabium', '', 'infinity')`, `(select artifact_id from document_search where search @@ 'astrolabium')`
	labels := func(tx pgx.Tx, keys string) []string {
		t.Helper()
		found, err := tx.Query(ctx, `select label from unnest('{hidden,open,owned,unfilled}'::text[]) label where md5(label || 1)::uuid in (select artifact_id from `+keys+` d) order by label`)
		if err != nil {
			t.Fatal(err)
		}
		labels, err := pgx.CollectRows(found, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return labels
	}
	every := []string{"hidden", "open", "owned", "unfilled"}
	for _, private := range []bool{true, false} {
		changeRow(t, database, `update projects set visibility = case when $1 then 'private' else 'public' end where key = 'SEEDB'`, private)
		for _, reader := range []struct {
			name, role string
			viewer     *Viewer
			want       []string
		}{
			{"the owner of the tables", "", nil, every},
			{"a request that works as dispatch_open", OpenRole, &Viewer{}, every},
			{"a full member of the private project", RequestRole, &Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, every},
			{"a full member outside it", RequestRole, &Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []string{"open", "owned", "unfilled"}},
			{"a reader with a list of projects", RequestRole, &Viewer{Sees: []string{"SEEDA"}}, []string{"open"}},
			{"a party of a document without a project", RequestRole, &Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, []string{"open", "owned"}},
			{"a party with no project", RequestRole, &Viewer{Person: "carol"}, []string{"owned"}},
			{"a reader without settings", RequestRole, nil, nil},
		} {
			if !private && reader.viewer != nil && reader.viewer.Open {
				reader.want = every
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if reader.viewer != nil {
				if err := SetViewer(ctx, tx, *reader.viewer); err != nil {
					t.Fatal(err)
				}
			}
			if reader.role != "" {
				if _, err := tx.Exec(ctx, `set local role `+reader.role); err != nil {
					t.Fatal(err)
				}
			}
			if got := labels(tx, words); !slices.Equal(got, reader.want) {
				t.Errorf("%s, with a private project %t, finds the documents %v with their words, want %v", reader.name, private, got, reader.want)
			}
			if got := labels(tx, table); !slices.Equal(got, reader.want) {
				t.Errorf("%s, with a private project %t, finds the documents %v in document_search, want %v", reader.name, private, got, reader.want)
			}
			if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
				t.Fatal(err)
			}
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local role `+RequestRole); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select from document_words`); err == nil {
		t.Error("a request reads document_words without the function")
	}
}

func TestTheWordsOfADocumentComeFromItsRowsWhileTheyAreCurrent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seed := func(key, text string) string {
		t.Helper()
		return seedPrimaryDocument(t, database, key, text)
	}
	current := seed("DEM-1", "The marlinspike lies aft of the sextant.")
	behind := seed("DEM-2", "The marlinspike lies aft.")
	never := seed("DEM-3", "The marlinspike lies below.")
	elsewhere := seed("DEM-4", "The marlinspike lies elsewhere.")
	keyless := seed("DEM-5", "The marlinspike lies without a key.")
	later := seed("DEM-6", "The marlinspike came later.")
	other := seed("DEM-7", "The sextant lies aft.")
	names := map[string]string{current: "current", behind: "behind", never: "never", elsewhere: "elsewhere", keyless: "keyless", later: "later", other: "other"}
	for _, document := range []string{current, behind, elsewhere, keyless, later, other} {
		if !storeDocumentWords(t, database, document, 1) {
			t.Fatalf("the words of %s are not stored in rows", names[document])
		}
	}
	insertDocumentVersion(t, database, behind, 2, "Forward lies the marlinspike.")
	makeVersionWords(t, database)
	names[seed("DEM-8", "The marlinspike waits for its words.")] = "unmade"
	asReplica(t, database, `update document_words set places = '77' where word = 'marlinspik'`)
	asReplica(t, database, `update document_search set project_key = 'OTHER' where artifact_id = $1::uuid`, elsewhere)
	asReplica(t, database, `update document_search set project_key = null, owner = null, parties = null where artifact_id = $1::uuid`, keyless)
	asReplica(t, database, `update document_search set created_at = now() + interval '1 day' where artifact_id = $1::uuid`, later)

	found := func(words []string, wanted, project string) map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select artifact_id::text, search::text from dispatch_document_words($1::text[], $2::text::tsquery, $3, now())`, words, wanted, project)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		var id, search string
		if _, err := pgx.ForEachRow(rows, []any{&id, &search}, func() error {
			if _, again := found[names[id]]; again {
				t.Errorf("%s is answered two times", names[id])
			}
			found[names[id]] = search
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	const behindItself, neverItself, fromRows = `'forward':1 'lie':2 'marlinspik':4`, `'lie':3 'marlinspik':2`, `'marlinspik':77`
	for _, test := range []struct {
		name, wanted, project string
		words                 []string
		want                  map[string]string
	}{
		{"a word", `'marlinspik'`, "", []string{"marlinspik"}, map[string]string{"current": fromRows, "behind": behindItself, "never": neverItself, "elsewhere": fromRows, "keyless": fromRows}},
		{"a word in a project", `'marlinspik'`, "DEM", []string{"marlinspik"}, map[string]string{"current": fromRows, "behind": behindItself, "never": neverItself, "keyless": fromRows}},
		{"two words", `'marlinspik' & 'sextant'`, "", []string{"marlinspik", "sextant"}, map[string]string{"current": fromRows + ` 'sextant':7`}},
		{"a word and one to leave out", `'marlinspik' & !'sextant'`, "DEM", []string{"marlinspik", "sextant"}, map[string]string{"behind": behindItself, "never": neverItself, "keyless": fromRows}},
		{"no question", "", "", []string{"marlinspik"}, map[string]string{}},
	} {
		if got := found(test.words, test.wanted, test.project); !maps.Equal(got, test.want) {
			t.Errorf("%s finds the words %v, want %v", test.name, got, test.want)
		}
	}
}

func TestTheWordsOfDocumentsAreReadFromTheIndexesAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedContentProjects(t, database)
	documents := textSearchTables[slices.IndexFunc(textSearchTables, func(table textSearchTable) bool { return table.name == "document_search" })]
	documents.write(t, database, "every", "astrolabium notes", "project_key = 'SEEDA'", nil, 1500)
	asReplica(t, database, `update document_search d set words_no = o.n, words_version = d.number from generate_series(1, 1500) o (n) where d.artifact_id = md5('every' || o.n)::uuid`)
	asReplica(t, database, `insert into document_words (word, no, places) select w, n, '1' from generate_series(1, 1500) n cross join lateral (select 'word' || i from generate_series(1, 40) i union all select 'astrolabium') o (w)`)
	for _, table := range []string{"document_search", "document_words"} {
		if _, err := database.Pool.Exec(ctx, `vacuum analyze `+table); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(settings string) string {
		t.Helper()
		var plan []string
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			var body string
			if err := tx.QueryRow(ctx, `select prosrc from pg_proc, unnest(array(select set_config(split_part(c, '=', 1), split_part(c, '=', 2), true) from unnest(proconfig) c where c ~ $1)) set_to
				where proname = 'dispatch_document_words' limit 1`, settings).Scan(&body); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `explain (costs off) `+strings.NewReplacer("any(words)", `any('{astrolabium,word1,word2}'::text[])`, "@@ wanted", `@@ 'astrolabium'::tsquery`,
				"saved_until", "'infinity'::timestamptz", "project = '' or", "true or", "= project or", "= '' or").Replace(body))
			if err != nil {
				return err
			}
			plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return strings.Join(plan, "\n")
	}
	got := plan("enable_seqscan")
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`Bitmap Index Scan on document_search_vector`),
		regexp.MustCompile(`Index Only Scan using document_words_word on document_words w\n\s*Index Cond: .*word = ANY .* AND .*no = ANY`),
	} {
		if !want.MatchString(got) {
			t.Errorf("the plan has no %s:\n%s", want, got)
		}
	}
	if without := plan("nothing"); !strings.Contains(without, "Seq Scan on document_search") {
		t.Errorf("without the function's own setting, the plan reads document_search by its index too, so this test does not show what the setting does:\n%s", without)
	}
}
