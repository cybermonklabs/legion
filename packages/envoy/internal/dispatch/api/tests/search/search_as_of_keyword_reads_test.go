//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	const boundBlocks = 4 * contracts.SearchKindDepth
	// The cut reads keyword versions, so this fixture needs no present-only index drain.
	started := time.Now()
	fixture := row709Fixture(t, "# Survey\n"+strings.Repeat("survey notes ", 600))
	t.Logf("row709 phase=fixture-total elapsed=%s", time.Since(started))
	database := fixture.Database
	started = time.Now()
	cut := cutReadsCutNow(t, database)
	t.Logf("row709 phase=cut-fill-vacuum elapsed=%s", time.Since(started))
	statements := &apitest.StatementCounter{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Tracer: statements, Embedder: fixture.Embedder,
	})
	defer api.ServerDetachedForTest(served).Wait()

	bind := func(sql string) string {
		t.Helper()
		bound, err := asof.Bind(sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	artifactReads := func(statement explaintest.Statement, scan []string, label string) (float64, float64) {
		t.Helper()
		began := time.Now()
		plan, _ := explainSearchSamplesWithTiming(t, database, statement, scan, "analyze, buffers", label, 1, 2, false, true)
		t.Logf("row709 phase=plan-total group=%q elapsed=%s", label, time.Since(began))
		tree := apitest.NewSearchPlanTree(t, plan)
		arms := map[int]struct{}{}
		for at, node := range tree.Nodes {
			if node.Relation != "document_search" {
				continue
			}
			for arm, input := at, at; tree.Nodes[arm].Parent >= 0 && tree.Nodes[arm].SubplanName == ""; arm, input = tree.Nodes[arm].Parent, arm {
				parent := tree.Nodes[tree.Nodes[arm].Parent].Type
				if parent == "Append" || parent == "Merge Append" {
					if tree.Nodes[arm].Type == "Subquery Scan" {
						arm = input
					}
					arms[arm] = struct{}{}
					break
				}
			}
		}
		var artifacts float64
		for arm := range arms {
			for _, at := range explaintest.Subtree(tree.Nodes, arm) {
				node := tree.Nodes[at]
				if node.Relation != "artifacts" {
					continue
				}
				own := node.SharedHitBlocks + node.SharedReadBlocks
				for _, child := range tree.Children[at] {
					node := tree.Nodes[child]
					if !strings.HasPrefix(node.SubplanName, "CTE ") {
						own -= node.SharedHitBlocks + node.SharedReadBlocks
					}
				}
				artifacts += own
			}
		}
		if artifacts == 0 {
			t.Fatalf("%s reads no document candidate artifacts, so the comparison is empty", label)
		}
		return artifacts, tree.Nodes[0].SharedHitBlocks + tree.Nodes[0].SharedReadBlocks
	}

	for _, search := range []struct {
		project  string
		kinds    []string
		comments bool
	}{
		{"", []string{"document"}, false},
		{"", []string{"document", "comment"}, true},
		{fixture.Project, []string{"document"}, false},
		{fixture.Project, []string{"document", "comment"}, true},
	} {
		t.Run(fmt.Sprintf("project=%s/kinds=%s", search.project, strings.Join(search.kinds, "+")), func(t *testing.T) {
			var oldKeyword explaintest.Statement
			var mainArtifacts, mainTotal, oldArtifacts, oldTotal float64
			for _, explicit := range []bool{false, true} {
				query := url.Values{"q": {"survey"}, "kind": search.kinds}
				if search.project != "" {
					query.Set("project", search.project)
				}
				if explicit {
					query.Set("keywords_only", "true")
				}
				target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
				live := searchStatementSent(t, statements, handler, target, cut.String(), "historical keyword statement",
					func(sql string) bool {
						return strings.Contains(sql, "ranked_page as") && strings.Contains(sql, "document_search")
					}, cutRoutedPageCheck(0))
				if !explicit {
					oldKeyword = explaintest.Statement{
						SQL:  bind(mainAt8853AsOfStatement(false, false, search.comments, cut.Time())),
						Args: slices.Clone(live.Args),
					}
					meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(apitest.QueryVector()), searchkit.SearchMeaningFloorForTest, fixture.Embedder.Identity())
					meaningArgs = append(meaningArgs, live.Args[8:]...)
					mainMeaning := explaintest.Statement{
						SQL:  bind(mainAt8853AsOfStatement(true, search.project != "", search.comments, cut.Time())),
						Args: meaningArgs,
					}
					mainArtifacts, mainTotal = artifactReads(mainMeaning, (*searchkit.SearchMeaningScanForTest), target+" frozen main full")
					oldArtifacts, oldTotal = artifactReads(oldKeyword, (*searchkit.SearchKeywordScanForTest), target+" frozen main keyword")
					if oldArtifacts <= mainArtifacts {
						t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
					}
				}
				began := time.Now()
				want := apitest.ReadStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), time.Minute))
				t.Logf("row709 phase=read-frozen-answer target=%q elapsed=%s", target, time.Since(began))
				began = time.Now()
				got := apitest.ReadStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), time.Minute))
				t.Logf("row709 phase=read-live-answer target=%q elapsed=%s", target, time.Since(began))
				if !slices.Equal(got.Rows, want.Rows) {
					t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer", target)
				}
				artifacts, total := artifactReads(live, (*searchkit.SearchKeywordScanForTest), target)
				artifactBound, totalBound := mainArtifacts, mainTotal
				if explicit {
					artifactBound, totalBound = oldArtifacts, oldTotal
				}
				totalBound += boundBlocks
				if artifacts > artifactBound {
					t.Errorf("%s reads %.0f artifact buffers, over its unchanged baseline %.0f", target, artifacts, artifactBound)
				}
				if total > totalBound {
					t.Errorf("%s reads %.0f total buffers, over %.0f, its baseline and %d for whether the reader may see each of the best %d documents", target, total, totalBound, boundBlocks, contracts.SearchKindDepth)
				}
			}
		})
	}
}

