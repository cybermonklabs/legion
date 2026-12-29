//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const documentSearchIndex = "document_search_vector"

// A1. Each statement of R1 reaches its document arm through document_search's GIN index, and no
// read of artifact_versions in its plan tests a tsquery: that test is what the new table exists
// to move off a table no index can serve. Naming the index is the assertion, not merely the
// absence of a sequential scan - a scan can carry an index condition on a column its index does
// not lead with and still read the whole index - so the scan's condition is held to the index's
// own first key column too. Sequential scans are off for the plan: a fixture this small is read
// faster whole than through any index, so this says the statement's shape permits the index scan,
// which is the claim under test.
//
// A search of the present matches no document through document_search:
// its bm25 read ranks search_items, every kind's item in one table, and its statement joins the
// read's answer to artifacts. So search's three statements are held to that instead
// (requirePresentSearchReads): the bm25 read reaches search_items through an ordered scan of each
// of its bm25 indexes, the capped count through search_items_search alone, and the statement reads
// no search_items row but by key or word, and tests no tsquery against artifact_versions.
//
// The related-item check's two statements are read in both shapes, since both are statements
// production runs: the plain pair, and the pair whose kinds CTE filters the owners the check
// leaves out (excludingStatements), which is what every write runs. The filter wraps the arms
// in a derived table, so it is the shape whose plan could stop reaching the index.
// If this test fails because it is brittle, delete it.
func TestEveryDocumentArmSearchesTheDocumentSearchIndex(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewDocumentSearchFixture(t)
	firstKeys := explaintest.NewIndexKeys(fixture.Database.Pool)
	for _, statement := range slices.Concat(fixture.Statements(t), fixture.ExcludingStatements()) {
		t.Run(statement.Name, func(t *testing.T) {
			plan := apitest.PlanWithoutSeqScans(t, fixture.Database, statement.Statement, statement.Arguments...)
			if statement.Present != nil {
				testserver.RequirePresentSearchReads(t, context.Background(), fixture.Database, statement.Name, *statement.Present, plan,
					"set local enable_seqscan = off")
			} else {
				firstKeys.RequireIndexKeyed(t, plan, documentSearchIndex, statement.Name, explaintest.CondRequired)
			}
			if matched := artifactVersionsTestingATSQuery(t, plan); len(matched) > 0 {
				t.Fatalf("%s still tests a tsquery against artifact_versions at %s:\n%s",
					statement.Name, strings.Join(matched, ", "), plan)
			}
		})
	}
}

// A2. Each statement of R1 answers exactly what its oracle answers over the same rows. For the
// three whose text the older main ran - search's keyword query, the related-item check's
// keyword stage and the related-terms probe - the oracle is that release's text, held in the
// test rather than built from this package's helpers, so an edit that changed what the document
// arm returns would move one side and not the other. For the two meaning statements it is
// main's text at 497581c7, written out whole in the test as well (search_oracle_test.go): the
// older main's meaning arms read whole-text vectors this release no longer writes, so its
// meaning text answers nothing over these rows and would decide nothing.
//
// Search's two statements of the present rank by BM25 and reciprocal rank fusion, so the order and
// the scores of their rows are their own and not main's: each is held to main's answer as far as
// requirePresentAnswer says a search of the present still answers it, and the row-and-order
// equality is dropped for those two alone.
// If this test fails because it is brittle, delete it.
func TestEveryDocumentArmAnswersWhatMainsStatementDoes(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewDocumentSearchFixture(t)
	ctx := context.Background()
	for _, statement := range fixture.Statements(t) {
		t.Run(statement.Name, func(t *testing.T) {
			seqScansOff := []string{"set local enable_seqscan = off"}
			var want, got []string
			if statement.Present != nil {
				wantAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Oracle, statement.OracleArgs(), nil)
				gotAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Statement, statement.Arguments, seqScansOff)
				testserver.RequirePresentAnswer(t, ctx, fixture.Database, *statement.Present, gotAnswer, wantAnswer, nil, false)
				want, got = wantAnswer.Rows, gotAnswer.Rows
			} else if statement.Sorted {
				want = documentSearchRows(t, ctx, fixture.Database, statement.Oracle, statement.OracleArgs(), nil)
				got = documentSearchRows(t, ctx, fixture.Database, statement.Statement, statement.Arguments, seqScansOff)
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("%s answered\n%v\nwant main's rows\n%v", statement.Name, got, want)
				}
			} else {
				wantAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Oracle, statement.OracleArgs(), nil)
				gotAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Statement, statement.Arguments, seqScansOff)
				want, got = wantAnswer.Rows, gotAnswer.Uncapped
				if !slices.Equal(got, want) {
					t.Fatalf("%s answered\n%v\nwant main's rows\n%v", statement.Name, got, want)
				}
			}
			answer := strings.Join(want, "\n")
			for _, held := range statement.Holds {
				if !strings.Contains(answer, held) {
					t.Fatalf("%s named nothing of %q, so the comparison decided nothing:\n%v", statement.Name, held, want)
				}
			}
			for _, lacked := range statement.Lacks {
				if strings.Contains(answer, lacked) || strings.Contains(strings.Join(got, "\n"), lacked) {
					t.Fatalf("%s named %q, which only an old version of a document holds:\n%v", statement.Name, lacked, got)
				}
			}
		})
	}
}

type documentSearchPlanNode struct {
	NodeType    string                   `json:"Node Type"`
	Relation    string                   `json:"Relation Name"`
	IndexCond   string                   `json:"Index Cond"`
	RecheckCond string                   `json:"Recheck Cond"`
	Filter      string                   `json:"Filter"`
	JoinFilter  string                   `json:"Join Filter"`
	Plans       []documentSearchPlanNode `json:"Plans"`
}

func artifactVersionsTestingATSQuery(t *testing.T, planJSON json.RawMessage) []string {
	t.Helper()
	var root documentSearchPlanNode
	if err := json.Unmarshal(planJSON, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	var matched []string
	var walk func(node documentSearchPlanNode)
	walk = func(node documentSearchPlanNode) {
		for _, condition := range []string{node.IndexCond, node.RecheckCond, node.Filter, node.JoinFilter} {
			if strings.Contains(condition, "@@") && readsRelation(node, "artifact_versions") {
				matched = append(matched, fmt.Sprintf("%s, `%s`", node.NodeType, condition))
			}
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(root)
	return matched
}

func readsRelation(node documentSearchPlanNode, relation string) bool {
	if node.Relation == relation {
		return true
	}
	for _, child := range node.Plans {
		if readsRelation(child, relation) {
			return true
		}
	}
	return false
}

func documentSearchRows(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) []string {
	t.Helper()
	read := []string{}
	apitest.RunSearchStatement(t, ctx, database, statement, arguments, settings, func(row pgx.CollectableRow) error {
		values, err := row.Values()
		if err != nil {
			return err
		}
		read = append(read, fmt.Sprint(values...))
		return nil
	})
	return read
}
