//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAnApproveOnlyTokensKeyedAnswerItsGateRefusesCarriesNoKeyAndKeepsNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	seeds := &testserver.UnreadableRowSeeds{T: t, Rig: rig}
	routes := []struct {
		label, method, path, code string
		body                      map[string]any
		approval                  string
	}{
		{label: "v1-answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer", code: "NOT_FOUND",
			body: map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
		{label: "v2-answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state", code: "ASK_NOT_FOUND",
			body: map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
	}
	for index := range routes {
		routes[index].approval, _ = seeds.ApprovalRequest("An approval request answered under a key, "+routes[index].label)(t, apitest.UnreadableRowPlace{Project: apitest.PrivateTestProject})
	}
	rig.MakePrivate(t)
	const approveOnly = "the owner's approve-only token"
	rig.Broker.Says(approveOnly, apitest.ApproveOnlyAnswer(rig.Caller.Jkt))
	missing := uuid.NewString()
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			if read := rig.AsPerson(t, http.MethodGet, "/api/v1/asks/"+route.approval, nil); read.Code != http.StatusOK {
				t.Fatalf("the approve-only token's person reads the approval request %s of %s: %d %s, want 200", route.approval, apitest.PrivateTestProject, read.Code, read.Body)
			}
			missingKey, rowKey := "approve-only-"+route.label+"-missing", "approve-only-"+route.label+"-row"
			held := requestKeyCount(t, rig.Database)
			for _, sent := range []struct{ what, id, key string }{
				{"a full id no row holds", missing, missingKey},
				{"the approval request " + route.approval + " of " + apitest.PrivateTestProject + ", which its person reads", route.approval, rowKey},
			} {
				request := rig.Caller.Presenting(t, route.method, strings.Replace(route.path, "{id}", sent.id, 1), approveOnly, route.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, sent.key)
				answer := rig.Serve(request)
				if code, _ := apitest.UnreadableRowRefusal(answer); answer.Code != http.StatusNotFound || code != route.code {
					t.Errorf("%s on %s, under the key %q: %d %s, want 404 %s, the approve-only gate's answer",
						approveOnly, sent.what, sent.key, answer.Code, strings.TrimSpace(answer.Body.String()), route.code)
				}
				if key, replayed := answer.Header().Get(contracts.IdempotencyKeyHeader), answer.Header().Get(contracts.IdempotencyReplayedHeader); key != "" || replayed != "" {
					t.Errorf("%s on %s, under the key %q: answered Idempotency-Key %q and Idempotency-Replayed %q, want neither: the approve-only gate answers before the keyed layer",
						approveOnly, sent.what, sent.key, key, replayed)
				}
			}
			if named := apitest.RequestKeysNaming(t, rig.Database, missingKey, rowKey); len(named) != 0 {
				t.Errorf("request_keys holds rows naming the approve-only token's keys %q and %q: %v, want none: the approve-only gate answers before the keyed layer keeps a key",
					missingKey, rowKey, named)
			}
			if kept := requestKeyCount(t, rig.Database); kept != held {
				t.Errorf("request_keys held %d rows before the approve-only token's two keyed requests and %d after, want no new row", held, kept)
			}
		})
	}
}

func requestKeyCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&count); err != nil {
		t.Fatalf("count the request_keys rows: %v", err)
	}
	return count
}
