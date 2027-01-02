//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	relatedHiddenWord    = "quillfrond"
	relatedHiddenSecond  = "marrowquint"
	relatedHiddenLimited = "carol@example.com"
	relatedHiddenCount   = contracts.SearchKindDepth + 10
	relatedVisibleCount  = 10
	relatedHiddenFillers = 1400
	relatedSearchRoute   = "POST /api/v2/projects/{key}/related-searches"
	relatedCreateRoute   = "POST /api/v2/issues"
)

type relatedRankSends struct {
	mu   sync.Mutex
	sql  string
	args []any
}

func (s *relatedRankSends) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "\nplaced as (\n") {
		s.mu.Lock()
		s.sql, s.args = data.SQL, slices.Clone(data.Args)
		s.mu.Unlock()
	}
	return ctx
}

func (*relatedRankSends) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *relatedRankSends) last() (string, []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sql, s.args
}

type relatedHiddenWorld struct {
	rig      *testserver.PrivateProjectRig
	requests *store.Store
	sends    *relatedRankSends
	readers  map[string]model.Viewer
	routes   map[string]core.ApiRoute
	thread   string
	visible  []string
}

func newRelatedHiddenWorld(t *testing.T, fillers int) *relatedHiddenWorld {
	t.Helper()
	ctx := t.Context()
	sends := &relatedRankSends{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: sends})
	testserver.SeedMember(t, rig.Database, rig.Deps, relatedHiddenLimited, "restricted", apitest.BrokerTestProject)
	rig.MakePrivate(t)
	if fillers > 0 {
		titles := make([]string, fillers)
		for at := range titles {
			titles[at] = fmt.Sprintf("Lantern rota filler %d", at)
		}
		apitest.SeedRelatedTitles(t, rig.Database, apitest.BrokerTestProject, titles)
	}
	w := &relatedHiddenWorld{rig: rig, sends: sends, readers: map[string]model.Viewer{}, routes: map[string]core.ApiRoute{}}
	w.thread = rig.Issue(t, apitest.BrokerTestProject, "Tally of the lantern rota", nil)
	for at := range relatedVisibleCount {
		w.visible = append(w.visible, testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+w.thread+"/comments",
			map[string]any{"body": fmt.Sprintf("The %s count of lantern %d is off.", relatedHiddenWord, at)}))
	}
	apitest.DrainSearchItems(t, ctx, rig.Database)
	for _, login := range []string{apitest.BrokerTestPerson, relatedHiddenLimited} {
		viewer, err := access.Resolve(ctx, rig.Database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s may read: %v", login, err)
		}
		w.readers[login] = viewer
	}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		w.routes[route.Method+" "+route.Pattern] = route
	}
	for _, name := range []string{relatedSearchRoute, relatedCreateRoute} {
		if _, held := w.routes[name]; !held {
			t.Fatalf("the route table holds no %s", name)
		}
	}
	w.requests = storetest.Request(t, rig.Database)
	return w
}

