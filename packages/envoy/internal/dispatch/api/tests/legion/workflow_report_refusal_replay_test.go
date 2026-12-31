//go:build testhooks

package legion_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestRunReportReplaysFinalProviderRefusalAfterLostReply(t *testing.T) {
	f := testserver.NewReportProviderReplayFixture(t, apitest.SettlementPull+1, http.StatusNotFound)
	key := uuid.NewString()
	first := loseReportAnswer(t, f.Handler, f.Request(t, key), func() {})
	apitest.RequireRefused(t, first, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if apitest.Replayed(first) || first.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		!strings.Contains(apitest.DecodeBody[apirefusal.ErrorBody](t, first).Error, "GitHub answers that the pull request does not exist") {
		t.Fatalf("first answer to the missing pull was %d %s with headers %v", first.Code, first.Body, first.Header())
	}
	f.CheckProviderReads(t, "first submission", http.StatusNotFound)
	f.CheckEffects(t, "first submission", 0)
	f.CheckKeptRefusals(t, key, 1)

	f.AnswerPull(http.StatusOK)
	retry := f.Serve(f.Request(t, key))
	if retry.Code != http.StatusConflict || !bytes.Equal(retry.Body.Bytes(), first.Body.Bytes()) ||
		retry.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		retry.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !apitest.Replayed(retry) {
		t.Errorf("retry after GitHub recovery = %d %s with headers %v, want the original %d %s with the replay marker",
			retry.Code, retry.Body, retry.Header(), first.Code, first.Body)
	}
	f.CheckProviderReads(t, "same-key retry", http.StatusNotFound)
	f.CheckEffects(t, "same-key retry", 0)

	freshKey := uuid.NewString()
	f.RequireAcceptance(t, f.Serve(f.Request(t, freshKey)), freshKey)
	f.CheckProviderReads(t, "fresh key", http.StatusNotFound, http.StatusOK)
	f.CheckEffects(t, "fresh key", 1)
}

func TestRunReportRetriesProviderOutageUnderSameKey(t *testing.T) {
	f := testserver.NewReportProviderReplayFixture(t, apitest.SettlementPull+2, http.StatusServiceUnavailable)
	key := uuid.NewString()
	first := f.Serve(f.Request(t, key))
	apitest.RequireRefused(t, first, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if apitest.Replayed(first) || first.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		!strings.Contains(apitest.DecodeBody[apirefusal.ErrorBody](t, first).Error, "GitHub did not answer with both IDs") {
		t.Fatalf("first answer during the GitHub outage was %d %s with headers %v", first.Code, first.Body, first.Header())
	}
	f.CheckProviderReads(t, "submission during outage", http.StatusServiceUnavailable)
	f.CheckEffects(t, "submission during outage", 0)
	f.CheckKeptRefusals(t, key, 0)

	f.AnswerPull(http.StatusOK)
	f.RequireAcceptance(t, f.Serve(f.Request(t, key)), key)
	f.CheckProviderReads(t, "same-key retry after recovery", http.StatusServiceUnavailable, http.StatusOK)
	f.CheckEffects(t, "same-key retry after recovery", 1)
}

//nolint:paralleltest // it swaps the default logger (CaptureLog).
func TestARunReportsFailedPullReadLogsItsFieldsAndNotItsText(t *testing.T) {
	const (
		number  = apitest.SettlementPull + 3
		message = "dispatch: read the identity of a reported pull request"
	)
	canary := apitest.PlantedCanary()
	logged := apitest.CaptureLog(t)
	f := testserver.NewReportProviderReplayFixture(t, number, http.StatusServiceUnavailable)
	f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", apitest.SettlementRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"message": canary})
	})
	response := f.Serve(f.Request(t, uuid.NewString()))
	apitest.RequireRefused(t, response, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	if strings.Contains(response.Body.String(), canary) || strings.Contains(logged.String(), canary) {
		t.Errorf("the answer or a log line of the report holds GitHub's text: %s\n%s", response.Body, logged.Lines(canary))
	}
	if line := logged.Lines(message); !strings.Contains(line, "error_types=") || !strings.Contains(line, "site=") {
		t.Errorf("the failed read was not logged with its error's fields: %q", line)
	}
}
