//go:build testhooks

package access_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cipher"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// TestEveryDeclaredBrokerCodeHasAFixedMessage holds each declared broker refusal to one fixed
// message on both API versions and one live-conversion log containing only safe upstream fields.
func TestEveryDeclaredBrokerCodeHasAFixedMessage(t *testing.T) {
	t.Parallel()
	declared := make(map[apicode.Code]bool)
	for _, call := range access.BrokerCallsForTest {
		type answered struct {
			status int
			name   string
			code   apicode.Code
		}
		var answers []answered
		for _, refusal := range call.Refusals {
			answers = append(answers, answered{refusal.Code.Status(), refusal.Code.Name(), refusal.Code})
		}
		for _, account := range access.BrokerAccountRefusalsForTest {
			answers = append(answers, answered{account.BrokerStatus, account.Refusal.Code.Name(), account.Refusal.Code})
		}
		if !call.Missing.Code.IsZero() {
			answers = append(answers, answered{http.StatusNotFound, apicode.NotFound.Name(), call.Missing.Code})
		}
		for _, answer := range answers {
			declared[answer.code] = true
			v2 := relayedBrokerMessage(t, call, core.ApiV2ForTest, answer.status, answer.name, answer.code.Status(), answer.code.Name())
			v1 := relayedBrokerMessage(t, call, core.ApiV1ForTest, answer.status, answer.name, answer.status, answer.name)
			if v1 != v2 && answer.code != call.Missing.Code {
				t.Errorf("%q: the broker's %d %s is answered %q on /api/v1 and %q on /api/v2, want one message", call.Routes, answer.status, answer.name, v1, v2)
			}
		}
	}
	for code := range access.BrokerFixedMessagesForTest {
		if !declared[code] {
			t.Errorf("brokerFixedMessages holds %s, which no brokerCall declares", code)
		}
	}
	for _, calls := range testserver.V2BrokerCalls {
		for _, call := range calls {
			if !slices.ContainsFunc(access.BrokerCallsForTest, func(listed access.BrokerCallForTest) bool { return slices.Equal(listed.Routes, call.Routes) }) {
				t.Errorf("brokerCalls does not hold the call of %q", call.Routes)
			}
		}
	}
}

func brokerClientRefusal(t *testing.T, status int, body []byte) *cipher.Error {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer upstream.Close()
	_, err := cipher.New(upstream.URL, apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken)).Pending(t.Context(), "alice")
	var refusal *cipher.Error
	if !errors.As(err, &refusal) || refusal.Status != status || string(refusal.Body) != string(body) {
		t.Fatalf("broker client error = %#v, want status %d and the upstream body", err, status)
	}
	return refusal
}

func relayedBrokerMessage(t *testing.T, call access.BrokerCallForTest, version core.ApiVersionForTest, brokerStatus int, brokerName string, status int, name string) string {
	t.Helper()
	logs := new(logtest.Recorder)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
	canary := apitest.PlantedCanary()
	var messages []string
	for _, words := range []string{"upstream-only diagnostic: " + canary, "other words of the broker's own"} {
		body, err := json.Marshal(map[string]string{"code": brokerName, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		refused := brokerClientRefusal(t, brokerStatus, body)
		if !strings.Contains(string(refused.Body), words) {
			t.Fatal("the broker client's error does not carry the planted words")
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		before := len(logs.Records())
		requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: version, Name: "GET /api/broker-probe"}), func(w http.ResponseWriter, r *http.Request) {
			if version == core.ApiV2ForTest {
				api.ServerRelayBrokerRefusalV2ForTest(served, w, r, refused, call)
			} else {
				api.ServerRelayBrokerResponseForTest(served, w, r, nil, refused)
			}
		})(response, request)
		code, message := testserver.RefusalOf(t, response)
		if response.Code != status || code != name {
			t.Errorf("%q, /api/v%d: the broker's %d %s is answered %d %s, want %d %s", call.Routes, version, brokerStatus, brokerName, response.Code, code, status, name)
		}
		if message == "" || strings.Contains(response.Body.String(), words) || strings.Contains(response.Body.String(), canary) {
			t.Errorf("%q, /api/v%d: the broker's %d %s worded %q is answered %s, want a nonempty message of none of its words", call.Routes, version, brokerStatus, brokerName, words, response.Body)
		}
		requireBrokerConversionLog(t, logs.Records()[before:], status, name, brokerStatus, brokerName, canary)
		messages = append(messages, message)
	}
	if messages[0] != messages[1] {
		t.Errorf("%q, /api/v%d: the broker's %d %s is answered %q, then %q for other words, want one fixed message", call.Routes, version, brokerStatus, brokerName, messages[0], messages[1])
	}
	return messages[0]
}

