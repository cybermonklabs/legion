package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// armsWord is in every item an arms test expects a reader to find, and in no other item.
const armsWord = "quokka"

// armsWorld is one project with an issue, on a server whose template built every search index,
// the small items' partial GIN among them, and recorded the item fill done.
type armsWorld struct {
	t        *testing.T
	ctx      context.Context
	handler  http.Handler
	database *store.Store
	project  string
	issue    string
}

func newArmsWorld(t *testing.T, project string) *armsWorld {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createSuggestionProject(t, handler, project)
	w := &armsWorld{t: t, ctx: context.Background(), handler: handler, database: database, project: project}
	w.issue = createSearchIssue(t, handler, project, "Arms of the search table", "")
	w.drain()
	return w
}

func (w *armsWorld) exec(statement string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.ctx, statement, args...); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
}

// comment posts body on the world's issue through the route and answers its id.
func (w *armsWorld) comment(body string) string {
	w.t.Helper()
	response := dispatchRequest(w.t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		w.t.Fatalf("post the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &comment); err != nil || comment.ID == "" {
		w.t.Fatalf("read the comment's id from %s: %v", response.Body.String(), err)
	}
	return comment.ID
}

// edit sets comment's body by SQL, as an edit writes it: its search column and its queue row follow.
func (w *armsWorld) edit(comment, body string) {
	w.t.Helper()
	w.exec(`update comments set body = $2, edited_at = now() where id = $1::uuid`, comment, body)
}

// lexemes is how many lexemes comment's own search column holds.
func (w *armsWorld) lexemes(comment string) int {
	w.t.Helper()
	var n int
	if err := w.database.Pool.QueryRow(w.ctx, `select length(search) from comments where id = $1::uuid`, comment).Scan(&n); err != nil {
		w.t.Fatalf("read the lexemes of comment %s: %v", comment, err)
	}
	return n
}

func (w *armsWorld) drain() {
	w.t.Helper()
	drainSearchItems(w.t, w.ctx, w.database)
}

// build runs every owed search chunk build to its end.
func (w *armsWorld) build() {
	w.t.Helper()
	for units := 0; ; units++ {
		build, err := w.database.BuildOwedSearchChunks(w.ctx)
		if err != nil {
			w.t.Fatalf("build the owed search chunks: %v", err)
		}
		if !build.Claimed {
			return
		}
		if units > 1000 {
			w.t.Fatal("the owed search chunk builds never ended")
		}
	}
}

// fill runs the item fill (store.StepItemSearchChunks) from its start to its end, which records it
// done.
func (w *armsWorld) fill() {
	w.t.Helper()
	w.exec(`update search_chunk_cutover set fill_cursor = null, filled_at = null where family = 'item'`)
	for steps := 0; ; steps++ {
		step, err := w.database.StepItemSearchChunks(w.ctx)
		if err != nil {
			w.t.Fatalf("step the item fill: %v", err)
		}
		if step.Done {
			return
		}
		if steps > 100 {
			w.t.Fatal("the item fill never ended")
		}
	}
}

// form sets which form the readers read search_items in: the small items' partial GIN where small,
// search_items_search otherwise, by the item fill's record (store.SearchItemsSmallForm), and holds
// the readers to it.
func (w *armsWorld) form(small bool) {
	w.t.Helper()
	if small {
		w.exec(`update search_chunk_cutover set filled_at = now() where family = 'item'`)
	} else {
		w.exec(`update search_chunk_cutover set filled_at = null where family = 'item'`)
	}
	holds, err := w.database.SearchItemsSmallFormHolds(w.ctx)
	if err != nil || holds != small {
		w.t.Fatalf("the small items' form holds %t (%v); want %t", holds, err, small)
	}
}

// count is the capped count of a search of the project for word (searchBM25CountSQL), bound as a
// search binds it.
func (w *armsWorld) count(word string) int64 {
	w.t.Helper()
	parameters := searchParameters{text: word, project: w.project, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	read := bm25ReadOfParameters(w.t, w.ctx, w.database, parameters)
	var matched int64
	if err := w.database.Pool.QueryRow(w.ctx, parameters.bm25Count(), searchBM25CountArguments(parameters, read.engine)...).Scan(&matched); err != nil {
		w.t.Fatalf("run the count of %q: %v", word, err)
	}
	return matched
}

// words is each row of search_items the condition words read (search_items_words over
// searchItemsWordsArms) answers for word, as "kind id", sorted; it fails where a row comes twice.
func (w *armsWorld) words(word string) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.ctx, `select s.kind || ' ' || s.id from `+
		conditionWordsCall("plainto_tsquery('english', $1)", "1000", `'1 hour'::interval`)+` x
		join search_items s on s.ctid = x.item`, word)
	if err != nil {
		w.t.Fatalf("read the condition words of %q: %v", word, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("read the condition words of %q: %v", word, err)
	}
	slices.Sort(read)
	if compacted := slices.Compact(slices.Clone(read)); len(compacted) != len(read) {
		w.t.Fatalf("the condition words of %q answer a row twice: %v", word, read)
	}
	return read
}

// posts is each post of the project the related-item check's post arms (searchItemPostHits) answer
// for word, as "kind id", sorted.
func (w *armsWorld) posts(word string) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.ctx, `with q as (select plainto_tsquery('english', $1) as tsq),
		term_weights as (select plainto_tsquery('english', $1) as tq, 1.0::float8 as idf, 1::bigint as ord)
		select distinct h.kind || ' ' || h.id from (`+searchItemPostHits()+`) h`, word, w.project)
	if err != nil {
		w.t.Fatalf("read the related posts of %q: %v", word, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("read the related posts of %q: %v", word, err)
	}
	slices.Sort(read)
	return read
}

