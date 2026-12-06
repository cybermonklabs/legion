package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func impactExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func impactRefill(t *testing.T, db *store.Store) {
	t.Helper()
	if err := db.RefillSearchItems(t.Context(), events.NewHorizon(db.Pool)); err != nil {
		t.Fatal(err)
	}
}

func impactBuild(t *testing.T, db *store.Store) store.ImpactBuildReport {
	t.Helper()
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	report, err := store.BuildImpactPostings(t.Context(), conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func impactReadFor(t *testing.T, db *store.Store, p searchParameters, action func(impactRead, pgx.Tx)) {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	r, err := newImpactRead(t.Context(), tx, p)
	if err != nil {
		t.Fatal(err)
	}
	action(r, tx)
}

func impactParameters(query string) searchParameters {
	return searchParameters{text: query, project: "SRCH", kinds: searchNoKind &^ (1 << searchMessageKind),
		limit: 50, who: searchItemsReader, viewer: model.Viewer{Sees: []string{"SRCH"}}}
}

// best is the tests' exhaustive scorer over source: the runtime's own ranking
// statement and arguments, under a marker no runtime statement carries.
func (r impactRead) best(ctx context.Context, tx pgx.Tx, source string, extra ...any) ([]impactCandidate, error) {
	return r.queryBest(ctx, tx, r.bestStatement("/* seedspeed-impact:test-oracle */\n", source), extra...)
}

func impactSameCandidates(t *testing.T, got, want []impactCandidate) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("candidate count %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].kind != want[i].kind || got[i].id != want[i].id || math.Float64bits(got[i].score) != math.Float64bits(want[i].score) {
			t.Fatalf("candidate %d = %+v (%x), want %+v (%x)", i, got[i], math.Float64bits(got[i].score), want[i], math.Float64bits(want[i].score))
		}
	}
}

