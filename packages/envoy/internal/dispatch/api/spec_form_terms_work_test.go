//go:build !race

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

type approvedOnce struct{ queryer }

func (approvedOnce) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch sql {
	case definitionJoinsQuery:
		return &approvalRows{ids: args[0].([]string), versions: args[1].([]int)}, nil
	case parentHistoryQuery:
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

func approvedJoins(t *testing.T, joins map[definitionOf]joinOrder) int {
	t.Helper()
	for definition, order := range joins {
		if order.approved.event == 0 {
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
			document := specFormDocument{
				artifact: model.Artifact{ID: "judged", Name: "spec.md", IssueKey: &issue}, version: 1,
				specScope: specScope{scope: specScopeCovered, root: &rooted},
				findings: []specFormFinding{{Document: "spec.md", ArtifactID: "judged", Version: 1,
					Finding: specform.Finding{Node: "s", Kind: specform.KindStatement, Where: "spec.md version 1", Rule: "sentences"}}},
			}
			for index := range n {
				unread := fmt.Sprintf("ACME-%d", index+3)
				document.list.Unread = append(document.list.Unread, specFormUnread{
					Document: "spec.md", ArtifactID: fmt.Sprintf("unread-%d", index), Issue: unread, Version: 1,
					Line: specform.UnreadLine("spec.md", 1, unread),
				})
			}
			result := specFormResult{documents: []specFormDocument{document}}
			if body := result.refusal(specform.ActRequest).body(apicode.SpecForm.Name()); !strings.Contains(body.Error, document.list.Unread[n-1].Line) {
				t.Fatalf("the refusal of %d unread versions does not name the last: %.300s", n, body.Error)
			}
			return len(result.summary("judged").Unread), n
		}},
		{"the documents of many definitions of one term", 300_000, func(t *testing.T, n int) (int, int) {
			documents := make([]approvedSpecDocument, n)
			contested := map[int][]string{}
			for index := range documents {
				documents[index] = approvedSpecDocument{
					id: fmt.Sprintf("document-%d", index), name: "spec.md", issue: fmt.Sprintf("ACME-%d", index+2),
					version: 1, terms: []specform.Term{{Name: "lease", Definition: "The hold of one session on one work unit."}},
				}
				contested[index] = []string{"lease"}
			}
			joins, _, err := definitionJoins(t.Context(), approvedOnce{}, root, roots, documents, contested)
			if err != nil {
				t.Fatal(err)
			}
			return approvedJoins(t, joins), n
		}},
		{"the parents of many issues", 400_000, func(_ *testing.T, n int) (int, int) {
			history := parentHistory{}
			keys := make([]string, n)
			for index := range keys {
				keys[index] = fmt.Sprintf("ACME-%d", index+2)
				history[keys[index]] = []parentChange{{event: int64(index + 1), parent: fmt.Sprintf("ACME-%d", n+index+2)}}
			}
			return len(history.above(keys)), n
		}},
		{"one issue that moved many times inside the root", 1_000_000, func(_ *testing.T, n int) (int, int) {
			const arrival = 11
			history := parentHistory{
				"ACME-4": {{event: 1, parent: root}},
				"ACME-5": {{event: 2, parent: root}},
				"ACME-3": {{event: 10, parent: "ACME-2"}, {event: arrival, parent: "ACME-4"}},
			}
			for index := range n {
				parent := map[bool]string{true: "ACME-5", false: "ACME-4"}[index%2 == 0]
				history["ACME-3"] = append(history["ACME-3"], parentChange{event: int64(index + arrival + 1), parent: parent})
			}
			event, _ := history.arrival("ACME-3", root, roots)
			return int(event), arrival
		}},
		{"the list of two documents that define the same terms", 250_000, func(t *testing.T, n int) (int, int) {
			terms := make([]specform.Term, n)
			for index := range terms {
				terms[index] = specform.Term{Name: fmt.Sprintf("term %d", index+1), Definition: fmt.Sprintf("Dispatch keeps record %d.", index+1)}
			}
			documents := []approvedSpecDocument{
				{id: "first", name: "spec.md", issue: "ACME-2", version: 1, terms: terms},
				{id: "second", name: "spec.md", issue: "ACME-3", version: 1, terms: terms},
			}
			definers, keys := definersOf(documents)
			joins, _, err := definitionJoins(t.Context(), approvedOnce{}, root, roots, documents, contestedOf(documents, definers, keys))
			if err != nil {
				t.Fatal(err)
			}
			if joined := approvedJoins(t, joins); joined != len(documents)*n {
				t.Fatalf("%d definitions have %d joins", len(documents)*n, joined)
			}
			listed := 0
			for _, definitions := range orderDefinitions(documents, definers, keys, joins) {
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
