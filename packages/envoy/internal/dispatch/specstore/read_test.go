package specstore

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// reader is the person whose act the facts below record.
var reader = model.Actor{Kind: "user", ID: "alice", Proven: true}

// seedFact writes one fact of the approved spec as the store holds it: the spec_node at address,
// project-visible and live, and one value tuple of attribute out of it at the sentinel, holding
// value as JSON.
func seedFact(t *testing.T, database *store.Store, project, address, attribute string, value any, at time.Time) {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	node := graphstore.Node{
		Kind: KindNode, ID: address, Supertag: KindNode, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		Project: project, MadeAt: at, MadeBy: reader, SourceEvent: graphstore.NoEvent, Restates: true,
	}
	tuple := graphstore.Tuple{
		FromKind: KindNode, FromID: address, Kind: attribute, ToKind: graphstore.KindValue, ToID: string(text),
		At: at, Who: reader, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, []graphstore.Tuple{tuple}); err != nil {
		t.Fatalf("write %s of %s: %v", attribute, address, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// seedVersion writes one approved version of node at the address of its id in project's repo.
func seedVersion(t *testing.T, database *store.Store, project, repo string, number int, node any, at time.Time) {
	t.Helper()
	kind, fields, err := EncodeNode(node)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	switch n := node.(type) {
	case specgraph.Statement:
		id = n.ID
	case specgraph.Check:
		id = n.ID
	case specgraph.Component:
		id = n.ID
	}
	provenance := Provenance{Act: ActApproval, Issue: "CORE-1", Person: reader}
	seedFact(t, database, project, Address(project, repo, id), AttributeVersion,
		Version{Version: number, At: at, Kind: kind, Node: fields, Provenance: provenance}, at)
}

// The reader of the approved spec (Read, ReadNode, Approved) reads each node's facts in the order
// they were appended: a node's versions with their numbers and provenance, a removal after them,
// and a version after a removal, which brings the node back. Approved prints each version's YAML
// document as The Spec's files print it now, and marks removed a node whose last fact is a removal.
// Two repositories of one project keep their own nodes of one id, and a node of another project is
// none of either.
func TestTheReaderReadsEachNodesFactsInTheOrderTheyWereAppended(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	at := time.Date(2026, 11, 30, 7, 0, 0, 0, time.UTC)
	sent := func(text string) specgraph.Statement {
		return specgraph.Statement{ID: "a-bill-is-sent", Text: text, Kind: specgraph.Kind("behavior")}
	}
	seedVersion(t, database, "CORE", "acme/app", 1, sent("A bill is sent."), at)
	seedVersion(t, database, "CORE", "acme/app", 2, sent("A bill is sent once."), at.Add(time.Minute))
	seedFact(t, database, "CORE", Address("CORE", "acme/app", "a-bill-is-sent"), AttributeRemoved,
		Removal{Version: 2, At: at.Add(2 * time.Minute), Provenance: Provenance{Act: ActApproval, Issue: "CORE-2", Person: reader}}, at.Add(2*time.Minute))
	seedVersion(t, database, "CORE", "acme/app", 1, specgraph.Component{ID: "billing", Name: "Billing", Purpose: "Billing sends each bill."}, at)
	seedVersion(t, database, "CORE", "acme/lib", 1, sent("A bill of the library is sent."), at)
	seedVersion(t, database, "OTHER", "acme/app", 1, sent("A bill of another project is sent."), at)

	ctx := context.Background()
	state, err := Read(ctx, database.Pool, "CORE", "acme/app")
	if err != nil {
		t.Fatalf("read the approved spec: %v", err)
	}
	if len(state.Nodes) != 2 {
		t.Fatalf("the approved spec of CORE's acme/app holds %d nodes, want a-bill-is-sent and billing", len(state.Nodes))
	}
	history := state.Nodes["a-bill-is-sent"]
	if len(history.Versions) != 2 || history.Versions[0].Version != 1 || history.Versions[1].Version != 2 ||
		history.Versions[1].Provenance.Issue != "CORE-1" || !history.Removed() || history.Current() != nil {
		t.Errorf("a-bill-is-sent reads %+v, want versions 1 and 2 by CORE-1, then removed", history)
	}
	if held := history.AsOf(at.Add(90 * time.Second)); held == nil || held.Version != 2 {
		t.Errorf("a-bill-is-sent as of between version 2 and its removal reads %+v, want version 2", held)
	}
	if held := history.AsOf(at); held != nil {
		t.Errorf("a-bill-is-sent as of the time of its first version reads %+v, want none: a fact counts only before that time", held)
	}
	if held := history.AsOf(at.Add(150 * time.Second)); held != nil {
		t.Errorf("a-bill-is-sent as of after its removal reads %+v, want none", held)
	}

	approved, err := state.Approved()
	if err != nil {
		t.Fatalf("build the approved spec: %v", err)
	}
	node := approved.Nodes["a-bill-is-sent"]
	if !node.Removed || len(node.Versions) != 2 || !strings.Contains(node.Versions[1].Document, "A bill is sent once.") ||
		!strings.Contains(node.Versions[1].Document, "kind: behavior") {
		t.Errorf("the approved a-bill-is-sent reads %+v, want removed, with version 2's YAML document", node)
	}
	if billing := approved.Nodes["billing"]; billing.Removed || len(billing.Versions) != 1 || !strings.Contains(billing.Versions[0].Document, "Billing sends each bill.") {
		t.Errorf("the approved billing reads %+v, want one version holding its purpose", billing)
	}

	// A version after the removal brings the node back.
	seedVersion(t, database, "CORE", "acme/app", 3, sent("A bill is sent again."), at.Add(3*time.Minute))
	back, err := ReadNode(ctx, database.Pool, "CORE", "acme/app", "a-bill-is-sent")
	if err != nil {
		t.Fatalf("read a-bill-is-sent: %v", err)
	}
	if back.Removed() || back.Current() == nil || back.Current().Version != 3 {
		t.Errorf("after version 3 a-bill-is-sent reads %+v, want version 3 current", back)
	}

	library, err := Approved(ctx, database.Pool, "CORE", "acme/lib")
	if err != nil {
		t.Fatalf("read the approved spec of acme/lib: %v", err)
	}
	if len(library.Nodes) != 1 || !strings.Contains(library.Nodes["a-bill-is-sent"].Versions[0].Document, "A bill of the library is sent.") {
		t.Errorf("the approved spec of CORE's acme/lib reads %+v, want its own a-bill-is-sent", library)
	}
	if none, err := ReadNode(ctx, database.Pool, "CORE", "acme/app", "a-bill-is-lost"); err != nil || none != nil {
		t.Errorf("a node the approved spec never held reads %+v, %v; want nil", none, err)
	}
}

// The reader refuses a repository that is not one `owner/name`. It reads each node whose address
// starts with the repository's, so `acme` would read the nodes of acme/app as ids such as
// app/a-bill-is-sent, and `acme/app/x` would read an empty spec as if it were one.
func TestTheReaderRefusesARepositoryThatIsNotOneOwnerAndName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	at := time.Date(2026, 11, 30, 7, 0, 0, 0, time.UTC)
	seedVersion(t, database, "CORE", "acme/app", 1, specgraph.Statement{ID: "a-bill-is-sent", Text: "A bill is sent.", Kind: specgraph.Kind("behavior")}, at)

	ctx := context.Background()
	for _, repo := range []string{"acme", "acme/app/x", "acme/", "/app", ""} {
		if state, err := Read(ctx, database.Pool, "CORE", repo); err == nil || !strings.Contains(err.Error(), "not one owner/name") {
			t.Errorf("Read of the repository %q reads %+v, %v; want a refusal of its shape", repo, state.Nodes, err)
		}
		if history, err := ReadNode(ctx, database.Pool, "CORE", repo, "a-bill-is-sent"); err == nil || history != nil {
			t.Errorf("ReadNode of the repository %q reads %+v, %v; want a refusal of its shape", repo, history, err)
		}
		if approved, err := Approved(ctx, database.Pool, "CORE", repo); err == nil {
			t.Errorf("Approved of the repository %q reads %+v; want a refusal of its shape", repo, approved.Nodes)
		}
	}
	if state, err := Read(ctx, database.Pool, "CORE", "acme/app"); err != nil || len(state.Nodes) != 1 {
		t.Errorf("Read of acme/app reads %+v, %v; want its one node", state.Nodes, err)
	}
}
