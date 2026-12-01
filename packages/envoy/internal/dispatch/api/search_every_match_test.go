package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheOldestBestMatchLeadsEveryKindUnderEachFilter holds RB2 of INFRA-5537 (the check
// cb-every-match): no step of a search drops a match for its age, and each step that keeps a
// fixed number of candidates keeps those it ranks most relevant. For each of the five kinds, of
// 1,500 items that each hold the kind's one word, the oldest is the best match, and the page must
// lead with it: in each tier, under each filter of the route.
//
// These are the steps that keep a fixed number of candidates, each by its own rank and none by
// age, read from search.go and search_as_of.go:
//
//   - Each keyword arm's list of its kind (ranked and legs, searchQueryBodyReading and
//     searchMeaningRankedPage): the best contracts.SearchKindDepth (100, packages/contracts) by
//     own, then the arm's rank, then recency, then id. In a statement with meaning each kind's
//     keyword rows are a list of their own (the partition by kind and list), held to the same
//     depth.
//   - The meaning issue arm's candidates (meaning_issue_candidates, and the issue walk at a cut,
//     searchAsOfWindows): the contracts.SearchKindDepth nearest issues, by distance.
//   - Each meaning window arm's candidates (the document, comment, ask and message arms, and
//     their walks at a cut): the searchWindowCandidates (1,000, search.go) nearest windows, by
//     distance; then each item's nearest window (distinct on); then the kind's meaning list, the
//     best contracts.SearchKindDepth items by similarity, then recency, then id (ranked and legs).
//   - The HNSW walk each meaning arm's scan reads its windows through: hnsw.ef_search (400,
//     searchMeaningScan) nearest vectors before the arm's filters run, which hnsw.iterative_scan
//     carries on past in order of distance.
//   - The fused list (searchRankFusedSQL, and at a cut searchFusedSQL): no bound of its own, one
//     row for each item the legs hold, so at most two lists of contracts.SearchKindDepth for each
//     of the five kinds.
//   - At a cut, each post kind's boundary (text_bounds, searchAsOfBoundedPosts): the least rank
//     of the kind's best contracts.SearchKindDepth rows by rank, every row at or above it kept.
//   - The page: limit rows from offset, ordered by score, then recency, then id. limit is
//     searchDefaultLimit unless the request names one, and at most searchMaxLimit (50, search.go;
//     GET /api/v2/search-results's listBounds the same); offset is any.
//
// The test fails first, by the step's name, unless the fixture's items of a kind are more than
// each of those numbers, so that a later raise of a depth past the fixture is a failure rather
// than a row that no longer reaches the step it was written for.
//
// The fixture is R3's (newSearchResultsFixture): each kind's 1,500 items, written n minutes
// after searchResultsBase, each holding the kind's word, the oldest three times or more and every
// other once, so the oldest is the best match by ts_rank_cd; and each item's window, whose vector
// is nearest the fake embedder's vector for the word for the oldest and further for each later
// one, so the meaning leg ranks it first too. The fill of embeddings.project_key is recorded done,
// as a deployment's is once it has labelled every row (the fixture's rows are labelled by the
// insert trigger of migration 20261110064913), so a search naming projects runs the statements
// that read the label. Each issue, comment, ask and message also has the creating event a route
// appends with it (writeSearchResultsEvents), which the shadows and the keyword table a search at
// a cut reads are made of, and the keyword table is filled past a cut taken after them.
//
// The tiers are the full search, whose fake embedder ranks the oldest nearest; the degraded
// full search, on a server with no embedder; and the keystroke tier, keywords_only=true. The
// filters are none; project; status; author; updated_since; the kind's own kind; GET
// /api/v2/search-results's several projects, from, from with to, and several projects with to,
// which run statements of their own (searchQuerySeveral, searchQueryUntil and
// searchQuerySeveralUntil, and their meaning shapes); and as_of, at the cut. The full search over
// several projects with to runs under the generic plan, as R3 runs the joined shape, since its
// custom plan runs past searchStatementBound on this fixture (the comment where its server is
// made says why). Each filter keeps the oldest item: it sits on the first issue, which is todo,
// in the first project, by alice, and was written after searchResultsBase and before the cut.
// Each must also keep more matches than contracts.SearchKindDepth, so that every list it reads
// has to choose among them. Each request must answer 200, with the degraded value its tier
// answers, and the page's first result must be the oldest item of the word's kind.
func TestTheOldestBestMatchLeadsEveryKindUnderEachFilter(t *testing.T) {
	t.Parallel()
	efSearch := searchMeaningScanEfSearch(t)
	for _, step := range []struct {
		name  string
		keeps int
	}{
		{"each keyword arm's list (contracts.SearchKindDepth)", contracts.SearchKindDepth},
		{"the meaning issue arm's candidates (contracts.SearchKindDepth)", contracts.SearchKindDepth},
		{"each meaning window arm's candidate windows (searchWindowCandidates)", searchWindowCandidates},
		{"each meaning arm's list of items (contracts.SearchKindDepth)", contracts.SearchKindDepth},
		{"the HNSW walk of a meaning arm (hnsw.ef_search in searchMeaningScan)", efSearch},
		{"the fused list (two lists of contracts.SearchKindDepth for each kind)", 2 * len(searchIndexedKinds) * contracts.SearchKindDepth},
		{"each post kind's boundary at a cut (contracts.SearchKindDepth)", contracts.SearchKindDepth},
		{"the page (searchMaxLimit)", searchMaxLimit},
	} {
		if searchResultsItems <= step.keeps {
			t.Fatalf("the fixture holds %d items of each kind, not more than the %d that %s keeps, so no row shows that the step keeps "+
				"the oldest best match: raise searchResultsItems past it", searchResultsItems, step.keeps, step.name)
		}
	}

	started := time.Now()
	fixture := newSearchResultsFixture(t)
	recordEmbeddingProjectKeyFill(t, fixture.database, true)
	writeSearchResultsEvents(t, fixture)
	cut := databaseCut(t, fixture.database)
	fillTextVersionsPast(t, fixture.database, cut)
	t.Logf("the fixture, its events and the keyword table's fill past the cut: %v", time.Since(started).Round(time.Millisecond))

	full, _, _ := newTestServer(t, testServerOptions{store: fixture.database, embedder: fixture.embedder})
	// The full search's meaning statement over several projects with an end to the window
	// (meaningSeveralJoinedUntil) runs under its custom plan, the plan a prepared text takes for
	// its first five runs, past searchStatementBound on this fixture: the route ended it at 15.04 s
	// and answered meaning_timeout, for each kind. R3 meets the same of the joined shape for one
	// project and runs it under the generic plan (TestSearchAnswersMainsRowsOrderTotalAndReachable's
	// generic, searchGenericPlanSetting). Under the generic plan the same statement answered in
	// 223 to 334 ms (dispatch://INFRA-5537/comment/c5f96299-c19a-4663-90fb-df6c02ee892d, where the
	// slowness is reported to INFRA-6549, which rewrites that statement). An answer does not depend
	// on the plan, and this row reads what the statement answers, not how fast, so that one tier and
	// filter run on a server of its own, whose pool, apart from every other, sets
	// searchGenericPlanSetting's plan_cache_mode on each of its sessions.
	generic := storetest.Reopened(t, fixture.database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	})
	fullGeneric, _, _ := newTestServer(t, testServerOptions{store: generic, embedder: fixture.embedder})
	degraded, _, _ := newTestServer(t, testServerOptions{store: fixture.database})
	tiers := []struct {
		name    string
		handler http.Handler
		// generic serves the filters that run under the generic plan (the filters' generic), nil
		// where the tier's own handler serves them too.
		generic  http.Handler
		values   url.Values
		degraded string
	}{
		{"the full search", full, fullGeneric, nil, ""},
		{"the degraded full search", degraded, nil, nil, contracts.SearchDegradedEmbedderUnavailable},
		{"the keystroke tier", full, nil, url.Values{"keywords_only": {"true"}}, ""},
	}
	projects := fixture.projects[:]
	from := searchResultsBase.Format(time.RFC3339Nano)
	// A minute past the cut: every item was written before it.
	to := cut.Time().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	filters := []struct {
		name   string
		route  everyMatchRoute
		values func(kind string) url.Values
		// generic is whether the filter runs on the tier's generic handler, where it has one.
		generic bool
	}{
		{"no filter", everyMatchV1, func(string) url.Values { return nil }, false},
		{"project " + projects[0], everyMatchV1, func(string) url.Values { return url.Values{"project": projects[:1]} }, false},
		{"status todo", everyMatchV1, func(string) url.Values { return url.Values{"status": {"todo"}} }, false},
		{"author alice", everyMatchV1, func(string) url.Values { return url.Values{"author": {"alice"}} }, false},
		{"updated_since searchResultsBase", everyMatchV1, func(string) url.Values { return url.Values{"updated_since": {from}} }, false},
		{"its own kind", everyMatchV1, func(kind string) url.Values { return url.Values{"kind": {kind}} }, false},
		{"/api/v2 projects " + strings.Join(projects, " and "), everyMatchV2, func(string) url.Values { return url.Values{"project": projects} }, false},
		{"/api/v2 from searchResultsBase", everyMatchV2, func(string) url.Values { return url.Values{"from": {from}} }, false},
		{"/api/v2 from searchResultsBase to past the cut", everyMatchV2, func(string) url.Values { return url.Values{"from": {from}, "to": {to}} }, false},
		{"/api/v2 projects " + strings.Join(projects, " and ") + " to past the cut", everyMatchV2,
			func(string) url.Values { return url.Values{"project": projects, "to": {to}} }, true},
		{"as_of the cut", everyMatchAtCut, func(string) url.Values { return nil }, false},
	}

	started = time.Now()
	for _, kind := range searchResultsKinds {
		oldest := fixture.oldest[kind.kind]
		for _, tier := range tiers {
			for _, filter := range filters {
				t.Run(kind.kind+"/"+tier.name+"/"+filter.name, func(t *testing.T) {
					query := url.Values{"q": {kind.word}}
					for name, values := range tier.values {
						query[name] = values
					}
					for name, values := range filter.values(kind.kind) {
						query[name] = values
					}
					handler := tier.handler
					if filter.generic && tier.generic != nil {
						handler = tier.generic
					}
					answer := filter.route.search(t, handler, query, cut)
					// Each failure of a row is reported, so a row that ran another tier than it names
					// still says whether its page led with the oldest item.
					if answer.Degraded != tier.degraded {
						t.Errorf("degraded = %q, want %q: the search did not run %s", answer.Degraded, tier.degraded, tier.name)
					}
					if counted(answer.Total) <= contracts.SearchKindDepth {
						t.Errorf("total = %d, not more than contracts.SearchKindDepth (%d): the filter keeps too few matches for a list to choose "+
							"among them", counted(answer.Total), contracts.SearchKindDepth)
					}
					// The oldest document sits on the first issue, which holds no document's word: a
					// search of the present that ranks issues stands that issue directly above it, with
					// its rank (searchPlacement), and the document comes second. At the cut, or for
					// documents alone, nothing is placed and the document leads.
					lead := answer.Results
					if kind.kind == "document" && filter.route != everyMatchAtCut &&
						(len(query["kind"]) == 0 || slices.Contains(query["kind"], "issue")) {
						if len(lead) < 2 || lead[0].Kind != "issue" || lead[0].ID != fixture.oldest["issue"] || lead[0].Rank != lead[1].Rank {
							t.Errorf("the page leads with %v, want the oldest document's issue %s directly above it, with its rank",
								searchRowsOf(answer), fixture.oldest["issue"])
						} else {
							lead = lead[1:]
						}
					}
					if len(lead) == 0 || lead[0].Kind != kind.kind || lead[0].ID != oldest {
						place := slices.IndexFunc(answer.Results, func(result model.SearchResult) bool {
							return result.Kind == kind.kind && result.ID == oldest
						})
						t.Errorf("the page leads with %v, want the oldest %s %s, the best match (its place on the page: %d, -1 for none) of %d matches",
							searchRowsOf(answer), kind.kind, oldest, place, counted(answer.Total))
					}
				})
			}
		}
	}
	t.Logf("the %d searches: %v", len(searchResultsKinds)*len(tiers)*len(filters), time.Since(started).Round(time.Millisecond))
}