// mainsMatches is each item of the project whose vector as main's row holds it
// (searchtest.ExpectedItemsQuery, read from the live tables) holds word, as "kind id", sorted: the
// rows main's count and words read.
func (w *armsWorld) mainsMatches(word string) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.ctx, `select e.kind || ' ' || e.id from (`+searchtest.ExpectedItemsQuery+`) e
		where e.project_key = $2 and e.search::tsvector @@ plainto_tsquery('english', $1) order by 1`, word, w.project)
	if err != nil {
		w.t.Fatalf("read main's matches of %q: %v", word, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("read main's matches of %q: %v", word, err)
	}
	return read
}

// readVectorsAreMains holds the vector each row of the project is read by (store.SearchItemVector)
// to the vector main's row holds for it (searchtest.ExpectedItemsQuery).
func (w *armsWorld) readVectorsAreMains(when string) {
	w.t.Helper()
	var differ []string
	rows, err := w.database.Pool.Query(w.ctx, `select s.kind || ' ' || s.id from search_items s
		join (`+searchtest.ExpectedItemsQuery+`) e on e.kind = s.kind and e.id = s.id
		where s.project_key = $1 and `+store.SearchItemVector("s")+` is distinct from e.search::tsvector order by 1`, w.project)
	if err != nil {
		w.t.Fatalf("%s: compare the read vectors: %v", when, err)
	}
	differ, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(differ) > 0 {
		w.t.Fatalf("%s: the rows %v are read by a vector main's row does not hold (%v)", when, differ, err)
	}
}

// only is the items of want of the kinds kinds.
func only(want []string, kinds ...string) []string {
	var kept []string
	for _, item := range want {
		for _, kind := range kinds {
			if len(item) > len(kind) && item[:len(kind)+1] == kind+" " {
				kept = append(kept, item)
			}
		}
	}
	return kept
}

// requireReadersAnswerMains holds the count, the condition words, the read's body list, the
// vector each row is read by and, in the small items' form, the related posts, to main's answer for
// armsWord, which want is, hand-derived from the fixture: so every owner is matched by exactly one
// arm, no row twice and none missed.
func (w *armsWorld) requireReadersAnswerMains(when string, small bool, want []string) {
	w.t.Helper()
	slices.Sort(want)
	if mains := w.mainsMatches(armsWord); !slices.Equal(mains, want) {
		w.t.Fatalf("%s: main's rows for %q are %v; the fixture expects %v", when, armsWord, mains, want)
	}
	w.readVectorsAreMains(when)
	if got := w.count(armsWord); got != int64(len(want)) {
		w.t.Fatalf("%s: the count of %q is %d; want main's %d, %v", when, armsWord, got, len(want), want)
	}
	if got := w.words(armsWord); !slices.Equal(got, want) {
		w.t.Fatalf("%s: the condition words of %q answer %v; want main's %v", when, armsWord, got, want)
	}
	if small {
		if got, posts := w.posts(armsWord), only(want, "comment", "ask", "message"); !slices.Equal(got, posts) {
			w.t.Fatalf("%s: the related posts of %q are %v; want main's %v", when, armsWord, got, posts)
		}
	}
	read := bm25BodyList(bm25ReadOfParameters(w.t, w.ctx, w.database, searchParameters{text: armsWord, project: w.project,
		limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}))
	for _, item := range want {
		if !slices.Contains(read, item) {
			w.t.Fatalf("%s: the bm25 read of %q lists %v; want %s among them", when, armsWord, read, item)
		}
	}
}

// wideBody is a comment's body of armsWord, when holds, and n other distinct words.
func wideBody(n int, holds bool) string {
	lead := "The"
	if holds {
		lead = "The " + armsWord
	}
	return lead + " " + searchtest.DistinctWords(n, " ")
}