func requireBrokerConversionLog(t *testing.T, records []slog.Record, status int, code string, upstreamStatus int, upstreamCode, canary string) {
	t.Helper()
	found := 0
	for _, record := range records {
		fields := apitest.RefusalRecordFields(record)
		if strings.Contains(record.Message+fmt.Sprint(fields), canary) {
			t.Errorf("conversion log holds the upstream canary: %v", fields)
		}
		if record.Message != "dispatch: converted the secrets broker's refusal" {
			continue
		}
		found++
		if fields["code"] != code || fields["status"] != fmt.Sprint(status) ||
			fields["operation"] != "GET /api/broker-probe" || fields["upstream_status"] != fmt.Sprint(upstreamStatus) ||
			!strings.Contains(fields["error_types"], "*cipher.Error") || fields["site"] == "" {
			t.Errorf("conversion fields = %v, want code %s, status %d, operation and safe broker fields", fields, code, status)
		}
		if apicode.IsValidCodeShape(upstreamCode) {
			if fields["upstream_code"] != upstreamCode {
				t.Errorf("upstream_code = %q, want %q", fields["upstream_code"], upstreamCode)
			}
		} else if _, present := fields["upstream_code"]; present {
			t.Errorf("an invalid broker code reached the log: %v", fields)
		}
	}
	if found != 1 {
		t.Fatalf("live conversion logged %d warnings, want one: %v", found, records)
	}
}

func TestAMalformedBrokerCodeKeepsItsRichMembersAndLogsItsConversion(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	upstreamBody := []byte(`{"code":"` + canary + `","error":"refused","answer_id":"answer-malformed","approve_url":"https://secrets.example.com/approve/answer-malformed"}`)
	refusal := brokerClientRefusal(t, http.StatusConflict, upstreamBody)
	if refusal.Code != canary {
		t.Fatal("the broker client did not retain the canary in code")
	}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		logs := new(logtest.Recorder)
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: version, Name: "GET /api/broker-probe"}), func(w http.ResponseWriter, r *http.Request) {
			if version == core.ApiV1ForTest {
				api.ServerRelayBrokerResponseForTest(served, w, r, nil, refusal)
			} else {
				api.ServerRelayBrokerRefusalV2ForTest(served, w, r, refusal, access.BrokerRevokeGrantCallForTest)
			}
		})(response, request)
		wantCode, wantStatus, wantMessage := "AGENT_SECRETS_UNAVAILABLE", http.StatusConflict, "the secrets broker returned an unreadable error"
		if version == core.ApiV2ForTest {
			wantCode, wantStatus, wantMessage = "AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway, "the secrets broker answered 409 naming no code"
		}
		body := apitest.DecodeBody[access.BrokerRefusalV2ForTest](t, response)
		if response.Code != wantStatus || body.Code != wantCode || body.Error != wantMessage || body.AnswerID != "answer-malformed" ||
			body.ApproveURL != "https://secrets.example.com/approve/answer-malformed" || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("v%d malformed broker refusal = %d %s, want its rich members and safe status/code", version, response.Code, response.Body)
		}
		requireBrokerConversionLog(t, logs.Records(), wantStatus, wantCode, http.StatusConflict, canary, canary)
	}
}

func TestBrokerReplayWritesNoLiveConversionLog(t *testing.T) {
	t.Parallel()
	logs := new(logtest.Recorder)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(logs)})
	status := http.StatusConflict
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/broker-probe", nil)
	api.ServerBrokerReplayForTest(served, nil, nil)(response, request, *core.NewHeldRequestKeyForTest(core.HeldRequestKeyFieldsForTest{Status: &status, Kept: true, Headers: http.Header{},
		Response: []byte(`{"code":"GRANT_MOVING","error":"old broker words","answer_id":"answer-log"}`)}), nil)
	if records := logs.Records(); len(records) != 0 {
		t.Fatalf("replay logged %d live conversions, want none: %v", len(records), records)
	}
}

func TestAnUnansweredBrokerLogsItsSafeCauseAndOperation(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	failure := errors.New(canary)
	if !strings.Contains(failure.Error(), canary) {
		t.Fatal("the transport failure holds no canary")
	}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		logs := new(logtest.Recorder)
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: version, Name: "GET /api/broker-probe"}), func(w http.ResponseWriter, r *http.Request) {
			api.ServerWriteBrokerUnansweredForTest(served, w, r, failure)
		})(response, request)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("unanswered broker = %d %s, want a safe 503", response.Code, response.Body)
		}
		code, _ := testserver.RefusalOf(t, response)
		apitest.RequireOwnConversionLog(t, logs.Records(), canary, "dispatch: the secrets broker did not answer", code, http.StatusServiceUnavailable, "GET /api/broker-probe")
	}
}

func TestAnUnreadableBrokerAccountTokenLogsItsSafeCauseAndOperation(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	failure := &cipher.AccountTokenError{Setting: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Path: canary, Err: errors.New(canary)}
	if failure.Path != canary || !strings.Contains(errors.Unwrap(failure).Error(), canary) {
		t.Fatal("the typed account-token error holds no canary")
	}
	if strings.Contains(failure.Error(), canary) {
		t.Fatal("the account-token error exposes its path or cause")
	}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		logs := new(logtest.Recorder)
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: version, Name: "GET /api/broker-probe"}), func(w http.ResponseWriter, r *http.Request) {
			api.ServerWriteBrokerUnansweredForTest(served, w, r, failure)
		})(response, request)
		if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("account-token failure = %d %s, want a safe 500", response.Code, response.Body)
		}
		apitest.RequireOwnConversionLog(t, logs.Records(), canary, "dispatch: cannot read its ServiceAccount token for the secrets broker", "AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", http.StatusInternalServerError, "GET /api/broker-probe")
	}
}
