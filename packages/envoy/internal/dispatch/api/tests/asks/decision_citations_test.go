//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func citedTargets(entry issues.DecisionEntryForTest) []string {
	targets := make([]string, 0, len(entry.Cited))
	for _, link := range entry.Cited {
		targets = append(targets, link.To.ID)
	}
	sort.Strings(targets)
	return targets
}

func TestTheDecisionsReadNamesEachRequirementThatCitesAnAskInItsOwnWords(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CITE")
	issue := apitest.CreateSpecIssue(t, handler, "CITE", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n")
	cited := apitest.CreateIssueAsk(t, handler, issue.Key, "Which store keeps each write?")
	quiet := apitest.CreateIssueAsk(t, handler, issue.Key, "Which port does it listen on?")
	address := "dispatch://" + issue.Key + "/ask/" + cited
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "One.", "with": "One log keeps each write, as " + address + " says."}})
	apitest.AgentUploadAs(t, handler, issue.Key, "notes.md",
		":::requirement{#n1}\nThe notes ask for it too: "+address+".\n:::\n\n:::check{#k1}\nRead "+address+" first.\n:::\n\nA paragraph that names "+address+".\n", nil)
	apitest.SettleIssue(t, documents, issue.Key)
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	notes := apitest.ReadDecisionDocument(t, database, issue.Key, "notes-md")

	entries := testserver.ReadEntries(t, handler, issue.Key)
	entry := testserver.RequireEntry(t, entries, "the cited ask", graphstore.KindAsk+":"+cited)
	want := []string{notes.Address("n1"), spec.Address("r1")}
	sort.Strings(want)
	if got := citedTargets(entry); !slices.Equal(got, want) {
		t.Fatalf("the cited ask names the citing requirements %v, want the two requirement blocks whose words cite it, %v, and no check or paragraph: %s",
			got, want, apitest.AsJSON(t, entry.Cited))
	}
	for _, link := range entry.Cited {
		if link.To.Ref == "" || link.To.BlockID == "" || !strings.Contains(link.To.Text, address) {
			t.Errorf("the citation of %s reads the ref %q, the block %q and the words %q, want the block's place and its own words: %s",
				link.To.ID, link.To.Ref, link.To.BlockID, link.To.Text, apitest.AsJSON(t, link))
		}
	}
	if len(entry.Shaped) != 0 {
		t.Errorf("a citation in a requirement's words is no shaped link, yet the cited ask answers %s", apitest.AsJSON(t, entry.Shaped))
	}
	other := testserver.RequireEntry(t, entries, "the ask nobody cites", graphstore.KindAsk+":"+quiet)
	if other.Cited == nil || len(other.Cited) != 0 {
		t.Errorf("the ask nobody cites answers the citations %s, want an empty list", apitest.AsJSON(t, other.Cited))
	}
	apitest.AnswerAskForChange(t, handler, cited, "alice", "Yes", nil)
	apitest.AnswerAskForChange(t, handler, quiet, "alice", "Yes", nil)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions?view=spec-marks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the Spec marks: %d %s", response.Code, response.Body)
	}
	marks := testserver.EntriesByNode(apitest.DecodeBody[issues.IssueDecisionsForTest](t, response).Entries)
	if _, found := marks[graphstore.KindAsk+":"+cited]; !found {
		t.Errorf("the Spec marks leave out the answered ask that a requirement of the spec cites in its words: %s", apitest.AsJSON(t, marks))
	}
	if _, found := marks[graphstore.KindAsk+":"+quiet]; found {
		t.Errorf("the Spec marks hold the answered ask that no requirement cites: %s", apitest.AsJSON(t, marks))
	}
	requireV2ReadsTheSameDecisions(t, handler, issue.Key)
}
