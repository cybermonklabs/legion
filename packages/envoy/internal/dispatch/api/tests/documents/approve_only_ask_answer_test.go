//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func readAskAsPerson(t *testing.T, rig *testserver.ApproveOnlyRig, ask string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, rig.Handler, http.MethodGet, "/api/v1/asks/"+ask, nil)
}

func TestAnApproveOnlyTokenAnswersAnApprovalAskAndNoOtherAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	for _, version := range testserver.ApproveOnlyVersions {
		t.Run(version.Prefix, func(t *testing.T) {
			asks := testserver.OpenApproveOnlyAsks(t, rig, version)

			const written = "free text written by the approve-only token"
			answered := rig.Serve(version.Answering(t, rig, rig.ApproveOnly, asks.Question, []string{"Yes"}, written))
			if !refusedAsApproveOnly(answered) {
				t.Errorf("the approve-only token's answer of a question ask = %d %s; want 403 %s", answered.Code, answered.Body.String(), contracts.DispatchApproveOnlyToken)
			}
			read := readAskAsPerson(t, rig, asks.Question)
			if read.Code != http.StatusOK || strings.Contains(read.Body.String(), written) {
				t.Errorf("the question after the approve-only token's answer = %d %s; want 200 with no answer of that token", read.Code, read.Body.String())
			}

			approved := rig.Serve(version.Answering(t, rig, rig.ApproveOnly, asks.Approval, []string{"Approve"}, ""))
			if approved.Code != http.StatusOK {
				t.Fatalf("the approve-only token's answer of the approval ask = %d %s; want 200", approved.Code, approved.Body.String())
			}
		})
	}
}

func TestAnApproveOnlyTokenIsRefusedARepeatOfTheAnswerThePersonGaveOnV2(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	asks := testserver.OpenApproveOnlyAsks(t, rig, testserver.ApproveV2)
	answer := func(token string) *httptest.ResponseRecorder {
		return rig.Serve(testserver.ApproveV2.Answering(t, rig, token, asks.Question, []string{"No"}, ""))
	}
	if own := answer(rig.Person); own.Code != http.StatusOK {
		t.Fatalf("the person-scoped token's answer of the question = %d %s; want 200", own.Code, own.Body.String())
	}
	if again := answer(rig.Person); again.Code != http.StatusOK {
		t.Fatalf("the person-scoped token's repeat of its answer = %d %s; want 200, the answer as it stands", again.Code, again.Body.String())
	}
	if repeat := answer(rig.ApproveOnly); !refusedAsApproveOnly(repeat) {
		t.Errorf("the approve-only token's repeat of the person's answer of a question ask = %d %s; want 403 %s", repeat.Code, repeat.Body.String(), contracts.DispatchApproveOnlyToken)
	}
}

func TestAnApproveOnlyTokenSendsNoStateOfAnAskButAnswered(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	asks := testserver.OpenApproveOnlyAsks(t, rig, testserver.ApproveV2)
	for _, ask := range []string{asks.Approval, asks.Question} {
		for _, body := range []map[string]any{
			{"state": "resolved", "reason": "closed by the approve-only token", "actor": apitest.SessionActor()},
			{"state": "retracted", "reason": "closed by the approve-only token", "actor": apitest.SessionActor()},
			{"state": "declined", "reason": "declined by the approve-only token"},
		} {
			refused := rig.Send(t, rig.ApproveOnly, http.MethodPut, testserver.ApproveV2.Prefix+"/asks/"+ask+"/state", body)
			if !refusedAsApproveOnly(refused) {
				t.Errorf("the approve-only token's state %v of ask %s = %d %s; want 403 %s", body["state"], ask, refused.Code, refused.Body.String(), contracts.DispatchApproveOnlyToken)
			}
		}
	}
	for _, ask := range []string{asks.Approval, asks.Question} {
		read := readAskAsPerson(t, rig, ask)
		if strings.Contains(read.Body.String(), `"state":"resolved"`) || strings.Contains(read.Body.String(), "by the approve-only token") {
			t.Errorf("ask %s after the approve-only token's refused states = %s; want it unmoved", ask, read.Body.String())
		}
	}
}

