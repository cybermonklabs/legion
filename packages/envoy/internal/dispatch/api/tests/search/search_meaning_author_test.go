//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const authorMeaningIdentity = "author-meaning-test"

type authorMeaningWorld struct {
	testserver.ProjectAccessFixture
	axis int
}

func newAuthorMeaningWorld(t *testing.T) *authorMeaningWorld {
	t.Helper()
	return &authorMeaningWorld{ProjectAccessFixture: testserver.SeedProjectAccess(t, true), axis: 2}
}

func (w *authorMeaningWorld) window(t *testing.T, kind refs.ItemKind, id string, similarity float64) {
	t.Helper()
	w.axis++
	apitest.SeedExec(t, w.Database, "a window of "+string(kind)+" "+id, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ($1, $2, 'a window', 'h', 'h', $3, $4::vector, now(), array['b1'])`,
		kind.WindowKind(), fmt.Sprintf("%s#author-%d", kind.WindowOwnerKey(id), w.axis), authorMeaningIdentity,
		embed.Literal(apitest.AngledVector(similarity, w.axis)))
}

func (w *authorMeaningWorld) message(t *testing.T, issue, author string, similarity float64) string {
	t.Helper()
	id := searchIssueMessage(t, w.Handler, issue, author, "A note with no word of the query.")
	w.window(t, refs.ItemMessage, id, similarity)
	return id
}

func (w *authorMeaningWorld) ask(t *testing.T, issue, author string, similarity float64) string {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "A question with no word of the query?"}, author)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's ask: status=%d body=%s", author, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[model.Ask](t, response).ID
	w.window(t, refs.ItemAsk, id, similarity)
	return id
}

func (w *authorMeaningWorld) sessionAsk(t *testing.T, author string, similarity float64) string {
	t.Helper()
	var id string
	if err := w.Database.Pool.QueryRow(context.Background(), `
		insert into asks (artifact_id, author, question)
		select a.id, jsonb_build_object('kind', 'user', 'id', $2::text), 'A question on a conversation file?'
		  from artifacts a where a.session_id = $1 limit 1 returning id::text`, apitest.ConversationSession, author).Scan(&id); err != nil {
		t.Fatalf("seed an ask of a conversation: %v", err)
	}
	w.window(t, refs.ItemAsk, id, similarity)
	return id
}

func (w *authorMeaningWorld) reader(t *testing.T, login string) core.SearchParameters {
	t.Helper()
	viewer, err := access.Resolve(context.Background(), w.Database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve %s: %v", login, err)
	}
	return core.SearchParameters{Text: "wibbleflorp", Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: login}, Viewer: viewer}
}

func authorMeaningArms(items int) string {
	return core.SearchQOpenerForTest(12, true) +
		core.SearchMeaningArmsByAuthorForTest(core.SearchMeaningSeenParamForTest, core.MeaningOneProjectJoinedForTest, core.SearchSinceForTest, core.SearchMeaningUnindexedKindsForTest, items)
}

func authorMeaningRows(items int) string {
	return authorMeaningArms(items) + `unread as (
  select $1::text, $3::int, $4::text, $5::text, $6::int, $7::int, $8::int, $18::boolean, $19::timestamptz
)
select kind || ' ' || id || ' ' || window_id || ' ' || round(r::numeric, 5) from (
  select kind, id, window_id, r from meaning_ask
  union all
  select kind, id, window_id, r from meaning_message
) found`
}

func (w *authorMeaningWorld) arguments(parameters core.SearchParameters) []any {
	return core.SearchMeaningQueryArgumentsForTest(context.Background(), parameters, apitest.QueryVector(), authorMeaningIdentity)
}

func (w *authorMeaningWorld) found(t *testing.T, statement string, parameters core.SearchParameters) []string {
	t.Helper()
	var found []string
	apitest.RunSearchStatement(t, context.Background(), w.Database, statement, w.arguments(parameters),
		core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBound), func(row pgx.CollectableRow) error {
			var line string
			err := row.Scan(&line)
			found = append(found, line)
			return err
		})
	slices.Sort(found)
	return found
}

func (w *authorMeaningWorld) plan(t *testing.T, statement string, parameters core.SearchParameters) json.RawMessage {
	t.Helper()
	return explaintest.AnalyzedPlanUnder(t, context.Background(), w.Database.Pool, statement,
		core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBound), w.arguments(parameters)...)
}

func foundItems(found []string) []string {
	items := make([]string, 0, len(found))
	for _, line := range found {
		words := strings.Fields(line)
		items = append(items, words[0]+" "+words[1])
	}
	slices.Sort(items)
	return items
}

func requireWindowsRead(tb testing.TB, name string, plan json.RawMessage, most float64) {
	tb.Helper()
	var read float64
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Relation == "embeddings" {
			read += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		}
	}
	if read == 0 || read > most {
		tb.Errorf("%s reads %v windows, want at least one and at most the author's %v:\n%s", name, read, most, explaintest.Outline(tb, plan))
	}
}

func requireItems(tb testing.TB, name string, found []string, want ...string) {
	tb.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := foundItems(found); !slices.Equal(got, want) {
		tb.Errorf("%s finds %v, want %v", name, got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsMeaningIsReadFromTheAuthorsOwnWindows(t *testing.T) {
	t.Parallel()
	w := newAuthorMeaningWorld(t)
	message := w.message(t, "OPEN-1", "bob", 0.6)
	ask := w.ask(t, "OPEN-1", "bob", 0.6)
	for range 20 {
		w.message(t, "OPEN-1", "alice", 0.9)
		w.ask(t, "OPEN-1", "alice", 0.9)
	}
	apitest.SeedExec(t, w.Database, "a crowd of alice's items", `
		insert into search_items (kind, id, project_key, author, written_at, node_kind, node_id, text, search)
		select kind, id, 'OPEN', '{"kind":"user","id":"alice"}', now(), kind, id, 'a note', to_tsvector('english', 'a note')
		  from (select unnest(array['message', 'ask']) as kind, gen_random_uuid()::text as id from generate_series(1, 4000)) crowd`)
	apitest.DrainThenAnalyze(t, context.Background(), w.Database, "vacuum analyze search_items, embeddings, messages, asks")
	parameters := w.reader(t, "alice")
	parameters.Author = "bob"
	requireItems(t, "a search by bob", w.found(t, authorMeaningRows(core.SearchMeaningAuthorItemsForTest), parameters), "message "+message, "ask "+ask)

	const theirs = 2
	served := authorMeaningPage(t, 0)
	plan := w.plan(t, served, parameters)
	requireWindowsRead(t, "the served statement by bob", plan, theirs)
	requireCountReads(t, "the served statement by bob", plan, 2*theirs)

	without := w.plan(t, authorMeaningPage(t, authorIndexMissing(t)), parameters)
	explaintest.RequireControlFails(t, "the statement served while "+store.SearchAuthorIndex+" is missing", "the control",
		"a read of the author's windows from one that walks every author's",
		without, func(tb testing.TB) { requireWindowsRead(tb, "the control", without, theirs) })

	dropSearchIndex(t, w.Database, store.SearchAuthorIndex)
	scanned := w.plan(t, served, parameters)
	explaintest.RequireControlFails(t, "the served statement with "+store.SearchAuthorIndex+" dropped", "the control",
		"a read of bob's items by their author from one of every item of the kind",
		scanned, func(tb testing.TB) { requireCountReads(tb, "the control", scanned, 2*theirs) })
}

func authorMeaningPage(t *testing.T, missing store.SearchIndexSet) string {
	t.Helper()
	posts, _ := api.ParseSearchKindsForTest([]string{"ask", "message"})
	parameters := core.SearchParameters{Kinds: posts}
	(*core.SearchParametersMissingIndexesForTest(&parameters)) = missing
	statement := core.SearchStatementsMeaningJoinedForTest(core.SearchParametersStatementsForTest(parameters))
	at := strings.Index(statement, "kinds as (")
	if at < 0 {
		t.Fatalf("the joined meaning statement holds no kinds CTE to cut its arms at:\n%s", statement)
	}
	arms := statement[:at]
	last := strings.LastIndex(arms, "meaning_message as (")
	if last < 0 {
		t.Fatalf("the joined meaning statement holds no message arm:\n%s", arms)
	}
	end := strings.Index(arms[last:], "\n),\n")
	return arms[:last+end+len("\n),\n")] + `unread as (
  select $1::text, $3::int, $4::text, $5::text, $6::int, $7::int, $8::int, $18::boolean, $19::timestamptz
)
select (select count(*) from meaning_ask), (select count(*) from meaning_message)`
}

// If this test fails because it is brittle, delete it.
func TestTheAuthorsItemsAnswerWhatEveryAuthorsWindowsWould(t *testing.T) {
	t.Parallel()
	w := newAuthorMeaningWorld(t)
	for at := range 4 {
		similarity := 0.3 + 0.15*float64(at)
		for _, issue := range []string{"OPEN-1", "VAULT-1"} {
			w.message(t, issue, "alice", similarity)
			w.ask(t, issue, "alice", similarity)
		}
		w.window(t, refs.ItemMessage, w.message(t, "OPEN-1", "bob", similarity), similarity+0.05)
		w.window(t, refs.ItemAsk, w.ask(t, "OPEN-1", "bob", similarity), similarity-0.1)
	}
	apitest.SeedConversationFileComment(t, w.Database)
	w.sessionAsk(t, "alice", 0.8)
	w.sessionAsk(t, "bob", 0.8)
	apitest.DrainSearchItems(t, context.Background(), w.Database)
	var middle time.Time
	if err := w.Database.Pool.QueryRow(context.Background(), `select created_at from messages
		where author->>'id' = 'bob' order by created_at offset 2 limit 1`).Scan(&middle); err != nil {
		t.Fatal(err)
	}
	compared := 0
	for _, login := range []string{"alice", "bob"} {
		for _, author := range []string{"", "alice", "bob", "nobody"} {
			for _, narrowed := range []func(*core.SearchParameters){
				func(*core.SearchParameters) {},
				func(p *core.SearchParameters) { p.Project = "OPEN" },
				func(p *core.SearchParameters) { p.Since = &middle },
				func(p *core.SearchParameters) { p.Status = model.IssueStatusTriage },
				func(p *core.SearchParameters) { p.Status = "done" },
			} {
				parameters := w.reader(t, login)
				parameters.Author = author
				narrowed(&parameters)
				want := w.found(t, authorMeaningRows(0), parameters)
				compared += len(want)
				for _, items := range []int{1, 4, core.SearchMeaningAuthorItemsForTest} {
					if got := w.found(t, authorMeaningRows(items), parameters); !slices.Equal(got, want) {
						t.Errorf("%s's search by %q (project %q, status %q, since %v) with the author's items read up to %d finds %v, want the walk's %v",
							login, author, parameters.Project, parameters.Status, parameters.Since, items, got, want)
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("the walk found no window in any search, so this test compares nothing")
	}
	apitest.SeedExec(t, w.Database, "bob's items out of the search table", `delete from search_items where author->>'id' = 'bob'`)
	parameters := w.reader(t, "alice")
	parameters.Author = "bob"
	if walked := w.found(t, authorMeaningRows(0), parameters); slices.Equal(w.found(t, authorMeaningRows(core.SearchMeaningAuthorItemsForTest), parameters), walked) {
		t.Fatalf("without bob's items in the search table both reads find %v, so this test cannot tell the author's items from the walk", walked)
	}
}

const authorMeaningAnswered = `unread as (
  select $1::text, $3::int, $4::text, $5::text, $6::int, $7::int, $8::int, $9::text, $10::float8, $11::text, $18::boolean, $19::timestamptz
)
select 'ask ' || (select complete from meaning_ask_author_whole)
union all
select 'message ' || (select complete from meaning_message_author_whole)`

func requireAnswered(tb testing.TB, name string, answered []string, fromAuthor bool) {
	tb.Helper()
	want := []string{fmt.Sprintf("ask %t", fromAuthor), fmt.Sprintf("message %t", fromAuthor)}
	if !slices.Equal(answered, want) {
		tb.Errorf("%s answers from the author's items: %v, want %v", name, answered, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsHiddenItemsLeaveAReadersSearchOnTheAuthorsItems(t *testing.T) {
	t.Parallel()
	const items, carol = 3, "carol@example.com"
	w := newAuthorMeaningWorld(t)
	apitest.SeedConversationFileComment(t, w.Database)
	testserver.SeedMember(t, w.Database, (*api.ServerDepsForTest(w.Served)), carol, "full", "VAULT")
	open := []string{
		"message " + w.message(t, "OPEN-1", carol, 0.5), "message " + w.message(t, "OPEN-1", carol, 0.6),
		"ask " + w.ask(t, "OPEN-1", carol, 0.5), "ask " + w.ask(t, "OPEN-1", carol, 0.6),
	}
	parameters := w.reader(t, "bob")
	parameters.Author = carol
	arms := authorMeaningArms(items)
	var before []string
	for _, row := range []struct {
		name   string
		hidden int
	}{{"no hidden item", 0}, {"her items at the bound", 1}, {"her items past the bound", 5}} {
		for range row.hidden {
			w.message(t, "VAULT-1", carol, 0.9)
			w.ask(t, "VAULT-1", carol, 0.9)
			w.sessionAsk(t, carol, 0.9)
		}
		apitest.DrainSearchItems(t, context.Background(), w.Database)
		requireAnswered(t, "bob's search by carol with "+row.name, w.found(t, arms+authorMeaningAnswered, parameters), true)
		found := w.found(t, authorMeaningRows(items), parameters)
		requireItems(t, "bob's search by carol with "+row.name, found, open...)
		if before == nil {
			before = found
		}
		if !slices.Equal(found, before) {
			t.Errorf("with %s bob finds %v, want what he finds without them: %v", row.name, found, before)
		}
	}
	everything := parameters
	everything.Viewer = apitest.EveryProjectViewer
	requireAnswered(t, "a reader of every project past the bound", w.found(t, arms+authorMeaningAnswered, everything), false)

	for _, control := range []struct{ name, test string }{
		{"the project test", "\n     and " + core.SearchJoinedReadableForTest("i.project_key")},
		{"the ask's project test", "\n     and " + core.SearchJoinedReadableOrNoneForTest("coalesce(i.project_key, p.key)")},
		{"the ask's owner rule", core.SearchMeaningAskOwnerRuleForTest},
	} {
		without := strings.ReplaceAll(arms, control.test, "")
		if without == arms {
			t.Fatalf("the arms hold no %s to take out:\n%s", control.name, control.test)
		}
		answered := w.found(t, without+authorMeaningAnswered, parameters)
		explaintest.RequireControlFails(t, "bob's search without "+control.name, "the control",
			"a bound that counts what the reader may read from one that counts what he may not",
			json.RawMessage(strings.Join(answered, "\n")), func(tb testing.TB) { requireAnswered(tb, "the control", answered, true) })
	}
}

// If this test fails because it is brittle, delete it.
func TestTheLiveRowDecidesWhoseMeaningIsRead(t *testing.T) {
	t.Parallel()
	w := newAuthorMeaningWorld(t)
	message := w.message(t, "OPEN-1", "alice", 0.6)
	ask := w.ask(t, "OPEN-1", "alice", 0.6)
	kept := w.message(t, "OPEN-1", "bob", 0.6)
	apitest.DrainSearchItems(t, context.Background(), w.Database)
	apitest.SeedExec(t, w.Database, "alice's items under bob's name in the search table alone",
		`update search_items set author = '{"kind":"user","id":"bob"}' where id = any($1)`, []string{message, ask})
	parameters := w.reader(t, "alice")
	parameters.Author = "bob"
	statement := authorMeaningRows(core.SearchMeaningAuthorItemsForTest)
	requireItems(t, "a search by bob", w.found(t, statement, parameters), "message "+kept)

	without := strings.NewReplacer(core.SearchAuthorFilterForTest("m.author"), "", core.SearchAuthorFilterForTest("k.author"), "").Replace(statement)
	found := w.found(t, without, parameters)
	explaintest.RequireControlFails(t, "the search without the live row's author test", "the control",
		"a search that the live row decides from one that the search table decides",
		json.RawMessage(strings.Join(found, "\n")), func(tb testing.TB) { requireItems(tb, "the control", found, "message "+kept) })
}

// If this test fails because it is brittle, delete it.
func TestAPostIsFoundByItsAuthorOnceTheSearchTableHoldsIt(t *testing.T) {
	t.Parallel()
	w := newAuthorMeaningWorld(t)
	message := w.message(t, "OPEN-1", "bob", 0.6)
	parameters := w.reader(t, "alice")
	anyone := authorMeaningRows(core.SearchMeaningAuthorItemsForTest)
	if found := foundItems(w.found(t, anyone, parameters)); !slices.Contains(found, "message "+message) {
		t.Fatalf("a search by no author finds %v, want the message %s that the search table does not hold yet", found, message)
	}
	parameters.Author = "bob"
	requireItems(t, "a search by bob while the queue holds his message", w.found(t, anyone, parameters))
	apitest.DrainSearchItems(t, context.Background(), w.Database)
	requireItems(t, "a search by bob after the queue is drained", w.found(t, anyone, parameters), "message "+message)
}