// A max-frontier stop (instead of their sum) stops among the opposing decoys
// and misses the balanced winner. A score-equality stop loses later recency ties.
func TestImpactThresholdMatchesExhaustiveAndKeepsTies(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8000-' || lpad(n::text,12,'0'))::uuid, 'SRCH-1', $1::jsonb,
	    case when n <= 300 then repeat('aurora ',25) || 'tidewater'
	         when n <= 600 then 'aurora ' || repeat('tidewater ',25)
	         else repeat('aurora tidewater ',8) end
	  from generate_series(1,601) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactBuild(t, db)
	p := impactParameters("aurora tidewater")
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		got, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
		if got[0].id != "00000000-0000-4000-8000-000000000601" {
			t.Fatalf("balanced winner missing: %+v", got[0])
		}
		var maxFrontier float64
		if err := tx.QueryRow(t.Context(), `select max(impact) from o5_impact_postings where kind='message'`).Scan(&maxFrontier); err != nil {
			t.Fatal(err)
		}
		if maxFrontier >= got[1].score {
			t.Fatal("fixture does not defeat an unsafe maximum-frontier stop")
		}
	})
	// All 300 single-word rows tie by impact; the last 100 ids belong to the
	// recently updated issue and must displace the first 200 ordered entries.
	searchItemsCommit(t, db, "add a newer owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "New owner")})
	impactExec(t, db, `update issues set updated_at = case key when 'SRCH-1' then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8001-' || lpad(n::text,12,'0'))::uuid,
	    case when n<=200 then 'SRCH-1' else 'SRCH-2' end,$1::jsonb,'quillon'
	  from generate_series(1,300) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactBuild(t, db)
	impactReadFor(t, db, impactParameters("quillon"), func(r impactRead, tx pgx.Tx) {
		got, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
		if got[0].id != "00000000-0000-4000-8001-000000000201" {
			t.Fatalf("recency boundary lost: %+v", got[0])
		}
	})
}

// Synthetic postings isolate float8 addition from term saturation: (1+.1)+.1
// exceeds .1+.1+1. The newer competing row wins if either path reverses the sum.
// A separate materializer test below verifies all built impacts against o5_impact.
func TestImpactPathSwitchAt5000And5001KeepsExactOrder(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add a more recent competing owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Newer owner")})
	impactExec(t, db, `update issues set updated_at=case key when 'SRCH-1' then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8002-' || lpad(n::text,12,'0'))::uuid,
	    case when n=2 then 'SRCH-2' else 'SRCH-1' end,$1::jsonb,'alpha beta gamma'
	  from generate_series(1,5000) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactBuild(t, db)
	impactExec(t, db, `update o5_impact_postings set impact =
	  case right(item,12)::int when 1 then case lexeme when 'alpha' then 1::float8 else 0.1::float8 end
	    when 2 then case lexeme when 'alpha' then 1.2::float8 else 0::float8 end
	    else right(item,12)::int * 0.000001::float8 end where kind='message'`)
	p := impactParameters("alpha beta gamma")
	var before []impactCandidate
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		sel, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if sel.path != "gin" || sel.rarest != 5000 || sel.total != 5000 {
			t.Fatalf("at cutover: %+v", sel)
		}
		before = sel.candidates
		walk, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, walk, before)
		if before[0].id != "00000000-0000-4000-8002-000000000001" || before[0].score <= before[1].score {
			t.Fatal("non-associative sum fixture does not distinguish the winner")
		}
		var reversed float64
		if err := tx.QueryRow(t.Context(), `select ((0.1::float8+0.1::float8)+1::float8)`).Scan(&reversed); err != nil {
			t.Fatal(err)
		}
		if reversed != before[1].score || !before[0].updated.Before(before[1].updated) {
			t.Fatal("reverse sum must tie the newer competing row")
		}
		var reverseWinner string
		if err := tx.QueryRow(t.Context(), `select s.id from search_items s join messages m on m.id=`+store.CanonicalUUID("s.id")+`
		  join issues i on i.key=m.issue_key where s.kind='message'
		  order by public.o5_score(s.kind,s.id,s.search,s.node_kind,s.node_id,s.project_key,array['gamma','beta','alpha']) desc,
		    i.updated_at desc,s.id limit 1`).Scan(&reverseWinner); err != nil {
			t.Fatal(err)
		}
		if reverseWinner != "00000000-0000-4000-8002-000000000002" {
			t.Fatalf("different summation order does not change the fixture's top result: %s", reverseWinner)
		}
	})
	// The hidden row changes only the path count; no public posting is rebuilt.
	id := "00000000-0000-4000-8002-000000005001"
	searchItemsCommit(t, db, "add the path-only hidden row", []searchItemsStatement{insertSearchMessage(id, "alpha beta gamma")})
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", id) }); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		sel, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if sel.path != "postings" || sel.rarest != 5001 || sel.total != 5000 {
			t.Fatalf("after hidden path switch: path=%s rarest=%d total=%d", sel.path, sel.rarest, sel.total)
		}
		impactSameCandidates(t, sel.candidates, before)
	})
}