func row709Fixture(t *testing.T, markdown string) testserver.DocumentSearchFixture {
	t.Helper()
	logPhase := func(phase string, elapsed time.Duration) {
		t.Logf("row709 phase=%s elapsed=%s", phase, elapsed)
	}
	var stock testserver.DocumentSearchFixture
	var want []row709RelationState
	var fillDone time.Time
	began := time.Now()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "row709 full document search " + uuid.NewString(),
		Fill: func(ctx context.Context, database *store.Store) error {
			logPhase("open-template-store", time.Since(began))
			started := time.Now()
			stock = testserver.FillDocumentSearchFixture(t, database, markdown, logPhase)
			logPhase("build-stock-template", time.Since(started))
			started = time.Now()
			want = row709FixtureState(t, ctx, database, markdown)
			logPhase("compare-read-stock", time.Since(started))
			fillDone = time.Now()
			return nil
		},
	})
	if fillDone.IsZero() {
		t.Fatal("row709 did not build and read the fresh stock fixture")
	}
	logPhase("seal-restore-open-clone", time.Since(fillDone))

	changed, err := database.Pool.Exec(t.Context(), `
		update public.document_search d set search = ''::tsvector
		from public.artifacts a
		where a.id = d.artifact_id and a.project_key = 'DOCS' and a.slug = 'sheet-1'
		  and a.kind = 'doc' and d.search <> ''::tsvector`)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("plant one stale row709 document-search row: changed %d: %v", changed.RowsAffected(), err)
	}
	t.Log("planted one stale row709 document-search row for DOCS/sheet-1 in the clone")
	began = time.Now()
	got := row709FixtureState(t, t.Context(), database, markdown)
	logPhase("compare-read-clone", time.Since(began))
	if len(got) != len(want) {
		t.Fatalf("row709 clone has %d relations, stock has %d", len(got), len(want))
	}
	var rows int64
	for i, relation := range want {
		if got[i] != relation {
			t.Fatalf("row709 clone relation %s differs from stock: clone %+v; stock %+v", relation.name(), got[i], relation)
		}
		rows += relation.rows
	}
	t.Logf("row709 compared 2000 sheets and their full Markdown with stock: %d relations, %d rows and sequence states", len(want), rows)
	stock.Database = database
	return stock
}

