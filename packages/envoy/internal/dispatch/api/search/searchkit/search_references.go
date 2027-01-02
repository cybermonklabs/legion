package searchkit

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const SearchShapeReferences = "references"

func (p SearchParameters) onlyKey(keys []string) string {
	if p.Versions != nil || p.KeywordsOnly || p.Kinds == searchIssuesAlone || len(keys) != 1 ||
		!strings.EqualFold(strings.TrimSpace(p.Text), keys[0]) {
		return ""
	}
	return keys[0]
}

func readsReferences(ctx context.Context, tx pgx.Tx, parameters SearchParameters) (readable bool, err error) {
	keys, _ := searchKeyForms(parameters.Text)
	key := parameters.onlyKey(keys)
	if key == "" {
		return false, nil
	}
	project, _, _ := strings.Cut(key, "-")
	err = tx.QueryRow(ctx, searchKeyProjectReadableSQL, []string{project}, access.VisibilityArgument(parameters.Viewer)).Scan(&readable)
	return readable, err
}

var searchReferencesScan = []string{
	searchClientConnectionCheck,
	`set local plan_cache_mode = force_generic_plan`,
}

var searchReferencesParams = searchBM25Params{status: 3, author: 4, since: 5, until: 6, seen: 7, viewer: 8}

const (
	searchReferencesKey   = "$1"
	searchReferencesKinds = "$9::text[]"
	searchReferencesLinks = "$10"
)

type searchReferencesStatements struct{ issue, items string }

var searchReferencesByScope = [...]func() searchReferencesStatements{
	searchOneProject:      sync.OnceValue(func() searchReferencesStatements { return searchReferencesIn(searchOneProject) }),
	searchSeveralProjects: sync.OnceValue(func() searchReferencesStatements { return searchReferencesIn(searchSeveralProjects) }),
}

func searchReferencesIn(projects searchProjectScope) searchReferencesStatements {
	seen, viewer := searchParam(searchReferencesParams.seen), searchParam(searchReferencesParams.viewer)
	filters := searchBM25FiltersOn(projects, 0, searchReferencesParams, "")
	return searchReferencesStatements{
		issue: `
select ` + searchKeyProjectReadable("array["+access.KeyProjectSQL(searchReferencesKey)+"]", viewer) + `,
       (select coalesce(s.kind = any(` + searchReferencesKinds + `)` + filters + `, false)
          from (select 'issue' as kind, i.key as id, i.key as issue_key, i.created_by as author, i.created_at as written_at,
                       'issue' as node_kind, i.key as node_id
                  from issues i
                 where i.key = ` + searchReferencesKey + ` and ` + access.ProjectClause("i.project_key", viewer) + `
                   and ` + refs.VisibleKind("issue", "i.key", seen) + `) s)`,
		items: refs.ReferencingItems(searchReferencesKey, seen, searchReferencesLinks) + `,
		referencing (kind, id, referenced_at) as (
			select case r.kind when 'artifact' then 'document' else r.kind end, r.id, r.referenced_at from referencing_items r
		)
select s.kind, s.id
  from (select * from referencing where kind = any(` + searchReferencesKinds + `) order by referenced_at desc, kind, id offset 0) r
  cross join lateral (
    select s.kind, s.id from search_items s where s.kind = r.kind and s.id = r.id` + filters + `
    offset 0) s
 order by r.referenced_at desc, r.kind, r.id
 limit ` + strconv.Itoa(searchTotalCap+1),
	}
}

type searchReference struct{ Kind, ID string }