// searchMeaningScanEfSearch is the hnsw.ef_search searchMeaningScan sets: how many nearest vectors
// the HNSW walk of a meaning arm reads before the arm's filters run. It fails the test when the
// scan sets none or a value that is no number, since the list of steps of
// TestTheOldestBestMatchLeadsEveryKindUnderEachFilter then needs reading again.
func searchMeaningScanEfSearch(t *testing.T) int {
	t.Helper()
	const setting = "set local hnsw.ef_search = "
	for _, statement := range searchMeaningScan {
		if value, found := strings.CutPrefix(statement, setting); found {
			number, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("searchMeaningScan sets hnsw.ef_search to %q, which is no number: %v", value, err)
			}
			return number
		}
	}
	t.Fatalf("searchMeaningScan %q sets no hnsw.ef_search: read again which steps of a meaning arm keep a fixed number of candidates", searchMeaningScan)
	return 0
}

// everyMatchRoute is the route a row of TestTheOldestBestMatchLeadsEveryKindUnderEachFilter
// searches: GET /api/v1/search/results of the present, GET /api/v2/search-results, or GET
// /api/v1/search/results at the cut.
type everyMatchRoute int

const (
	everyMatchV1 everyMatchRoute = iota
	everyMatchV2
	everyMatchAtCut
)