func TestAnApproveOnlyTokenIsRefusedAKeyedAnswerOfAnAskThatIsNoApprovalRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	for _, version := range testserver.ApproveOnlyVersions {
		t.Run(version.Prefix, func(t *testing.T) {
			asks := testserver.OpenApproveOnlyAsks(t, rig, version)
			keyed := func(token, ask, key string, selected []string) *httptest.ResponseRecorder {
				request := version.Answering(t, rig, token, ask, selected, "")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			claims := func(key string) int {
				var held int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			saved, fresh, control := "saved-answer-"+version.Project, "unused-key-"+version.Project, "approval-answer-"+version.Project

			if own := keyed(rig.Person, asks.Question, saved, []string{"No"}); own.Code != http.StatusOK || apitest.Replayed(own) {
				t.Fatalf("the person-scoped token's keyed answer of the question = %d %s (replayed %v); want 200, run", own.Code, own.Body.String(), apitest.Replayed(own))
			}
			if again := keyed(rig.Person, asks.Question, saved, []string{"No"}); again.Code != http.StatusOK || !apitest.Replayed(again) {
				t.Fatalf("the person-scoped token's repeat under its key = %d %s (replayed %v); want 200, replayed", again.Code, again.Body.String(), apitest.Replayed(again))
			}

			stolen := keyed(rig.ApproveOnly, asks.Question, saved, []string{"No"})
			if !refusedAsApproveOnly(stolen) || apitest.Replayed(stolen) {
				t.Errorf("the approve-only token's request under the person's saved key = %d %s (replayed %v); want 403 %s, not replayed",
					stolen.Code, stolen.Body.String(), apitest.Replayed(stolen), contracts.DispatchApproveOnlyToken)
			}
			claimed := keyed(rig.ApproveOnly, asks.Question, fresh, []string{"Yes"})
			if !refusedAsApproveOnly(claimed) || apitest.Replayed(claimed) {
				t.Errorf("the approve-only token's keyed answer of the question = %d %s (replayed %v); want 403 %s, not replayed",
					claimed.Code, claimed.Body.String(), apitest.Replayed(claimed), contracts.DispatchApproveOnlyToken)
			}
			if held := claims(fresh); held != 0 {
				t.Errorf("the refused keyed answer claimed %d keys; want none", held)
			}

			if first := keyed(rig.ApproveOnly, asks.Approval, control, []string{"Approve"}); first.Code != http.StatusOK || apitest.Replayed(first) {
				t.Fatalf("the approve-only token's keyed answer of the approval ask = %d %s (replayed %v); want 200, run", first.Code, first.Body.String(), apitest.Replayed(first))
			}
			if again := keyed(rig.ApproveOnly, asks.Approval, control, []string{"Approve"}); again.Code != http.StatusOK || !apitest.Replayed(again) {
				t.Fatalf("the approve-only token's repeat under its key = %d %s (replayed %v); want 200, replayed", again.Code, again.Body.String(), apitest.Replayed(again))
			}
			if held := claims(control); held != 1 {
				t.Errorf("the approval ask's keyed answer holds %d keys; want one", held)
			}
		})
	}
}

func TestAnApproveOnlyTokensKeyedAnswerKeepsVersionSpecificMalformedAskIDRefusals(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	for _, test := range []struct {
		version testserver.ApproveOnlyVersion
		status  int
		code    string
		message string
	}{
		{version: testserver.ApproveV1, status: http.StatusBadRequest, code: "ASK_ID_INPUT",
			message: "ask id must be a whole uuid or a unique prefix of 8 characters or more"},
		{version: testserver.ApproveV2, status: http.StatusNotFound, code: "ASK_NOT_FOUND",
			message: "no ask has the id not-a-uuid"},
	} {
		t.Run(test.version.Prefix, func(t *testing.T) {
			key := "malformed-ask-answer-" + test.version.Project
			request := test.version.Answering(t, rig, rig.ApproveOnly, "not-a-uuid", []string{"Approve"}, "")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			answer := rig.Serve(request)
			apitest.RequireRefused(t, answer, test.status, test.code)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); refusal.Error != test.message {
				t.Errorf("the malformed ask id refusal = %q, want %q", refusal.Error, test.message)
			}
			if held, replayed := answer.Header().Get(contracts.IdempotencyKeyHeader), answer.Header().Get(contracts.IdempotencyReplayedHeader); held != "" || replayed != "" {
				t.Errorf("the malformed ask id refusal carries Idempotency-Key %q and Idempotency-Replayed %q, want neither", held, replayed)
			}
		})
	}
	var kept int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Errorf("the malformed ask id refusals retained %d request keys, want none", kept)
	}
}