func TestImpactLiveVisibilityAuthorGINAndHiddenCrowd(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8003-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	    case when n<=400 then repeat('astrolabe ',20) else 'astrolabe' end
	  from generate_series(1,520) n`, searchItemsAuthorJSON)
	privateID := "00000000-0000-4000-8003-000000000521"
	searchItemsCommit(t, db, "add a pre-build author-only item", []searchItemsStatement{insertSearchMessage(privateID, strings.Repeat("astrolabe ", 30))})
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", privateID) }); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	impactBuild(t, db)
	var privatePostings int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from o5_impact_postings where kind='message' and item=$1`, privateID).Scan(&privatePostings); err != nil {
		t.Fatal(err)
	}
	if privatePostings != 0 {
		t.Fatal("build included an author-only item")
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		for n := 1; n <= 400; n++ {
			if err := reserveSearchItemNode(t.Context(), tx, "message", fmt.Sprintf("00000000-0000-4000-8003-%012d", n)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := impactParameters("astrolabe")
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		sel, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, sel.candidates, want)
		if sel.total != 120 || len(sel.candidates) != 100 {
			t.Fatalf("hidden crowd consumed depth: total=%d candidates=%d", sel.total, len(sel.candidates))
		}
	})
	p.who = searchItemsAuthor
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		sel, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		// The public and author arms each return their best 100. Merge them
		// exactly as the final SQL does before checking the exhaustive scorer.
		kinds, ids, _ := impactCandidateArrays(sel.candidates)
		got, err := r.best(t.Context(), tx, `(select si.* from search_items si join unnest($10::text[],$11::text[]) c(kind,id) using(kind,id)) s`, kinds, ids)
		if err != nil {
			t.Fatal(err)
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
		if sel.total != 521 {
			t.Fatalf("author's GIN rows missing: %d", sel.total)
		}
		if len(got) == 0 || got[0].id != privateID {
			t.Fatal("the author cannot retrieve the best item omitted from materialization")
		}
		var stored, onDemand float64
		if err := tx.QueryRow(t.Context(), `select p.impact,public.o5_impact(s.search,p.lexeme) from o5_impact_postings p join search_items s on s.kind=p.kind and s.id=p.item where p.kind='message' and p.item='00000000-0000-4000-8003-000000000001'`).Scan(&stored, &onDemand); err != nil {
			t.Fatal(err)
		}
		if math.Float64bits(stored) != math.Float64bits(onDemand) {
			t.Fatal("author-only and stored impact differ")
		}
	})
	p.viewer = model.Viewer{}
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		sel, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if sel.total != 0 || len(sel.candidates) != 0 {
			t.Fatal("project access revoked but search still answers rows")
		}
	})
}

func TestImpactHTTPPhraseMinusKeysAndBothRoutes(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{impactSearch: true})
	issue := createInteractionIssue(t, handler, "PHR", "Harbour register", "Routine notes.")
	good := searchIssueMessage(t, handler, issue.Key, "alice", "silver compass")
	_ = searchIssueMessage(t, handler, issue.Key, "alice", "silver distant compass")
	_ = searchIssueMessage(t, handler, issue.Key, "alice", "silver compass forbidden")
	awaitQuietDatabase(t, db, false)
	if err := db.IndexToHorizon(t.Context(), events.NewHorizon(db.Pool)); err != nil {
		t.Fatal(err)
	}
	impactBuild(t, db)
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		for _, keywords := range []string{"true", "false"} {
			q := url.Values{"q": {`"silver compass" -forbidden`}, "keywords_only": {keywords}, "kind": {"message"}}
			rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+q.Encode(), nil, "alice")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", route, rec.Code, rec.Body.String())
			}
			resp := decodeBody[model.SearchResponse](t, rec)
			if counted(resp.Total) != 1 || len(resp.Results) != 1 || resp.Results[0].ID != good {
				t.Fatalf("exact phrase/minus: %+v", resp)
			}
		}
		q := url.Values{"q": {issue.Key + " absentword"}, "keywords_only": {"true"}}
		rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+q.Encode(), nil, "alice")
		if rec.Code != 200 {
			t.Fatalf("key: %d %s", rec.Code, rec.Body.String())
		}
		resp := decodeBody[model.SearchResponse](t, rec)
		if counted(resp.Total) != 1 || len(resp.Results) != 1 || resp.Results[0].ID != issue.Key || resp.Query.Broadened {
			t.Fatalf("explicit key changed: %+v", resp)
		}
		q = url.Values{"q": {"silver nonexistentword"}, "keywords_only": {"true"}, "kind": {"message"}}
		rec = dispatchRequest(t, handler, http.MethodGet, route+"?"+q.Encode(), nil, "alice")
		if rec.Code != 200 {
			t.Fatalf("broaden: %d %s", rec.Code, rec.Body.String())
		}
		resp = decodeBody[model.SearchResponse](t, rec)
		if !resp.Query.Broadened || counted(resp.Total) != 3 {
			t.Fatalf("OR broadening changed: %+v", resp)
		}
	}
}