func (s *Server) searchReferences(ctx context.Context, parameters SearchParameters, key string, step *searchStepClock) (response displaymodel.SearchResponse, answered bool, err error) {
	started, bound := time.Now(), s.StatementBound()
	defer func() {
		if err != nil {
			err = SearchFailed(ctx, SearchEndedAt(err, bound))
		}
	}()
	reads, viewer, err := s.openSnapshot(ctx, s.SearchReads(parameters).within(bound), searchReferencesScan...)
	if err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	defer reads.end(ctx)
	parameters.Viewer = viewer
	kinds := parameters.Kinds.ranked()
	if parameters.Kinds == 0 {
		kinds = SearchIndexedKinds[:]
	}
	statements := searchReferencesByScope[parameters.projectScope()]()
	arguments := []any{key, parameters.projectArgument(), parameters.Status, parameters.Author, parameters.Since, parameters.Until,
		refs.VisibilityArg(parameters.Who), access.VisibilityArgument(viewer), kinds}
	var readable bool
	var issueListed *bool
	stop := core.AuthTimeOf(ctx).Span()
	err = reads.QueryRow(ctx, statements.issue, arguments...).Scan(&readable, &issueListed)
	stop()
	if err != nil || !readable {
		return displaymodel.SearchResponse{}, false, err
	}
	parameters.noteShape(ctx, SearchShapeReferences)
	trace := SearchTraceOf(ctx)
	project, _, _ := strings.Cut(key, "-")
	trace.noteKeyProjects([]string{project})
	var listed []searchReference
	if issueListed != nil {
		step.end(core.SearchOutcomeOK)
		*step = trace.start(searchStepReferences)
		if *issueListed {
			listed = append(listed, searchReference{Kind: SearchIndexedKinds[searchIssueKind], ID: key})
		}
		rows, err := reads.Query(ctx, statements.items, append(arguments, pmdoc.LinkKinds())...)
		if err != nil {
			return displaymodel.SearchResponse{}, false, err
		}
		if listed, err = pgx.AppendRows(listed, rows, pgx.RowToStructByPos[searchReference]); err != nil {
			return displaymodel.SearchResponse{}, false, err
		}
	}
	if response, err = readReferencesPage(ctx, reads, parameters, key, listed); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, true, nil
}

func readReferencesPage(ctx context.Context, reads searchReads, parameters SearchParameters, key string, listed []searchReference) (displaymodel.SearchResponse, error) {
	total := min(len(listed), searchTotalCap)
	response := displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.Limit, Offset: parameters.Offset}
	from := min(parameters.Offset, total)
	page := listed[from:min(from+parameters.Limit, total)]
	if len(page) > 0 {
		kinds, ids, ranks := make([]string, len(page)), make([]string, len(page)), make([]float64, len(page))
		for index, item := range page {
			kinds[index], ids[index] = item.Kind, item.ID
			ranks[index] = 1 / float64(searchFusionK+from+index+1)
			if item == (searchReference{Kind: SearchIndexedKinds[searchIssueKind], ID: key}) {
				ranks[index] = searchOwnKeyLead + 0.5
			}
		}
		arguments := []any{parameters.Text, "", len(page), parameters.queryReading().FirstTerm(), headlineOptions, 0,
			kinds, ids, []string{}, "", "", nil, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer)}
		rows, err := reads.Query(ctx, searchReferencesPage, append(appendSearchOrigins(ctx, arguments, parameters.Trees), ranks)...)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		defer rows.Close()
		if response, err = scanSearchRows(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees); err != nil {
			return displaymodel.SearchResponse{}, err
		}
	}
	response.Total, response.Reachable, response.TotalCapped = total, total, len(listed) > total
	return response, nil
}

var searchReferencesPage = searchQOpenerIn(9, searchSince, false, searchOneProject) + `keyword_top as (
  select '` + searchListKeyword + `' as list, t.kind, t.id, null::timestamptz as written_at, t.rank as r
    from unnest($7::text[], $8::text[], $` + strconv.Itoa(searchSeenParam+4) + `::float8[]) as t(kind, id, rank)
),
` + searchKindsCTE(searchBM25Legs(searchOneProject, searchSince, 0), "", "", searchSeenParam) + `legs_unique as (
  select * from kinds
),
fused as (
  select kind, id, false as own_lead, r as score, null::text as passage_id, null::float8 as passage_score from kinds
),
totals as (
  select 0::bigint as total, 0::bigint as reachable, false as capped
),
` + searchPresentPageAndTail(searchSeenParam, false)
