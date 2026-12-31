//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt: two broker sessions of one job
// keep their Idempotency-Keys under the job, so each can repeat the other's request, and each is
// an author of its own, so a node that one reserves for its author is no node the other reads.
// With every project public, the other's repeat answers ANSWER_NOT_KEPT at the first answer's
// status and names nothing of the node, and the writer's own repeat and a repeat by a credential
// that reads the node get the kept answer. No repeat writes again.
func TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	under := "/api/v1/issues/" + own.Issue
	spec := "dispatch://" + own.Issue + "/spec"

	type caller func(method, path, key string, body any) *httptest.ResponseRecorder
	session := func(answer func(jkt string) ciphertoken.Introspection, id, token string) caller {
		broker := testserver.NewBrokerCaller(t)
		introspection := answer(broker.Jkt)
		introspection.Session = id
		rig.Broker.Says(token, introspection)
		return func(method, path, key string, body any) *httptest.ResponseRecorder {
			request := broker.Presenting(t, method, path, token, body)
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			return rig.Serve(request)
		}
	}
	writer := session(apitest.LiveJobNamedToken, "ses_job_writer_0001", "the-job's-writing-session")
	other := session(apitest.LiveJobNamedToken, "ses_job_other_00001", "the-job's-other-session")
	read := func(as caller, address string) *httptest.ResponseRecorder {
		return as(http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), "", nil)
	}
	invoked := func(response *httptest.ResponseRecorder) (id, address string) {
		lens := apitest.DecodeBody[issues.LensInvokedForTest](t, response)
		return lens.ID, lens.Address
	}
	found := func(response *httptest.ResponseRecorder) (id, address string) {
		finding := apitest.DecodeBody[issues.LensFindingForTest](t, response)
		return finding.ID, finding.Address
	}
	lensNodes := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = $1 or kind = $2 and id like $3`,
			graphstore.KindLens, refs.BlockNodeKind, graphstore.KindLens+"/%")
	}

	projectLens := writer(http.MethodPost, under+"/lenses", "", map[string]any{"on": spec, "kind": "botec"})
	apitest.RequireTaken(t, "the writing session's project lens", projectLens, http.StatusCreated)
	projectLensID, _ := invoked(projectLens)

	for _, row := range []struct {
		name, key, path string
		body            map[string]any
		written         func(response *httptest.ResponseRecorder) (id, address string)
	}{
		{"lens of /api/v1", "repeat-lens-v1", under + "/lenses",
			map[string]any{"on": spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor}, invoked},
		{"lens of /api/v2", "repeat-lens-v2", "/api/v2/issues/" + own.Issue + "/lenses",
			map[string]any{"on": spec, "kind": "inversion", "visibility": graphstore.VisibilityAuthor}, invoked},
		{"finding", "repeat-finding", under + apitest.NodePath(graphstore.KindLens+"/"+projectLensID, "findings"),
			map[string]any{"text": "The quillwort index is rebuilt by hand.", "visibility": graphstore.VisibilityAuthor}, found},
	} {
		first := writer(http.MethodPost, row.path, row.key, row.body)
		apitest.RequireTaken(t, "the writing session's "+row.name, first, http.StatusCreated)
		id, address := row.written(first)
		apitest.RequireTaken(t, "the writing session's read of its "+row.name, read(writer, address), http.StatusOK)
		apitest.RequireTaken(t, "the other session's read of the writer's "+row.name, read(other, address), http.StatusNotFound)
		nodes := lensNodes()

		repeat := other(http.MethodPost, row.path, row.key, row.body)
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != first.Code || !apitest.Replayed(repeat) || code != contracts.IdempotencyAnswerNotKept {
			t.Fatalf("the other session repeats the writer's %s under its key: status=%d replayed=%t body=%s, want %d %s, replayed",
				row.name, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Code, contracts.IdempotencyAnswerNotKept)
		}
		if strings.Contains(repeat.Body.String(), id) {
			t.Fatalf("the other session's repeat names the writer's %s %s: %s", row.name, id, repeat.Body.String())
		}

		again := writer(http.MethodPost, row.path, row.key, row.body)
		if again.Code != first.Code || !apitest.Replayed(again) {
			t.Fatalf("the writer repeats its %s: status=%d replayed=%t body=%s, want %d, replayed",
				row.name, again.Code, apitest.Replayed(again), again.Body.String(), first.Code)
		}
		if kept, _ := row.written(again); kept != id {
			t.Fatalf("the writer's repeat answers the %s %s, want the kept %s", row.name, kept, id)
		}
		if after := lensNodes(); after != nodes {
			t.Fatalf("the repeats of the %s left %d graph nodes, want the %d before them", row.name, after, nodes)
		}
	}

	hers := session(apitest.LiveNamedToken, "ses_person_session1", "the-person's-session")
	body := map[string]any{"on": spec, "kind": "conway", "visibility": graphstore.VisibilityAuthor}
	const key = "repeat-her-lens"
	first := hers(http.MethodPost, under+"/lenses", key, body)
	apitest.RequireTaken(t, "the person's session's lens", first, http.StatusCreated)
	id, _ := invoked(first)
	again := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, under+"/lenses", body, apitest.BrokerTestPerson, key)
	if again.Code != first.Code || !apitest.Replayed(again) {
		t.Fatalf("the person's sign-in repeats her session's lens, which it reads: status=%d replayed=%t body=%s, want %d, replayed",
			again.Code, apitest.Replayed(again), again.Body.String(), first.Code)
	}
	if kept, _ := invoked(again); kept != id {
		t.Fatalf("the person's sign-in's repeat answers the lens %s, want the kept %s", kept, id)
	}
}