// N's answers equal main's from its first boot, in the release's form before the small items'
// partial GIN serves and in the form after it, for an owner in each state: a small comment read from
// its row; comments over store.SearchItemsRowLexemeBound whose chunks are complete, whose build is
// owed, which the earlier build wrote whole after it was complete (its row's vector and an owed
// row), and which the earlier build wrote whole before the trigger (no state and no owed row, until
// the item fill owes it, which the small form waits for); a document whose row the release before
// wrote whole and that has no chunk state, read from its document_search row; and a document this
// release wrote empty, read from its complete state. Comments over the bound and a small comment
// that do not hold the word are counted by none. Each reader answers main's rows: the count, the
// condition words, the bm25 read's any-word test, the vector each row is read by, and, in the small
// form, the related-item check's post arms.
func TestEveryReaderAnswersMainsRowsForAnOwnerInEachState(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "ARMS")
	small := w.comment("The " + armsWord + " sleeps in the shade.")
	w.comment("A wombat sleeps in the shade.")
	complete := w.comment(wideBody(800, true))
	changed := w.comment(wideBody(820, true))
	w.comment(wideBody(810, false))
	written := createProjectDocument(t, w.handler, w.project, "written.md", "# Written\n\nThe "+armsWord+" grazes.\n").ID
	unbuilt := createProjectDocument(t, w.handler, w.project, "unbuilt.md", "# Unbuilt\n\nA "+armsWord+" hops.\n").ID
	w.drain()
	if w.lexemes(complete) <= store.SearchItemsRowLexemeBound || w.lexemes(changed) <= store.SearchItemsRowLexemeBound {
		t.Fatalf("the wide comments hold %d and %d lexemes; want each over the bound", w.lexemes(complete), w.lexemes(changed))
	}
	w.build()

	// The release before rewrites the complete comment's row whole after an edit, which
	// search_items_chunk_owed owes, and this release's worker does not reach it.
	w.edit(changed, wideBody(830, true)+" wombat")
	w.exec(`update search_items s set text = search_text(c.body), search = c.search, written_at = c.edited_at
		from comments c where s.kind = 'comment' and s.id = $1 and c.id = $1::uuid`, changed)
	w.exec(`delete from search_items_queue where kind = 'comment' and item_id = $1`, changed)
	// The release before wrote the unbuilt document's row whole, and D1's fill has not reached it.
	w.exec(`delete from search_chunks where kind = 'document' and id = $1`, unbuilt)
	w.exec(`delete from search_chunk_state where kind = 'document' and id = $1`, unbuilt)
	w.exec(`delete from search_chunk_owed where kind = 'document' and id = $1`, unbuilt)
	w.exec(`update search_items s set search = d.search from document_search d
		where s.kind = 'document' and s.id = $1 and d.artifact_id = $1::uuid`, unbuilt)
	w.exec(`delete from search_items_queue where kind = 'document' and item_id = $1`, unbuilt)

	owed := w.comment(wideBody(840, true))
	w.drain()
	// The release before wrote this comment whole before search_items_chunk_owed existed.
	unfilled := w.comment(wideBody(850, true))
	w.drain()
	w.exec(`alter table search_items disable trigger search_items_chunk_owed`)
	w.exec(`update search_items s set text = search_text(c.body), search = c.search
		from comments c where s.kind = 'comment' and s.id = $1 and c.id = $1::uuid`, unfilled)
	w.exec(`alter table search_items enable trigger search_items_chunk_owed`)
	w.exec(`delete from search_chunk_owed where kind = 'comment' and id = $1`, unfilled)

	var shape [6]bool
	if err := w.database.Pool.QueryRow(w.ctx, `select
		(select length(search) = 0 from search_items where kind = 'comment' and id = $1)
		  and exists (select from search_chunk_state where kind = 'comment' and id = $1)
		  and not exists (select from search_chunk_owed where kind = 'comment' and id = $1),
		(select length(search) = 0 from search_items where kind = 'comment' and id = $2)
		  and exists (select from search_chunk_owed where kind = 'comment' and id = $2),
		(select length(search) > 0 from search_items where kind = 'comment' and id = $3)
		  and exists (select from search_chunk_state where kind = 'comment' and id = $3)
		  and exists (select from search_chunk_owed where kind = 'comment' and id = $3),
		(select length(search) > 0 from search_items where kind = 'comment' and id = $4)
		  and not exists (select from search_chunk_state where kind = 'comment' and id = $4)
		  and not exists (select from search_chunk_owed where kind = 'comment' and id = $4),
		(select length(search) > 0 from search_items where kind = 'document' and id = $5)
		  and not exists (select from search_chunk_state where kind = 'document' and id = $5),
		(select length(search) = 0 from search_items where kind = 'document' and id = $6)
		  and exists (select from search_chunk_state where kind = 'document' and id = $6)`,
		complete, owed, changed, unfilled, unbuilt, written).Scan(&shape[0], &shape[1], &shape[2], &shape[3], &shape[4], &shape[5]); err != nil {
		t.Fatalf("read the owners' states: %v", err)
	}
	if shape != [6]bool{true, true, true, true, true, true} {
		t.Fatalf("the owners stand [complete owed changed unfilled unbuilt-document written-document] = %v; want each in its state", shape)
	}
	want := []string{"comment " + small, "comment " + complete, "comment " + owed, "comment " + changed, "comment " + unfilled,
		"document " + unbuilt, "document " + written}
	w.form(false)
	w.requireReadersAnswerMains("before the small items' form", false, want)
	w.fill()
	w.form(true)
	w.requireReadersAnswerMains("in the small items' form, the fill done", true, want)
}

