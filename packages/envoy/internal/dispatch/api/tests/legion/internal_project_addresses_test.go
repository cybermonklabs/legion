//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func requireRepeated(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, first, other, key string, status int, at func(string) *http.Request) {
	t.Helper()
	under := func(path string) *httptest.ResponseRecorder {
		request := at(path)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return serve(request)
	}
	settled, repeat := under(first), under(other)
	if settled.Code != status || apitest.Replayed(settled) {
		t.Errorf("the write at %s answered %d %s (replayed: %t), want %d", first, settled.Code, settled.Body.String(), apitest.Replayed(settled), status)
	}
	if repeat.Code != status || !apitest.Replayed(repeat) || repeat.Body.String() != settled.Body.String() {
		t.Errorf("the repeat at %s answered %d %s (replayed: %t), want the first answer again: %s",
			other, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), settled.Body.String())
	}
}

func TestARepeatOfAProjectsWriteGetsItsFirstAnswerAtTheOtherAddress(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	by := func(method string, body any) func(string) *http.Request {
		return func(path string) *http.Request {
			return rig.caller.Presenting(t, method, path, fenceDaemonTokenOf(fenceTestProject), body)
		}
	}
	binding := func(session string, revision int) func(string) *http.Request {
		return by(http.MethodPut, map[string]any{"session": session, "status_session": session, "revision": revision})
	}
	const public, internal = "/api/v2/projects/" + fenceTestProject, "/api/internal/projects/" + fenceTestProject
	requireRepeated(t, rig.Serve, public+"/controller", internal+"/controller", "a-controller-at-v2", http.StatusOK, binding("ses-first-controller", 1))
	requireRepeated(t, rig.Serve, internal+"/controller", public+"/controller", "a-controller-at-internal", http.StatusOK, binding("ses-second-controller", 2))

	requireRepeated(t, rig.Serve, public+"/legion-outages", internal+"/outages", "a-join", http.StatusOK,
		by(http.MethodPost, apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused")))
	requireRepeated(t, rig.Serve, internal+"/outages", public+"/legion-outages", "an-end", http.StatusOK,
		by(http.MethodPost, map[string]any{"action": "end", "item": 1, "effect": 2}))
	if effects := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects"); effects != 2 {
		t.Errorf("a join and an end, each sent at both addresses, left %d effects, want 2", effects)
	}
}

type addressedRefusal struct {
	Type, Title                string
	Status                     int
	Detail, Code, Error, Input string
}

func badRequestOf(code, words, input string) addressedRefusal {
	return addressedRefusal{dispatchwire.ProblemType(code), "Bad Request", http.StatusBadRequest, words, code, words, input}
}

func addressedRefusalOf(t *testing.T, what string, answer *httptest.ResponseRecorder) addressedRefusal {
	t.Helper()
	if form := answer.Header().Get("Content-Type"); answer.Code != http.StatusBadRequest || form != apirefusal.ProblemContentType {
		t.Errorf("%s answered %d %s %s, want a 400 problem", what, answer.Code, form, answer.Body)
	}
	return apitest.DecodeBody[addressedRefusal](t, answer)
}

// A row that has an old address under /api/v2 and a second one under /api/internal refuses a body in the
// code of the address called: at the first the code of before, and at the second the code of the case,
// which names the member that does not fit. A code that has no partner is the same at both.
func TestABodyIsRefusedInTheCodeOfTheAddressCalled(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const public, internal = "/api/v2/projects/" + fenceTestProject, "/api/internal/projects/" + fenceTestProject
	outage := func(member string, value any, of map[string]any) map[string]any {
		of[member] = value
		return of
	}
	join := func() map[string]any { return apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused") }
	end := func() map[string]any { return map[string]any{"action": "end", "item": 1, "effect": 2} }
	const counts = "item and effect must be positive"
	const joins = "a join requires its obligation kind, subject and positive episode"
	const ends = "an end carries no obligation or start error"
	for _, refused := range []struct {
		body                map[string]any
		member, words, code string
	}{
		{outage("item", 0, join()), "item", counts, "INVALID_BODY"},
		{outage("effect", -1, join()), "effect", counts, "INVALID_BODY"},
		{outage("action", "pause", join()), "action", "action must be join or end", "INVALID_BODY"},
		{outage("kind", " ", join()), "kind", joins, "INVALID_BODY"},
		{outage("subject", "", join()), "subject", joins, "INVALID_BODY"},
		{outage("episode", 0, join()), "episode", joins, "INVALID_BODY"},
		{outage("kind", "step", end()), "kind", ends, "INVALID_BODY"},
		{outage("subject", "x", end()), "subject", ends, "INVALID_BODY"},
		{outage("episode", 1, end()), "episode", ends, "INVALID_BODY"},
		{outage("last_error", "x", end()), "last_error", ends, "INVALID_BODY"},
		{outage("item", "one", join()), "item", "invalid JSON body: item takes a whole number, not a string", "INVALID_JSON"},
		{outage("subject", "\x00", join()), "subject", "subject holds a NUL character (U+0000) at character 1, which Dispatch cannot store", "NUL_CHARACTER"},
	} {
		for path, want := range map[string]addressedRefusal{
			public + "/legion-outages": badRequestOf(refused.code, refused.words, ""),
			internal + "/outages":      badRequestOf("INVALID_INPUT", refused.words, refused.member),
		} {
			answer := rig.Serve(rig.caller.Presenting(t, http.MethodPost, path, fenceDaemonTokenOf(fenceTestProject), refused.body))
			if got := addressedRefusalOf(t, path, answer); got != want {
				t.Errorf("%s with %v answered %+v, want %+v", path, refused.body, got, want)
			}
		}
	}

	const noSession = "session must be a non-empty session ID or null"
	const unstorable = "session holds a NUL character (U+0000) at character 1, which Dispatch cannot store"
	for _, refused := range []struct {
		session          any
		public, internal addressedRefusal
	}{
		{"\x00", badRequestOf("NUL_CHARACTER", unstorable, ""), badRequestOf("INVALID_INPUT", unstorable, "session")},
		{7, badRequestOf("INVALID_PROJECT", noSession, ""), badRequestOf("INVALID_PROJECT", noSession, "")},
	} {
		for path, want := range map[string]addressedRefusal{public + "/controller": refused.public, internal + "/controller": refused.internal} {
			body := map[string]any{"session": refused.session, "revision": 1}
			answer := rig.Serve(rig.caller.Presenting(t, http.MethodPut, path, fenceDaemonTokenOf(fenceTestProject), body))
			if got := addressedRefusalOf(t, path, answer); got != want {
				t.Errorf("%s with %v answered %+v, want %+v", path, body, got, want)
			}
		}
	}
}

// A refusal that is kept for a repeat is the first answer, so it comes back with the code that it was
// given first, at either address of its row. It comes back as a problem also where an earlier build kept
// it in the plain form. The document of the public address does not name the code that the internal one
// gave, so the check of each refusal against the documents leaves these repeats out.
func TestAKeptRefusalHasItsFirstCodeAtEachAddress(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() {
		testserver.HeldV2Refusals.Lock()
		defer testserver.HeldV2Refusals.Unlock()
		maps.DeleteFunc(testserver.HeldV2Refusals.Bodies, func(refusal testserver.HeldV2Refusal, _ int) bool {
			return refusal.Pattern == "/api/v2/projects/{key}/legion-outages" && strings.Contains(refusal.Body, `"INVALID_INPUT"`)
		})
	})
	rig := newFenceRig(t)
	const public, internal = "/api/v2/projects/" + fenceTestProject + "/legion-outages", "/api/internal/projects/" + fenceTestProject + "/outages"
	for _, order := range []struct{ key, first, other, code string }{
		{"refused-at-v2", public, internal, "INVALID_BODY"},
		{"refused-at-internal", internal, public, "INVALID_INPUT"},
	} {
		send := func(path string) *httptest.ResponseRecorder {
			request := rig.caller.Presenting(t, http.MethodPost, path, fenceDaemonTokenOf(fenceTestProject), map[string]any{"action": "pause", "item": 1, "effect": 1})
			request.Header.Set(contracts.IdempotencyKeyHeader, order.key)
			return rig.Serve(request)
		}
		if first := addressedRefusalOf(t, order.first, send(order.first)); first.Code != order.code {
			t.Errorf("%s answered %+v first, want %s", order.first, first, order.code)
		}
		for _, kept := range []string{"as this build keeps it", "as an earlier build kept it"} {
			if kept == "as an earlier build kept it" {
				apitest.SeedExec(t, rig.Database, "keep the refusal in the plain form, as an earlier build did", `
					update request_keys set headers = (headers - $2::text[]) || '{"Content-Type":["application/json"]}'::jsonb
					where idempotency_key = $1`, order.key, []string{requestkit.StoredProblemRepresentationForTest, core.StoredOwnRefusalForTest})
			}
			var answers []addressedRefusal
			for _, path := range []string{order.first, order.other} {
				repeat := send(path)
				got := addressedRefusalOf(t, path, repeat)
				if want := badRequestOf(order.code, got.Error, got.Input); !apitest.Replayed(repeat) || got.Error == "" || got != want {
					t.Errorf("%s, %s: the repeat at %s answered %+v (replayed: %t), want the first refusal: %+v", order.key, kept, path, got, apitest.Replayed(repeat), want)
				}
				answers = append(answers, got)
			}
			if answers[0] != answers[1] {
				t.Errorf("%s, %s: the repeats answered %+v at %s and %+v at %s, want one answer", order.key, kept, answers[0], order.first, answers[1], order.other)
			}
		}
	}
}
