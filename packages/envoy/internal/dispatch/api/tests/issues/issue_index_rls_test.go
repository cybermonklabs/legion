//go:build testhooks

package issues_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestRequestStatementsSearchIssuesByIndexUnderRLS(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{
		`set local enable_seqscan = off`,
		`select set_config('dispatch.viewer_sees', 'SRCH', true), set_config('dispatch.viewer_open', 'true', true)`,
		`set local role ` + store.RequestRole,
	} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	unsearched := func(name, statement string, arguments ...any) []string {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (format json) `+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		return explaintest.ScansWithoutIndexCondOf(t, explaintest.OnePlan(t, raw), "issues")
	}

	viewer := model.Viewer{Person: "alice", Open: true, Sees: []string{"SRCH"}}
	words := []string{"astrolabe"}
	seen, sees := refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)
	picked := core.RelatedTermsForTest{TSQuery: "'astrolabe'", Terms: []core.RelatedTermForTest{{Lexeme: "astrolabe", Surface: "astrolabe", IDF: 2.5}}}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	matches := *core.NewRelatedMatchesForTest(core.RelatedMatchesFieldsForTest{Kinds: []string{"issue"}, Ids: []string{"SRCH-1"}, WrittenAt: []time.Time{day}, Ranks: []float64{1}})
	related := append(append([]any{
		picked.TSQuery, "SRCH", core.SuggestionSearchDepthForTest, "astrolabe", core.HeadlineOptionsForTest, 0, contracts.SearchKindDepth, core.SearchFusionKForTest,
	}, core.RelatedMatchesArgumentsForTest(matches)...), testserver.DocumentSearchSeen()...)
	search := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "astrolabe", Project: "SRCH", Limit: core.SearchDefaultLimitForTest, Viewer: viewer})
	engine, err := core.ReadSearchEngineForTest(ctx, database.Pool, (*core.SearchParametersTextForTest(&search)))
	if err != nil {
		t.Fatalf("read the query's words: %v", err)
	}
	matched, matchedNames := core.SearchParametersBm25ReadForTest(search, core.SearchBM25NarrowForTest)
	everywhere := search
	(*core.SearchParametersProjectForTest(&everywhere)) = ""
	identity := (&apitest.FakeEmbedder{}).Identity()
	for _, read := range []struct {
		name, statement string
		arguments       []any
	}{
		{"a search's match of its words", matched, core.SearchBM25ReadArgumentsForTest(search, engine, matchedNames)},
		{"a search by its words", core.SearchStatementsKeywordForTest(core.SearchParametersStatementsForTest(search)), testserver.PresentKeywordArguments(t, ctx, database, search)},
		{"a search by meaning in a project", core.SearchStatementsMeaningScopedForTest(core.SearchParametersStatementsForTest(search)), testserver.PresentMeaningArguments(t, ctx, database, search, apitest.QueryVector(), identity)},
		{"a search by meaning in every project", core.SearchStatementsMeaningEveryForTest(core.SearchParametersStatementsForTest(search)), testserver.PresentMeaningArguments(t, ctx, database, everywhere, apitest.QueryVector(), identity)},
		{"the near-copy score of an issue create", core.DuplicateScoreQueryForTest, []any{"SRCH", words, []string{"2.5"}, []string{}, "0.5", "Astrolabe", seen, sees}},
		{"the near-copy comparison of a short text", core.DuplicateEqualLexemesQueryForTest, []any{"SRCH", "Astrolabe", "", []string{}, seen, sees}},
		{"the counts of a text's words by the kept totals", core.RelatedTermSetSQLForTest, []any{words, "SRCH", "SRCH-1", (*string)(nil)}},
		{"the counts of a text's words over readable rows", core.RelatedTermCountsSQLForTest, []any{words, "SRCH", "SRCH-1", (*string)(nil), seen, sees}},
		{"the related-item check's keyword matches", core.RelatedKeywordMatchesQueryForTest, core.RelatedMatchArgumentsForTest("SRCH", viewer, picked)},
		{"the related-item check's keyword search", core.RelatedKeywordQueryForTest, related},
		{"the workflow changes of a day", api.WorkflowChangesStatementForTest, []any{day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer)}},
		{"the project of a workflow record", api.WorkflowRecordVisibilitySQLForTest("$2") + `select ` + api.WorkflowRecordVisibleSQLForTest + ` from events e where e.id = $1`, []any{int64(1), access.VisibilityArgument(viewer)}},
		{"the root of an ask's issue", `select ` + api.HistoryRootForTest("coalesce(a.issue_key, ar.issue_key)", false) + ` from asks a left join artifacts ar on ar.id = a.artifact_id`, nil},
		{"the last seen ancestor of an ask's issue", `select ` + api.HistoryRootForTest("coalesce(a.issue_key, ar.issue_key)", true) + ` from asks a left join artifacts ar on ar.id = a.artifact_id`, nil},
		{"the issues that the rows of a list name", api.IssueKeysSeenQueryForTest, []any{[]string{"SRCH-1", "SRCH-2"}}},
		{"an issue at a past time", `select ` + asof.IssueAtCut("(entry.kept->>'issue_key')", "now()") + ` from (select $1::jsonb as kept offset 0) entry`, []any{`{"issue_key":"SRCH-1"}`}},
	} {
		if scans := unsearched(read.name, read.statement, read.arguments...); len(scans) != 0 {
			t.Errorf("%s reads issues with no index condition as %s: %v", read.name, store.RequestRole, scans)
		}
	}
	for name, statement := range map[string]string{
		"a computed key": `select i.title from asks a left join artifacts ar on ar.id = a.artifact_id join issues i on i.key = coalesce(a.issue_key, ar.issue_key)`,
		"a text match":   `select title from issues where search @@ plainto_tsquery('english', 'astrolabe')`,
	} {
		if scans := unsearched(name, statement); len(scans) == 0 {
			t.Errorf("%s compared in the statement itself reads issues by an index condition as %s: this test sees no lost search", name, store.RequestRole)
		}
	}
}