type row709RelationState struct {
	schema, relation, kind string
	rows                   int64
	state                  string
}

func (r row709RelationState) name() string { return pgx.Identifier{r.schema, r.relation}.Sanitize() }

func row709FixtureState(t *testing.T, ctx context.Context, database *store.Store, markdown string) []row709RelationState {
	t.Helper()
	const sheets = 2000
	var artifacts, versions, expected int
	if err := database.Pool.QueryRow(ctx, `
		with sheets as (
			select a.id, a.slug from public.artifacts a
			where a.project_key = 'DOCS' and a.kind = 'doc' and a.slug like 'sheet-%'
		), versions as (
			select s.slug, v.number, v.markdown from sheets s
			join public.artifact_versions v on v.artifact_id = s.id
		)
		select (select count(*) from sheets), (select count(*) from versions),
		       (select count(*) from generate_series(1, $2::integer) as n
		        join versions v on v.slug = 'sheet-' || n and v.number = 1 and v.markdown = $1)`, markdown, sheets).
		Scan(&artifacts, &versions, &expected); err != nil {
		t.Fatalf("read the row709 full sheet seed: %v", err)
	}
	if artifacts != sheets || versions != sheets || expected != sheets {
		t.Fatalf("row709 requires %d sheets and versions with full Markdown: got %d artifacts, %d versions and %d matching versions", sheets, artifacts, versions, expected)
	}
	rows, err := database.Pool.Query(ctx, `
		select n.nspname::text, c.relname::text, c.relkind::text
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm', 'S') and c.relispopulated and c.relpersistence <> 't'
		  and left(n.nspname, 3) <> 'pg_' and n.nspname <> 'information_schema'
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatalf("list row709 fixture relations: %v", err)
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (row709RelationState, error) {
		var relation row709RelationState
		err := row.Scan(&relation.schema, &relation.relation, &relation.kind)
		return relation, err
	})
	if err != nil || len(relations) == 0 {
		t.Fatalf("read row709 fixture relations: %d relations: %v", len(relations), err)
	}
	for i := range relations {
		relation := &relations[i]
		if relation.kind == "S" {
			if err := database.Pool.QueryRow(ctx, `select 1, jsonb_build_array(last_value, is_called)::text from `+relation.name()).Scan(&relation.rows, &relation.state); err != nil {
				t.Fatalf("read row709 sequence %s: %v", relation.name(), err)
			}
			continue
		}
		// Both databases come from the same cluster and have the same column type IDs.
		err := database.Pool.QueryRow(ctx, `
			select count(*), encode(sha256(convert_to(coalesce(string_agg(digest, '' order by digest collate "C"), ''), 'UTF8')), 'hex')
			from (select encode(sha256(pg_catalog.record_send(fixture_row.*)), 'hex') as digest
			      from only `+relation.name()+` as fixture_row) as fixture_rows`).Scan(&relation.rows, &relation.state)
		if err != nil {
			t.Fatalf("read row709 relation %s: %v", relation.name(), err)
		}
	}
	return relations
}

const (
	mainAt8853AsOfVisibilityAuthor = `coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ({seen}::jsonb -> 'author')->>'kind', 'id', case when ({seen}::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(({seen}::jsonb -> 'author')->>'id') else ({seen}::jsonb -> 'author')->>'id' end), false)`
	mainAt8853AsOfHiddenAuthor = `coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ({seen}::jsonb -> 'author')->>'kind', 'id', case when ({seen}::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(({seen}::jsonb -> 'author')->>'id') else ({seen}::jsonb -> 'author')->>'id' end), false)`
	mainAt8853AsOfOpenerKeyword = `
