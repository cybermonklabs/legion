//go:build testhooks

package graph_test

import (
	"fmt"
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
)

// TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt: two broker sessions of one job
// keep their Idempotency-Keys under the job, so each can repeat the other's request, and each is
// an author of its own. With every project public, a repeat of a graph write answers
// ANSWER_NOT_KEPT at the first answer's status, naming nothing of the node, where a fresh read
// refuses its caller a node the kept answer names: one the other session reserved for its author,
// or one a person took to gone after the write. A repeat gets the kept answer where a fresh read
// gives every node it names: the writer's own, the other session's of a node the project sees, a
// person's of the lens her own write took to gone, and a sign-in's of what her session wrote.
func TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	under := "/api/v1/issues/" + own.Issue
	spec := "dispatch://" + own.Issue + "/spec"

	type caller func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder
	session := func(answer func(jkt string) ciphertoken.Introspection, id, token string) caller {
		broker := testserver.NewBrokerCaller(t)
		introspection := answer(broker.Jkt)
		introspection.Session = id
		rig.Broker.Says(token, introspection)
		return func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
			t.Helper()
			request := broker.Presenting(t, method, path, token, body)
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			return rig.Serve(request)
		}
	}
	writer := session(apitest.LiveJobNamedToken, "ses_job_writer_0001", "the-job's-writing-session")
	other := session(apitest.LiveJobNamedToken, "ses_job_other_00001", "the-job's-other-session")
	hers := session(apitest.LiveNamedToken, "ses_person_session1", "the-person's-session")
	person := func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, rig.Handler, method, path, body, apitest.BrokerTestPerson, key)
	}
	read := func(t *testing.T, as caller, address string) *httptest.ResponseRecorder {
		t.Helper()
		return as(t, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), "", nil)
	}
	lens := func(t *testing.T, kind, visibility string) issues.LensInvokedForTest {
		t.Helper()
		written := writer(t, http.MethodPost, under+"/lenses", "", map[string]any{"on": spec, "kind": kind, "visibility": visibility})
		apitest.RequireTaken(t, "the writing session's "+visibility+" "+kind+" lens", written, http.StatusCreated)
		return apitest.DecodeBody[issues.LensInvokedForTest](t, written)
	}
	takeToGone := func(t *testing.T, address string) {
		t.Helper()
		apitest.RequireTaken(t, "the person takes "+address+" to gone",
			apitest.WriteStateAs(t, rig.Handler, own.Issue, address, graphstore.StateGone, apitest.BrokerTestPerson), http.StatusOK)
	}
	reasoningRows := func(t *testing.T) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select
			(select count(*) from graph_nodes where kind in ('lens', 'risk', 'constraint') or kind = 'block' and id like 'lens/%') +
			(select count(*) from graph_tuples where from_kind in ('lens', 'risk', 'constraint') or from_kind = 'block' and from_id like 'lens/%')`)
	}
	requireWithheld := func(t *testing.T, what string, first, repeat *httptest.ResponseRecorder, secret string) {
		t.Helper()
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != first.Code || !apitest.Replayed(repeat) || code != contracts.IdempotencyAnswerNotKept {
			t.Fatalf("%s: status=%d replayed=%t body=%s, want %d %s, replayed",
				what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Code, contracts.IdempotencyAnswerNotKept)
		}
		if strings.Contains(repeat.Body.String(), secret) {
			t.Fatalf("%s names %q: %s", what, secret, repeat.Body.String())
		}
	}
	requireKept := func(t *testing.T, what string, first, repeat *httptest.ResponseRecorder, written func(*testing.T, *httptest.ResponseRecorder) string) {
		t.Helper()
		if repeat.Code != first.Code || !apitest.Replayed(repeat) {
			t.Fatalf("%s: status=%d replayed=%t body=%s, want %d, replayed", what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Code)
		}
		if kept, want := written(t, repeat), written(t, first); kept != want {
			t.Fatalf("%s answers %s, want the kept %s", what, kept, want)
		}
	}
	lensAddress := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[issues.LensInvokedForTest](t, response).Address
	}
	stateAddress := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[issues.NodeStateWrittenForTest](t, response).Node.Address
	}

	for _, row := range []struct {
		name, key string
		status    int
		write     func(t *testing.T) (path string, body map[string]any)
		written   func(t *testing.T, response *httptest.ResponseRecorder) string
	}{
		{"lens of /api/v1", "repeat-lens-v1", http.StatusCreated, func(*testing.T) (string, map[string]any) {
			return under + "/lenses", map[string]any{"on": spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor}
		}, lensAddress},
		{"lens of /api/v2", "repeat-lens-v2", http.StatusCreated, func(*testing.T) (string, map[string]any) {
			return "/api/v2/issues/" + own.Issue + "/lenses", map[string]any{"on": spec, "kind": "inversion", "visibility": graphstore.VisibilityAuthor}
		}, lensAddress},
		{"finding", "repeat-finding", http.StatusCreated, func(t *testing.T) (string, map[string]any) {
			return under + apitest.NodePath(graphstore.KindLens+"/"+lens(t, "botec", graphstore.VisibilityProject).ID, "findings"),
				map[string]any{"text": "The quillwort index is rebuilt by hand.", "visibility": graphstore.VisibilityAuthor}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.LensFindingForTest](t, response).Address
		}},
		{"risk", "repeat-risk", http.StatusCreated, func(t *testing.T) (string, map[string]any) {
			return under + "/risks", map[string]any{
				"lens": lens(t, graphstore.LensKindPreMortem, graphstore.VisibilityProject).Address, "heading": "The brackenridge cache fills the disk.",
				"early_warning": "The disk alarm fires.", "prevention": "Cap the cache.", "visibility": graphstore.VisibilityAuthor,
			}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.RiskWrittenForTest](t, response).Address
		}},
		{"constraint", "repeat-constraint", http.StatusCreated, func(*testing.T) (string, map[string]any) {
			return under + "/constraints", map[string]any{"standard": "The lowmoor standard", "reference": "Its notes", "visibility": graphstore.VisibilityAuthor}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.ConstraintReadForTest](t, response).Address
		}},
		{"pointer", "repeat-pointer", http.StatusOK, func(t *testing.T) (string, map[string]any) {
			trigger := lens(t, "trade-off", graphstore.VisibilityAuthor)
			triggered := lens(t, "conway", graphstore.VisibilityProject)
			return under + apitest.NodePath(graphstore.KindLens+"/"+triggered.ID, "pointers"),
				map[string]any{"kind": graphstore.TupleTriggeredBy, "action": "append", "to": trigger.Address}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.PointerWrittenForTest](t, response).To.Address
		}},
		{"node state", "repeat-state", http.StatusOK, func(t *testing.T) (string, map[string]any) {
			return under + apitest.NodePath(graphstore.KindLens+"/"+lens(t, "botec", graphstore.VisibilityAuthor).ID, "state"),
				map[string]any{"state": graphstore.StateProposed}
		}, stateAddress},
		{"settle", "repeat-settle", http.StatusOK, func(t *testing.T) (string, map[string]any) {
			proposed := graphstore.KindLens + "/" + lens(t, "conway", graphstore.VisibilityAuthor).ID
			apitest.RequireTaken(t, "the writing session proposes its lens",
				writer(t, http.MethodPost, under+apitest.NodePath(proposed, "state"), "", map[string]any{"state": graphstore.StateProposed}), http.StatusOK)
			return under + apitest.NodePath(proposed, "settle"), map[string]any{}
		}, stateAddress},
	} {
		t.Run("the other session's repeat of the writer's own "+row.name, func(t *testing.T) {
			path, body := row.write(t)
			first := writer(t, http.MethodPost, path, row.key, body)
			apitest.RequireTaken(t, "the writing session's "+row.name, first, row.status)
			address := row.written(t, first)
			apitest.RequireTaken(t, "the writing session's read of "+address, read(t, writer, address), http.StatusOK)
			apitest.RequireTaken(t, "the other session's read of "+address, read(t, other, address), http.StatusNotFound)
			before := reasoningRows(t)
			requireWithheld(t, "the other session's repeat", first, other(t, http.MethodPost, path, row.key, body), address)
			requireKept(t, "the writer's repeat", first, writer(t, http.MethodPost, path, row.key, body), row.written)
			if after := reasoningRows(t); after != before {
				t.Fatalf("the repeats left %d rows of reasoning nodes and tuples, want the %d before them", after, before)
			}
		})
	}

	t.Run("the other session's repeat of a project lens that a person then takes to gone", func(t *testing.T) {
		const key, verdict = "repeat-gone-later", "The marramfield rollout waits a week."
		body := map[string]any{"on": spec, "kind": "second-order", "verdict": verdict}
		first := writer(t, http.MethodPost, under+"/lenses", key, body)
		apitest.RequireTaken(t, "the writing session's project lens", first, http.StatusCreated)
		requireKept(t, "the other session's repeat while the lens stands", first, other(t, http.MethodPost, under+"/lenses", key, body), lensAddress)
		takeToGone(t, graphstore.KindLens+"/"+apitest.DecodeBody[issues.LensInvokedForTest](t, first).ID)
		requireWithheld(t, "the other session's repeat once the lens is gone", first, other(t, http.MethodPost, under+"/lenses", key, body), verdict)
	})

	t.Run("a repeat of the write that took a lens to gone", func(t *testing.T) {
		const key = "repeat-took-to-gone"
		path := "/api/v1/issues/" + own.Issue + apitest.NodePath(graphstore.KindLens+"/"+lens(t, "botec", graphstore.VisibilityProject).ID, "state")
		body := map[string]any{"state": graphstore.StateGone}
		first := person(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the person takes the lens to gone", first, http.StatusOK)
		requireKept(t, "the person's repeat", first, person(t, http.MethodPost, path, key, body), stateAddress)
		requireKept(t, "her session's repeat", first, hers(t, http.MethodPost, path, key, body), stateAddress)
	})

	t.Run("the pre-mortem conversion", func(t *testing.T) {
		const key = "repeat-conversion"
		document := apitest.UploadDocument(t, rig.Handler, under, "graph-premortem.md", apitest.ReadPremortemCapture(t).Document.Markdown)
		entries := make([]map[string]any, 0, 11)
		for risk := range 11 {
			entries = append(entries, map[string]any{"risk": risk, "checks": []string{}, "reason": fmt.Sprintf("No check of this tree covers risk %d.", risk)})
		}
		path, body := under+"/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries}
		converted := func(t *testing.T, response *httptest.ResponseRecorder) string {
			t.Helper()
			report := apitest.DecodeBody[struct {
				Lens struct {
					Address *string `json:"address"`
				} `json:"lens"`
			}](t, response)
			if report.Lens.Address == nil {
				t.Fatalf("the conversion answers no lens: %s", response.Body.String())
			}
			return *report.Lens.Address
		}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's conversion", first, http.StatusOK)
		requireKept(t, "the other session's repeat while the lens stands", first, other(t, http.MethodPost, path, key, body), converted)
		lensID := strings.TrimPrefix(converted(t, first), "dispatch://"+graphstore.KindLens+"/")
		takeToGone(t, graphstore.KindLens+"/"+lensID)
		requireWithheld(t, "the other session's repeat once the lens is gone", first, other(t, http.MethodPost, path, key, body), lensID)
	})

	t.Run("a sign-in's repeat of what her session wrote", func(t *testing.T) {
		const key = "repeat-her-lens"
		body := map[string]any{"on": spec, "kind": "conway", "visibility": graphstore.VisibilityAuthor}
		first := hers(t, http.MethodPost, under+"/lenses", key, body)
		apitest.RequireTaken(t, "the person's session's lens", first, http.StatusCreated)
		requireKept(t, "the person's sign-in's repeat", first, person(t, http.MethodPost, under+"/lenses", key, body), lensAddress)
	})
}
