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

var handoffAddresses = []struct {
	name   string
	inBody bool
}{{"the issue's address", false}, {"/handoffs", true}}

func handoffWriteAt(inBody bool, issue string, body map[string]any) (path string, sent map[string]any) {
	if !inBody {
		return "/api/v2/issues/" + issue + "/handoffs", body
	}
	sent = maps.Clone(body)
	sent["issue"] = issue
	return "/api/v2/handoffs", sent
}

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
			path, sent := handoffWriteAt(address.inBody, issue, body)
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
	issue := apitest.CreateInteractionIssue(t, handler, "BOTH", "One count of versions", "spec").Key
	for index, inBody := range []bool{true, false, true} {
		path, sent := handoffWriteAt(inBody, issue, map[string]any{"phase": "test", "body": `{}`, "actor": apitest.SessionActor()})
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
		{name: "a blank step", issue: open, body: map[string]any{"phase": "plan", "body": `{}`, "actor": session, "step_session": " "}, status: http.StatusForbidden, code: "HANDOFF_FORBIDDEN"},
		{name: "a step named by a session that is no daemon", issue: open, body: map[string]any{"phase": "plan", "body": `{}`, "actor": session, "step_session": "ses-tester"}, status: http.StatusForbidden, code: "HANDOFF_FORBIDDEN"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			said := map[bool]string{}
			for _, address := range handoffAddresses {
				path, sent := handoffWriteAt(address.inBody, refused.issue, refused.body)
				var answer *httptest.ResponseRecorder
				if refused.person {
					answer = apitest.DispatchRequest(t, handler, http.MethodPost, path, sent, "alice")
				} else {
					answer = apitest.SessionRequest(t, handler, http.MethodPost, path, sent)
				}
				code, message := testserver.RefusalOf(t, answer)
				want := refused.code
				if address.inBody && want == "HANDOFF_INPUT" {
					want = "INVALID_INPUT"
				}
				if answer.Code != refused.status || code != want {
					t.Errorf("%s answers %d %.300s, want %d %s", address.name, answer.Code, answer.Body.String(), refused.status, want)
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

func TestAHandoffWriteWithoutAMemberThatItNeedsIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoffs without a member", "spec").Key
	for _, member := range []string{"issue", "phase", "body"} {
		for name, change := range map[string]func(map[string]any){
			"left out": func(body map[string]any) { delete(body, member) },
			"null":     func(body map[string]any) { body[member] = nil },
			"empty":    func(body map[string]any) { body[member] = "" },
			"a number": func(body map[string]any) { body[member] = 1 },
		} {
			body := map[string]any{"issue": issue, "phase": "plan", "body": `{}`, "actor": apitest.SessionActor()}
			change(body)
			answer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/handoffs", body)
			if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "INVALID_INPUT" || !strings.Contains(message, member) {
				t.Errorf("%s %s: %d %s %q, want 400 INVALID_INPUT that names it", member, name, answer.Code, code, message)
			}
		}
	}
	if stored := storedHandoffs(t, database, issue); len(stored) != 0 {
		t.Errorf("the refused writes stored %+v, want none", stored)
	}
}

func TestAHandoffRequestPastItsLimitIsRefusedAtBothAddresses(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A handoff past its limit", "spec").Key
	for _, address := range handoffAddresses {
		path, sent := handoffWriteAt(address.inBody, issue, map[string]any{
			"phase": "plan", "actor": apitest.SessionActor(), "body": strings.Repeat("a", int(issues.HandoffRequestLimitForTest)),
		})
		answer := apitest.SessionRequest(t, handler, http.MethodPost, path, sent)
		if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" ||
			!strings.Contains(message, "a handoff body is at most") {
			t.Errorf("%s answers %d %.300s, want 413 REQUEST_TOO_LARGE that names a handoff's bound", address.name, answer.Code, answer.Body.String())
		}
	}
}

func TestAHandoffSentAgainUnderItsKeyIsStoredOnce(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "KEY", "A repeated handoff", "spec").Key
	other := apitest.CreateInteractionIssue(t, handler, "ELSE", "Another issue under the key", "spec").Key
	key, refusedKey := uuid.NewString(), uuid.NewString()
	write := func(key string, inBody bool, issue, text string) *httptest.ResponseRecorder {
		path, sent := handoffWriteAt(inBody, issue, map[string]any{"phase": "implement", "actor": apitest.SessionActor(), "body": text})
		return apitest.PressedAs(t, handler, http.MethodPost, path, sent, "agent-token", nil, key)
	}
	first := apitest.WantStatus(t, "the first write", write(key, true, issue, `{"round":1}`), http.StatusCreated)
	apitest.RequireAnswerAgain(t, "the same write under its key", first, write(key, true, issue, `{"round":1}`))
	for name, changed := range map[string]*httptest.ResponseRecorder{
		"another handoff":                     write(key, true, issue, `{"round":2}`),
		"the handoff on another issue":        write(key, true, other, `{"round":1}`),
		"the handoff at the issue's address ": write(key, false, issue, `{"round":1}`),
	} {
		if changed.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, changed) != contracts.IdempotencyKeyReused {
			t.Errorf("%s under the key answers %d %s, want 422 %s", name, changed.Code, changed.Body.String(), contracts.IdempotencyKeyReused)
		}
	}
	refused := write(refusedKey, true, issue, `[1]`)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_INPUT" {
		t.Errorf("a text that is no JSON object answers %d %s, want 400 INVALID_INPUT", refused.Code, refused.Body.String())
	}
	apitest.RequireAnswerAgain(t, "the same refused write under its key", refused, write(refusedKey, true, issue, `[1]`))
	if stored := append(storedHandoffs(t, database, issue), storedHandoffs(t, database, other)...); len(stored) != 1 {
		t.Errorf("the writes under one key stored %+v, want one handoff", stored)
	}
}

func TestADryRunOfAHandoffStoresNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ACME", "A handoff that is tried", "spec").Key
	path, sent := handoffWriteAt(true, issue, map[string]any{"phase": "plan", "body": `{"waits_for":["a review"]}`})
	bySession := maps.Clone(sent)
	bySession["actor"] = apitest.SessionActor()
	apitest.WantStatus(t, "the first handoff", apitest.SessionRequest(t, rig.Handler, http.MethodPost, path, bySession), http.StatusCreated)
	held := func() (counts string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select format('%s handoffs, %s events, %s recipients, %s kept answers', (select count(*) from handoffs), (select count(*) from events),
				(select count(*) from event_recipients), (select count(*) from request_keys))`).Scan(&counts); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before, tried, key := held(), path+"?dry_run=true", uuid.NewString()
	for who, answer := range map[string]*httptest.ResponseRecorder{
		"a session":                     apitest.PressedAs(t, rig.Handler, http.MethodPost, tried, bySession, "agent-token", nil, key),
		"a token that may only compute": rig.Send(t, http.MethodPost, tried, sent, key),
	} {
		found := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the dry run of "+who, answer, http.StatusOK))
		if want := (map[string]any{"issue_key": issue, "phase": "plan", "version": 2.0}); !reflect.DeepEqual(found, want) {
			t.Errorf("the dry run of %s answers %v, want %v", who, found, want)
		}
	}
	noObject := maps.Clone(bySession)
	noObject["body"] = `[1]`
	apitest.RequireRefused(t, apitest.SessionRequest(t, rig.Handler, http.MethodPost, tried, noObject), http.StatusBadRequest, "INVALID_INPUT", "body")
	apitest.RequireRefused(t, rig.Send(t, http.MethodPost, path, sent, ""), http.StatusForbidden, apitest.DelegationOnlyCode)
	if after := held(); after != before {
		t.Errorf("after the dry runs the store holds %s, want %s as before", after, before)
	}
	written := apitest.WantStatus(t, "the session's write under the key of its dry run",
		apitest.PressedAs(t, rig.Handler, http.MethodPost, path, bySession, "agent-token", nil, key), http.StatusCreated)
	if made := apitest.DecodeBody[model.HandoffSummary](t, written); made.Version != 2 {
		t.Errorf("the write after the dry runs is version %d, want the 2 that they answered", made.Version)
	}
	apitest.WantStatus(t, "close "+issue, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]string{"status": "done"}, "alice"), http.StatusOK)
	apitest.RequireRefused(t, apitest.SessionRequest(t, rig.Handler, http.MethodPost, tried, bySession), http.StatusConflict, "ISSUE_CLOSED")
}
