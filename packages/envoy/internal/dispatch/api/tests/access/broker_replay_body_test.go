//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestBrokerReplayRewritesOnlyBrokerRoutesAndKeepsOwnWords(t *testing.T) {
	t.Parallel()
	const stored = `{"code":"GRANT_MOVING","error":"upstream-only diagnostic","answer_id":"answer-1"}`
	const fixed = "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again"
	for _, form := range []apirefusal.Form{apirefusal.V1, apirefusal.V2, apirefusal.V2Problem} {
		replayed := access.ReplayedBrokerBodyForTest(form, nil, http.StatusConflict, []byte(stored))
		var refusal struct {
			dispatchwire.Problem
			AnswerID string `json:"answer_id"`
		}
		if err := json.Unmarshal(replayed, &refusal); err != nil || refusal.Code != "GRANT_MOVING" || refusal.Error != fixed || refusal.AnswerID != "answer-1" {
			t.Errorf("form %v: replay = %s, want GRANT_MOVING in fixed words with answer_id: %v", form, replayed, err)
		}
		if form == apirefusal.V2Problem && (refusal.Type != dispatchwire.ProblemType("GRANT_MOVING") || refusal.Status != http.StatusConflict || refusal.Detail != fixed) {
			t.Errorf("problem replay = %s, want its type, status and fixed detail", replayed)
		}
	}
	for _, row := range []struct {
		name   string
		form   apirefusal.Form
		status int
		broker bool
		body   string
	}{
		{"a plain route that does not relay the broker", apirefusal.V2, http.StatusConflict, false, stored},
		{"a v1 route that does not relay the broker", apirefusal.V1, http.StatusConflict, false, stored},
		{"a successful broker answer", apirefusal.V2Problem, http.StatusOK, true, stored},
		{"Dispatch's own invalid-decision message", apirefusal.V1, http.StatusBadRequest, true, `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`},
		{"Dispatch's own internal error", apirefusal.V1, http.StatusInternalServerError, true, `{"code":"INTERNAL","error":"internal server error"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			replayed := core.ReplayedBodyForTest(row.form, row.status, []byte(row.body))
			if row.broker {
				replayed = access.ReplayedBrokerBodyForTest(row.form, nil, row.status, []byte(row.body))
			}
			if string(replayed) != row.body {
				t.Errorf("replay = %s, want the stored bytes %s", replayed, row.body)
			}
		})
	}
	const oldUndeclared = `{"code":"AGENT_SECRETS_REFUSAL_UNDECLARED","error":"the secrets broker answered 409 GRANT_SHIFTING: upstream-only diagnostic","answer_id":"answer-2"}`
	replayed := access.ReplayedBrokerBodyForTest(apirefusal.V2Problem, nil, http.StatusBadGateway, []byte(oldUndeclared))
	if strings.Contains(string(replayed), "upstream-only diagnostic") || !strings.Contains(string(replayed), `"error":"the secrets broker answered 409 GRANT_SHIFTING"`) || !strings.Contains(string(replayed), `"answer_id":"answer-2"`) {
		t.Errorf("undeclared broker replay = %s, want only the broker's status and code, with answer_id", replayed)
	}
}