func (w *relatedHiddenWorld) plantHidden(t *testing.T) []string {
	t.Helper()
	ctx := t.Context()
	pen := w.rig.Issue(t, apitest.BrokerTestProject, "Holding pen of the rota", nil)
	hidden := make([]string, 0, relatedHiddenCount)
	for at := range relatedHiddenCount {
		hidden = append(hidden, testserver.SeededID(t, w.rig.BrokerTokenRig, "comment", "/api/v1/issues/"+pen+"/comments",
			map[string]any{"body": fmt.Sprintf("A %s %s note %d on the pen.", relatedHiddenWord, relatedHiddenSecond, at)}))
	}
	apitest.DrainSearchItems(t, ctx, w.rig.Database)
	err := pgx.BeginFunc(ctx, w.rig.Database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table public.comments disable trigger user`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update public.comments set target_project_keys = array[$2::text, $3::text] where id::text = any($1::text[])`,
			hidden, apitest.BrokerTestProject, apitest.PrivateTestProject); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table public.comments enable trigger user`)
		return err
	})
	if err != nil {
		t.Fatalf("name a project that carol does not read on the hidden comments: %v", err)
	}
	return hidden
}

func (w *relatedHiddenWorld) callerContext(ctx context.Context, login, route string) context.Context {
	viewer := w.readers[login]
	ctx = store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open})
	return requestkit.RouteOwnerRulesForTest(w.routes[route])(ctx)
}

func (w *relatedHiddenWorld) asCaller(t *testing.T, ctx context.Context, login, route string, read func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx = w.callerContext(ctx, login, route)
	if err := pgx.BeginFunc(ctx, w.requests.Pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != store.RequestRole {
			return fmt.Errorf("the request transaction runs as %s, want %s", role, store.RequestRole)
		}
		return read(ctx, tx)
	}); err != nil {
		t.Fatalf("read as %s under the rules of %s on the request role: %v", login, route, err)
	}
}

func relatedHiddenTerms() searchkit.RelatedTerms {
	return searchkit.RelatedTerms{TSQuery: "'" + relatedHiddenWord + "' | '" + relatedHiddenSecond + "'",
		Terms: []searchkit.RelatedTermForTest{
			{Lexeme: relatedHiddenWord, Surface: relatedHiddenWord, IDF: 1},
			{Lexeme: relatedHiddenSecond, Surface: relatedHiddenSecond, IDF: 1},
		}}
}

func (w *relatedHiddenWorld) related(t *testing.T, ctx context.Context, login string, tx pgx.Tx, excluded []string) displaymodel.SearchResponse {
	t.Helper()
	viewer := w.readers[login]
	matches, err := searchkit.RelatedMatchKeywordsForTest(ctx, tx, apitest.BrokerTestProject, viewer, relatedHiddenTerms())
	if err != nil {
		t.Fatalf("match the related items as the owner for %s: %v", login, err)
	}
	response, err := api.ServerRelatedSearchForTest(w.rig.Served, ctx, tx, searchkit.RelatedKeywordStatementForTest, apitest.BrokerTestProject,
		viewer, relatedHiddenTerms(), matches, excluded, false, nil)
	if err != nil {
		t.Fatalf("the related items for %s: %v", login, err)
	}
	return response
}

func (w *relatedHiddenWorld) relatedAsCaller(t *testing.T, login string, trace *searchkit.SearchTrace) displaymodel.SearchResponse {
	t.Helper()
	var response displaymodel.SearchResponse
	w.asCaller(t, searchkit.WithSearchTrace(t.Context(), trace), login, relatedSearchRoute, func(ctx context.Context, tx pgx.Tx) error {
		response = w.related(t, ctx, login, tx, nil)
		return nil
	})
	return response
}

func (w *relatedHiddenWorld) check(t *testing.T, login, route string, trace *searchkit.SearchTrace) *displaymodel.Suggestions {
	t.Helper()
	deps := w.rig.Deps
	deps.Store, deps.Requests, deps.Embedder, deps.SearchItemsWorkerRuns = w.requests, w.requests, nil, true
	served := testserver.DirectServer(deps)
	viewer := w.readers[login]
	input := *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: apitest.BrokerTestProject,
		Text: "Is the " + relatedHiddenWord + " off", Title: relatedHiddenWord, Viewer: search.FixedRelatedViewerForTest(viewer)})
	ctx := w.callerContext(searchkit.WithSearchTrace(t.Context(), trace), login, route)
	suggestions, _ := api.ServerRunRelatedCheckForTest(served, ctx, input, api.ServerClockForTest(served).Now())
	if suggestions == nil || suggestions.Outcome != searchkit.RelatedFound {
		t.Fatalf("the related check as %s under the rules of %s = %+v, want items found", login, route, suggestions)
	}
	return suggestions
}

func relatedJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return string(encoded)
}

func relatedResultIDs(response displaymodel.SearchResponse) []string {
	ids := make([]string, 0, len(response.Results))
	for _, result := range response.Results {
		ids = append(ids, result.Kind+" "+result.ID)
	}
	return ids
}

// TestRelatedHiddenHitsChangeNoItemRankTotalOrRounds: more comments than the owner's rank takes of a kind
// (contracts.SearchKindDepth) sit in BRK, which carol reads as a restricted member, and name PRIV among their target
// projects, so the comments policy hides them from her. They hold both searched words and ten visible comments hold
// one, so each hidden comment ranks above each visible one. The related items that she gets, on the request role
// under the rules of the related-search route, equal those of the same search before the hidden comments were written:
// the same items in the same order with the same scores, snippets, total and reachable count. The owner's match holds
// every hidden comment, and the caller's screen drops them all over more than one round, which the search trace
// counts. The related check that the related-search route and the issue create run, whose text holds one of the words,
// answers her the same suggestions as before as well, after more than one round.
func TestRelatedHiddenHitsChangeNoItemRankTotalOrRounds(t *testing.T) {
	t.Parallel()
	w := newRelatedHiddenWorld(t, relatedHiddenFillers)

	before := w.relatedAsCaller(t, relatedHiddenLimited, nil)
	if got := relatedResultIDs(before); len(got) != relatedVisibleCount || before.Total != relatedVisibleCount {
		t.Fatalf("control: before the hidden comments carol gets %v (total %d), want the %d visible comments", got, before.Total, relatedVisibleCount)
	}
	checkedBefore := map[string]string{}
	for _, route := range []string{relatedSearchRoute, relatedCreateRoute} {
		checkedBefore[route] = relatedJSON(t, w.check(t, relatedHiddenLimited, route, nil))
	}

	hidden := w.plantHidden(t)
	w.asCaller(t, t.Context(), relatedHiddenLimited, relatedSearchRoute, func(ctx context.Context, tx pgx.Tx) error {
		var read int
		if err := tx.QueryRow(ctx, `select count(*) from public.comments where id::text = any($1::text[])`, hidden).Scan(&read); err != nil {
			return err
		}
		if read != 0 {
			t.Fatalf("control: carol reads %d of the %d hidden comments on the request role, want none", read, len(hidden))
		}
		if err := tx.QueryRow(ctx, `select count(*) from public.comments where id::text = any($1::text[])`, w.visible).Scan(&read); err != nil {
			return err
		}
		if read != len(w.visible) {
			t.Fatalf("control: carol reads %d of the %d visible comments on the request role, want all", read, len(w.visible))
		}
		matches, err := searchkit.RelatedMatchKeywordsForTest(ctx, tx, apitest.BrokerTestProject, w.readers[relatedHiddenLimited], relatedHiddenTerms())
		if err != nil {
			return err
		}
		matched := *searchkit.RelatedMatchesIdsForTest(&matches)
		for _, id := range hidden {
			if !slices.Contains(matched, id) {
				t.Fatalf("control: the owner's match for carol lacks the hidden comment %s, so no screen is tested", id)
			}
		}
		return nil
	})

	trace := searchkit.NewSearchTrace()
	after := w.relatedAsCaller(t, relatedHiddenLimited, trace)
	if got, want := relatedJSON(t, after), relatedJSON(t, before); got != want {
		t.Errorf("with %d hidden comments ranking above the visible ones carol gets\n%s\nwant what she got without them\n%s", len(hidden), got, want)
	}
	if rounds, dropped := trace.CallerScreenRounds["related"], trace.CallerScreenDropped["related"]; rounds < 2 || dropped != len(hidden) {
		t.Errorf("the related search ranked %d rounds and dropped %d keys, want more than one round and all %d hidden comments dropped",
			rounds, dropped, len(hidden))
	}

	for _, route := range []string{relatedSearchRoute, relatedCreateRoute} {
		trace := searchkit.NewSearchTrace()
		if got := relatedJSON(t, w.check(t, relatedHiddenLimited, route, trace)); got != checkedBefore[route] {
			t.Errorf("under the rules of %s, with the hidden comments the related check answers carol\n%s\nwant what it answered without them\n%s",
				route, got, checkedBefore[route])
		}
		if rounds := trace.CallerScreenRounds["related"]; rounds < 2 {
			t.Errorf("under the rules of %s the related check ranked %d rounds, want more than one", route, rounds)
		}
	}

	full := w.relatedAsCaller(t, apitest.BrokerTestPerson, nil)
	if got := relatedResultIDs(full); !slices.ContainsFunc(hidden, func(id string) bool { return slices.Contains(got, "comment "+id) }) {
		t.Errorf("control: alice, who reads PRIV, gets %v, want the comments hidden from carol among them", got)
	}
}

func relatedToday(t *testing.T, ctx context.Context, tx pgx.Tx, viewer model.Viewer, excluded []string) displaymodel.SearchResponse {
	t.Helper()
	terms := relatedHiddenTerms()
	matches, err := searchkit.RelatedMatchKeywordsForTest(ctx, tx, apitest.BrokerTestProject, viewer, terms)
	if err != nil {
		t.Fatalf("match the related items: %v", err)
	}
	query := searchkit.RelatedKeywordQueryForTest
	args := []any{terms.TSQuery, apitest.BrokerTestProject, searchkit.SuggestionSearchDepthForTest, relatedHiddenWord, searchkit.HeadlineOptionsForTest,
		0, contracts.SearchKindDepth, searchkit.SearchFusionKForTest}
	args = append(args, searchkit.RelatedMatchesArgumentsForTest(matches)...)
	if len(excluded) > 0 {
		query, args = searchkit.RelatedKeywordExcludingQueryForTest, append(args, excluded)
	}
	args = append(args, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
	args = searchkit.AppendSearchOriginsForTest(ctx, args, false)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("today's related statement: %v", err)
	}
	defer rows.Close()
	response, err := searchkit.ScanSearchRowsForTest(rows, relatedHiddenWord+" "+relatedHiddenSecond, searchkit.SuggestionSearchDepthForTest, 0, false)
	if err != nil {
		t.Fatalf("read today's related statement: %v", err)
	}
	return response
}

// TestRelatedItemsForAFullReaderEqualTodaysStatement: for alice, who reads every project and every row, the related
// items of the split (the owner's rank, the caller's screen and the caller's page by key) equal those of today's one
// statement, run as the owner: the same items in the same order with the same scores, snippets, total and reachable
// count, with and without excluded owners, on the owner's store and on the request role. The owner's rank answers
// keys, numbers and marks alone: its columns are kind, id, score, own_lead, covers and place, with their types.
func TestRelatedItemsForAFullReaderEqualTodaysStatement(t *testing.T) {
	t.Parallel()
	w := newRelatedHiddenWorld(t, 0)
	w.plantHidden(t)
	viewer := w.readers[apitest.BrokerTestPerson]
	for _, excluded := range [][]string{nil, {"issue:" + w.thread}} {
		var today displaymodel.SearchResponse
		owned := w.callerContext(t.Context(), apitest.BrokerTestPerson, relatedSearchRoute)
		if err := pgx.BeginFunc(owned, w.rig.Database.Pool, func(tx pgx.Tx) error {
			today = relatedToday(t, owned, tx, viewer, excluded)
			split := w.related(t, owned, apitest.BrokerTestPerson, tx, excluded)
			if got, want := relatedJSON(t, split), relatedJSON(t, today); got != want {
				t.Errorf("excluding %v, the split as the owner answers\n%s\nwant today's statement's\n%s", excluded, got, want)
			}
			return nil
		}); err != nil {
			t.Fatalf("read as the owner: %v", err)
		}
		if len(today.Results) < 2 {
			t.Fatalf("control: excluding %v today's statement answers %v, want more than one item", excluded, relatedResultIDs(today))
		}
		w.asCaller(t, t.Context(), apitest.BrokerTestPerson, relatedSearchRoute, func(ctx context.Context, tx pgx.Tx) error {
			if got, want := relatedJSON(t, w.related(t, ctx, apitest.BrokerTestPerson, tx, excluded)), relatedJSON(t, today); got != want {
				t.Errorf("excluding %v, the split on the request role answers\n%s\nwant today's statement's\n%s", excluded, got, want)
			}
			return nil
		})
	}

	query, args := w.sends.last()
	if query == "" {
		t.Fatal("no statement of the owner's rank was sent")
	}
	rows, err := w.rig.Database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("run the owner's rank again: %v", err)
	}
	fields := rows.FieldDescriptions()
	rows.Close()
	want := []struct {
		name string
		oid  uint32
	}{{"kind", 25}, {"id", 25}, {"score", 701}, {"own_lead", 16}, {"covers", 1009}, {"place", 20}}
	got := make([]string, 0, len(fields))
	for _, field := range fields {
		got = append(got, fmt.Sprintf("%s %d", field.Name, field.DataTypeOID))
	}
	wanted := make([]string, 0, len(want))
	for _, column := range want {
		wanted = append(wanted, fmt.Sprintf("%s %d", column.name, column.oid))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the owner's rank answers the columns %v, want the keys, numbers and marks %v alone", got, wanted)
	}
}
