//go:build testhooks

package artifacts_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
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

func TestAnApproveOnlyTokenSendsNoStateOfAnAskButAnsweredAndOpen(t *testing.T) {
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

func TestAnApproveOnlyTokenTakesBackItsApprovalAndNoAnswerOfAnotherAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	asks := testserver.OpenApproveOnlyAsks(t, rig, testserver.ApproveV2)
	answered := func(token, ask, selected string) model.AskAnswer {
		t.Helper()
		response := rig.Serve(testserver.ApproveV2.Answering(t, rig, token, ask, []string{selected}, ""))
		if response.Code != http.StatusOK {
			t.Fatalf("the answer %s of ask %s = %d %s; want 200", selected, ask, response.Code, response.Body.String())
		}
		written := apitest.DecodeBody[displaymodel.AskWriteV2](t, response)
		if written.Answer == nil {
			t.Fatalf("the answer %s of ask %s wrote no answer: %s", selected, ask, response.Body.String())
		}
		return written.Answer.AskAnswer
	}
	takeBack := func(ask, key string, answer model.AskAnswer) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodPut, testserver.ApproveV2.Prefix+"/asks/"+ask+"/state", rig.ApproveOnly, map[string]any{
			"state": "open", "expected_answer_at": apiform.Timestamp(answer.At),
		})
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(request)
	}

	approval := answered(rig.ApproveOnly, asks.Approval, "Approve")
	if read := apitest.ReadApproval(t, rig.Handler, asks.Document).Approval; read == nil || read.State != "approved" {
		t.Fatalf("after the approve-only token's approval, the document's approval reads %+v; want approved", read)
	}
	for _, name := range []string{"take-back", "repeat of the take-back"} {
		response := takeBack(asks.Approval, "", approval)
		if response.Code != http.StatusOK {
			t.Fatalf("the approve-only token's %s of its approval = %d %s; want 200", name, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[displaymodel.AskWriteV2](t, response); got.ID != asks.Approval || got.State != "open" || got.Answer != nil {
			t.Fatalf("after the approve-only token's %s, the approval request %s is %s with answer %+v; want it open with no answer", name, got.ID, got.State, got.Answer)
		}
	}
	if read := apitest.ReadApproval(t, rig.Handler, asks.Document).Approval; read == nil || read.State != "awaiting" ||
		read.AskID == nil || *read.AskID != asks.Approval || read.Version != nil {
		t.Errorf("after the approve-only token's take-back, the document's approval reads %+v; want the request %s awaiting with no standing review", read, asks.Approval)
	}

	answer := answered(rig.Person, asks.Question, "No")
	if refused := takeBack(asks.Question, "", answer); !refusedAsApproveOnly(refused) {
		t.Errorf("the approve-only token's take-back of its person's answer of a question ask = %d %s; want 403 %s", refused.Code, refused.Body.String(), contracts.DispatchApproveOnlyToken)
	}
	const key = "question-take-back"
	if refused := takeBack(asks.Question, key, answer); !refusedAsApproveOnly(refused) || apitest.Replayed(refused) {
		t.Errorf("the approve-only token's keyed take-back of its person's answer of a question ask = %d %s (replayed %v); want 403 %s, not replayed",
			refused.Code, refused.Body.String(), apitest.Replayed(refused), contracts.DispatchApproveOnlyToken)
	}
	var claimed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Errorf("the refused keyed take-back claimed %d keys; want none", claimed)
	}
	read := readAskAsPerson(t, rig, asks.Question)
	if state := apitest.DecodeBody[struct {
		Ask struct {
			State string `json:"state"`
		} `json:"ask"`
	}](t, read).Ask.State; read.Code != http.StatusOK || state != "answered" {
		t.Errorf("the question after the approve-only token's refused take-backs = %d %s; want 200, still answered", read.Code, read.Body.String())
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
