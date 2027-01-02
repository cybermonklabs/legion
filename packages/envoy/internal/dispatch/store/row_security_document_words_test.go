//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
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
	const table = `(select artifact_id from document_search where search @@ 'astrolabium')`
	words := map[string]string{
		"a word":   `dispatch_document_words('{astrolabium}', 'astrolabium', null, null, '', 'infinity')`,
		"a phrase": `dispatch_document_words('{astrolabium,note}', $$'astrolabium' & 'note'$$, '{astrolabium,note}', $$'astrolabium' <-> 'note'$$, '', 'infinity')`,
	}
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
			for question, words := range words {
				if got := labels(tx, `(select artifact_id from `+words+` where search is not null)`); !slices.Equal(got, reader.want) {
					t.Errorf("%s, with a private project %t, finds the documents %v with their words for %s, want %v", reader.name, private, got, question, reader.want)
				}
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

	found := func(words []string, wanted string, phraseWords []string, phrase, project string) map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select artifact_id::text, coalesce(search::text, '') from dispatch_document_words($1::text[], $2::text::tsquery, $3::text[], nullif($4::text, '')::tsquery, $5, now())`,
			words, wanted, phraseWords, phrase, project)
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
	every := map[string]string{"current": fromRows, "behind": behindItself, "never": neverItself, "elsewhere": fromRows, "keyless": fromRows}
	inDemo := maps.Clone(every)
	delete(inDemo, "elsewhere")
	for _, test := range []struct {
		name, wanted, project string
		words, phraseWords    []string
		phrase                string
		want                  map[string]string
	}{
		{name: "a word", wanted: `'marlinspik'`, words: []string{"marlinspik"}, want: every},
		{name: "a word in a project", wanted: `'marlinspik'`, project: "DEM", words: []string{"marlinspik"}, want: inDemo},
		{name: "two words", wanted: `'marlinspik' & 'sextant'`, words: []string{"marlinspik", "sextant"}, want: map[string]string{"current": fromRows + ` 'sextant':7`}},
		{name: "a word and one to leave out", wanted: `'marlinspik' & !'sextant'`, project: "DEM", words: []string{"marlinspik", "sextant"},
			want: map[string]string{"behind": behindItself, "never": neverItself, "keyless": fromRows}},
		{name: "a phrase that the rows of one document hold", wanted: `'marlinspik'`, project: "DEM", words: []string{"marlinspik", "sextant"},
			phraseWords: []string{"lie", "aft"}, phrase: `'lie' <-> 'aft'`,
			want: map[string]string{"current": fromRows + ` 'sextant':7`, "behind": behindItself, "never": neverItself, "keyless": ""}},
		{name: "a phrase that no rows hold", wanted: `'marlinspik'`, project: "DEM", words: []string{"marlinspik"},
			phraseWords: []string{"aft", "lie"}, phrase: `'aft' <-> 'lie'`,
			want: map[string]string{"current": "", "behind": behindItself, "never": neverItself, "keyless": ""}},
		{name: "no question", words: []string{"marlinspik"}, want: map[string]string{}},
	} {
		if got := found(test.words, test.wanted, test.phraseWords, test.phrase, test.project); !maps.Equal(got, test.want) {
			t.Errorf("%s finds the words %v, want %v", test.name, got, test.want)
		}
	}
}

// TestTheWordsOfDocumentsAreReadFromTheIndexesAlone: dispatch_document_words finds the documents by the word index and
// reads document_words by its index alone. With a phrase that two of 1,500 documents hold it reads the rows of the
// phrase's words for each document, and of the other 38 words for those two alone.
func TestTheWordsOfDocumentsAreReadFromTheIndexesAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedContentProjects(t, database)
	documents := textSearchTables[slices.IndexFunc(textSearchTables, func(table textSearchTable) bool { return table.name == "document_search" })]
	documents.write(t, database, "every", "astrolabium notes", "project_key = 'SEEDA'", nil, 1500)
	asReplica(t, database, `update document_search d set words_no = o.n, words_version = d.number from generate_series(1, 1500) o (n) where d.artifact_id = md5('every' || o.n)::uuid`)
	asReplica(t, database, `insert into document_words (word, no, places) select 'word' || i, n, case when i = 2 and n > 2 then '9' else i::text end from generate_series(1, 1500) n cross join generate_series(1, 40) i`)
	for _, table := range []string{"document_search", "document_words"} {
		testwait.Until(t, "every page of "+table+" all-visible", func() (string, bool) {
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum (analyze, index_cleanup on) `+table); err != nil {
				t.Fatal(err)
			}
			var pages, visible int
			if err := database.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = $1::regclass`, table).Scan(&pages, &visible); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
		})
	}
	scans := func(setting, phrase string) []explaintest.ScanRead {
		t.Helper()
		var plans []byte
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			var body string
			if err := tx.QueryRow(ctx, `select prosrc from pg_proc where proname = 'dispatch_document_words'`).Scan(&body); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('enable_seqscan', $1, true)`, setting); err != nil {
				return err
			}
			phraseWords := "null::text[]"
			if phrase != "null" {
				phraseWords = `'{word1,word2}'::text[]`
			}
			return tx.QueryRow(ctx, `explain (analyze, format json) `+strings.NewReplacer(
				"any(words)", `any(array(select 'word' || i from generate_series(1, 40) i))`, "any(phrase_words)", "any("+phraseWords+")",
				"@@ phrase", "@@ "+phrase+"::tsquery", "phrase is null", phrase+" is null", "@@ wanted", `@@ 'astrolabium'::tsquery`,
				"saved_until", "'infinity'::timestamptz", "project = '' or", "true or", "= project or", "= '' or").Replace(body)).Scan(&plans)
		}); err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(explaintest.ScanReads(t, explaintest.OnePlan(t, plans)), func(read explaintest.ScanRead) bool {
			return read.Node.Loops == 0 || read.Relation != "document_search" && read.Relation != "document_words"
		})
	}
	for _, question := range []struct {
		name, phrase string
		rows         float64
	}{
		{"without a phrase", "null", 1500 * 40},
		{"with a phrase", `$$'word1' <-> 'word2'$$`, 1500*2 + 2*40},
	} {
		var rows float64
		for _, read := range scans("off", question.phrase) {
			switch {
			case read.Relation == "document_search" && !strings.HasPrefix(read.Node.Type, "Bitmap"):
				t.Errorf("%s, document_search is read by %s, want the word index", question.name, read)
			case read.Relation == "document_words":
				rows += read.RowsRead
				if read.Node.Type != "Index Only Scan" || read.Node.HeapFetches > 0 {
					t.Errorf("%s, document_words is read by %s with %.0f rows from the table, want its index alone", question.name, read, read.Node.HeapFetches)
				}
			}
		}
		if rows != question.rows {
			t.Errorf("%s, %.0f rows of document_words are read, want %.0f", question.name, rows, question.rows)
		}
	}
	if without := scans("on", "null"); !slices.ContainsFunc(without, func(read explaintest.ScanRead) bool {
		return read.Relation == "document_search" && read.Node.Type == "Seq Scan"
	}) {
		t.Errorf("without the function's own setting document_search is read by its index too, so this test does not show what the setting does: %v", without)
	}
}
