package searchkit

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchIssuesAlone = SearchNoKind &^ (1 << searchIssueKind)

const SearchShapeIssueKey = "issue-key"

var searchSpacedKeyDashesPattern = regexp.MustCompile(`\s+-[-\s]*`)

var searchKeyProjectReadableSQL = `select ` + searchKeyProjectReadable("$1::text[]", "$2")

func searchKeyProjectReadable(projects, viewer string) string {
	return `exists (select from public.projects p
	where p.key = any(` + projects + `) and ` + access.ProjectClause("p.key", viewer) + `)`
}

func searchAsOfIssueKeyQuery(versions store.TextVersions) string {
	return searchQOpener(9, false) + "text_versions as not materialized " + versions.SQLForQuery(searchAsOfWordsRead) + `,
text_matched as (
  select ''::text as kind, ''::text as id, 0::real as r where false
),
` + searchQueryBodyReading(searchAsOfKeywordLegs(searchAsOfLiteral(versions), false, searchIssuesAlone), searchFusedSQL,
		searchIssuesAlone.exclusion(), searchAsOfTexts, searchAsOfShown, searchSeenParam)
}

func (p SearchParameters) issueKeyStatement(ctx context.Context) (statement string, arguments []any) {
	arguments = searchQueryArguments(ctx, p)
	if p.Versions != nil {
		return searchAsOfIssueKeyQuery(*p.Versions), arguments
	}
	return p.keywordStatement(), searchBM25StatementArguments(arguments, searchBM25Read{matched: new(int64)}, false)
}

func (s *Server) searchIssueKey(ctx context.Context, parameters SearchParameters, keys []string) (response displaymodel.SearchResponse, answered bool, err error) {
	if len(keys) == 0 || parameters.Kinds != searchIssuesAlone {
		return displaymodel.SearchResponse{}, false, nil
	}
	bound := s.StatementBound()
	response, answered, err = s.readIssueKey(ctx, parameters, keys, bound)
	if err != nil {
		return displaymodel.SearchResponse{}, false, SearchFailed(ctx, SearchEndedAt(err, bound))
	}
	return response, answered, nil
}

func (s *Server) readIssueKey(ctx context.Context, parameters SearchParameters, keys []string, bound time.Duration) (response displaymodel.SearchResponse, answered bool, err error) {
	started := time.Now()
	deadline := parameters.boundClock().Now().Add(bound)
	if !parameters.Deadline.IsZero() && parameters.Deadline.Before(deadline) {
		deadline = parameters.Deadline
	}
	if err := searchWithinBound(ctx, parameters, deadline); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	tx, err := s.BeginSearchScan(ctx, searchKeywordScan, deadline.Sub(parameters.boundClock().Now()))
	if err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	projects := make([]string, len(keys))
	for index, key := range keys {
		projects[index], _, _ = strings.Cut(key, "-")
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	var readable bool
	stop := core.AuthTimeOf(ctx).Span()
	err = tx.QueryRow(ctx, searchKeyProjectReadableSQL, projects, access.VisibilityArgument(parameters.Viewer)).Scan(&readable)
	stop()
	if err != nil || !readable {
		return displaymodel.SearchResponse{}, false, err
	}
	parameters.noteShape(ctx, SearchShapeIssueKey)
	SearchTraceOf(ctx).noteKeyProjects(projects)
	parameters.ownKeys = keys
	parameters.Text = searchSpacedKeyDashesPattern.ReplaceAllString(parameters.Text, "-")
	statement, arguments := parameters.issueKeyStatement(ctx)
	if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	defer rows.Close()
	page, err := scanSearchPage(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees, parameters.rerank)
	if err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	response = page.SearchResponse
	response.Total, response.TotalCapped = response.Reachable, false
	response.TookMS = time.Since(started).Milliseconds()
	return response, true, nil
}
