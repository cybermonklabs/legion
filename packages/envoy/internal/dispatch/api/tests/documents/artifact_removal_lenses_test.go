//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALensOnADeletedDocumentStaysLive(t *testing.T) {
	t.Parallel()
	settle := testserver.NewSettleRigOn(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	document := apitest.EmptyDocument(t, settle.Handler, settle.Issue.Key, "Notes kept.md")
	address := "dispatch://" + settle.Issue.Key + "/artifact/" + document.Slug
	ld := settle.Invoke(t, "alice's trade-off analysis LD on the document", settle.AsAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.Invoke(t, "the second agent's lens LH on FD", settle.AsSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	stood := []string{ld.Address, fd.Address, lh.Address}
	reads := func() map[string]deletedReadAnswer {
		t.Helper()
		answers := map[string]deletedReadAnswer{}
		for _, reader := range []testserver.LensReader{{Login: "alice", As: settle.AsAlice, Lens: ld}, {Login: "the second agent", As: settle.AsSecond, Lens: lh}} {
			for _, route := range []string{"/api/v2/lenses?on=", "/api/v1/references?to="} {
				answers[reader.Login+"'s GET "+route+reader.Lens.Address] = deletedAnswerOf(reader.As(http.MethodGet, route+url.QueryEscape(reader.Lens.Address), nil))
			}
		}
		return answers
	}
	before := reads()
	for read, answer := range before {
		if answer.status != http.StatusOK {
			t.Fatalf("before the delete, %s answers %d %s, want 200", read, answer.status, answer.body)
		}
	}

	for _, step := range []struct {
		name string
		run  func()
	}{
		{"after delete", func() {
			apitest.RemovedDocument(t, settle.Handler, document.ID)
			requireDeletedBy(t, settle.Database, document.ID, "user", "alice")
		}},
		{"after restore", func() { apitest.RestoredDocument(t, settle.Handler, document.ID) }},
	} {
		step.run()
		for _, node := range stood {
			if state := testserver.StoredNodeOf(t, settle.Database, node).State; state != "live" {
				t.Errorf("%s, %s reads %s, want live", step.name, node, state)
			}
		}
		for read, answer := range reads() {
			if answer.status != http.StatusOK {
				t.Errorf("%s, %s answers %d %s, want 200", step.name, read, answer.status, answer.body)
			}
			for _, id := range before[read].ids {
				if !slices.Contains(answer.ids, id) {
					t.Errorf("%s, %s no longer names %s: %s", step.name, read, id, answer.body)
				}
			}
		}
	}
}

func reasoningWrites(t *testing.T, database *store.Store) (nodes, tuples int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes
		        where kind = any($1) or (kind = $2 and id like $3)),
		       (select count(*) from graph_tuples
		        where from_kind = any($1) or (from_kind = $2 and from_id like $3))
	`, []string{graphstore.KindLens, graphstore.KindRisk}, refs.BlockNodeKind, graphstore.KindLens+"/%").Scan(&nodes, &tuples); err != nil {
		t.Fatalf("count the lenses, findings and risks and the tuples out of them: %v", err)
	}
	return nodes, tuples
}

func TestANewLensFindingOrRiskUnderADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aNewLensFindingOrRiskUnderADeletedDocumentIsRefusedOn)
}

func aNewLensFindingOrRiskUnderADeletedDocumentIsRefusedOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	d := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes-d.md", "# D\n\nThe one paragraph of D.\n").Artifact
	address := "dispatch://" + rig.Issue + "/artifact/" + d.Slug
	ld := rig.Invoke(address, graphstore.LensKindPreMortem, "alice", nil)
	lb := rig.Invoke(refs.BlockRef(address, testserver.FirstBlockOf(t, rig.Handler, d.ID)), "trade-off", "alice", nil)
	writes := []struct {
		name, target string
		body         map[string]any
	}{
		{"a lens on D", routes.Lenses(rig.Issue), map[string]any{"on": address, "kind": "trade-off"}},
		{"a finding under LD", routes.Under(rig.Issue, apitest.NodePath(ld.Address, "findings")), map[string]any{"text": "The import holds a lock."}},
		{"a risk under LD", routes.Under(rig.Issue, "/risks"), map[string]any{
			"lens": ld.Address, "heading": "The import stalls.", "early_warning": "Rows stop.", "prevention": "Batch it.",
		}},
		{"a finding under LB, on D's block", routes.Under(rig.Issue, apitest.NodePath(lb.Address, "findings")), map[string]any{"text": "The paragraph says too little."}},
	}

	apitest.MarkDeleted(t, rig.Database, d.ID, 1)
	for _, write := range writes {
		nodes, tuples := reasoningWrites(t, rig.Database)
		apitest.RequireDeletedAnswer(t, "while D is deleted, "+write.name, rig.As()(http.MethodPost, write.target, write.body))
		if afterNodes, afterTuples := reasoningWrites(t, rig.Database); afterNodes != nodes || afterTuples != tuples {
			t.Errorf("while D is deleted, the refused %s moved the lenses, findings and risks from %d to %d and the tuples out of them from %d to %d",
				write.name, nodes, afterNodes, tuples, afterTuples)
		}
	}
	for _, lens := range []issues.LensInvokedForTest{ld, lb} {
		if state := testserver.StoredNodeOf(t, rig.Database, lens.Address).State; state != graphstore.StateLive {
			t.Errorf("while D is deleted, %s reads %s, want live: a lens invoked before the delete stays", lens.Address, state)
		}
	}

	apitest.UnmarkDeleted(t, rig.Database, d.ID)
	for _, write := range writes {
		apitest.Created(t, "once D is restored, "+write.name, rig.As()(http.MethodPost, write.target, write.body))
	}
}

func TestAWriteOnANodeThatStandsOnADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aWriteOnANodeThatStandsOnADeletedDocumentIsRefusedOn)
}

func aWriteOnANodeThatStandsOnADeletedDocumentIsRefusedOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	d := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes-d.md", "# D\n\nThe one paragraph of D.\n").Artifact
	testserver.AwaitSettled(t, rig.Database, d.ID)
	address := "dispatch://" + rig.Issue + "/artifact/" + d.Slug
	ld := rig.Invoke(address, "trade-off", "alice", nil)
	nodes := []struct{ name, address string }{{"D's own node", address}, {"LD, invoked on D before its delete", ld.Address}}
	for _, node := range nodes {
		rig.WriteState(node.address, graphstore.StateProposed)
	}
	tuplesOut := func(address string) int64 {
		t.Helper()
		kind, id, _ := graphkit.DecodeNodeAddressForTest(address)
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2`, refs.StoredKindOf(kind), id)
	}
	type write struct {
		send   func(address string) *httptest.ResponseRecorder
		status int
		code   string
	}
	settle := write{func(address string) *httptest.ResponseRecorder {
		return routes.SettleAs(t, rig.Handler, rig.Issue, address, "alice")
	}, http.StatusOK, ""}
	overtaken := write{func(address string) *httptest.ResponseRecorder {
		return routes.WriteStateAs(t, rig.Handler, rig.Issue, address, graphstore.StateOvertaken, "alice")
	}, http.StatusOK, ""}
	point := func(body map[string]any, status int, code string) write {
		return write{func(address string) *httptest.ResponseRecorder {
			return rig.Post(apitest.NodePath(address, "pointers"), body, "alice")
		}, status, code}
	}
	writes := []struct {
		name string
		on   [2]write
	}{
		{"the settle", [2]write{settle, settle}},
		{"overtaken", [2]write{overtaken, overtaken}},
		{"a pointer", [2]write{
			point(map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerAppendForTest, "to": "botec"}, http.StatusBadRequest, "INVALID_POINTER"),
			point(map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": "trade-off", "to": "botec"}, http.StatusOK, ""),
		}},
	}

	apitest.MarkDeleted(t, rig.Database, d.ID, 1)
	for _, write := range writes {
		for index, node := range nodes {
			what := "while D is deleted, " + write.name + " on " + node.name
			before := tuplesOut(node.address)
			apitest.RequireDeletedAnswer(t, what, write.on[index].send(node.address))
			if after := tuplesOut(node.address); after != before {
				t.Errorf("%s moved the tuples out of it from %d to %d", what, before, after)
			}
			if state := testserver.StoredNodeOf(t, rig.Database, node.address).State; state != graphstore.StateProposed {
				t.Errorf("%s left it %s, want proposed", what, state)
			}
		}
	}

	apitest.UnmarkDeleted(t, rig.Database, d.ID)
	for _, write := range writes {
		for index, node := range nodes {
			want := write.on[index]
			response := want.send(node.address)
			if response.Code != want.status || (want.code != "" && apitest.ResponseCode(t, response) != want.code) {
				t.Errorf("once D is restored, %s on %s: status=%d body=%s, want %d %s",
					write.name, node.name, response.Code, response.Body.String(), want.status, want.code)
			}
		}
	}
}