with q as (select websearch_to_tsquery('english', $1) as tsq,
         $4::text as term, $9::text[] as own_keys,
         $10::text as status_filter, $11::text as author_filter, $12::timestamptz as updated_since,
         $14::jsonb as viewer),
`
	mainAt8853AsOfOpenerMeaning = `
with q as not materialized (select websearch_to_tsquery('english', $1) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer),
`
	mainAt8853AsOfTextVersions = `text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(ts_filter(v.search, '{a}') || setweight((select a.search from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version), 'C'), v.search)
             else v.search
        end as search,
        case v.kind
          when 'comment' then (select c.deleted_at from public.comments c
                                where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
          when 'message' then (select m.deleted_at from public.messages m
                                where m.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search
   from public.search_text_versions v
  where v.started_at <= '{cut}'::timestamptz
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= '{cut}'::timestamptz)),
`
	mainAt8853AsOfTextMatchedRanksFirst = `text_matched as materialized (
  select v.kind, v.id, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T'{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
),
`
	mainAt8853AsOfPostsRanksFirst = `text_standing as materialized (
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'comment' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.comments d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
  union all
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'ask' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
  union all
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'message' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.messages d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
),
text_bounds as materialized (
  select 'comment' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'comment' order by w.r desc offset 0) s
              where /* visibility predicate: comment */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
  union all
  select 'ask' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'ask' order by w.r desc offset 0) s
              where /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
  union all
  select 'message' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'message' order by w.r desc offset 0) s
              where /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
),
text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
),
text_posts as materialized (
  select w.kind, c.id, c.issue_key, c.artifact_id, c.created_at, w.r
    from text_candidates w
    join public.comments c on c.id = w.id
   where w.kind = 'comment'
  union all
  select w.kind, k.id, k.issue_key, k.artifact_id, k.created_at, w.r
    from text_candidates w
    join public.asks k on k.id = w.id
   where w.kind = 'ask'
  union all
  select w.kind, m.id, m.issue_key, null::uuid, m.created_at, w.r
    from text_candidates w
    join public.messages m on m.id = w.id
   where w.kind = 'message'
),
`
	mainAt8853AsOfTextIssues = `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