// An item at the bound's edge is matched by exactly one arm in each state, with main's answer: a
// comment within the bound (its row); grown one lexeme past it (owed); built (complete); shrunk
// back within it while its state and owed row stand (its row again); and given back to its row by
// its build. Each state is read in both forms.
func TestAnItemAtTheBoundsEdgeIsMatchedOnceInEachState(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "EDGE")
	bound := store.SearchItemsRowLexemeBound
	comment := w.comment(wideBody(bound-1, true))
	w.drain()
	want := []string{"comment " + comment}
	for _, state := range []struct {
		name   string
		step   func()
		chunks int
	}{
		{"within the bound", func() {}, 0},
		{"grown one past the bound", func() { w.edit(comment, wideBody(bound, true)); w.drain() }, 1},
		{"built past the bound", w.build, 1},
		{"shrunk within the bound beside its state", func() { w.edit(comment, wideBody(bound-1, true)); w.drain() }, 1},
		{"given back to its row", w.build, 0},
	} {
		state.step()
		var held int
		if err := w.database.Pool.QueryRow(w.ctx, `select (select count(*) from search_chunk_state where kind = 'comment' and id = $1)
			+ (select count(*) from search_chunk_owed where kind = 'comment' and id = $1)`, comment).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if (held > 0) != (state.chunks > 0) {
			t.Fatalf("%s: the comment of %d lexemes holds %d states and owed rows; want some %t", state.name, w.lexemes(comment), held, state.chunks > 0)
		}
		for _, small := range []bool{false, true} {
			w.form(small)
			w.requireReadersAnswerMains(fmt.Sprintf("%s, small form %t", state.name, small), small, want)
		}
	}
}

// An item over the bound written before the small items' partial GIN exists, while it is built and
// after it is valid is found by every reader, in the form search_items_search serves until the index
// is valid and in the small items' form after: the item's row is empty and its owed row or state
// holds its vector, whichever GINs stand when it is written. The build is held in its first wait by
// a writer of search_items, with the index in the catalog, neither ready nor valid.
func TestAnItemOverTheBoundIsFoundBeforeDuringAndAfterThePartialGINsBuild(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "GINB")
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == store.SearchItemsSmallSearchIndex })
	dropSearchIndex(t, w.database, store.SearchItemsSmallSearchIndex)
	before := w.comment(wideBody(800, true))
	w.drain()
	w.requireReadersAnswerMains("before the partial GIN exists", false, []string{"comment " + before})

	holder, err := w.database.Pool.Begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(w.ctx, `lock table search_items in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	builder, err := pgx.ConnectConfig(w.ctx, w.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = builder.Close(context.Background()) }()
	built := make(chan error, 1)
	go func() {
		_, err := builder.Exec(context.Background(), store.SearchIndexes()[at].Statement)
		built <- err
	}()
	var building bool
	for tries := 0; !building; tries++ {
		if err := w.database.Pool.QueryRow(w.ctx, `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
			where c.relname = $1 and not i.indisvalid)`, store.SearchItemsSmallSearchIndex).Scan(&building); err != nil {
			t.Fatal(err)
		}
		if tries > 600 {
			t.Fatal("the partial GIN's build never put its index in the catalog")
		}
		if !building {
			if _, err := w.database.Pool.Exec(w.ctx, `select pg_sleep(0.05)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	during := w.comment(wideBody(810, true))
	w.drain()
	w.requireReadersAnswerMains("while the partial GIN is built", false, []string{"comment " + before, "comment " + during})
	if err := holder.Rollback(w.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-built; err != nil {
		t.Fatalf("build the partial GIN: %v", err)
	}
	after := w.comment(wideBody(820, true))
	w.drain()
	w.requireReadersAnswerMains("after the partial GIN is valid", true, []string{"comment " + before, "comment " + during, "comment " + after})
}
