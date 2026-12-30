//go:build testhooks

package documents_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func newDocumentSearchFixture(t *testing.T) testserver.DocumentSearchFixture {
	t.Helper()
	fixture := testserver.SeedDocumentSearchFixture(t, "")
	apitest.DrainThenAnalyze(t, t.Context(), fixture.Database, "analyze")
	return fixture
}

// A2. Each statement of R1 answers exactly what its oracle answers over the same rows. For the
// two whose text the older main ran - search's keyword query and the related-item check's
// keyword stage - the oracle is that release's text, held in the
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
	fixture := newDocumentSearchFixture(t)
	ctx := context.Background()
	for _, statement := range fixture.Statements(t) {
		t.Run(statement.Name, func(t *testing.T) {
			wantAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Oracle, statement.OracleArgs(), nil)
			gotAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement.Statement, statement.Arguments, []string{"set local enable_seqscan = off"})
			want := wantAnswer.Rows
			if statement.Present != nil {
				testserver.RequirePresentAnswer(t, ctx, fixture.Database, *statement.Present, gotAnswer, wantAnswer, nil, false)
			} else if got := gotAnswer.Uncapped; !slices.Equal(got, want) {
				t.Fatalf("%s answered\n%v\nwant main's rows\n%v", statement.Name, got, want)
			}
			answer := strings.Join(want, "\n")
			for _, held := range statement.Holds {
				if !strings.Contains(answer, held) {
					t.Fatalf("%s named nothing of %q, so the comparison decided nothing:\n%v", statement.Name, held, want)
				}
			}
		})
	}
}