func TestImpactVisibleCountsStopAt10001(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body,created_at)
	  select ('00000000-0000-4000-8004-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,'pangolin',
	    '2026-01-01'::timestamptz + n*interval '1 second' from generate_series(1,10002) n`, searchItemsAuthorJSON)
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		for n := 1; n <= 2; n++ {
			if err := reserveSearchItemNode(t.Context(), tx, "message", fmt.Sprintf("00000000-0000-4000-8004-%012d", n)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	impactBuild(t, db)
	p := impactParameters("pangolin")
	for _, row := range []struct {
		since int
		want  int
	}{{0, 10000}, {4, 9999}, {10003, 0}} {
		if row.since != 0 {
			v := time.Date(2026, 1, 1, 0, 0, row.since, 0, time.UTC)
			p.since = &v
		} else {
			p.since = nil
		}
		impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
			got, err := r.count(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			if got != row.want {
				t.Fatalf("since %d total=%d want %d", row.since, got, row.want)
			}
		})
	}
	p.since = nil
	p.who = searchItemsAuthor
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		got, err := r.count(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if got != 10001 {
			t.Fatalf("author count=%d want capped sentinel10001", got)
		}
	})
	// Exercise the actual HTTP cap and count=none on the same built source.
	handler, _, _ := newTestServer(t, testServerOptions{store: db, impactSearch: true})
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		for _, count := range []string{"capped", "none"} {
			rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+url.Values{"q": {"pangolin"}, "kind": {"message"}, "count": {count}, "keywords_only": {"true"}}.Encode(), nil, "alice")
			if rec.Code != 200 {
				t.Fatalf("count: %d %s", rec.Code, rec.Body.String())
			}
			resp := decodeBody[model.SearchResponse](t, rec)
			if count == "capped" && (counted(resp.Total) != contracts.SearchCountCap || !resp.TotalCapped) {
				t.Fatalf("cap answer: %+v", resp)
			}
			if count == "none" && (resp.Total != nil || resp.Reachable != nil || resp.TotalCapped) {
				t.Fatalf("none answer: %+v", resp)
			}
		}
	}
}

func TestImpactMaterializerMeasuresBuildAndRollsBackEveryKind(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	statements := []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "aurora tidewater"),
		insertSearchComment("00000000-0000-4000-8005-000000000001", "aurora tidewater"),
		insertSearchAsk("00000000-0000-4000-8005-000000000002", "aurora tidewater"),
		insertSearchMessage("00000000-0000-4000-8005-000000000003", "aurora tidewater")}
	statements = append(statements, insertSearchDocument("00000000-0000-4000-8005-000000000004", "", "notes", "notes.md", "aurora tidewater")...)
	searchItemsCommit(t, db, "seed every materializer kind", statements)
	impactRefill(t, db)
	report := impactBuild(t, db)
	if report.Stage != "impact-built" || report.Rows <= 0 || report.SourceItems < 6 || report.TableBytes <= 0 || report.IndexBytes <= 0 || report.ElapsedMS <= 0 {
		t.Fatalf("unmeasured build report: %+v", report)
	}
	var wrong int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from o5_impact_postings p join search_items s on s.kind=p.kind and s.id=p.item where p.impact is distinct from public.o5_impact(s.search,p.lexeme)`).Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	if wrong != 0 {
		t.Fatalf("%d built impacts differ from authoritative function", wrong)
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: db, impactSearch: true})
	response := runSearchForLogin(t, handler, "alice", url.Values{"q": {"aurora tidewater"}, "keywords_only": {"true"}})
	var gotKinds []string
	for _, hit := range response.Results {
		gotKinds = append(gotKinds, hit.Kind)
	}
	slices.Sort(gotKinds)
	if !slices.Equal(gotKinds, []string{"ask", "comment", "document", "issue", "message"}) || counted(response.Total) != 5 {
		t.Fatalf("not every built kind reaches HTTP search: %+v", response)
	}
	fingerprint := func() string {
		var hash string
		if err := db.Pool.QueryRow(t.Context(), `select md5(string_agg(row(lexeme,project_key,kind,impact,item)::text,',' order by kind,item,lexeme)) from o5_impact_postings`).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	before := fingerprint()
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	probes, err := store.ProbeImpactWrites(t.Context(), conn.Conn())
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	if !probes.Rollback || probes.SourceTextChanged || probes.Stage != "impact-write-probes" || len(probes.Kinds) != 5 {
		t.Fatalf("probe contract: %+v", probes)
	}
	for kind, probe := range probes.Kinds {
		if probe.Inserted < 1 || probe.Updated < 1 || probe.Deleted < 1 || probe.ElapsedMS <= 0 || probe.Lexemes < 2 {
			t.Fatalf("%s has no measured refresh: %+v", kind, probe)
		}
	}
	if after := fingerprint(); after != before {
		t.Fatalf("rollback changed postings: %s != %s", after, before)
	}
	encoded, err := json.Marshal(probes)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("actual rollback DML: %s", encoded)
	// A failed build cannot leave a successful-looking partial replacement.
	impactExec(t, db, `alter table o5_impact_postings add constraint impact_reject_all check (impact<0) not valid`)
	conn, err = db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.BuildImpactPostings(t.Context(), conn.Conn())
	conn.Release()
	if err == nil {
		t.Fatal("build reported success after its insert was refused")
	}
	if after := fingerprint(); after != before {
		t.Fatal("failed build published partial postings")
	}
}

