//go:build testhooks

package legion_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// handoffAddresses are the two /api/v2 addresses of a handoff write: one names the issue in its
// path and the other in its body.
var handoffAddresses = []struct {
	name   string
	inBody bool
}{{"the issue's address", false}, {"/handoffs", true}}

type storedHandoff struct {
	Phase       string
	Version     int
	Body        string
	Author      string
	StepSession *string
	Event       string
}

func storedHandoffs(t *testing.T, database *store.Store, issue string) []storedHandoff {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select h.phase, h.version, h.body, h.author::text, h.step_session,
			coalesce((select e.type || ' ' || (e.payload - 'handoff_id')::text || ' by ' || e.actor::text from events e
				where e.issue_key = h.issue_key and e.type = 'handoff.recorded' and e.payload->>'handoff_id' = h.id::text), 'no event')
		from handoffs h where h.issue_key = $1 order by h.created_at, h.phase, h.version`, issue)
	if err != nil {
		t.Fatalf("read the handoffs of %s: %v", issue, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedHandoff])
	if err != nil {
		t.Fatalf("read the handoffs of %s: %v", issue, err)
	}
	return stored
}

func TestAHandoffThatNamesItsIssueInItsBodyIsStoredAsAtTheIssuesAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	written := map[bool][]storedHandoff{}
	for at, address := range handoffAddresses {
		issue := apitest.CreateInteractionIssue(t, handler, []string{"PATH", "BODY"}[at], "Handoffs at "+address.name, "spec").Key
		for index, body := range []map[string]any{
			{"phase": "implement", "body": "{\"round\":1,\r\n\"waits_for\":[\"a review\"]}"},
			{"phase": "implement", "body": `{"round":2}`},
			{"phase": "plan", "body": `{}`, "undeclared": "a member that the write leaves out"},
		} {
			body["actor"] = apitest.SessionActor()
			path, sent := apitest.HandoffWriteV2(address.inBody, issue, body)
			answer := apitest.WantStatus(t, fmt.Sprintf("write %d at %s", index, address.name),
				apitest.SessionRequest(t, handler, http.MethodPost, path, sent), http.StatusCreated)
			if made := apitest.DecodeBody[model.HandoffSummary](t, answer); made.IssueKey != issue || made.Version != []int{1, 2, 1}[index] {
				t.Errorf("write %d at %s answers version %d of %s, want %d of %s", index, address.name, made.Version, made.IssueKey, []int{1, 2, 1}[index], issue)
			}
		}
		written[address.inBody] = storedHandoffs(t, database, issue)
	}
	if len(written[false]) != 3 || !strings.Contains(written[false][0].Event, "a review") {
		t.Fatalf("the issue's address stored %+v, want three handoffs, the first with an event that carries what it waits for", written[false])
	}
	if !reflect.DeepEqual(written[true], written[false]) {
		t.Errorf("/handoffs stored\n\t%+v\nwant what the issue's address stores\n\t%+v", written[true], written[false])
	}
}

func TestBothHandoffAddressesCountTheVersionsOfOnePhaseTogether(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One count of versions", "spec").Key
	for index, inBody := range []bool{true, false, true} {
		path, sent := apitest.HandoffWriteV2(inBody, issue, map[string]any{"phase": "test", "body": `{}`, "actor": apitest.SessionActor()})
		answer := apitest.WantStatus(t, "write at "+path, apitest.SessionRequest(t, handler, http.MethodPost, path, sent), http.StatusCreated)
		if made := apitest.DecodeBody[model.HandoffSummary](t, answer); made.Version != index+1 {
			t.Errorf("write %d, at %s, is version %d, want %d", index, path, made.Version, index+1)
		}
	}
}

func TestAHandoffThatNamesItsIssueInItsBodyIsRefusedAsAtTheIssuesAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	open := apitest.CreateInteractionIssue(t, handler, "TEST", "Refused handoffs", "spec").Key
	closed := apitest.CreateInteractionIssue(t, handler, "DONE", "A closed issue", "spec").Key
	apitest.WantStatus(t, "close "+closed, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed,
		map[string]string{"status": "done"}, "alice"), http.StatusOK)
	session := apitest.SessionActor()
	overCap := `{"a":"` + strings.Repeat("x", contracts.DispatchHandoffBodyMax) + `"}`
	for _, refused := range []struct {
		name, issue string
		body        map[string]any
		person      bool
		status      int
		code        string
	}{
		{name: "a closed issue", issue: closed, body: map[string]any{"phase": "plan", "body": `{}`, "actor": session}, status: http.StatusConflict, code: "ISSUE_CLOSED"},
		{name: "an issue that does not exist", issue: "TEST-999", body: map[string]any{"phase": "plan", "body": `{}`, "actor": session}, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		{name: "a person's sign-in", issue: open, body: map[string]any{"phase": "plan", "body": `{}`}, person: true, status: http.StatusForbidden, code: "HANDOFF_FORBIDDEN"},
		{name: "a bearer that names no session", issue: open, body: map[string]any{"phase": "plan", "body": `{}`}, status: http.StatusBadRequest, code: "ACTOR_KIND"},
		{name: "a phase that is no slug", issue: open, body: map[string]any{"phase": "Plan", "body": `{}`, "actor": session}, status: http.StatusBadRequest, code: "HANDOFF_INPUT"},
		{name: "a text that is no JSON object", issue: open, body: map[string]any{"phase": "plan", "body": `[1]`, "actor": session}, status: http.StatusBadRequest, code: "HANDOFF_INPUT"},
		{name: "a text past its bound", issue: open, body: map[string]any{"phase": "plan", "body": overCap, "actor": session}, status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
		{name: "a step named by a session that is no daemon", issue: open, body: map[string]any{"phase": "plan", "body": `{}`, "actor": session, "step_session": "ses-tester"}, status: http.StatusForbidden, code: "HANDOFF_FORBIDDEN"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			said := map[bool]string{}
			for _, address := range handoffAddresses {
				path, sent := apitest.HandoffWriteV2(address.inBody, refused.issue, refused.body)
				var answer *httptest.ResponseRecorder
				if refused.person {
					answer = apitest.DispatchRequest(t, handler, http.MethodPost, path, sent, "alice")
				} else {
					answer = apitest.SessionRequest(t, handler, http.MethodPost, path, sent)
				}
				code, message := testserver.RefusalOf(t, answer)
				if answer.Code != refused.status || code != refused.code {
					t.Errorf("%s answers %d %.300s, want %d %s", address.name, answer.Code, answer.Body.String(), refused.status, refused.code)
				}
				said[address.inBody] = message
			}
			if said[true] != said[false] {
				t.Errorf("/handoffs says %q, want the words of the issue's address, %q", said[true], said[false])
			}
		})
	}
	for _, issue := range []string{open, closed} {
		if stored := storedHandoffs(t, database, issue); len(stored) != 0 {
			t.Errorf("the refused writes stored %+v on %s, want none", stored, issue)
		}
	}
}

func TestAHandoffWriteWithNoIssueIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for name, issue := range map[string]map[string]any{"left out": {}, "null": {"issue": nil}, "empty": {"issue": ""}} {
		body := map[string]any{"phase": "plan", "body": `{}`, "actor": apitest.SessionActor()}
		maps.Copy(body, issue)
		answer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/handoffs", body)
		if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "INVALID_BODY" || message != "issue is required" {
			t.Errorf("issue %s: %d %s %q, want 400 INVALID_BODY that says issue is required", name, answer.Code, code, message)
		}
	}
}

func TestAHandoffRequestPastItsLimitIsRefusedAtBothAddresses(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A handoff past its limit", "spec").Key
	for _, address := range handoffAddresses {
		path, sent := apitest.HandoffWriteV2(address.inBody, issue, map[string]any{
			"phase": "plan", "actor": apitest.SessionActor(), "body": strings.Repeat("a", int(issues.HandoffRequestLimitForTest)),
		})
		answer := apitest.SessionRequest(t, handler, http.MethodPost, path, sent)
		if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" ||
			!strings.Contains(message, "a handoff body is at most") {
			t.Errorf("%s answers %d %.300s, want 413 REQUEST_TOO_LARGE that names a handoff's bound", address.name, answer.Code, answer.Body.String())
		}
	}
}

func TestARepeatedHandoffWriteGetsTheKeptAnswerAtBothV2Addresses(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for index, order := range [][2]bool{{true, true}, {true, false}, {false, true}} {
		t.Run(fmt.Sprintf("first in the body %t, then %t", order[0], order[1]), func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("KEY%d", index), "A repeated handoff", "spec").Key
			other := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("ELSE%d", index), "Another issue under the key", "spec").Key
			key, refusedKey := uuid.NewString(), uuid.NewString()
			write := func(key string, inBody bool, issue, text string) *httptest.ResponseRecorder {
				path, sent := apitest.HandoffWriteV2(inBody, issue, map[string]any{"phase": "implement", "actor": apitest.SessionActor(), "body": text})
				return apitest.PressedAs(t, handler, http.MethodPost, path, sent, "agent-token", nil, key)
			}
			first := apitest.WantStatus(t, "the first write", write(key, order[0], issue, `{"round":1}`), http.StatusCreated)
			repeat := write(key, order[1], issue, `{"round":1}`)
			if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || !apitest.Replayed(repeat) {
				t.Errorf("the repeat answers %d %s, replayed %t, want the kept answer %d %s", repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), first.Code, first.Body.String())
			}
			for name, changed := range map[string]*httptest.ResponseRecorder{
				"another handoff": write(key, order[1], issue, `{"round":2}`), "the handoff on another issue": write(key, order[1], other, `{"round":1}`),
			} {
				if changed.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, changed) != contracts.IdempotencyKeyReused {
					t.Errorf("%s under the key answers %d %s, want 422 %s", name, changed.Code, changed.Body.String(), contracts.IdempotencyKeyReused)
				}
			}
			refused := write(refusedKey, order[0], issue, `[1]`)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "HANDOFF_INPUT" {
				t.Errorf("a text that is no JSON object answers %d %s, want 400 HANDOFF_INPUT", refused.Code, refused.Body.String())
			}
			if again := write(refusedKey, order[1], issue, `[1]`); again.Code != refused.Code || again.Body.String() != refused.Body.String() || !apitest.Replayed(again) {
				t.Errorf("the repeat of a refused write answers %d %s, replayed %t, want the kept refusal %d %s",
					again.Code, again.Body.String(), apitest.Replayed(again), refused.Code, refused.Body.String())
			}
			if stored := append(storedHandoffs(t, database, issue), storedHandoffs(t, database, other)...); len(stored) != 1 {
				t.Errorf("the writes under one key stored %+v, want one handoff", stored)
			}
		})
	}
}
