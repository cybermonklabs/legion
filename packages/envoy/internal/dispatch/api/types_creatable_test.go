package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// creatableSpec is the spec both tests below start from: a paragraph of prose, the requirement r1
// a shaped names, and the ask block a1, which gives no shaped yet. creatableAskOpener is a1's
// opening line as the spec's markdown reads back, which a write extends with a shaped.
const (
	creatableSpec = "The spec opens with prose.\n\n:::requirement{#r1}\nOne.\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"
	creatableAskOpener = `:::ask{#a1 urgency="med" multiple="false"`
)

// openCreatableSpec creates an issue whose spec is creatableSpec and settles it, which opens the
// ask a1, and answers the issue, its spec and the ask's id.
func openCreatableSpec(t *testing.T, handler http.Handler, database *store.Store, documents *docs.Service) (model.Issue, decisionDocument, string) {
	t.Helper()
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", creatableSpec)
	settleIssue(t, documents, issue.Key)
	return issue, readDecisionDocument(t, database, issue.Key, "spec"), blockAskID(t, handler, issue.Key, "a1")
}

// withAskShaped is the spec's markdown as it reads now, with the ask a1 giving the attribute text
// shaped.
func withAskShaped(t *testing.T, handler http.Handler, artifactID, shaped string) string {
	t.Helper()
	markdown := documentMarkdown(t, handler, artifactID)
	if !strings.Contains(markdown, creatableAskOpener) {
		t.Fatalf("the spec reads\n%s\nwant its ask opening %q", markdown, creatableAskOpener)
	}
	return strings.Replace(markdown, creatableAskOpener, creatableAskOpener+shaped, 1)
}

// requireTypeSupertag fails unless the node of the block at address, of the type typ, carries
// typ's own supertag, naming the block and the supertag it found.
func requireTypeSupertag(t *testing.T, database *store.Store, typ, address string) {
	t.Helper()
	node, held, err := graphstore.ReadNode(context.Background(), database.Pool, refs.BlockNodeKind, address)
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

// shapedRowNode is the node the block_refs row of the ask block a1's shaped to the block target
// names, "" for a column that names none. artifactID is the artifact the row is keyed by: the
// room's tree artifact for a block of a document converted into its issue's room
// (decisionDocument.room), as the block index keys every row of a room's blocks.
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

// newTypesCreatableVersion is the block schema version from which decision, reading and ask's
// shaped are creatable: the version of the build that first wrote their nodes. A later build's
// schema is of a higher version and keeps them creatable, as this build's is (INFRA-1253's R21:
// "This child bumps the block schema once, to the version after dispatch://INFRA-1150's").
const newTypesCreatableVersion = 15

// The decision and reading types and ask's shaped attribute are creatable from block schema
// version 15 (newTypesCreatableVersion), this build's installed schema is of that version or a
// later one, and one write brings all three in with their nodes. An agent's upload of the spec
// gives the answered ask a shaped to a requirement and adds a decision shaping the same
// requirement, holding a reading. The write is accepted, and with no block-index reconcile started
// the decision's node and the reading's carry their own types' supertags, the reading states its
// part_of to the decision, and the requirement holds one shaped tuple from the decision's node and
// one from the ask's node. Each of those tuples carries the event that wrote the version, so the
// write itself wrote them.
func TestTheNewTypesAreWrittenWithTheirNodesInOneWrite(t *testing.T) {
	t.Parallel()
	if installed := pmdoc.SchemaVersion(); installed < newTypesCreatableVersion {
		t.Fatalf("the installed block schema is version %d, below version %d, from which the new types are creatable", installed, newTypesCreatableVersion)
	}
	for _, element := range []pmdoc.Element{
		{Kind: pmdoc.TypedBlockElement, Name: "decision"},
		{Kind: pmdoc.TypedBlockElement, Name: "reading"},
		{Kind: pmdoc.AttributeElement, Block: "ask", Name: "shaped"},
	} {
		if versions, declared := element.Versions(); !declared || versions.CreatableSince != newTypesCreatableVersion {
			t.Fatalf("the installed manifest declares %s %t, creatable from version %d; want it declared and creatable from version %d, the version of the build that first wrote its nodes",
				element, declared, versions.CreatableSince, newTypesCreatableVersion)
		}
	}

	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue, spec, askID := openCreatableSpec(t, handler, database, deps.Docs.(*docs.Service))
	answerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "", nil)

	// One upload by an agent's session: the answered ask gives shaped to r1, and the decision d1,
	// which shapes r1 too, holds the reading g1.
	shaped := ` shaped="dispatch://` + issue.Key + `/spec#b-r1"`
	content := strings.TrimRight(withAskShaped(t, handler, spec.id, shaped), "\n") + "\n\n" +
		"::::decision{#d1" + shaped + "}\nREST for every service.\n\n" +
		":::reading{#g1}\nThe agent reads the answer as REST for every service.\n:::\n::::\n"
	before := latestVersion(t, database, spec.id).Number
	requireAgentWrite(t, "the agent's upload of the spec", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec.md", "content": content, "precondition": uploadBase(t, handler, spec.id),
	}), http.StatusCreated)
	written := latestVersion(t, database, spec.id).Number
	if written != before+1 {
		t.Fatalf("the agent's upload left the spec at version %d, want %d, the one version it writes", written, before+1)
	}
	event := versionEvent(t, database, spec.id, written)

	decision, reading, requirement := spec.address("d1"), spec.address("g1"), spec.address("r1")
	requireTypeSupertag(t, database, "decision", decision)
	requireTypeSupertag(t, database, "reading", reading)
	if parents := currentTies(t, database, reading, graphstore.TuplePartOf); len(parents) != 1 ||
		parents[0].ToKind != refs.BlockNodeKind || parents[0].ToID != decision || parents[0].SourceEvent != event {
		t.Errorf("the reading block %s states the part_of %s, want one, to the decision %s, carrying the event %d that wrote version %d",
			reading, tuplesText(parents), decision, event, written)
	}
	fromDecision, fromAsk := refs.BlockNodeKind+":"+decision, graphstore.KindAsk+":"+askID
	ties := requireShapedFrom(t, database, "the requirement the agent's upload shaped", requirement, fromDecision, fromAsk)
	for _, near := range []string{fromDecision, fromAsk} {
		if tie := ties[near]; tie.SourceEvent != event {
			t.Errorf("the shaped tuple from %s to %s carries source_event %d, want %d, the event that wrote version %d",
				near, requirement, tie.SourceEvent, event, written)
		}
	}
}

