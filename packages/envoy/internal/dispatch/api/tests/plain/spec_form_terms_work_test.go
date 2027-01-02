//go:build !race && testhooks

package plain_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

type approvedOnce struct{ core.QueryerForTest }

func (approvedOnce) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch sql {
	case core.DefinitionJoinsQueryForTest:
		return &approvalRows{ids: args[0].([]string), versions: args[1].([]int)}, nil
	case core.ParentHistoryQueryForTest:
		return &approvalRows{}, nil
	}
	return nil, fmt.Errorf("approvedOnce holds no answer to %s", sql)
}

type approvalRows struct {
	pgx.Rows
	ids      []string
	versions []int
	read     int
}

func (*approvalRows) Close()                        {}
func (*approvalRows) Err() error                    { return nil }
func (*approvalRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

func (r *approvalRows) Next() bool {
	r.read++
	return r.read <= len(r.ids)
}

func (r *approvalRows) Scan(into ...any) error {
	*into[0].(*string) = r.ids[r.read-1]
	*into[1].(*int) = r.versions[r.read-1]
	*into[2].(*int64) = int64(r.read)
	return nil
}

func approvedJoins(t *testing.T, joins map[core.DefinitionOfForTest]core.JoinOrderForTest) int {
	t.Helper()
	for definition, order := range joins {
		if core.MomentEventForTest(core.JoinOrderApprovedForTest(&order)) == 0 {
			t.Fatalf("the join of %+v carries no approval", definition)
		}
	}
	return len(joins)
}

// No row measures time. Each n is large enough that a linear search at each step of the walk runs past
// the deadline of api_term_list_walks_test. The rows run one at a time, since some hold hundreds of MB.
func TestTheWalksOfTheListOfTermsEndAtALargeSize(t *testing.T) {
	t.Parallel()
	const root = "ACME-1"
	roots := []string{root}
	for _, row := range []struct {
		name string
		n    int
		walk func(t *testing.T, n int) (found, want int)
	}{
		{"the unread list of a judgment", 200_000, func(t *testing.T, n int) (int, int) {
			issue, rooted := "ACME-2", root
			document := *core.NewSpecFormDocumentForTest(core.SpecFormDocumentFieldsForTest{
				Artifact: model.Artifact{ArtifactLookup: documentwire.ArtifactLookup{ID: "judged", Name: "spec.md"}, IssueKey: &issue}, Version: 1,
				SpecScope: *core.NewSpecScopeForTest(core.SpecScopeFieldsForTest{Scope: core.SpecScopeCoveredForTest, Root: &rooted}),
				Findings: []core.SpecFormFindingForTest{{Document: "spec.md", ArtifactID: "judged", Version: 1,
					Finding: specform.Finding{Node: "s", Kind: specform.KindStatement, Where: "spec.md version 1", Rule: "sentences"}}},
			})
			for index := range n {
				unread := fmt.Sprintf("ACME-%d", index+3)
				core.SpecFormDocumentListForTest(&document).Unread = append(core.SpecFormDocumentListForTest(&document).Unread, core.SpecFormUnreadForTest{
					Document: "spec.md", ArtifactID: fmt.Sprintf("unread-%d", index), Issue: unread, Version: 1,
					Line: specform.UnreadLine("spec.md", 1, unread),
				})
			}
			result := *core.NewSpecFormResultForTest(core.SpecFormResultFieldsForTest{Documents: []core.SpecFormDocumentForTest{document}})
			if body := core.SpecFormRefusalBodyForTest(core.SpecFormResultRefusalForTest(result, specform.ActRequest), apicode.SpecForm.Name()); !strings.Contains(body.Error, core.SpecFormDocumentListForTest(&document).Unread[n-1].Line) {
				t.Fatalf("the refusal of %d unread versions does not name the last: %.300s", n, body.Error)
			}
			return len(core.SpecFormResultSummaryForTest(result, "judged").Unread), n
		}},
		{"the documents of many definitions of one term", 300_000, func(t *testing.T, n int) (int, int) {
			documents := make([]core.ApprovedSpecDocumentForTest, n)
			contested := map[int][]string{}
			for index := range documents {
				documents[index] = *core.NewApprovedSpecDocumentForTest(core.ApprovedSpecDocumentFieldsForTest{
					Id: fmt.Sprintf("document-%d", index), Name: "spec.md", Issue: fmt.Sprintf("ACME-%d", index+2),
					Version: 1, Terms: []specform.Term{{Name: "lease", Definition: "The hold of one session on one work unit."}},
				})
				contested[index] = []string{"lease"}
			}
			joins, _, err := core.DefinitionJoinsForTest(t.Context(), approvedOnce{}, root, roots, documents, contested)
			if err != nil {
				t.Fatal(err)
			}
			return approvedJoins(t, joins), n
		}},
		{"the parents of many issues", 400_000, func(_ *testing.T, n int) (int, int) {
			history := core.ParentHistoryForTest{}
			keys := make([]string, n)
			for index := range keys {
				keys[index] = fmt.Sprintf("ACME-%d", index+2)
				history[keys[index]] = []core.ParentChangeForTest{*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: int64(index + 1), Parent: fmt.Sprintf("ACME-%d", n+index+2)})}
			}
			return len(core.ParentHistoryAboveForTest(history, keys)), n
		}},
		{"one issue that moved many times inside the root", 1_000_000, func(_ *testing.T, n int) (int, int) {
			const arrival = 11
			history := core.ParentHistoryForTest{
				"ACME-4": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 1, Parent: root})},
				"ACME-5": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 2, Parent: root})},
				"ACME-3": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "ACME-2"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: arrival, Parent: "ACME-4"})},
			}
			for index := range n {
				parent := map[bool]string{true: "ACME-5", false: "ACME-4"}[index%2 == 0]
				history["ACME-3"] = append(history["ACME-3"], *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: int64(index + arrival + 1), Parent: parent}))
			}
			event, _ := core.ParentHistoryArrivalForTest(history, "ACME-3", root, roots)
			return int(event), arrival
		}},
		{"the list of two documents that define the same terms", 250_000, func(t *testing.T, n int) (int, int) {
			terms := make([]specform.Term, n)
			for index := range terms {
				terms[index] = specform.Term{Name: fmt.Sprintf("term %d", index+1), Definition: fmt.Sprintf("Dispatch keeps record %d.", index+1)}
			}
			documents := []core.ApprovedSpecDocumentForTest{
				*core.NewApprovedSpecDocumentForTest(core.ApprovedSpecDocumentFieldsForTest{Id: "first", Name: "spec.md", Issue: "ACME-2", Version: 1, Terms: terms}),
				*core.NewApprovedSpecDocumentForTest(core.ApprovedSpecDocumentFieldsForTest{Id: "second", Name: "spec.md", Issue: "ACME-3", Version: 1, Terms: terms}),
			}
			definers, keys := core.DefinersOfForTest(documents)
			joins, _, err := core.DefinitionJoinsForTest(t.Context(), approvedOnce{}, root, roots, documents, core.ContestedOfForTest(documents, definers, keys))
			if err != nil {
				t.Fatal(err)
			}
			if joined := approvedJoins(t, joins); joined != len(documents)*n {
				t.Fatalf("%d definitions have %d joins", len(documents)*n, joined)
			}
			listed := 0
			for _, definitions := range core.OrderDefinitionsForTest(documents, definers, keys, joins) {
				listed += len(definitions)
			}
			return listed, len(documents) * n
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if found, want := row.walk(t, row.n); found != want {
				t.Fatalf("the walk of %d units found %d, want %d", row.n, found, want)
			}
		})
	}
}