// search sends query to the route as alice, fails the test unless it answers 200 (and, at the
// cut, names the cut in Dispatch-As-Of), and answers what the test reads of it in /api/v1's shape:
// the results, the total and the degraded value.
func (route everyMatchRoute) search(t *testing.T, handler http.Handler, query url.Values, cut asof.Cut) model.SearchResponse {
	t.Helper()
	target := "/api/v1/search/results?" + query.Encode()
	switch route {
	case everyMatchV2:
		target = "/api/v2/search-results?" + query.Encode()
	case everyMatchAtCut:
		target = withAsOf(t, target, cut)
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	switch route {
	case everyMatchV2:
		answer := decodeBody[searchResultsV2](t, response)
		return model.SearchResponse{Results: answer.Items, Total: answer.Total, Reachable: answer.Reachable, Degraded: answer.Degraded}
	case everyMatchAtCut:
		if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
			t.Fatalf("GET %s: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
		}
	}
	return decodeBody[model.SearchResponse](t, response)
}

// writeSearchResultsEvents appends the creating event of each issue, comment, ask and message of
// R3's fixture (newSearchResultsFixture), which writes its items as SQL and so appends none: a
// search at a cut reads the issues, the comments and the asks at the cut from their events (the
// asof package's shadows), and the keyword table it matches is filled from them
// (textversions). Each event is the one the item's route appends with it, as events.Broker's
// append writes it: of the item's owner (its issue, or the project document it is on) at that
// owner's next seq, at the item's own created_at, which is its transaction's start, the time a
// route's event takes, and notified, as a person's write is (events.Broker.Notify). Its payload
// holds the item's fields under the names the model writes them (model.IssueEventPayload,
// model.CommentEventPayload, model.AskEventPayload and model.MessageEventPayload), each field the
// fixture leaves at its default left out as the shadows read it absent. As the append does, each
// owner row is advanced to its newest event, and each ask.opened's payload names its own id. Every
// event is recorded published, as the outbox leaves an event it has sent, so no server of the test
// sends the fixture's six thousand events anywhere. A document's own creation appends no event the
// search reads: a document, and its versions, stand at a cut from their rows' created_at.
func writeSearchResultsEvents(t *testing.T, fixture searchResultsFixture) {
	t.Helper()
	ctx := context.Background()
	for _, step := range []struct {
		what, statement string
		arguments       []any
		rows            int64
	}{
		{"the items' creating events", `
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at, published_at)
			select w.issue_key, w.artifact_id, row_number() over (partition by w.issue_key, w.artifact_id order by w.at, w.step),
			       w.type, w.actor, w.payload, true, w.at, w.at
			  from (
			    select i.key as issue_key, null::uuid as artifact_id, 1 as step, 'issue.created' as type, i.created_by as actor,
			           jsonb_build_object('key', i.key, 'project', i.project_key, 'number', i.number, 'title', i.title,
			                              'status', i.status, 'rank', i.rank, 'labels', '[]'::jsonb, 'blocked_by', '[]'::jsonb,
			                              'external_links', '[]'::jsonb, 'created_by', i.created_by, 'created_at', i.created_at,
			                              'updated_at', i.updated_at, 'primary_artifact_id', '', 'last_seq', 1) as payload,
			           i.created_at as at
			      from issues i where i.project_key = any($1::text[])
			    union all
			    select c.issue_key, case when c.issue_key is null then c.artifact_id end, 2, 'comment.created', c.author,
			           jsonb_build_object('id', c.id, 'issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'author', c.author,
			                              'body', c.body, 'resolved', c.resolved, 'created_at', c.created_at,
			                              'artifact_name', coalesce(a.name, '')),
			           c.created_at
			      from comments c left join artifacts a on a.id = c.artifact_id
			    union all
			    select k.issue_key, case when k.issue_key is null then k.artifact_id end, 3, 'ask.opened', k.author,
			           jsonb_build_object('id', k.id, 'issue_key', k.issue_key, 'artifact_id', k.artifact_id, 'author', k.author,
			                              'kind', k.kind, 'question', k.question, 'options', k.options, 'multiple', k.multiple,
			                              'urgency', k.urgency, 'state', k.state, 'answer', k.answer, 'created_at', k.created_at),
			           k.created_at
			      from asks k
			    union all
			    select m.issue_key, null::uuid, 4, 'message.created', m.author,
			           jsonb_build_object('id', m.id, 'issue_key', m.issue_key, 'author', m.author, 'body', m.body,
			                              'target', m.target, 'created_at', m.created_at),
			           m.created_at
			      from messages m
			  ) w
			 order by w.at, w.step
		`, []any{fixture.projects[:]}, 4 * searchResultsItems},
		{"each ask.opened's own id", `
			update events set payload = jsonb_set(payload, '{opened_event_id}', to_jsonb(id))
			 where type = 'ask.opened'
		`, nil, searchResultsItems},
		{"the issues' newest events", `
			update issues i
			   set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq,
			       updated_at = greatest(i.updated_at, e.created_at)
			  from (select distinct on (issue_key) issue_key, seq, created_at from events
			         where issue_key is not null order by issue_key, seq desc) e
			 where i.key = e.issue_key
		`, nil, searchResultsItems},
		// The fixture's project documents are those whose n%4 is 3 or 0, and the comment and the
		// ask of each n%4 = 3 sit on that document: a quarter of the documents own events.
		{"the documents' newest events", `
			update artifacts a set last_seq = e.seq
			  from (select artifact_id, max(seq) as seq from events where artifact_id is not null group by artifact_id) e
			 where a.id = e.artifact_id
		`, nil, searchResultsItems / 4},
		{"the statistics", `analyze`, nil, 0},
	} {
		written, err := fixture.database.Pool.Exec(ctx, step.statement, step.arguments...)
		if err != nil {
			t.Fatalf("write %s: %v", step.what, err)
		}
		if step.rows > 0 && written.RowsAffected() != step.rows {
			t.Fatalf("writing %s wrote %d rows, want %d", step.what, written.RowsAffected(), step.rows)
		}
	}
}
