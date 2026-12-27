package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func searchIndexMissing(t *testing.T, name string) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == name })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", name)
	}
	return store.SearchIndexSet(1) << at
}

func TestTheKeywordCandidateStatementReadsNoTableItself(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	viewer := model.Viewer{Sees: []string{"PLANA"}, Person: "alice", Open: true, AnyPrivate: true}
	setSearchReader(t, ctx, tx, viewer)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	tablesOf := func(name, statement string, arguments []any) []string {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", name, err)
		}
		var tables []string
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
			if node.Relation != "" && node.Relation != "pg_class" && !slices.Contains(tables, node.Relation) {
				tables = append(tables, node.Relation)
			}
		}
		return tables
	}
	read := func(parameters searchParameters, path searchBM25Path) (statement string, arguments []any) {
		t.Helper()
		parameters.limit, parameters.who, parameters.viewer = searchDefaultLimit, model.BrowserActor("alice"), viewer
		engine, err := readSearchEngine(ctx, tx, parameters.text)
		if err != nil {
			t.Fatal(err)
		}
		names := false
		if parameters.builtin {
			statement, names = parameters.builtinRead()
		} else {
			statement, names = parameters.bm25Read(path)
		}
		return statement, searchBM25ReadArguments(parameters, engine, names)
	}
	comments, _ := parseSearchKinds([]string{"comment"})
	until := time.Now().Add(time.Hour)
	// A planner drops the lists whose test of the question's words is false, so each form of a question shows its own.
	for _, text := range []string{"astrolabium survey", "astrolabium -survey", "-survey"} {
		for _, kinds := range []searchKinds{0, comments} {
			for _, missing := range []store.SearchIndexSet{0, searchIndexMissing(t, searchBM25Index), searchIndexMissing(t, searchBM25NewestIndex), searchIndexMissing(t, searchBM25CountIndex)} {
				for _, parameters := range []searchParameters{
					{project: "PLANA"}, {projects: []string{"PLANA", "PLANB"}},
					{project: "PLANA", until: &until}, {projects: []string{"PLANA", "PLANB"}, until: &until},
				} {
					parameters.text, parameters.kinds, parameters.missingIndexes = text, kinds, missing
					for path := range searchBM25Paths + 1 {
						parameters.builtin = path == searchBM25Paths
						name := fmt.Sprintf("the read of %q, built-in %t, path %q, kinds %d, missing indexes %d, project %q, projects %v, until %t",
							text, parameters.builtin, path, kinds, missing, parameters.project, parameters.projects, parameters.until != nil)
						statement, arguments := read(parameters, path)
						if tables := tablesOf(name, statement, arguments); len(tables) > 0 {
							t.Errorf("%s names the tables %v; want each row from a function that applies the caller's policy", name, tables)
						}
					}
				}
			}
		}
		for _, builtin := range []bool{false, true} {
			statement, arguments := read(searchParameters{text: text, project: "PLANA", builtin: builtin}, searchBM25Narrow)
			planted := strings.Replace(statement, "from public.dispatch_status_comments() c", "from public.comments c", 1)
			if tables := tablesOf("the control", planted, arguments); !slices.Contains(tables, "comments") {
				t.Errorf("the plan of %q, built-in %t, with a read of comments planted names the tables %v, so the check would miss one", text, builtin, tables)
			}
		}
	}
}