// impactCancelAt passes every statement to its transaction and counts the posting
// and scoring batches by their markers. It cancels the walk's context just before
// the at-th statement of mark, so that statement meets a context ended after
// earlier batches of the walk actually ran and returned their rows.
type impactCancelAt struct {
	pgx.Tx
	mark   string
	at     int
	cancel context.CancelFunc
	seen   map[string]int
}

func (c *impactCancelAt) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	for _, mark := range []string{impactMarkPosting, impactMarkQueryBest} {
		if strings.HasPrefix(sql, mark) {
			c.seen[mark]++
		}
	}
	if c.cancel != nil && strings.HasPrefix(sql, c.mark) && c.seen[c.mark] == c.at {
		c.cancel()
	}
	return c.Tx.Query(ctx, sql, args...)
}

func TestImpactCancelledWalkReturnsNoPartialAnswer(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	// The threshold test's fixture: the opposing decoys keep the frontier sum above the
	// retained depth for several rounds, so the walk issues several posting and scoring batches.
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8009-' || lpad(n::text,12,'0'))::uuid, 'SRCH-1', $1::jsonb,
	    case when n <= 300 then repeat('aurora ',25) || 'tidewater'
	         when n <= 600 then 'aurora ' || repeat('tidewater ',25)
	         else repeat('aurora tidewater ',8) end
	  from generate_series(1,601) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactBuild(t, db)
	p := impactParameters("aurora tidewater")
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		counted := &impactCancelAt{Tx: tx, seen: map[string]int{}}
		whole, err := r.walk(t.Context(), counted, "SRCH", "message")
		if err != nil || len(whole) == 0 {
			t.Fatalf("uncancelled walk: %d candidates, %v", len(whole), err)
		}
		if counted.seen[impactMarkPosting] < 2 || counted.seen[impactMarkQueryBest] < 2 {
			t.Fatalf("the fixture's walk ran %d posting and %d scoring batches, want at least two of each to cancel between",
				counted.seen[impactMarkPosting], counted.seen[impactMarkQueryBest])
		}
	})
	for _, row := range []struct {
		name string
		mark string
	}{
		{"before the second posting batch", impactMarkPosting},
		{"before the second scoring batch", impactMarkQueryBest},
	} {
		impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cancelling := &impactCancelAt{Tx: tx, mark: row.mark, at: 2, cancel: cancel, seen: map[string]int{}}
			got, err := r.walk(ctx, cancelling, "SRCH", "message")
			if cancelling.seen[row.mark] != 2 {
				t.Fatalf("%s: the walk reached %d statements of its kind, want the cancel at the second", row.name, cancelling.seen[row.mark])
			}
			if row.mark == impactMarkQueryBest && cancelling.seen[impactMarkPosting] < 1 {
				t.Fatalf("%s: no posting batch ran before the scoring batches", row.name)
			}
			if got != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: cancelled walk answered %d candidates and error %v, want none and context.Canceled", row.name, len(got), err)
			}
		})
	}
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := r.walk(ctx, tx, "SRCH", "message")
		if err == nil || len(got) != 0 {
			t.Fatalf("cancelled exact walk returned partial success: %+v %v", got, err)
		}
	})
}

