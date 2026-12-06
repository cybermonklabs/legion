package api

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestImpactPhraseAndMinusAreFilteredBeforeThresholdDepth(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages(id,issue_key,author,body)
	  select ('00000000-0000-4000-8006-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	    case when n<=400 then repeat('silver ',25)||'distant '||repeat('compass ',25)
	         when n<=800 then repeat('silver compass ',25)||'forbidden'
	         else 'silver compass' end
	  from generate_series(1,920) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactBuild(t, db)
	query := `"silver compass" -forbidden`
	impactReadFor(t, db, impactParameters(query), func(r impactRead, tx pgx.Tx) {
		got, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
		if len(got) != 100 || got[0].id != "00000000-0000-4000-8006-000000000801" {
			t.Fatalf("phrase/exclusion crowd consumed depth: %+v", got)
		}
		count, err := r.count(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if count != 120 {
			t.Fatalf("exact phrase/exclusion count=%d want120", count)
		}
	})
}

// This exercises the real combined SQL, with the same fake-embedding fixture as
// the existing fusion tests. The oracle is rank fusion of the observed O5 keyword
// order and known cosine order, never the old keyword scorer.
func TestImpactMeaningFusionCountsBothListsExactlyOnce(t *testing.T) {
	t.Parallel()
	const query = "quillon"
	const title, spec = "Quillon forging", "Routine upkeep."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query: queryVector(), issueEmbeddingText(title, spec): angledVector(0.3, 2),
	}}
	handler, db, deps := newTestServer(t, testServerOptions{embedder: embedder, impactSearch: true})
	issue := createInteractionIssue(t, handler, "FUSE", title, spec)
	host := createSearchIssue(t, handler, "FUSE", "Harbour logbook", "Nothing of note.")
	document := createProjectDocument(t, handler, "FUSE", "notes.md", "The quillon, the quillon and the quillon again.")
	comment := createThreadComment(t, handler, host, map[string]any{"body": "One quillon was chipped."}, "alice")
	ask := createSearchAsk(t, handler, host, "Which steel for the guard?", "Spring steel", "Mild steel")
	windowOwedOwners(t, deps)
	embedWindowsAs(t, db, embedder, "document_block", document.ID, angledVector(0.6, 3))
	embedWindowsAs(t, db, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.9, 4))
	embedWindowsAs(t, db, embedder, "ask_part", "ask/"+ask, angledVector(0.8, 5))
	settleHiddenRowsRig(t, db, deps, embedder)
	impactBuild(t, db)
	meaning := []string{"comment " + comment.ID, "ask " + ask, "document " + document.ID, "issue " + issue.Key}
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		request := func(values url.Values) model.SearchResponse {
			rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+values.Encode(), nil, "alice")
			if rec.Code != 200 {
				t.Fatalf("%s: %d %s", route, rec.Code, rec.Body.String())
			}
			return decodeBody[model.SearchResponse](t, rec)
		}
		keyword := request(url.Values{"q": {query}, "keywords_only": {"true"}})
		keywordOrder := searchRowsOf(keyword)
		if counted(keyword.Total) != 3 || len(keywordOrder) != 3 {
			t.Fatalf("keyword matches: %+v", keyword)
		}
		scores := map[string]float64{}
		for i, key := range keywordOrder {
			scores[key] += searchRankFusionKeywordWeight / float64(searchRankFusionK+i+1)
		}
		for i, key := range meaning {
			scores[key] += searchRankFusionMeaningWeight / float64(searchRankFusionK+i+1)
		}
		want := fusionOrder(t, "impact rank fusion", scores)
		full := request(url.Values{"q": {query}})
		if full.Degraded != "" || counted(full.Total) != 4 || !slices.Equal(searchRowsOf(full), want) {
			t.Fatalf("combined O5 list/count: %+v want order %v", full, want)
		}
		for _, hit := range full.Results {
			if math.Abs(hit.Rank-scores[hit.Kind+" "+hit.ID]) > 1e-15 {
				t.Fatalf("fused rank=%v want%v", hit.Rank, scores[hit.Kind+" "+hit.ID])
			}
		}
		// Page offsets use the same fused order, including the meaning-only ask.
		var paged []string
		for offset := 0; offset < 4; offset += 2 {
			page := request(url.Values{"q": {query}, "limit": {"2"}, "offset": {strconv.Itoa(offset)}})
			if counted(page.Total) != 4 || counted(page.Reachable) != 4 {
				t.Fatalf("paged totals: %+v", page)
			}
			paged = append(paged, searchRowsOf(page)...)
		}
		if !slices.Equal(paged, want) {
			t.Fatalf("paged=%v want%v", paged, want)
		}
	}
}

func TestImpactSingleWordFiltersReachPastUnkeyedCrowds(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add the filtered owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Filtered owner")})
	impactExec(t, db, `update issues set status=case key when 'SRCH-2' then 'done' else 'todo' end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages(id,issue_key,author,body,created_at)
	  select ('00000000-0000-4000-8007-'||lpad(n::text,12,'0'))::uuid,
	    case when n<=400 then 'SRCH-1' else 'SRCH-2' end,
	    case when n<=400 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"user","id":"bob"}'::jsonb end,
	    case when n<=400 then repeat('quadrant ',25) else 'quadrant' end,
	    case when n<=400 then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end
	  from generate_series(1,520) n`)
	impactRefill(t, db)
	impactBuild(t, db)
	for _, filter := range []string{"status", "author", "updated_since"} {
		p := impactParameters("quadrant")
		switch filter {
		case "status":
			p.status = "done"
		case "author":
			p.author = "bob"
		case "updated_since":
			v := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
			p.since = &v
		}
		impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
			selection, err := r.selectCandidates(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			want, err := r.best(t.Context(), tx, "search_items s")
			if err != nil {
				t.Fatal(err)
			}
			impactSameCandidates(t, selection.candidates, want)
			if selection.total != 120 || len(want) != 100 || want[0].id != "00000000-0000-4000-8007-000000000401" {
				t.Fatalf("%s filter consumed visible depth: total=%d best=%v", filter, selection.total, want)
			}
		})
	}
}

func TestImpactPlacementStillLeadsWithTheMatchingDocumentOwner(t *testing.T) {
	t.Parallel()
	handler, db, deps := newTestServer(t, testServerOptions{impactSearch: true})
	issue := createInteractionIssue(t, handler, "LIFT", "Navigation", "quillon quillon quillon")
	settleHiddenRowsRig(t, db, deps, nil)
	impactBuild(t, db)
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		rec := dispatchRequest(t, handler, http.MethodGet, route+"?q=quillon&keywords_only=true", nil, "alice")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", route, rec.Code, rec.Body.String())
		}
		response := decodeBody[model.SearchResponse](t, rec)
		if len(response.Results) != 2 || response.Results[0].Kind != "issue" || response.Results[0].ID != issue.Key || response.Results[1].Kind != "document" || counted(response.Total) != 2 {
			t.Fatalf("document owner placement changed: %s", fmt.Sprint(response))
		}
	}
}