func TestOnlyTheOwnerRuleRanksTheKeywordCandidates(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible, hidden := f.project(t, "RANKOPEN"), f.project(t, "RANKHIDE")
	f.makePrivate(t, "RANKHIDE")
	seedExec(t, f.database, "matching titles", `update issues set title = 'Astrolabium survey' where key = any($1::text[])`, []string{visible, hidden})
	drainSearchItems(t, t.Context(), f.database)
	requests := storetest.Request(t, f.database)
	issues, _ := parseSearchKinds([]string{"issue"})
	parameters := searchParameters{text: "astrolabium", kinds: issues, limit: searchDefaultLimit, who: model.BrowserActor(accessFull),
		viewer: model.Viewer{Sees: []string{"RANKOPEN"}, Person: accessFull, Open: true, AnyPrivate: true}}
	reader := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"RANKOPEN"}, Person: accessFull, Open: true})
	inRequest := func(t *testing.T, ctx context.Context, run func(tx pgx.Tx)) {
		t.Helper()
		tx, err := requests.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		run(tx)
	}
	requireRequest := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		t.Helper()
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
			t.Errorf("the transaction runs as %q, %v; want %s", role, err, store.RequestRole)
		}
	}

	t.Run("the request alone", func(t *testing.T) {
		ctx, _ := storetest.WithOwnRequestStatements(reader)
		inRequest(t, ctx, func(tx pgx.Tx) {
			engine, err := readSearchEngine(ctx, tx, parameters.text)
			if err != nil {
				t.Fatal(err)
			}
			candidates, err := parameters.bm25Candidates(ctx, tx, engine)
			if err != nil {
				t.Fatal(err)
			}
			if read, err := candidates.read(ctx, tx); !store.ReadSQLState(err).Is("42501") {
				t.Errorf("the statement without the rule answered %v, %v; want it refused with SQLSTATE 42501", read.ids, err)
			}
		})
	})
	t.Run("the rule", func(t *testing.T) {
		inRequest(t, reader, func(tx pgx.Tx) {
			read, err := readBM25ForTest(reader, tx, parameters, searchStatementBound)
			if err != nil {
				t.Fatal(err)
			}
			if ids := slices.Compact(slices.Sorted(slices.Values(read.ids))); !slices.Equal(ids, []string{visible}) {
				t.Errorf("the candidates are %v, want %s alone", ids, visible)
			}
			requireRequest(t, reader, tx)
			requireClosedToRequest(t, reader, tx, "search_items")
		})
	})
	t.Run("the rule with no viewer", func(t *testing.T) {
		ctx := store.WithViewer(t.Context(), store.Viewer{})
		inRequest(t, ctx, func(tx pgx.Tx) {
			if read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound); err != nil || len(read.ids) != 0 {
				t.Errorf("the candidates are %v, %v; want none", read.ids, err)
			}
		})
	})
	t.Run("a route that does not declare it", func(t *testing.T) {
		ctx := store.WithOwnerRules(reader, "GET /probe", nil)
		inRequest(t, ctx, func(tx pgx.Tx) {
			if read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("the candidates are %v, %v; want the rule refused", read.ids, err)
			}
			requireRequest(t, ctx, tx)
		})
	})
	t.Run("the built-in ranking on that route", func(t *testing.T) {
		ctx := store.WithOwnerRules(reader, "GET /probe", nil)
		builtin := parameters
		builtin.builtin = true
		inRequest(t, ctx, func(tx pgx.Tx) {
			read, err := readBM25ForTest(ctx, tx, builtin, searchStatementBound)
			if err != nil {
				t.Fatal(err)
			}
			if ids := slices.Compact(slices.Sorted(slices.Values(read.ids))); !slices.Equal(ids, []string{visible}) {
				t.Errorf("the candidates are %v, want %s alone", ids, visible)
			}
			requireRequest(t, ctx, tx)
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestABroadenedReadThatEndsAtItsBoundGivesTheRequestItsTransactionBack(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testServerOptions{})
	createSearchIssue(t, w.handler, "FALL", "Keeper ledger", strings.Repeat("The lighthouse keeper logs the tide at dawn. ", 4000))
	drainSearchItems(t, t.Context(), w.database)
	requests := storetest.Request(t, w.database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"FALL"}, Person: "alice", Open: true})
	parameters := searchParameters{text: fallbackParagraph(fallbackAbsentPhrase), limit: searchDefaultLimit, who: model.BrowserActor("alice"),
		viewer: model.Viewer{Sees: []string{"FALL"}, Person: "alice", Open: true}}
	for _, row := range []struct {
		name      string
		bound     time.Duration
		broadened bool
	}{{"within its bound", time.Minute, true}, {"past its bound", time.Millisecond, false}} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := requests.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			read, err := readBM25ForTest(ctx, tx, parameters, row.bound)
			if err != nil {
				t.Fatalf("the read failed: %v; want the first read's answer, or the second's", err)
			}
			if read.broadened != row.broadened || (len(read.ids) > 0) != row.broadened {
				t.Errorf("the read answered %v, broadened %t; want broadened %t, with candidates only where broadened", read.ids, read.broadened, row.broadened)
			}
			if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
				t.Fatalf("lift the statement timeout: %v", err)
			}
			var role, snapshot string
			if err := tx.QueryRow(ctx, "select current_user::text, pg_export_snapshot()").Scan(&role, &snapshot); err != nil || role != store.RequestRole {
				t.Errorf("after the read the transaction runs as %q, %v; want %s with no subtransaction open", role, err, store.RequestRole)
			}
		})
	}
}

func TestAHiddenItemChangesNoCountAndNoListOfAKeywordSearch(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	for _, project := range []string{"SEEN", "UNSEEN"} {
		f.project(t, project)
	}
	file := func(project, title, spec string) string {
		t.Helper()
		return createdIssue(t, "file "+title, f.send(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": title, "spec": spec, "force": true}, accessOwner)).Key
	}
	best := file("SEEN", "Astrolabium survey", "The astrolabium is calibrated.")
	worst := file("SEEN", "Harbour ledger", "The astrolabium waits. "+bm25Padding(400))
	hidden := file("UNSEEN", "Astrolabium astrolabium", strings.Repeat("The astrolabium hides a quillfeather. ", 5))
	f.makePrivate(t, "UNSEEN")
	search := func(word, login string) displaymodel.SearchResponse {
		t.Helper()
		query := keywords(word)
		query.Set("kind", "issue")
		response := f.send(t, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("search for %s as %s: %d %s", word, login, response.Code, response.Body)
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		answer.SearchID, answer.TookMS = "", 0
		return answer
	}
	idsOf := func(answer displaymodel.SearchResponse) []string {
		var ids []string
		for _, hit := range answer.Results {
			ids = append(ids, hit.ID)
		}
		return ids
	}
	if owner := idsOf(search("astrolabium", accessOwner)); len(owner) != 3 || !slices.Contains(owner, hidden) {
		t.Fatalf("the owner finds %v, want all three issues, or no hidden one matches", owner)
	}
	if answer := search("astrolabium", accessFull); !slices.Equal(idsOf(answer), []string{best, worst}) || answer.Total != 2 || answer.Reachable != 2 {
		t.Errorf("a reader outside the project finds %v, total %d, reachable %d; want %v and 2 of each", idsOf(answer), answer.Total, answer.Reachable, []string{best, worst})
	}
	if owner := idsOf(search("quillfeather", accessOwner)); !slices.Equal(owner, []string{hidden}) {
		t.Fatalf("the owner finds %v by the word of the hidden issue alone, want %s", owner, hidden)
	}
	if held, absent := search("quillfeather", accessFull), search("zephyrquill", accessFull); !reflect.DeepEqual(held, absent) || held.Total != 0 {
		t.Errorf("a word that only the hidden issue holds answers %+v, and a word that none holds %+v; want one empty answer", held, absent)
	}
}