// A build without the typed-node pass hangs an ask block's shaped on the block's own node: the
// block_refs row its insert writes names the ask's block node, and the one current shaped tuple
// runs from that node, with none from the ask's node. The test stores that state by SQL over a
// spec whose ask block gives shaped to a requirement, and starts no block-index reconcile. An
// agent's edit of one word of prose in another block of the spec moves the tie in its own write:
// the row names the ask's node, one shaped tuple runs from the ask's node to the requirement, the
// block node's tuple stands retracted, and both carry the event that wrote the edit's version. The
// issue is born converted, so the spec's block rows are keyed by the issue room's tree artifact
// (spec.room), whose ref_key its blocks' node addresses carry.
func TestAnEditMovesAShapedTieAnEarlierBuildHungOnTheAskBlockToTheAsk(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	issue, spec, askID := openCreatableSpec(t, handler, database, deps.Docs.(*docs.Service))
	askBlock, requirement := spec.address("a1"), spec.address("r1")
	uploadAs(t, handler, issue.Key, "spec.md", withAskShaped(t, handler, spec.id, ` shaped="dispatch://`+issue.Key+`/spec#b-r1"`), "alice")

	// That upload hung the tie on the ask's node, as this build does. The earlier build's insert
	// names the block's own node in the row instead, and states the tuple out of that node with the
	// same time, writer and event, so the seed renames both: the store then holds no shaped tuple
	// from the ask's node.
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
		`, []any{refs.BlockNodeKind, askBlock, spec.room, refs.TupleShaped, requirement}},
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
	if kind, address := shapedRowNode(t, database, spec.room, requirement); kind != refs.BlockNodeKind || address != askBlock {
		t.Fatalf("the seeded row of a1's shaped names the node (%s, %s), want the ask's block node (%s, %s)", kind, address, refs.BlockNodeKind, askBlock)
	}
	if held := currentTies(t, database, askBlock, refs.TupleShaped); len(held) != 1 || held[0].ToID != requirement {
		t.Fatalf("the seed states the shaped %s out of the ask's block node %s, want one, to %s", tuplesText(held), askBlock, requirement)
	}
	if history, err := graphstore.History(ctx, database.Pool, graphstore.KindAsk, askID, refs.TupleShaped); err != nil || len(history) != 0 {
		t.Fatalf("the seed leaves the shaped %s (%v) on the ask's node %s, want none", tuplesText(history), err, askID)
	}

	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": "The spec opens with prose.", "with": "The spec opens with words."}},
		"actor": sessionActor(), "summary": "reword the opening",
	})
	requireAgentWrite(t, "the agent's edit of the prose", edited, http.StatusOK)
	version := decodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if version == nil {
		t.Fatalf("the agent's edit wrote no version: %s", edited.Body.String())
	}
	event := versionEvent(t, database, spec.id, version.Number)

	// The block node's tuple stands retracted, by the edit's event.
	for _, tuple := range currentTies(t, database, askBlock, refs.TupleShaped) {
		t.Fatalf("the shaped tuple from the ask's block node %s to %s still stands after this build's edit", askBlock, tuple.ToID)
	}
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, askBlock, refs.TupleShaped)
	if err != nil {
		t.Fatalf("read the shaped history of the ask's block node %s: %v", askBlock, err)
	}
	if len(history) == 0 || history[len(history)-1].Asserted || history[len(history)-1].ToID != requirement || history[len(history)-1].SourceEvent != event {
		t.Errorf("the ask's block node %s holds the shaped history %s, want it ending in a retraction of the tie to %s carrying the event %d that wrote version %d",
			askBlock, tuplesText(history), requirement, event, version.Number)
	}

	// The row names the ask's node, and the one tie into the requirement runs from it.
	if kind, address := shapedRowNode(t, database, spec.room, requirement); kind != graphstore.KindAsk || address != askID {
		t.Errorf("after this build's edit the block_refs row of a1's shaped names the node (%s, %s), want the ask's node (%s, %s)", kind, address, graphstore.KindAsk, askID)
	}
	fromAsk := graphstore.KindAsk + ":" + askID
	if tie := requireShapedFrom(t, database, "the requirement after this build's edit", requirement, fromAsk)[fromAsk]; tie.SourceEvent != event {
		t.Errorf("the shaped tuple from the ask's node %s to %s carries source_event %d, want %d, the event that wrote version %d",
			askID, requirement, tie.SourceEvent, event, version.Number)
	}
}
