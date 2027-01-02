//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt: two broker sessions of one job
// keep their Idempotency-Keys under the job, so each can repeat the other's request, and each is
// an author of its own. With every project public, a repeat of a graph write answers
// ANSWER_NOT_KEPT at the first answer's status, naming nothing of the node, where a fresh read
// refuses its caller a node the kept answer names: one the other session reserved for its author,
// whichever part of the answer names it, or one taken to gone, a lens kind among them, dropped
// from its document or removed after the write. A refused write keeps no answer, and a refusal an
// earlier build kept for the same route is dropped, also where two repeats read it at once, so a
// repeat runs again for its own caller, answers what a fresh request answers and names its key,
// and writes once when it passes; a refusal kept with a commit mark or a recovery point stays, and
// another route's answers KEY_REUSED. A repeat gets the kept answer where a fresh read gives every
// node it names: the writer's own, a lens on a recorded result among them, the other session's of a
// node the project sees, a person's of the lens her own write took to gone, and a sign-in's of what
// her session wrote.
func TestARepeatedGraphWriteGivesItsCallerNoNodeAFreshReadRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	under := "/api/v1/issues/" + own.Issue
	lenses := "/api/v2/issues/" + own.Issue + "/lenses"
	spec := "dispatch://" + own.Issue + "/spec"
	var withheldMu sync.Mutex
	withheldKeys := map[string]int{}
	(*api.ServerKeptSuccessWithheldForTest(rig.Served)) = func(r *http.Request) {
		withheldMu.Lock()
		defer withheldMu.Unlock()
		withheldKeys[r.Header.Get(contracts.IdempotencyKeyHeader)]++
	}

	type sending func(t *testing.T, method, path, key string, body any) *http.Request
	type caller func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder
	session := func(answer func(jkt string) ciphertoken.Introspection, id, token string) sending {
		broker := testserver.NewBrokerCaller(t)
		introspection := answer(broker.Jkt)
		introspection.Session = id
		rig.Broker.Says(token, introspection)
		return func(t *testing.T, method, path, key string, body any) *http.Request {
			t.Helper()
			request := broker.Presenting(t, method, path, token, body)
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			return request
		}
	}
	serving := func(send sending) caller {
		return func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Serve(send(t, method, path, key, body))
		}
	}
	writer := serving(session(apitest.LiveJobNamedToken, "ses_job_writer_0001", "the-job's-writing-session"))
	otherSends := session(apitest.LiveJobNamedToken, "ses_job_other_00001", "the-job's-other-session")
	other := serving(otherSends)
	hers := serving(session(apitest.LiveNamedToken, "ses_person_session1", "the-person's-session"))
	person := func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, rig.Handler, method, path, body, apitest.BrokerTestPerson, key)
	}
	read := func(t *testing.T, as caller, address string) *httptest.ResponseRecorder {
		t.Helper()
		return as(t, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), "", nil)
	}
	lensOf := func(t *testing.T, as caller, kind, visibility string) issues.LensInvokedForTest {
		t.Helper()
		written := as(t, http.MethodPost, lenses, "", map[string]any{"on": spec, "kind": kind, "visibility": visibility})
		apitest.RequireTaken(t, "the "+visibility+" "+kind+" lens", written, http.StatusCreated)
		return apitest.DecodeBody[issues.LensInvokedForTest](t, written)
	}
	lens := func(t *testing.T, kind, visibility string) issues.LensInvokedForTest {
		t.Helper()
		return lensOf(t, writer, kind, visibility)
	}
	takeToGone := func(t *testing.T, address string) {
		t.Helper()
		apitest.RequireTaken(t, "the person takes "+address+" to gone",
			apitest.WriteStateAs(t, rig.Handler, own.Issue, address, graphstore.StateGone, apitest.BrokerTestPerson), http.StatusOK)
	}
	checkOf := func(t *testing.T, title string) (address string, drop func(*testing.T)) {
		t.Helper()
		created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.Key, "title": title, "spec": "# Spec\n\nA passage.", "force": true})
		apitest.RequireTaken(t, "the issue "+title, created, http.StatusCreated)
		issue := apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, created).Key
		verification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
		return refs.BlockRef("dispatch://"+issue+"/artifact/"+verification.Artifact.Slug, "k1"), func(t *testing.T) {
			t.Helper()
			apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", "The checks of this work moved to another issue.\n")
		}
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
		withheldMu.Lock()
		key := repeat.Header().Get(contracts.IdempotencyKeyHeader)
		withheld := withheldKeys[key]
		if withheld > 0 {
			withheldKeys[key]--
		}
		withheldMu.Unlock()
		if withheld == 0 {
			t.Fatalf("%s under %q is ANSWER_NOT_KEPT, but the node check did not withhold its kept success: %s", what, key, repeat.Body.String())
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
	refusedWider := func(t *testing.T, what string, first *httptest.ResponseRecorder) {
		t.Helper()
		if code, _ := testserver.RefusalOf(t, first); first.Code != http.StatusBadRequest || code != apicode.VisibilityWiderThanParent.V1Name() {
			t.Fatalf("%s: status=%d body=%s, want 400 %s", what, first.Code, first.Body.String(), apicode.VisibilityWiderThanParent.V1Name())
		}
	}
	requireRunAgain := func(t *testing.T, what string, fresh, repeat *httptest.ResponseRecorder) {
		t.Helper()
		wantCode, _ := testserver.RefusalOf(t, fresh)
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != fresh.Code || apitest.Replayed(repeat) || code != wantCode {
			t.Fatalf("%s: status=%d replayed=%t body=%s, want what a fresh request answers, not replayed: %d %s",
				what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), fresh.Code, fresh.Body.String())
		}
	}
	requireNamesKey := func(t *testing.T, what string, response *httptest.ResponseRecorder, key string) {
		t.Helper()
		if named := response.Header().Get(contracts.IdempotencyKeyHeader); named != key {
			t.Fatalf("%s names %s %q, want %q", what, contracts.IdempotencyKeyHeader, named, key)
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
	pointerTo := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[nodes.PointerWrittenForTest](t, response).To.Address
	}
	riskAddress := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[issues.RiskWrittenForTest](t, response).Address
	}
	type conversion struct {
		Lens struct {
			Address *string `json:"address"`
		} `json:"lens"`
		Risks []struct {
			Address *string `json:"address"`
		} `json:"risks"`
	}
	operated := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes[0].Address
	}
	operation := func(routes apitest.NodeRoutes, op map[string]any) (method, path string, body map[string]any) {
		return http.MethodPost, routes.Under(own.Issue, "/node-operations"), map[string]any{"ops": []map[string]any{op}}
	}
	converted := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		report := apitest.DecodeBody[conversion](t, response)
		if report.Lens.Address == nil {
			t.Fatalf("the conversion answers no lens: %s", response.Body.String())
		}
		return *report.Lens.Address
	}
	convert := func(t *testing.T, name, key string, firstRiskChecks ...string) (document apitest.UploadedArtifact, path string, body map[string]any, first *httptest.ResponseRecorder) {
		t.Helper()
		document = apitest.UploadDocument(t, rig.Handler, under, name, apitest.ReadPremortemCapture(t).Document.Markdown)
		entries := make([]map[string]any, 0, 11)
		for risk := range 11 {
			checks, reason := []string{}, fmt.Sprintf("No check of this tree covers risk %d.", risk)
			if risk == 0 && len(firstRiskChecks) > 0 {
				checks, reason = firstRiskChecks, "The named check covers risk 0."
			}
			entries = append(entries, map[string]any{"risk": risk, "checks": checks, "reason": reason})
		}
		path, body = under+"/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries}
		first = writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's conversion of "+name, first, http.StatusOK)
		return document, path, body, first
	}

	bothVersions, v2Only := []string{"v1", "v2"}, []string{"v2"}
	for _, row := range []struct {
		name, key string
		status    int
		versions  []string
		write     func(t *testing.T, routes apitest.NodeRoutes) (method, path string, body map[string]any)
		written   func(t *testing.T, response *httptest.ResponseRecorder) string
	}{
		{"lens", "repeat-lens", http.StatusCreated, v2Only, func(_ *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return http.MethodPost, routes.Lenses(own.Issue), map[string]any{"on": spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor}
		}, lensAddress},
		{"lens on a recorded result", "repeat-lens-on-result", http.StatusCreated, v2Only, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			result := refs.StoreRef(refs.ResultNodeKind, testserver.SeedCheckResult(t, rig, own).Result)
			return http.MethodPost, routes.Lenses(own.Issue), map[string]any{"on": result, "kind": "botec", "visibility": graphstore.VisibilityAuthor}
		}, lensAddress},
		{"finding", "repeat-finding", http.StatusCreated, bothVersions, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return http.MethodPost, routes.Under(own.Issue, apitest.NodePath(graphstore.KindLens+"/"+lens(t, "botec", graphstore.VisibilityProject).ID, "findings")),
				map[string]any{"text": "The quillwort index is rebuilt by hand.", "visibility": graphstore.VisibilityAuthor}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.LensFindingForTest](t, response).Address
		}},
		{"risk", "repeat-risk", http.StatusCreated, bothVersions, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return http.MethodPost, routes.Under(own.Issue, "/risks"), map[string]any{
				"lens": lens(t, graphstore.LensKindPreMortem, graphstore.VisibilityProject).Address, "heading": "The brackenridge cache fills the disk.",
				"early_warning": "The disk alarm fires.", "prevention": "Cap the cache.", "visibility": graphstore.VisibilityAuthor,
			}
		}, riskAddress},
		{"constraint", "repeat-constraint", http.StatusCreated, bothVersions, func(_ *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return http.MethodPost, routes.Constraints(own.Issue), map[string]any{"standard": "The lowmoor standard", "reference": "Its notes", "visibility": graphstore.VisibilityAuthor}
		}, func(t *testing.T, response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[issues.ConstraintReadForTest](t, response).Address
		}},
		{"pointer", "repeat-pointer", http.StatusOK, bothVersions, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			trigger := lens(t, "trade-off", graphstore.VisibilityAuthor)
			triggered := lens(t, "conway", graphstore.VisibilityProject)
			return http.MethodPost, routes.Under(own.Issue, apitest.NodePath(graphstore.KindLens+"/"+triggered.ID, "pointers")),
				map[string]any{"kind": graphstore.TupleTriggeredBy, "action": "append", "to": trigger.Address}
		}, pointerTo},
		{"node state", "repeat-state", http.StatusOK, bothVersions, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return routes.State(own.Issue, graphstore.KindLens+"/"+lens(t, "botec", graphstore.VisibilityAuthor).ID, graphstore.StateProposed)
		}, stateAddress},
		{"settle", "repeat-settle", http.StatusOK, bothVersions, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			proposed := graphstore.KindLens + "/" + lens(t, "conway", graphstore.VisibilityAuthor).ID
			apitest.RequireTaken(t, "the writing session proposes its lens",
				writer(t, http.MethodPost, under+apitest.NodePath(proposed, "state"), "", map[string]any{"state": graphstore.StateProposed}), http.StatusOK)
			return routes.Settle(own.Issue, proposed)
		}, stateAddress},
		{"state operation", "repeat-state-op", http.StatusOK, v2Only, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			return operation(routes, stateOp(lens(t, "botec", graphstore.VisibilityAuthor).Address, graphstore.StateProposed))
		}, operated},
		{"pointers operation", "repeat-pointers-op", http.StatusOK, v2Only, func(t *testing.T, routes apitest.NodeRoutes) (string, string, map[string]any) {
			trigger := lens(t, "trade-off", graphstore.VisibilityProject)
			return operation(routes, map[string]any{
				"op": "pointers", "node": lens(t, "conway", graphstore.VisibilityAuthor).Address,
				"kind": graphstore.TupleTriggeredBy, "action": "append", "to": trigger.Address,
			})
		}, operated},
	} {
		for _, version := range row.versions {
			t.Run("the other session's repeat of the writer's own "+row.name+" on /api/"+version, func(t *testing.T) {
				method, path, body := row.write(t, apitest.NodeRoutes{Version: version})
				key := row.key + "-" + version
				before := reasoningRows(t)
				first := writer(t, method, path, key, body)
				apitest.RequireTaken(t, "the writing session's "+row.name, first, row.status)
				written := reasoningRows(t)
				if written == before {
					t.Fatalf("the writing session's %s left %d rows of reasoning nodes and tuples, as many as before it, so the count could not see a repeat that writes", row.name, written)
				}
				address := row.written(t, first)
				apitest.RequireTaken(t, "the writing session's read of "+address, read(t, writer, address), http.StatusOK)
				apitest.RequireTaken(t, "the other session's read of "+address, read(t, other, address), http.StatusNotFound)
				requireWithheld(t, "the other session's repeat", first, other(t, method, path, key, body), address)
				requireKept(t, "the writer's repeat", first, writer(t, method, path, key, body), row.written)
				if after := reasoningRows(t); after != written {
					t.Fatalf("the repeats left %d rows of reasoning nodes and tuples, want the %d before them", after, written)
				}
			})
		}
	}

	t.Run("the other session's repeat of the writer's refused finding", func(t *testing.T) {
		apitest.OnEachNodeRoutes(t, func(t *testing.T, routes apitest.NodeRoutes) {
			key := "repeat-refused-finding-" + routes.Version
			reserved := lens(t, "trade-off", graphstore.VisibilityAuthor)
			path := routes.Under(own.Issue, apitest.NodePath(graphstore.KindLens+"/"+reserved.ID, "findings"))
			body := map[string]any{"text": "Every reader of the project would see this.", "visibility": graphstore.VisibilityProject}
			first := writer(t, http.MethodPost, path, key, body)
			refusedWider(t, "the writing session's project finding under its own lens", first)
			requireNamesKey(t, "the writing session's refused finding", first, key)
			fresh := other(t, http.MethodPost, path, "", body)
			apitest.RequireTaken(t, "the other session's fresh request", fresh, http.StatusNotFound)
			repeat := other(t, http.MethodPost, path, key, body)
			requireRunAgain(t, "the other session's repeat", fresh, repeat)
			requireNamesKey(t, "the other session's repeat", repeat, key)
			_, freshText := testserver.RefusalOf(t, fresh)
			if _, text := testserver.RefusalOf(t, repeat); text != freshText {
				t.Fatalf("the other session's repeat answers %s, want its fresh request's %s", repeat.Body.String(), fresh.Body.String())
			}
			if strings.Contains(repeat.Body.String(), reserved.Address+"#") || strings.Contains(repeat.Body.String(), apicode.VisibilityWiderThanParent.V1Name()) {
				t.Fatalf("the other session's repeat names the refused finding under %s: %s", reserved.Address, repeat.Body.String())
			}
			again := writer(t, http.MethodPost, path, key, body)
			requireRunAgain(t, "the writer's repeat", first, again)
			requireNamesKey(t, "the writer's repeat", again, key)
			before := reasoningRows(t)
			changed := writer(t, http.MethodPost, path, key, map[string]any{"text": "Only the writer would see this.", "visibility": graphstore.VisibilityAuthor})
			if changed.Code != http.StatusCreated || apitest.Replayed(changed) {
				t.Fatalf("the writer's request with another body under the refused request's key: status=%d replayed=%t body=%s, want 201, not replayed, since the key holds nothing",
					changed.Code, apitest.Replayed(changed), changed.Body.String())
			}
			requireNamesKey(t, "the writer's request with another body", changed, key)
			if written := reasoningRows(t); written == before {
				t.Fatalf("the writer's request with another body left the %d rows of reasoning nodes and tuples as they were, want its finding", written)
			}
		})
	})

	t.Run("a refused settle repeated once its lens is proposed", func(t *testing.T) {
		apitest.OnEachNodeRoutes(t, func(t *testing.T, routes apitest.NodeRoutes) {
			key := "repeat-refused-settle-" + routes.Version
			proposed := graphstore.KindLens + "/" + lens(t, "botec", graphstore.VisibilityProject).ID
			method, path, body := routes.Settle(own.Issue, proposed)
			first := writer(t, method, path, key, body)
			if code, _ := testserver.RefusalOf(t, first); first.Code != http.StatusConflict || code != apicode.NodeNotProposed.V1Name() {
				t.Fatalf("the writing session's settle of a live lens: status=%d body=%s, want 409 %s", first.Code, first.Body.String(), apicode.NodeNotProposed.V1Name())
			}
			apitest.RequireTaken(t, "the writing session proposes its lens",
				writer(t, http.MethodPost, under+apitest.NodePath(proposed, "state"), "", map[string]any{"state": graphstore.StateProposed}), http.StatusOK)
			before := reasoningRows(t)
			again := writer(t, method, path, key, body)
			if again.Code != http.StatusOK || apitest.Replayed(again) {
				t.Fatalf("the writing session's repeat of the settle once its lens is proposed: status=%d replayed=%t body=%s, want 200, not replayed",
					again.Code, apitest.Replayed(again), again.Body.String())
			}
			if state := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, again).Node.State; state != graphstore.StateSettled {
				t.Fatalf("the repeat of the settle leaves the lens %s, want %s", state, graphstore.StateSettled)
			}
			if settled := reasoningRows(t); settled == before {
				t.Fatalf("the repeat of the settle left the %d rows of reasoning nodes and tuples as they were, want its write", settled)
			}
			kept := writer(t, method, path, key, body)
			requireKept(t, "the writing session's next repeat of the settle", again, kept, stateAddress)
		})
	})

	t.Run("the repeats of operations on a requirement and on a comment", func(t *testing.T) {
		routes := apitest.NodeRoutes{Version: "v2"}
		message := person(t, http.MethodPost, under+"/messages", "", map[string]any{"body": "Every write keeps its order."})
		apitest.RequireTaken(t, "the person's message", message, http.StatusCreated)
		comment := person(t, http.MethodPost, under+"/comments", "", map[string]any{"body": "The order of the writes."})
		apitest.RequireTaken(t, "the person's comment", comment, http.StatusCreated)
		idOf := func(response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
		source, post := "dispatch://"+own.Issue+"/message/"+idOf(message), "dispatch://"+own.Issue+"/comment/"+idOf(comment)

		method, path, body := operation(routes, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source})
		created := writer(t, method, path, "repeat-create-op", body)
		apitest.RequireTaken(t, "the writing session's requirement", created, http.StatusOK)
		requireKept(t, "the other session's repeat of the create", created, other(t, method, path, "repeat-create-op", body), operated)

		_, _, body = operation(routes, map[string]any{"op": "unsettle", "node": operated(t, created)})
		refused := person(t, method, path, "repeat-refused-unsettle-op", body)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != apicode.NodeNotSettled.Name() {
			t.Fatalf("the person's unsettle of a proposed requirement: status=%d body=%s, want 409 %s", refused.Code, refused.Body.String(), apicode.NodeNotSettled.Name())
		}
		_, _, settle := operation(routes, map[string]any{"op": "settle", "node": operated(t, created)})
		apitest.RequireTaken(t, "the person settles the requirement", person(t, method, path, "", settle), http.StatusOK)
		again := person(t, method, path, "repeat-refused-unsettle-op", body)
		if again.Code != http.StatusOK || apitest.Replayed(again) {
			t.Fatalf("the person's repeat of the unsettle once the requirement is settled: status=%d replayed=%t body=%s, want 200, not replayed",
				again.Code, apitest.Replayed(again), again.Body.String())
		}
		requireKept(t, "the person's next repeat of the unsettle", again, person(t, method, path, "repeat-refused-unsettle-op", body), operated)

		_, _, body = operation(routes, map[string]any{"op": "move", "node": post, "under": operated(t, created)})
		moved := writer(t, method, path, "repeat-move-op", body)
		apitest.RequireTaken(t, "the writing session's move of the comment", moved, http.StatusOK)
		requireKept(t, "the other session's repeat of the move", moved, other(t, method, path, "repeat-move-op", body), operated)
		apitest.SeedExec(t, rig.Database, "reserve the comment for its author", `
			update graph_nodes set visibility = $2 where kind = 'comment' and id = $1
		`, idOf(comment), graphstore.VisibilityAuthor)
		requireWithheld(t, "the other session's repeat of the move of a comment it no longer reads", moved, other(t, method, path, "repeat-move-op", body), post)
	})

	jobKeyLogin := func(t *testing.T, probe string) string {
		t.Helper()
		apitest.RequireTaken(t, "the writing session's keyed lens",
			writer(t, http.MethodPost, lenses, probe, map[string]any{"on": spec, "kind": "botec"}), http.StatusCreated)
		var login string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select login from request_keys where idempotency_key = $1`, probe).Scan(&login); err != nil {
			t.Fatalf("read the login the job's keys are kept under: %v", err)
		}
		return login
	}

	type refusedFinding struct {
		reserved issues.LensInvokedForTest
		path     string
		body     map[string]any
		refused  *httptest.ResponseRecorder
	}
	refuseFinding := func(t *testing.T, text string) refusedFinding {
		t.Helper()
		reserved := lens(t, "trade-off", graphstore.VisibilityAuthor)
		path := under + apitest.NodePath(graphstore.KindLens+"/"+reserved.ID, "findings")
		body := map[string]any{"text": text, "visibility": graphstore.VisibilityProject}
		refused := writer(t, http.MethodPost, path, "", body)
		refusedWider(t, "the writing session's project finding under its own lens", refused)
		return refusedFinding{reserved: reserved, path: path, body: body, refused: refused}
	}
	badRequest := http.StatusBadRequest
	holdFinding := func(t *testing.T, login, key string, finding refusedFinding, status *int, recovery any) {
		t.Helper()
		testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{
			Login: login, Key: key, Pattern: "/api/v1/issues/{key}/nodes/{id}/findings", Status: status, Recovery: recovery,
			Request: apitest.JsonRequest(t, http.MethodPost, finding.path, finding.body, map[string]string{"key": own.Issue, "id": graphstore.KindLens + "/" + finding.reserved.ID}),
		})
		if status != nil {
			apitest.SeedExec(t, rig.Database, "the refusal an earlier build kept under the key", `
				update request_keys set response = $3 where login = $1 and idempotency_key = $2
			`, login, key, finding.refused.Body.Bytes())
		}
	}
	requireNamesNoFinding := func(t *testing.T, what string, finding refusedFinding, response *httptest.ResponseRecorder) {
		t.Helper()
		if strings.Contains(response.Body.String(), finding.reserved.Address+"#") || strings.Contains(response.Body.String(), apicode.VisibilityWiderThanParent.V1Name()) {
			t.Fatalf("%s names the writer's refused finding under %s: %s", what, finding.reserved.Address, response.Body.String())
		}
	}
	requireKeyKeeps := func(t *testing.T, what, login, key string) {
		t.Helper()
		if kept := apitest.CountRows(t, rig.Database, `
			select count(*) from request_keys where login = $1 and idempotency_key = $2 and status = 400
		`, login, key); kept != 1 {
			t.Fatalf("%s: the key holds %d refusals, want the one an earlier build kept", what, kept)
		}
	}
	requireKeptRefusal := func(t *testing.T, what, login, key string, repeat *httptest.ResponseRecorder) {
		t.Helper()
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusBadRequest || !apitest.Replayed(repeat) || code != apicode.VisibilityWiderThanParent.V1Name() {
			t.Fatalf("%s: status=%d replayed=%t body=%s, want the kept 400 %s, replayed",
				what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), apicode.VisibilityWiderThanParent.V1Name())
		}
		requireKeyKeeps(t, what, login, key)
	}

	t.Run("the other session's repeat of a refusal that an earlier build kept", func(t *testing.T) {
		const key = "repeat-earlier-kept-refusal"
		login := jobKeyLogin(t, "repeat-earlier-login")
		finding := refuseFinding(t, "Every reader of the project would see this, an earlier build kept.")
		holdFinding(t, login, key, finding, &badRequest, nil)
		fresh := other(t, http.MethodPost, finding.path, "", finding.body)
		apitest.RequireTaken(t, "the other session's fresh request", fresh, http.StatusNotFound)
		repeat := other(t, http.MethodPost, finding.path, key, finding.body)
		requireRunAgain(t, "the other session's repeat", fresh, repeat)
		requireNamesKey(t, "the other session's repeat", repeat, key)
		_, freshText := testserver.RefusalOf(t, fresh)
		if _, text := testserver.RefusalOf(t, repeat); text != freshText {
			t.Fatalf("the other session's repeat answers %s, want its fresh request's %s", repeat.Body.String(), fresh.Body.String())
		}
		requireNamesNoFinding(t, "the other session's repeat", finding, repeat)
	})

	t.Run("the writing session's repeat of a refusal that an earlier build kept and marked committed", func(t *testing.T) {
		const key = "repeat-earlier-committed"
		login := jobKeyLogin(t, "repeat-earlier-committed-login")
		finding := refuseFinding(t, "Every reader of the project would see this, once committed.")
		holdFinding(t, login, key, finding, &badRequest, nil)
		apitest.SeedExec(t, rig.Database, "the commit mark of the earlier build's request", `
			update request_keys set committed_at = now() where login = $1 and idempotency_key = $2
		`, login, key)
		requireKeptRefusal(t, "the writing session's repeat", login, key, writer(t, http.MethodPost, finding.path, key, finding.body))
	})

	t.Run("the writing session's repeat of a refusal that an earlier build kept with a recovery point", func(t *testing.T) {
		const key = "repeat-earlier-recovery"
		login := jobKeyLogin(t, "repeat-earlier-recovery-login")
		finding := refuseFinding(t, "Every reader of the project would see this, once recovered.")
		holdFinding(t, login, key, finding, &badRequest, map[string]any{core.PointOutside: true})
		requireKeptRefusal(t, "the writing session's repeat", login, key, writer(t, http.MethodPost, finding.path, key, finding.body))
	})

	t.Run("the other session's repeat under a key that keeps another route's refusal", func(t *testing.T) {
		const key = "repeat-earlier-other-route"
		login := jobKeyLogin(t, "repeat-earlier-other-route-login")
		finding := refuseFinding(t, "Every reader of the project would see this, on another route.")
		testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{
			Login: login, Key: key, Pattern: "/api/v1/issues", Status: &badRequest,
			Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.Key, "title": "An issue an earlier build refused"}, nil),
		})
		repeat := other(t, http.MethodPost, finding.path, key, finding.body)
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
			t.Fatalf("the other session's repeat: status=%d body=%s, want 422 %s", repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyReused)
		}
		requireKeyKeeps(t, "the other session's repeat", login, key)
	})

	t.Run("two simultaneous repeats of a write whose refusal an earlier build kept", func(t *testing.T) {
		const key = "repeat-earlier-twice"
		login := jobKeyLogin(t, "repeat-earlier-twice-login")
		finding := refuseFinding(t, "Every reader of the project would see this, twice over.")
		path, body := lenses, map[string]any{"on": spec, "kind": "botec"}
		testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{
			Login: login, Key: key, Pattern: "/api/v2/issues/{key}/lenses", Status: &badRequest,
			Request: apitest.JsonRequest(t, http.MethodPost, path, body, map[string]string{"key": own.Issue}),
		})
		apitest.SeedExec(t, rig.Database, "the refusal an earlier build kept under the key", `
			update request_keys set response = $3 where login = $1 and idempotency_key = $2
		`, login, key, finding.refused.Body.Bytes())
		before := reasoningRows(t)
		fresh := other(t, http.MethodPost, path, "", body)
		apitest.RequireTaken(t, "the other session's fresh lens", fresh, http.StatusCreated)
		freshLens := apitest.DecodeBody[issues.LensInvokedForTest](t, fresh)
		oneWrite := reasoningRows(t) - before
		if oneWrite <= 0 {
			t.Fatalf("the other session's fresh lens moved %d rows of reasoning nodes and tuples, so the count could not see a second write", oneWrite)
		}
		holder, err := rig.Database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the transaction that holds the key: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(context.Background(), `
			select 1 from request_keys where login = $1 and idempotency_key = $2 for update
		`, login, key); err != nil {
			t.Fatalf("hold the key's row: %v", err)
		}
		requests := []*http.Request{
			otherSends(t, http.MethodPost, path, key, body),
			otherSends(t, http.MethodPost, path, key, body),
		}
		before = reasoningRows(t)
		answers := make(chan servedAnswer, len(requests))
		for _, request := range requests {
			go func() { answers <- servedAnswer{rig.Serve(request)} }()
		}
		reading := testwait.ReadingContext(t)
		testwait.UntilBeforeAnswer(t, "both repeats to queue behind the held row", "a repeat", answers, func() (int, bool) {
			waiting, err := storetest.LockWaiters(reading, holder)
			if err != nil {
				t.Fatalf("read the repeats waiting on the held row: %v", err)
			}
			return waiting, waiting >= len(requests)
		})
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let the repeats read the key: %v", err)
		}
		var ran, second *httptest.ResponseRecorder
		for range requests {
			repeat := (<-answers).ResponseRecorder
			requireNamesKey(t, "one of two simultaneous repeats", repeat, key)
			requireNamesNoFinding(t, "one of two simultaneous repeats", finding, repeat)
			if repeat.Code == http.StatusCreated && !apitest.Replayed(repeat) && ran == nil {
				ran = repeat
			} else {
				second = repeat
			}
		}
		if ran == nil {
			t.Fatalf("neither of two simultaneous repeats ran as a fresh request does (%d): %d %s", fresh.Code, second.Code, second.Body.String())
		}
		if lens := apitest.DecodeBody[issues.LensInvokedForTest](t, ran); lens.On != freshLens.On || lens.Kind != freshLens.Kind || lens.Address == freshLens.Address {
			t.Fatalf("the repeat that ran answers %s, want a new lens as the fresh request's %s", ran.Body.String(), fresh.Body.String())
		}
		code, _ := testserver.RefusalOf(t, second)
		switch {
		case second.Code == http.StatusCreated && apitest.Replayed(second):
			if kept, want := lensAddress(t, second), lensAddress(t, ran); kept != want {
				t.Fatalf("the other repeat replays %s, want the lens the first wrote, %s", kept, want)
			}
		case second.Code == http.StatusConflict && code == contracts.IdempotencyKeyInFlight:
		default:
			t.Fatalf("the other of two simultaneous repeats: status=%d replayed=%t body=%s, want the first's 201 replayed or 409 %s",
				second.Code, apitest.Replayed(second), second.Body.String(), contracts.IdempotencyKeyInFlight)
		}
		if written := reasoningRows(t) - before; written != oneWrite {
			t.Fatalf("two simultaneous repeats wrote %d rows of reasoning nodes and tuples, want the %d of one write", written, oneWrite)
		}
	})

	t.Run("the other session's repeat found in flight, whose key an earlier build then answers with its refusal", func(t *testing.T) {
		const key = "repeat-earlier-in-flight"
		login := jobKeyLogin(t, "repeat-earlier-in-flight-login")
		finding := refuseFinding(t, "Every reader of the project would see this, while it ran.")
		holdFinding(t, login, key, finding, nil, nil)
		var answered error
		(*api.ServerRepeatFoundInFlightForTest(rig.Served)) = func() {
			_, answered = rig.Database.Pool.Exec(context.Background(), `
				update request_keys set status = 400, response = $3, leased_at = null where login = $1 and idempotency_key = $2
			`, login, key, finding.refused.Body.Bytes())
		}
		t.Cleanup(func() { (*api.ServerRepeatFoundInFlightForTest(rig.Served)) = nil })
		repeat := other(t, http.MethodPost, finding.path, key, finding.body)
		if answered != nil {
			t.Fatalf("the earlier build's refusal under the key: %v", answered)
		}
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
			t.Fatalf("the other session's repeat found in flight: status=%d body=%s, want 409 %s, as for a key that holds nothing",
				repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyInFlight)
		}
		requireNamesNoFinding(t, "the other session's repeat", finding, repeat)
		fresh := other(t, http.MethodPost, finding.path, "", finding.body)
		apitest.RequireTaken(t, "the other session's fresh request", fresh, http.StatusNotFound)
		requireRunAgain(t, "the other session's next repeat", fresh, other(t, http.MethodPost, finding.path, key, finding.body))
	})

	t.Run("the other session's repeat of a lens whose finding a person then takes to gone", func(t *testing.T) {
		const key, text = "repeat-finding-gone", "The heathmoor index drifts by a day."
		path, body := lenses, map[string]any{"on": spec, "kind": "inversion", "visibility": graphstore.VisibilityProject, "findings": []string{text}}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's lens with a finding", first, http.StatusCreated)
		requireKept(t, "the other session's repeat while the finding stands", first, other(t, http.MethodPost, path, key, body), lensAddress)
		invoked := apitest.DecodeBody[issues.LensInvokedForTest](t, first)
		takeToGone(t, invoked.Findings[0].Address)
		apitest.RequireTaken(t, "the other session's read of the lens once its finding is gone", read(t, other, invoked.Address), http.StatusOK)
		requireWithheld(t, "the other session's repeat once the finding is gone", first, other(t, http.MethodPost, path, key, body), text)
	})

	t.Run("the other session's repeat of a project lens that the writer's own lens triggered", func(t *testing.T) {
		const key = "repeat-lens-triggered"
		trigger := lens(t, "trade-off", graphstore.VisibilityAuthor)
		path, body := lenses, map[string]any{"on": spec, "kind": "second-order", "visibility": graphstore.VisibilityProject, "triggered_by": trigger.Address}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's project lens", first, http.StatusCreated)
		apitest.RequireTaken(t, "the other session's read of the project lens", read(t, other, lensAddress(t, first)), http.StatusOK)
		requireWithheld(t, "the other session's repeat", first, other(t, http.MethodPost, path, key, body), trigger.ID)
		requireKept(t, "the writer's repeat", first, writer(t, http.MethodPost, path, key, body), lensAddress)
	})

	t.Run("the other session's repeat of a pointer from the writer's own lens", func(t *testing.T) {
		const key = "repeat-pointer-node"
		to := lens(t, "botec", graphstore.VisibilityProject)
		from := lens(t, "trade-off", graphstore.VisibilityAuthor)
		path := under + apitest.NodePath(graphstore.KindLens+"/"+from.ID, "pointers")
		body := map[string]any{"kind": graphstore.TupleTriggeredBy, "action": "append", "to": to.Address}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's pointer from its own lens", first, http.StatusOK)
		requireWithheld(t, "the other session's repeat", first, other(t, http.MethodPost, path, key, body), from.ID)
		requireKept(t, "the writer's repeat", first, writer(t, http.MethodPost, path, key, body), pointerTo)
	})

	t.Run("the other session's repeat of a retarget away from the writer's own lens", func(t *testing.T) {
		const key = "repeat-pointer-from"
		from := lens(t, "trade-off", graphstore.VisibilityAuthor)
		to := lens(t, "botec", graphstore.VisibilityProject)
		node := lens(t, "conway", graphstore.VisibilityProject)
		path := under + apitest.NodePath(graphstore.KindLens+"/"+node.ID, "pointers")
		apitest.RequireTaken(t, "the writing session's pointer at its own lens",
			writer(t, http.MethodPost, path, "", map[string]any{"kind": graphstore.TupleTriggeredBy, "action": "append", "to": from.Address}), http.StatusOK)
		body := map[string]any{"kind": graphstore.TupleTriggeredBy, "action": "retarget", "to": to.Address, "from": from.Address}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's retarget", first, http.StatusOK)
		requireWithheld(t, "the other session's repeat", first, other(t, http.MethodPost, path, key, body), from.ID)
		requireKept(t, "the writer's repeat", first, writer(t, http.MethodPost, path, key, body), pointerTo)
	})

	t.Run("the other session's repeat of a risk whose check a new version then drops", func(t *testing.T) {
		const key, heading = "repeat-risk-check", "The thornbury queue backs up."
		check, drop := checkOf(t, "The work whose check a risk names")
		path, body := under+"/risks", map[string]any{
			"lens": lens(t, graphstore.LensKindPreMortem, graphstore.VisibilityProject).Address, "heading": heading,
			"early_warning": "The queue depth climbs.", "prevention": "Drain the queue hourly.", "prevented_by": check,
		}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's risk", first, http.StatusCreated)
		requireKept(t, "the other session's repeat while the check stands", first, other(t, http.MethodPost, path, key, body), riskAddress)
		drop(t)
		requireWithheld(t, "the other session's repeat once the check is dropped", first, other(t, http.MethodPost, path, key, body), heading)
	})

	t.Run("the other session's repeat of a project lens that a person then takes to gone", func(t *testing.T) {
		const key, verdict = "repeat-gone-later", "The marramfield rollout waits a week."
		body := map[string]any{"on": spec, "kind": "second-order", "verdict": verdict}
		first := writer(t, http.MethodPost, lenses, key, body)
		apitest.RequireTaken(t, "the writing session's project lens", first, http.StatusCreated)
		requireKept(t, "the other session's repeat while the lens stands", first, other(t, http.MethodPost, lenses, key, body), lensAddress)
		takeToGone(t, graphstore.KindLens+"/"+apitest.DecodeBody[issues.LensInvokedForTest](t, first).ID)
		requireWithheld(t, "the other session's repeat once the lens is gone", first, other(t, http.MethodPost, lenses, key, body), verdict)
	})

	t.Run("the other session's repeat of a lens whose kind is then taken to gone", func(t *testing.T) {
		const key, kind = "repeat-lens-of-a-gone-kind", "repeat-kind-gone"
		ctx := context.Background()
		inTransaction := func(t *testing.T, what string, write func(tx pgx.Tx) error) {
			t.Helper()
			tx, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", what, err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := write(tx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", what, err)
			}
		}
		inTransaction(t, "add the lens kind", func(tx pgx.Tx) error {
			_, err := graphstore.AddLensKind(ctx, tx, graphstore.LensKind{
				ID: kind, Words: "a kind the catalogue later retires", Source: "A source the test names", Reference: "Section 1",
			}, time.Now().UTC())
			return err
		})
		path, body := lenses, map[string]any{"on": spec, "kind": kind, "visibility": graphstore.VisibilityProject}
		first := writer(t, http.MethodPost, path, key, body)
		apitest.RequireTaken(t, "the writing session's lens of the added kind", first, http.StatusCreated)
		requireKept(t, "the other session's repeat while the kind stands", first, other(t, http.MethodPost, path, key, body), lensAddress)
		inTransaction(t, "take the lens kind to gone", func(tx pgx.Tx) error {
			node, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindLensKind, kind)
			if err != nil || !found {
				return fmt.Errorf("read the lens kind: found=%t: %w", found, err)
			}
			_, err = graphstore.WriteState(ctx, tx, []graphstore.Node{node}, graphstore.StateGone, time.Now().UTC(), model.Actor{Kind: "system", ID: "lens-kind-retire"})
			return err
		})
		apitest.RequireTaken(t, "the other session's read of the lens once its kind is gone", read(t, other, lensAddress(t, first)), http.StatusOK)
		apitest.RequireRefused(t, other(t, http.MethodPost, path, "", body),
			http.StatusBadRequest, apicode.InvalidPointer.V1Name(), kind)
		requireWithheld(t, "the other session's repeat once the kind is gone", first, other(t, http.MethodPost, path, key, body), kind)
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
		_, path, body, first := convert(t, "graph-premortem.md", key)
		requireKept(t, "the other session's repeat while the lens stands", first, other(t, http.MethodPost, path, key, body), converted)
		lensID := strings.TrimPrefix(converted(t, first), "dispatch://"+graphstore.KindLens+"/")
		takeToGone(t, graphstore.KindLens+"/"+lensID)
		requireWithheld(t, "the other session's repeat once the lens is gone", first, other(t, http.MethodPost, path, key, body), lensID)
	})

	t.Run("the pre-mortem conversion whose risk a person then takes to gone", func(t *testing.T) {
		const key = "repeat-conversion-risk"
		_, path, body, first := convert(t, "graph-premortem-risk.md", key)
		requireKept(t, "the other session's repeat while its risks stand", first, other(t, http.MethodPost, path, key, body), converted)
		risks := apitest.DecodeBody[conversion](t, first).Risks
		if len(risks) == 0 || risks[0].Address == nil {
			t.Fatalf("the conversion answers no first risk: %s", first.Body.String())
		}
		risk := strings.TrimPrefix(*risks[0].Address, "dispatch://")
		takeToGone(t, risk)
		requireWithheld(t, "the other session's repeat once a risk is gone", first, other(t, http.MethodPost, path, key, body),
			strings.TrimPrefix(risk, graphstore.KindRisk+"/"))
	})

	t.Run("the pre-mortem conversion whose check a new version then drops", func(t *testing.T) {
		const key = "repeat-conversion-check"
		check, drop := checkOf(t, "The work whose check a conversion names")
		_, path, body, first := convert(t, "graph-premortem-check.md", key, check)
		requireKept(t, "the other session's repeat while the check stands", first, other(t, http.MethodPost, path, key, body), converted)
		drop(t)
		requireWithheld(t, "the other session's repeat once the check is dropped", first, other(t, http.MethodPost, path, key, body),
			strings.TrimPrefix(converted(t, first), "dispatch://"+graphstore.KindLens+"/"))
	})

	t.Run("the pre-mortem conversion whose document is then removed", func(t *testing.T) {
		const key = "repeat-conversion-removed"
		document, path, body, first := convert(t, "graph-premortem-removed.md", key)
		requireKept(t, "the other session's repeat while the document stands", first, other(t, http.MethodPost, path, key, body), converted)
		apitest.RemoveAsTheReleaseBefore(t, rig.Database, document.Artifact)
		requireWithheld(t, "the other session's repeat once the document is removed", first, other(t, http.MethodPost, path, key, body),
			strings.TrimPrefix(converted(t, first), "dispatch://"+graphstore.KindLens+"/"))
	})

	t.Run("a sign-in's repeat of what her session wrote", func(t *testing.T) {
		const key = "repeat-her-lens"
		body := map[string]any{"on": spec, "kind": "conway", "visibility": graphstore.VisibilityAuthor}
		first := hers(t, http.MethodPost, lenses, key, body)
		apitest.RequireTaken(t, "the person's session's lens", first, http.StatusCreated)
		requireKept(t, "the person's sign-in's repeat", first, person(t, http.MethodPost, lenses, key, body), lensAddress)
	})
}

// TestARepeatedGraphWriteReadsAnOwedSpecsBlocksAsAFreshReadDoes: while a document's block index is
// owed, a repeat of a keyed lens on one of its decisions reads that decision as the fresh lens read
// of it does, before and after the reconciliation indexes the owed version. It gives the kept lens
// on a decision the owed version states that the index does not hold yet, on one the owed version
// keeps, and on one the owed version states of a document an earlier build marked deleted; it
// withholds the kept lens on a decision the owed version drops that the index of the version before
// still holds.
func TestARepeatedGraphWriteReadsAnOwedSpecsBlocksAsAFreshReadDoes(t *testing.T) {
	t.Parallel()
	type watched struct {
		handler  http.Handler
		issue    string
		withheld func(key string) int
	}
	watch := func(handler http.Handler, served *api.ServerForTest, issue string) watched {
		var mu sync.Mutex
		withheld := map[string]int{}
		(*api.ServerKeptSuccessWithheldForTest(served)) = func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			withheld[r.Header.Get(contracts.IdempotencyKeyHeader)]++
		}
		return watched{handler: handler, issue: issue, withheld: func(key string) int {
			mu.Lock()
			defer mu.Unlock()
			return withheld[key]
		}}
	}
	lensOn := func(t *testing.T, at watched, key, on string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, at.handler, http.MethodPost, "/api/v2/issues/"+at.issue+"/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice", key)
	}
	requireRead := func(t *testing.T, at watched, what, on string, want bool) {
		t.Helper()
		fresh := apitest.DispatchRequest(t, at.handler, http.MethodGet, "/api/v2/lenses?on="+url.QueryEscape(on), nil, "alice")
		if (fresh.Code == http.StatusOK) != want {
			t.Fatalf("a fresh read of %s answers %d %s, want it read: %t", what, fresh.Code, fresh.Body.String(), want)
		}
	}
	addressOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[issues.LensInvokedForTest](t, response).Address
	}
	requireKept := func(t *testing.T, at watched, what, key, on string, first *httptest.ResponseRecorder) {
		t.Helper()
		before := at.withheld(key)
		repeat := lensOn(t, at, key, on)
		if repeat.Code != first.Code || !apitest.Replayed(repeat) || addressOf(t, repeat) != addressOf(t, first) || at.withheld(key) != before {
			t.Fatalf("%s: status=%d replayed=%t withheld=%d body=%s, want the kept %d %s, replayed", what, repeat.Code, apitest.Replayed(repeat), at.withheld(key)-before, repeat.Body.String(), first.Code, first.Body.String())
		}
	}
	requireWithheld := func(t *testing.T, at watched, what, key, on string, first *httptest.ResponseRecorder) {
		t.Helper()
		before := at.withheld(key)
		repeat := lensOn(t, at, key, on)
		if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != first.Code || !apitest.Replayed(repeat) || code != contracts.IdempotencyAnswerNotKept || at.withheld(key) != before+1 {
			t.Fatalf("%s: status=%d replayed=%t withheld=%d body=%s, want %d %s, replayed, withheld once by the node check", what, repeat.Code, apitest.Replayed(repeat), at.withheld(key)-before, repeat.Body.String(), first.Code, contracts.IdempotencyAnswerNotKept)
		}
	}

	t.Run("a lens on a decision the owed version states", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewOwedSpecRig(t)
		at := watch(rig.Handler, rig.Served, rig.Issue)
		decision := rig.Address("d1")
		first := lensOn(t, at, "owed-decision", decision)
		apitest.RequireTaken(t, "a lens on the owed version's decision", first, http.StatusCreated)
		requireRead(t, at, "the owed version's decision", decision, true)
		requireKept(t, at, "the repeat of the lens while the index is owed", "owed-decision", decision, first)
		rig.Reconcile()
		requireRead(t, at, "the decision once indexed", decision, true)
		requireKept(t, at, "the repeat of the lens once indexed", "owed-decision", decision, first)
	})

	t.Run("a lens on a decision the owed version drops, and on one it keeps", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewOwedSpecRig(t)
		at := watch(rig.Handler, rig.Served, rig.Issue)
		rig.Reconcile()
		dropped, kept := rig.Address("d2"), rig.Address("d1")
		onDropped := lensOn(t, at, "dropped-decision", dropped)
		apitest.RequireTaken(t, "a lens on the indexed decision d2", onDropped, http.StatusCreated)
		onKept := lensOn(t, at, "kept-decision", kept)
		apitest.RequireTaken(t, "a lens on the indexed decision d1", onKept, http.StatusCreated)
		owed := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "spec.md", rig.SecondVersion("d2"))
		rig.Owed = owed.Version.Number
		if indexed := apitest.BlockIndexVersion(t, rig.Database, rig.SpecID); indexed != nil {
			t.Fatalf("version %d of the spec is indexed at %d, want its block index owed", rig.Owed, *indexed)
		}
		requireRead(t, at, "the decision the owed version drops", dropped, false)
		requireRead(t, at, "the decision the owed version keeps", kept, true)
		requireWithheld(t, at, "the repeat of the lens on the dropped decision while the index is owed", "dropped-decision", dropped, onDropped)
		requireKept(t, at, "the repeat of the lens on the kept decision while the index is owed", "kept-decision", kept, onKept)
		rig.Reconcile()
		requireRead(t, at, "the dropped decision once indexed", dropped, false)
		requireRead(t, at, "the kept decision once indexed", kept, true)
		requireWithheld(t, at, "the repeat of the lens on the dropped decision once indexed", "dropped-decision", dropped, onDropped)
		requireKept(t, at, "the repeat of the lens on the kept decision once indexed", "kept-decision", kept, onKept)
	})

	t.Run("a lens on a stated decision of an owed document an earlier build marked deleted", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewOwedSpecRig(t)
		at := watch(rig.Handler, rig.Served, rig.Issue)
		decision := rig.Address("d1")
		first := lensOn(t, at, "deleted-decision", decision)
		apitest.RequireTaken(t, "a lens on the owed version's decision", first, http.StatusCreated)
		apitest.MarkDeleted(t, rig.Database, rig.SpecID, 1)
		requireRead(t, at, "the owed version's decision once the document is marked deleted", decision, true)
		requireKept(t, at, "the repeat of the lens once the document is marked deleted", "deleted-decision", decision, first)
	})
}

type servedAnswer struct{ *httptest.ResponseRecorder }

func (answer servedAnswer) String() string {
	return fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
}