// A walk the request's bound ends answers 503 SEARCH_TIMEOUT through the real route,
// never a partial page: the postings are held, so the walk's posting batch waits and
// the bound, not the statement's own speed, ends it (endSearchStatementsAt says why).
func TestImpactWalkPastItsBoundAnswersSearchTimeout(t *testing.T) {
	// Not parallel: it writes the package variable searchStatementBound (endSearchStatementsAt).
	handler, db, deps := newTestServer(t, testServerOptions{impactSearch: true})
	issue := createInteractionIssue(t, handler, "TIMED", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
	settleHiddenRowsRig(t, db, deps, nil)
	impactBuild(t, db)
	const path, query = "/api/v1/search/results", "q=quillmotor&keywords_only=true"
	healthy := searchResponseOn(t, handler, path, query)
	if len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
		t.Fatalf("search before the bound was shortened = %+v, want the issue %s", healthy, issue.Key)
	}
	const bound = 100 * time.Millisecond
	endSearchStatementsAt(t, bound)
	release := holdLock(t, db, "lock table o5_impact_postings in access exclusive mode")
	ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), path, query))
	release()
	requireSearchTimedOut(t, ended, bound, issue.Key)
}

// The default scorer mode runs O2's statements and needs no prototype schema; the O5
// mode on a database without it fails each search rather than answering O2's rows.
func TestImpactModeSelectsTheScorerAndFailsClosedWithoutItsSchema(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	o2, _, deps := newTestServer(t, testServerOptions{store: database})
	issue := createInteractionIssue(t, o2, "MODE", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
	// O2 reads search_items, which the test's writes reach only once the worker's batches run.
	settleHiddenRowsRig(t, database, deps, nil)
	const query = "q=quillmotor&keywords_only=true"
	answered := searchResponseOn(t, o2, "/api/v1/search/results", query)
	if len(answered.Results) != 1 || answered.Results[0].ID != issue.Key {
		t.Fatalf("O2 search without the prototype schema = %+v, want the issue %s", answered, issue.Key)
	}
	o5, _, _ := newTestServer(t, testServerOptions{store: database, impactSearch: true})
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refused := dispatchRequest(t, o5, http.MethodGet, path+"?"+query, nil, "alice")
		if refused.Code != http.StatusInternalServerError || strings.Contains(refused.Body.String(), issue.Key) {
			t.Fatalf("O5 search of %s without the prototype schema answered %d %s, want 500 and no O2 rows", path, refused.Code, refused.Body.String())
		}
	}
}

