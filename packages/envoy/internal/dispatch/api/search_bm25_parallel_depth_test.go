package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestKeywordKindHelpersKeepEachHundredAndTheCappedTotal(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	ctx := t.Context()
	const count = 111
	seedExec(t, w.database, "ranked titles", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'KHLP-' || (1000+n), 'KHLP', 1000+n, 'Sextant calibration ' || n,
		       '{"kind":"user","id":"alice"}', 'L' || lpad(n::text,4,'0')
		from generate_series(1,$1::int) n`, count)
	seedExec(t, w.database, "documents", `
		insert into artifacts (issue_key,project_key,slug,name,kind,is_primary,created_by)
		select 'KHLP-' || (1000+n),'KHLP','spec','Sextant calibration ' || n,'doc',true,'{"kind":"user","id":"alice"}'
		from generate_series(1,$1::int) n`, count)
	seedExec(t, w.database, "document versions", `
		insert into artifact_versions (artifact_id,number,markdown,authors)
		select id,1,'The sextant needs calibration.','[]' from artifacts
		where project_key='KHLP' and split_part(issue_key, '-', 2)::int > 1000`)
	seedExec(t, w.database, "comments", `
		insert into comments (issue_key,author,body)
		select $1,'{"kind":"user","id":"alice"}','The sextant needs calibration ' || n || '.'
		from generate_series(1,$2::int) n`, w.issue, count)
	seedExec(t, w.database, "asks", `
		insert into asks (issue_key,author,question)
		select $1,'{"kind":"user","id":"alice"}','Which sextant needs calibration ' || n || '?'
		from generate_series(1,$2::int) n`, w.issue, count)
	seedSextantMessagesBySQL(t, w.database, w.issue, decidedSearchCountCap+1)
	awaitBackgroundWrites(t, w.served)
	drainSearchItems(t, ctx, w.database)
	warmKindHelpers(t, w.database)
	parameters := searchParameters{text: "sextant calibration", limit: searchMaxLimit, viewer: everyProjectViewer}
	tx, err := w.served.beginKeywordRead(ctx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	want, err := readBM25(ctx, tx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	helper := w.served.prepareSearchKindRead(ctx, parameters, time.Now().Add(time.Minute))
	defer helper.close()
	parameters.keywordHelpers = helper
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	got, err := readBM25(ctx, tx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if helper.opened != 2 {
		t.Fatalf("read opened %d helpers, want 2", helper.opened)
	}
	if !slices.Equal(got.lists, want.lists) || !slices.Equal(got.kinds, want.kinds) || !slices.Equal(got.ids, want.ids) || !slices.Equal(got.written, want.written) {
		t.Fatal("split changed the ordered lists")
	}
	for _, kind := range searchIndexedKinds {
		hits := 0
		for i, listed := range got.kinds {
			if listed == kind && got.lists[i] == searchListKeyword {
				hits++
			}
		}
		if hits != contracts.SearchKindDepth {
			t.Errorf("%s retained %d, want %d", kind, hits, contracts.SearchKindDepth)
		}
	}
	_ = tx.Rollback(ctx)
	w.served.deps.KeywordHelperConnections = 0
	wantPage := w.search(t, "depth-single")
	w.served.deps.KeywordHelperConnections = 2
	gotPage := w.search(t, "depth-split")
	requireSameKindPage(t, gotPage, wantPage)
	if !gotPage.TotalCapped || gotPage.Total != decidedSearchCountCap {
		t.Fatalf("count was not capped: %+v", gotPage)
	}
}

func TestKeywordHelpersLeaveOtherPathsOnTheirSingleStatement(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	ctx := withHeldViewer(t.Context(), everyProjectViewer)
	since := time.Now().Add(-time.Hour)
	engine := searchEngine{ranked: "sextant", nodes: 1}
	for _, row := range []struct {
		name   string
		change func(*searchParameters)
	}{
		{"builtin", func(p *searchParameters) { p.builtin = true }},
		{"narrow", func(p *searchParameters) { p.since = &since }},
		{"empty kind group", func(p *searchParameters) { p.kinds, _ = parseSearchKinds([]string{"comment", "ask"}) }},
		{"condition", func(p *searchParameters) { p.text = "sextant -missingword"; p.engine = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer, engine: &engine}
			row.change(&p)
			w.served.deps.KeywordHelperConnections = 0
			want, err := w.served.runKeywordSearch(ctx, p, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			w.served.deps.KeywordHelperConnections = 2
			trace := newSearchTrace()
			got, err := w.served.runKeywordSearch(withSearchTrace(ctx, trace), p, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			requireSameKindPage(t, got, want)
			if slices.ContainsFunc(trace.steps, func(s searchStep) bool { return s.Name == "bm25_helpers" }) {
				t.Fatalf("%s asked for helpers: %+v", row.name, trace.steps)
			}
		})
	}
	w.served.deps.KeywordHelperConnections = 2
	if got := w.served.prepareSearchKindRead(ctx, searchParameters{versions: &store.TextVersions{}, viewer: everyProjectViewer}, time.Now().Add(time.Minute)); got != nil {
		t.Fatal("a past-time search prepared helpers")
	}
}
