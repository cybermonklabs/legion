//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	case node.Supertag != typ:
		t.Errorf("the %s block %s's node has supertag %s, want %s", typ, address, node.Supertag, typ)
	}
}

func shapedRowNode(t *testing.T, database *store.Store, artifactID, target string) (kind, address string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(node_kind, ''), coalesce(node_address, '') from block_refs
		where artifact_id = $1::uuid and block_id = 'a1' and kind = $2 and to_kind = $3 and to_id = $4
	`, artifactID, refs.TupleShaped, refs.BlockNodeKind, target).Scan(&kind, &address); err != nil {
		t.Fatalf("read the block_refs row of a1's shaped to %s: %v", target, err)
	}
	return kind, address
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
			t.Errorf("the shaped tuple from %s to %s carries source_event %d, want %d, the event that wrote version %d",
				near, requirement, tie.SourceEvent, event, written)
		}
	}
}

func TestAnEditMovesAShapedTieAnEarlierBuildHungOnTheAskBlockToTheAsk(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	issue, spec, askID := openCreatableSpec(t, handler, database, deps.Docs.(*docs.Service))
	askBlock, requirement := spec.Address("a1"), spec.Address("r1")
	apitest.UploadAs(t, handler, issue.Key, "spec.md", withAskShaped(t, handler, spec.Id, ` shaped="dispatch://`+issue.Key+`/spec#b-r1"`), "alice")

	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(context.Background())
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the block_refs row of a1's shaped", `
			update block_refs set node_kind = $1, node_address = $2
			where artifact_id = $3::uuid and block_id = 'a1' and kind = $4 and to_kind = $1 and to_id = $5
		`, []any{refs.BlockNodeKind, askBlock, spec.Id, refs.TupleShaped, requirement}},
		{"the shaped tuple of a1", `
			update graph_tuples set from_kind = $1, from_id = $2
			where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $1 and to_id = $6
		`, []any{refs.BlockNodeKind, askBlock, graphstore.KindAsk, askID, refs.TupleShaped, requirement}},
	} {
		if tag, err := seed.Exec(ctx, statement.sql, statement.args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hang %s on the ask's block node %s: %d rows (%v), want one", statement.what, askBlock, tag.RowsAffected(), err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if kind, address := shapedRowNode(t, database, spec.Id, requirement); kind != refs.BlockNodeKind || address != askBlock {
		t.Fatalf("the seeded row of a1's shaped names the node (%s, %s), want the ask's block node (%s, %s)", kind, address, refs.BlockNodeKind, askBlock)
	}
	if held := apitest.CurrentTies(t, database, askBlock, refs.TupleShaped); len(held) != 1 || held[0].ToID != requirement {
		t.Fatalf("the seed states the shaped %s out of the ask's block node %s, want one, to %s", apitest.TuplesText(held), askBlock, requirement)
	}
	if history, err := graphstore.History(ctx, database.Pool, graphstore.KindAsk, askID, refs.TupleShaped); err != nil || len(history) != 0 {
		t.Fatalf("the seed leaves the shaped %s (%v) on the ask's node %s, want none", apitest.TuplesText(history), err, askID)
	}

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": "The spec opens with prose.", "with": "The spec opens with words."}},
		"actor": apitest.SessionActor(), "summary": "reword the opening",
	})
	apitest.RequireAgentWrite(t, "the agent's edit of the prose", edited, http.StatusOK)
	version := apitest.DecodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if version == nil {
		t.Fatalf("the agent's edit wrote no version: %s", edited.Body.String())
	}
	event := apitest.VersionEvent(t, database, spec.Id, version.Number)

	for _, tuple := range apitest.CurrentTies(t, database, askBlock, refs.TupleShaped) {
		t.Fatalf("the shaped tuple from the ask's block node %s to %s still stands after this build's edit", askBlock, tuple.ToID)
	}
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, askBlock, refs.TupleShaped)
	if err != nil {
		t.Fatalf("read the shaped history of the ask's block node %s: %v", askBlock, err)
	}
	if len(history) == 0 || history[len(history)-1].Asserted || history[len(history)-1].ToID != requirement || history[len(history)-1].SourceEvent != event {
		t.Errorf("the ask's block node %s holds the shaped history %s, want it ending in a retraction of the tie to %s carrying the event %d that wrote version %d",
			askBlock, apitest.TuplesText(history), requirement, event, version.Number)
	}

	if kind, address := shapedRowNode(t, database, spec.Id, requirement); kind != graphstore.KindAsk || address != askID {
		t.Errorf("after this build's edit the block_refs row of a1's shaped names the node (%s, %s), want the ask's node (%s, %s)", kind, address, graphstore.KindAsk, askID)
	}
	fromAsk := graphstore.KindAsk + ":" + askID
	if tie := apitest.RequireShapedFrom(t, database, "the requirement after this build's edit", requirement, fromAsk)[fromAsk]; tie.SourceEvent != event {
		t.Errorf("the shaped tuple from the ask's node %s to %s carries source_event %d, want %d, the event that wrote version %d",
			askID, requirement, tie.SourceEvent, event, version.Number)
	}
}
