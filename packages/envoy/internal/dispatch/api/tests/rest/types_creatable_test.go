//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	creatableSpec = "The spec opens with prose.\n\n:::requirement{#r1}\nOne.\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"
	creatableAskOpener = `:::ask{#a1 urgency="med" multiple="false"`
)

func openCreatableSpec(t *testing.T, handler http.Handler, database *store.Store, documents *docs.Service) (model.Issue, apitest.DecisionDocument, string) {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", creatableSpec)
	apitest.SettleIssue(t, documents, issue.Key)
	return issue, apitest.ReadDecisionDocument(t, database, issue.Key, "spec"), apitest.BlockAskID(t, handler, issue.Key, "a1")
}

func withAskShaped(t *testing.T, handler http.Handler, artifactID, shaped string) string {
	t.Helper()
	markdown := testserver.DocumentMarkdown(t, handler, artifactID)
	if !strings.Contains(markdown, creatableAskOpener) {
		t.Fatalf("the spec reads\n%s\nwant its ask opening %q", markdown, creatableAskOpener)
	}
	return strings.Replace(markdown, creatableAskOpener, creatableAskOpener+shaped, 1)
}

func requireTypeSupertag(t *testing.T, database *store.Store, typ, address string) {
	t.Helper()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, refs.BlockNodeKind, address)
	if err != nil {
		t.Fatalf("read the node of the %s block %s: %v", typ, address, err)
	}
	switch {
	case !held:
		t.Errorf("the %s block %s has no node, want one of supertag %s", typ, address, typ)
	case node.Type.Supertag() != typ:
		t.Errorf("the %s block %s's node has supertag %s, want %s", typ, address, node.Type.Supertag(), typ)
	}
}

func TestTheNewTypesAreWrittenWithTheirNodesInOneWrite(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue, spec, askID := openCreatableSpec(t, handler, database, deps.Docs.(*docs.Service))
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "", nil)

	shaped := ` shaped="dispatch://` + issue.Key + `/spec#b-r1"`
	content := strings.TrimRight(withAskShaped(t, handler, spec.Id, shaped), "\n") + "\n\n" +
		"::::decision{#d1" + shaped + "}\nREST for every service.\n\n" +
		":::reading{#g1}\nThe agent reads the answer as REST for every service.\n:::\n::::\n"
	before := apitest.LatestVersion(t, database, spec.Id).Number
	apitest.RequireAgentWrite(t, "the agent's upload of the spec", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md", "content": content, "precondition": apitest.UploadBase(t, handler, spec.Id),
	}), http.StatusCreated)
	written := apitest.LatestVersion(t, database, spec.Id).Number
	if written != before+1 {
		t.Fatalf("the agent's upload left the spec at version %d, want %d, the one version it writes", written, before+1)
	}
	event := apitest.VersionEvent(t, database, spec.Id, written)

	decision, reading, requirement := spec.Address("d1"), spec.Address("g1"), spec.Address("r1")
	requireTypeSupertag(t, database, "decision", decision)
	requireTypeSupertag(t, database, "reading", reading)
	if parents := apitest.CurrentTies(t, database, reading, graphstore.TuplePartOf); len(parents) != 1 ||
		parents[0].ToKind != refs.BlockNodeKind || parents[0].ToID != decision || parents[0].SourceEvent != event {
		t.Errorf("the reading block %s states the part_of %s, want one, to the decision %s, carrying the event %d that wrote version %d",
			reading, apitest.TuplesText(parents), decision, event, written)
	}
	fromDecision, fromAsk := refs.BlockNodeKind+":"+decision, graphstore.KindAsk+":"+askID
	ties := apitest.RequireShapedFrom(t, database, "the requirement the agent's upload shaped", requirement, fromDecision, fromAsk)
	for _, near := range []string{fromDecision, fromAsk} {
		if tie := ties[near]; tie.SourceEvent != event {
			t.Errorf("the shaped link from %s to %s carries source_event %d, want %d, the event that wrote version %d",
				near, requirement, tie.SourceEvent, event, written)
		}
	}
}