// Lexemes holding a quote or a backslash take the same impact, list order and
// escaping on every path. Expected tf and saturation are written here from the
// vectors' own positions, not read back from the prototype's functions.
func TestImpactLexemesAreQuotedSortedAndExcludeNegation(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	const one, two, three = "00000000-0000-4000-800a-000000000001", "00000000-0000-4000-800a-000000000002", "00000000-0000-4000-800a-000000000003"
	searchItemsCommit(t, db, "seed the escaped-lexeme items", []searchItemsStatement{
		insertSearchMessage(one, "first"), insertSearchMessage(two, "second"), insertSearchMessage(three, "third"),
	})
	impactRefill(t, db)
	// No text configuration yields these lexemes, so the items' vectors are written as
	// tsvector input: '' is a quote and \\ a backslash inside a quoted lexeme.
	for id, vector := range map[string]string{
		one:   `'o''neil':1,3 'back\\slash':2 'plain':4`,
		two:   `'o''neil':1 'plain':2`,
		three: `'plain':1 'other':2`,
	} {
		impactExec(t, db, `update search_items set search = $2::tsvector where kind = 'message' and id = $1`, id, vector)
	}
	impactBuild(t, db)
	const quote, backslash = `o'neil`, `back\slash`
	saturation := func(tf, length float64) float64 {
		return tf * 2.2 / (tf + 1.2*(1-0.75+0.75*length/100))
	}
	for _, row := range []struct {
		word, query string
		tf          float64
	}{{quote, `'o''neil'`, 2}, {backslash, `'back\\slash'`, 1}} {
		var tf, impact, posted float64
		var length int
		if err := db.Pool.QueryRow(t.Context(), `select ts_rank_cd('{1,1,1,1}', s.search, $2::tsquery, 0)::float8, length(s.search),
		    public.o5_impact(s.search, $3), p.impact
		  from search_items s join o5_impact_postings p on p.kind = s.kind and p.item = s.id and p.lexeme = $3
		  where s.kind = 'message' and s.id = $1`, one, row.query, row.word).Scan(&tf, &length, &impact, &posted); err != nil {
			t.Fatalf("%q: %v", row.word, err)
		}
		want := saturation(row.tf, 3)
		if tf != row.tf || length != 3 || math.Abs(impact-want) > 1e-12 || math.Float64bits(posted) != math.Float64bits(impact) {
			t.Fatalf("%q: tf %v, length %d, impact %v, posting %v; want tf %v, length 3, impact %v and the posting equal to it",
				row.word, tf, length, impact, posted, row.tf, want)
		}
	}
	var got []string
	if err := db.Pool.QueryRow(t.Context(), `select public.o5_lexemes(websearch_to_tsquery('english','zebra "alpha beta" -gamma alpha'))`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"alpha", "beta", "zebra"}) {
		t.Fatalf("positive lexeme order: %v", got)
	}
	const tsq = `'zebra' & 'o''neil' <-> 'back\\slash' & !'excluded' & 'o''neil' & 'plain'`
	if err := db.Pool.QueryRow(t.Context(), `select public.o5_lexemes($1::tsquery)`, tsq).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{backslash, quote, "plain", "zebra"}) {
		t.Fatalf("escaped positive lexemes in C order: %q", got)
	}
	const matching = `'o''neil' & 'back\\slash' & 'plain'`
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	r := impactReadForQuery(impactParameters("unused"), matching, []string{backslash, quote, "plain"})
	for word, want := range map[string]int{quote: 2, backslash: 1, "plain": 3} {
		var count int
		if err := tx.QueryRow(t.Context(), r.rarestStatement(), append(append([]any(nil), r.args...), word)...).Scan(&count); err != nil {
			t.Fatalf("%q: %v", word, err)
		}
		if count != want {
			t.Fatalf("capped GIN count of %q = %d, want %d", word, count, want)
		}
	}
	if rarest, err := r.rarest(t.Context(), tx); err != nil || rarest != 1 {
		t.Fatalf("rarest capped count = %d, %v; want 1", rarest, err)
	}
	walked, err := r.walk(t.Context(), tx, "SRCH", "message")
	if err != nil {
		t.Fatal(err)
	}
	exhaustive, err := r.best(t.Context(), tx, "search_items s")
	if err != nil {
		t.Fatal(err)
	}
	impactSameCandidates(t, walked, exhaustive)
	if len(walked) != 1 || walked[0].id != one || math.Abs(walked[0].score-(saturation(1, 3)+saturation(2, 3)+saturation(1, 3))) > 1e-12 {
		t.Fatalf("escaped-lexeme walk = %+v, want %s alone scoring the three saturations", walked, one)
	}
}