`
	mainAt8853AsOfKeywordDocument = `
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null) and v.created_at <= '{cut}'::timestamptz
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, n.search from artifact_versions n
                         where n.artifact_id = a.id and n.markdown is not null
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > '{cut}'::timestamptz and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)`
	mainAt8853AsOfKeywordCommentRanksFirst = `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key where c.kind = 'comment'`
	mainAt8853AsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`
	mainAt8853AsOfMeaningProjects = `meaning_projects as materialized (select p.key from projects p),
`
	mainAt8853AsOfKeywordColumns = `
) keyword_arms(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)`
	mainAt8853AsOfMeaningDocument = `meaning_document_candidates as (
  with meaning_document_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) as item, e.distance,
                 case when (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) not in (
                   select hidden_document.id from public.artifacts hidden_document
                     join graph_nodes item_node on item_node.id = hidden_document.ref_key
                    where item_node.kind = 'artifact' and /* visibility predicate: artifact */item_node.visibility <> 'project'
                      and not /* visibility predicate: artifact */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) then (select jsonb_build_object('issue_key', a.issue_key, 'owner_project', a.owner_project, 'owner_slug', a.slug, 'owner_name', a.name,
                   'created_at', v.created_at)
                from (
                  with document_row as materialized (
                    select a.id, a.issue_key, a.slug, a.name, p.key as owner_project
                      from artifacts a
                      left join artifact_deletions ad on ad.artifact_id = a.id
                      join meaning_projects p on p.key = a.project_key, q
                     where a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) and a.kind = 'doc' and ad.deleted_at is null
                       and a.ref_key not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'artifact' and /* visibility predicate: artifact */item_node.visibility <> 'project'
                      and not /* visibility predicate: artifact */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = a.issue_key) = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
                  )
                  select * from document_row
                ) a
                join lateral (select v.number, v.created_at from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
               where v.created_at <= '{cut}'::timestamptz
     and (q.updated_since is null or v.created_at >= q.updated_since)
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'document_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk}
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_document_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_document_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers,
         w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_document_walk w
    left join meaning_document_issues i on i.key = w.kept->>'issue_key'
),
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_document_candidates where 1 - distance >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfMeaningComment = `meaning_comment_candidates as (
  with meaning_comment_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'comment' and /* visibility predicate: comment */item_node.visibility <> 'project'
                      and not /* visibility predicate: comment */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) then (select jsonb_build_object('issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'anchor', c.anchor, 'owner_project', c.owner_project,
                   'owner_slug', c.owner_slug, 'owner_name', c.owner_name, 'created_at', c.created_at)
                from (
                  with comment_row as materialized (
                    select c.id, c.body, c.issue_key, c.artifact_id, c.anchor, c.created_at
                      from public.comments c
                      cross join lateral (select coalesce(bool_or(r.type in ('comment.created', 'comment.answered') and r.created_at <= '{cut}'::timestamptz), false) as created,
                         coalesce(bool_and(r.created_at <= '{cut}'::timestamptz) and bool_or(r.type in ('comment.created', 'comment.answered')), false) as unchanged
                    from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r) s, q
                     where c.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and c.deleted_at is null and s.created
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (case when q.updated_since is null or c.created_at >= q.updated_since then true
               else coalesce((case when s.unchanged then c.edited_at else (select x.edited_at from comments x where x.id = c.id) end), c.created_at) >= q.updated_since end)
                  ),
                  comment_owner as materialized (
                    select c.*,
                           p.key as owner_project, a.slug as owner_slug, a.name as owner_name
                      from comment_row c
                      left join lateral (
                        select present_issue.key, present_issue.project_key, present_issue.status, present_issue.updated_at
                          from public.issues present_issue
                         where present_issue.key = c.issue_key and ($2 <> '' or (select q.status_filter from q) <> '' or not (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)))
                        offset 0
                      ) present_issue on true
                      left join artifacts a on a.id = c.artifact_id
                      left join meaning_projects p on p.key = a.project_key, q
                     where true and ($2 = '' or coalesce(present_issue.project_key, p.key) = $2) and /* access test */ (nullif((case when (c.issue_key is not null or p.key is not null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(present_issue.project_key, p.key))), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.status_filter = '' or (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) = q.status_filter)
                  )
                  select * from comment_owner
                ) c
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'comment' and n.id = c.id::text and n.started_at <= '{cut}'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = c.body
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'comment_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk}
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_comment_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_comment_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         w.kept->'anchor' as anchor, w.item as id, w.window_id, w.covers, w.kept->>'owner_project' as owner_project,
         w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_comment_walk w
    left join meaning_comment_issues i on i.key = w.kept->>'issue_key'
),
meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_comment_candidates where 1 - distance >= $10
   order by meaning_comment_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfKindsTail = `
) arms where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ({seen}::jsonb - 'author'::text), false) else ` + mainAt8853AsOfVisibilityAuthor + ` end)
		from graph_nodes visible_node where visible_node.kind = (case case arms.kind when 'document' then 'artifact' else arms.kind end when 'lens_block' then 'block' else case arms.kind when 'document' then 'artifact' else arms.kind end end) and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true))
),
`
	mainAt8853AsOfRankedKeyword = `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
`
	mainAt8853AsOfRankedMeaning = `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
`
	mainAt8853AsOfLegsAndFused = `legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
`
	mainAt8853AsOfTotalsKeyword = `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
`
	mainAt8853AsOfTotalsMeaning = `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
`
	mainAt8853AsOfPage = `ranked_page as (
  select l.*, f.score, f.own_lead
    from {page legs} l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
),
page as (
  select r.kind, r.issue_key,
         case r.kind when 'ask' then shown_ask.owner_artifact_id else r.owner_artifact_id end as owner_artifact_id,
         case r.kind when 'ask' then shown_ask.artifact_id when 'comment' then shown_comment.artifact_id else r.artifact_id end as artifact_id,
         r.id, case r.kind when 'ask' then shown_ask.block_id else r.block_id end as block_id, r.covers,
         r.issue_title, r.issue_status,
         case r.kind when 'ask' then shown_ask.owner_project else r.owner_project end as owner_project,
         case r.kind when 'ask' then shown_ask.owner_slug else r.owner_slug end as owner_slug,
         case r.kind when 'ask' then shown_ask.owner_name else r.owner_name end as owner_name,
         r.updated_at, r.score, r.own_lead
    from ranked_page r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)) as artifact_id,
             case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name
        from asks k
        left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
        left join projects p on p.key = a.project_key
       where r.kind = 'ask' and k.id = (case when r.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (r.id)::uuid end)
      offset 0
    ) shown_ask on true
    left join lateral (
      select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id
        from comments c
       where r.kind = 'comment' and c.id = (case when r.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (r.id)::uuid end)
      offset 0
    ) shown_comment on true
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces, null::text, null::text, t.capped
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, case when k.node_kind is null then k.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end) from asks k where k.id = r.id::uuid)
      else (select tv.body from text_versions tv where tv.kind = r.kind and tv.id = r.id)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, 4000)) as text,
           source_start.window_start
  ) src on true
  left join lateral (select r.id as id) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select (with answer as (select case when origin_ask.node_kind is null then origin_ask.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end as value),
	options as (
	  select value, ord from jsonb_array_elements(case when jsonb_typeof(origin_ask.options) = 'array' then origin_ask.options else '[]'::jsonb end) with ordinality as o(value, ord)
	), selected as (
	  select s.value, row_number() over (order by s.ord) as ord
	  from answer, jsonb_array_elements_text(case when jsonb_typeof(answer.value->'selected') = 'array' then answer.value->'selected' else '[]'::jsonb end) with ordinality as s(value, ord)
	  where s.value is not null
	), pieces as (
	  select 0 as section, 0::bigint as n, 0 as part, origin_ask.question as value
	  union all select 1, 0, 0, ' '
	  union all select 2, ord, 0, case when ord > 1 then ' ' else '' end from options
	  union all select 2, ord, 1, value->>'label' from options
	  union all select 2, ord, 2, case when value->>'label' is not null and value->>'description' is not null then ' ' else '' end from options
	  union all select 2, ord, 3, value->>'description' from options
	  union all select 3, 0, 0, ' '
	  union all select 4, 0, 0, coalesce(value->>'text', '') from answer
	  union all select 5, 0, 0, ' '
	  union all select 6, ord, 0, case when ord > 1 then ' ' else '' end from selected
	  union all select 6, ord, 1, value from selected
	)
	select array_agg(value order by section, n, part) from pieces where value is not null) from asks origin_ask where origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)) end as pieces
     where {origin trees}::boolean
       and r.kind not in ('comment', 'message')
       and strpos(src.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or {origin cut}::timestamptz is null then true
                else not exists (select a.id
	from unnest(array[origin_hit.id]::text[]) as a(id)
	left join lateral (
		select ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= {origin cut}::timestamptz
		order by ev.id desc limit 1
	) s on true
	left join lateral (
		select ev.type, ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at > {origin cut}::timestamptz
		order by ev.id limit 1
	) n on true
	left join public.asks r on n.type is null and s.payload is not null
		and r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
	where case
		when s.payload is null then false
		when n.type is null then r.id is not null and ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (r.question, (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements(r.options) with ordinality o), r.multiple, r.urgency))
		when n.type = 'ask.edited' and n.payload->'previous' ? 'question' then ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from ((n.payload->'previous'->>'question'), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case when jsonb_typeof(n.payload->'previous'->'options') = 'array' then n.payload->'previous'->'options' else (case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end) end)) with ordinality o), coalesce((n.payload->'previous'->>'multiple')::boolean, coalesce((s.payload->>'multiple')::boolean, false)), coalesce(n.payload->'previous'->>'urgency', coalesce(s.payload->>'urgency', 'med'))))
		else ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (coalesce(n.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(n.payload->'options') when 'array' then n.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((n.payload->>'multiple')::boolean, false), coalesce(n.payload->>'urgency', 'med')))
	end) end
  ) origin on true

  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ({seen}::jsonb - 'author'::text), false) else ` + mainAt8853AsOfVisibilityAuthor + ` end)
		from graph_nodes visible_node where visible_node.kind = (case case r.kind when 'document' then 'block' else r.kind || '_block' end when 'lens_block' then 'block' else case r.kind when 'document' then 'block' else r.kind || '_block' end end) and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true))
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`
)

