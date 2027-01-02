//go:build testhooks

package asks_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestADecisionInAQuoteIsListedWhileTheIndexOfItsDocumentIsOwed(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nA need.\n:::\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "big.md", strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)+
		"\n:::decision{#top}\nAt the top.\n:::\n"+
		"\n> :::decision{#plain}\n> In a quote.\n> :::\n"+
		"\n> :::decision{#shaping shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n> In a quote, and it shaped r1.\n> :::\n", nil)
	doc := apitest.ReadDecisionDocument(t, database, issue.Key, "big-md")
	if indexed := apitest.BlockIndexVersion(t, database, doc.Id); indexed != nil {
		t.Fatalf("big.md is indexed at %d, want it owed", *indexed)
	}
	want := func(when string, want ...string) {
		t.Helper()
		listed := []string{}
		for node := range testserver.EntriesByNode(testserver.ReadEntries(t, handler, issue.Key)) {
			_, block, _ := strings.Cut(node, "#")
			listed = append(listed, block)
		}
		slices.Sort(listed)
		if !slices.Equal(listed, want) {
			t.Errorf("%s, the decisions are %v, want %v", when, listed, want)
		}
	}
	change := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}

	want("with an author for each", "plain", "shaping", "top")

	change(`delete from block_refs where artifact_id = $1::uuid and kind = 'decided_by' and block_id <> 'top'`, doc.Id)
	change(`delete from graph_tuples where kind = 'decided_by' and from_kind = 'block' and from_id in ($1, $2)`, doc.Address("plain"), doc.Address("shaping"))
	want("with no known author for the two in a quote", "shaping", "top")

	change(`delete from text_links where from_kind = 'artifact' and from_id = $1::uuid and block_id = 'shaping'`, doc.Id)
	want("with no link out of the decision that shaped r1", "top")
}