// mainAt8853AsOfStatement is main's statement of a search at a past time of documents, or of
// documents and comments.
func mainAt8853AsOfStatement(meaning, scoped, comments bool, cut time.Time) string {
	left, keyword := "'issue', 'comment', 'ask', 'message'", mainAt8853AsOfKeywordDocument
	walks, union := mainAt8853AsOfMeaningDocument, "\n  union all select * from meaning_document"
	if comments {
		left = "'issue', 'ask', 'message'"
		keyword += "\n  union all" + mainAt8853AsOfKeywordCommentRanksFirst
		walks += mainAt8853AsOfMeaningComment
		union += "\n  union all select * from meaning_comment"
	}
	keyword = "select * from (" + keyword + mainAt8853AsOfKeywordColumns
	if comments {
		keyword = "select * from (" + keyword + ") kept\n  union all\n" + mainAt8853AsOfBoundedTail
	}
	versions := mainAt8853AsOfTextVersions + strings.ReplaceAll(mainAt8853AsOfTextMatchedRanksFirst, "{kinds}", " and not (v.kind in ("+left+"))") +
		mainAt8853AsOfPostsRanksFirst + mainAt8853AsOfTextIssues
	seen, statement := 13, mainAt8853AsOfOpenerKeyword+versions+"kinds as (select * from ("+keyword+mainAt8853AsOfKindsTail+
		mainAt8853AsOfRankedKeyword+mainAt8853AsOfLegsAndFused+mainAt8853AsOfTotalsKeyword+
		strings.Replace(mainAt8853AsOfPage, "{page legs}", "legs", 1)
	if meaning {
		walk := ""
		if scoped {
			walk = " and x.project_key = $2"
		}
		seen, statement = 16, mainAt8853AsOfOpenerMeaning+versions+mainAt8853AsOfMeaningProjects+strings.ReplaceAll(walks, "{walk}", walk)+
			"kinds as (select * from ("+keyword+union+mainAt8853AsOfKindsTail+
			mainAt8853AsOfRankedMeaning+mainAt8853AsOfLegsAndFused+mainAt8853AsOfTotalsMeaning+
			strings.Replace(mainAt8853AsOfPage, "{page legs}", "legs_unique", 1)
	}
	return strings.NewReplacer(
		"'{cut}'", "'"+cut.UTC().Truncate(time.Microsecond).Format("2006-01-02T15:04:05.000000Z07:00")+"'",
		"{seen}", fmt.Sprintf("$%d", seen),
		"{origin trees}", fmt.Sprintf("$%d", seen+2),
		"{origin cut}", fmt.Sprintf("$%d", seen+3),
		"\n) arms where ", "\n) arms where not (kind in ("+left+")) and ",
	).Replace(statement)
}
