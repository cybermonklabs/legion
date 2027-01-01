//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestInvocationRefusalNamesEarlierCommittedSteps(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.RuleProject}, Settle: time.Hour})
	apitest.CreateTestProject(t, rig.Handler, apitest.RuleProject, "OTHER")
	rules := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	issue := rules.File(t, "Invocation refusal", "in_progress", "")
	child := rules.File(t, "Open child prevents the invocation close", "todo", issue)
	other := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "Bob's comment stays."}, "bob")
	target := "/api/v2/comments/" + other.ID
	const id = "refused-invocation"
	digest := strings.Repeat("a", 64)
	invoke := func(request *http.Request, key string) *httptest.ResponseRecorder {
		t.Helper()
		request.Header.Set("Dispatch-Invocation-Id", id)
		request.Header.Set("Dispatch-Invocation-Digest", digest)
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	person := func(method, path string, body any, login string) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
	}
	steps := func(response *httptest.ResponseRecorder, keys []string, statuses []int) {
		t.Helper()
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("refusal JSON: %v: %s", err, response.Body)
		}
		var got []map[string]json.RawMessage
		if err := json.Unmarshal(body["invocation_steps"], &got); err != nil || got == nil || len(got) != len(keys) {
			t.Fatalf("refusal must name earlier durable invocation steps %v: status=%d body=%s (%v)", keys, response.Code, response.Body, err)
		}
		for index, step := range got {
			want := map[string]json.RawMessage{
				"key":    json.RawMessage(fmt.Sprintf("%q", keys[index])),
				"state":  json.RawMessage(`"answered"`),
				"status": json.RawMessage(fmt.Sprint(statuses[index])),
			}
			if !reflect.DeepEqual(step, want) {
				t.Errorf("step %d = %s, want key=%q state=answered status=%d and no private members", index, body["invocation_steps"], keys[index], statuses[index])
			}
		}
		if length := response.Header().Get("Content-Length"); length != fmt.Sprint(response.Body.Len()) {
			t.Errorf("refusal Content-Length = %q for %d bytes", length, response.Body.Len())
		}
	}
	noDisclosure := func(response *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if raw, exists := body["invocation_steps"]; exists && string(raw) != "[]" {
			t.Fatalf("refusal disclosed another invocation's steps: %d %s", response.Code, response.Body)
		}
	}

	baseline := rig.Serve(person(http.MethodDelete, target, nil, "alice"))
	if code, _ := testserver.RefusalOf(t, baseline); baseline.Code != http.StatusForbidden || code != "NOT_AUTHOR" {
		t.Fatalf("handler control: %d %s, want 403 NOT_AUTHOR", baseline.Code, baseline.Body)
	}
	written := invoke(person(http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Earlier durable note."}, "alice"), `"z-note"`)
	if written.Code != http.StatusCreated {
		t.Fatalf("earlier durable write: %d %s", written.Code, written.Body)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	beforeClose := apitest.DatabaseFingerprint(t, rig.Database)
	closeRefusal := invoke(person(http.MethodPut, apitest.IssueStatePath(issue), map[string]any{
		"state": "done", "reason": "A refused invocation close must post no reason.",
	}, "alice"), "atomic-close-refusal")
	if code, _ := testserver.RefusalOf(t, closeRefusal); closeRefusal.Code != http.StatusConflict || code != "PARENT_STATUS_CONFLICT" {
		t.Fatalf("atomic close refusal: %d %s, want 409 PARENT_STATUS_CONFLICT", closeRefusal.Code, closeRefusal.Body)
	}
	steps(closeRefusal, []string{"z-note"}, []int{201})
	if issues, want := string(apitest.DecodeBody[map[string]json.RawMessage](t, closeRefusal)["issues"]),
		fmt.Sprintf(`[{"key":%q,"title":"Open child prevents the invocation close","status":"todo","relation":"child"}]`, child); issues != want ||
		closeRefusal.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Errorf("atomic close refusal under %s names issues %s beside its steps, want a problem that names %s", closeRefusal.Header().Get("Content-Type"), issues, want)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	afterClose := apitest.DatabaseFingerprint(t, rig.Database)
	for _, table := range []string{"request_keys", "request_invocation_steps"} {
		delete(beforeClose, table)
		delete(afterClose, table)
	}
	apitest.AssertUnchanged(t, "the invocation's refused atomic close", beforeClose, afterClose)
	rules.RequireIssue(t, issue, "in_progress", "")
	rules.RequireIssue(t, child, "todo", issue)
	if note := testserver.ReadThreadComment(t, rig.Handler, apitest.DecodeBody[model.Comment](t, written).ID); note.Body != "Earlier durable note." {
		t.Fatalf("refused close changed the earlier committed comment: %+v", note)
	}
	refused := invoke(person(http.MethodDelete, target, nil, "alice"), "handler-refusal")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != baseline.Code || code != "NOT_AUTHOR" {
		t.Fatalf("handler refusal: %d %s, want unchanged 403 NOT_AUTHOR", refused.Code, refused.Body)
	}
	steps(refused, []string{"z-note"}, []int{201})
	members := apitest.DecodeBody[map[string]any](t, refused)
	delete(members, "invocation_steps")
	if want := apitest.DecodeBody[map[string]any](t, baseline); !reflect.DeepEqual(members, want) {
		t.Fatalf("enrichment changed refusal members: %v, want %v", members, want)
	}
	if refused.Header().Get("Idempotency-Key") != "handler-refusal" || refused.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("enrichment changed response headers: %v", refused.Header())
	}

	noop := invoke(person(http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "Unchanged text."}, "alice"), "noop")
	if noop.Code != http.StatusOK {
		t.Fatalf("uncommitted computation: %d %s", noop.Code, noop.Body)
	}
	for _, key := range []string{"noop", "handler-refusal", "atomic-close-refusal"} {
		var durable bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select k.committed_at is not null or k.recovery is not null
			from request_keys k join request_invocation_steps s on s.login = k.login and s.physical_key = k.idempotency_key
			where s.login = 'alice' and s.step_key = $1`, key).Scan(&durable); err != nil || durable {
			t.Fatalf("%s durable = %t (%v), want an uncommitted predecessor", key, durable, err)
		}
	}

	named := rules.File(t, "Partially closed parent", "in_progress", "")
	first := rules.File(t, "First child commits", "todo", named)
	second := rules.File(t, "Second child refuses", "todo", named)
	(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = func(_ context.Context, step int) {
		if step == 0 {
			created := rules.Send(t, apitest.CreateUnder(second, "Late child prevents close"))
			if created.Code != http.StatusCreated {
				t.Fatalf("late child: %d %s", created.Code, created.Body)
			}
		}
	}
	t.Cleanup(func() { (*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil })
	partial := invoke(person(http.MethodPatch, "/api/v2/issues/"+named, map[string]any{"status": "done", "include_children": true}, "alice"), "a-partial")
	(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil
	if code, _ := testserver.RefusalOf(t, partial); partial.Code != http.StatusConflict || code != "PARENT_STATUS_CONFLICT" {
		t.Fatalf("partial predecessor: %d %s, want stored 409 PARENT_STATUS_CONFLICT", partial.Code, partial.Body)
	}
	if got := testserver.ChangedOf(t, partial); !reflect.DeepEqual(got, []string{first + " done under " + named}) {
		t.Fatalf("partial predecessor lost its route members: %s", partial.Body)
	}
	steps(partial, []string{"noop", "z-note"}, []int{200, 201})
	rules.RequireIssue(t, first, "done", named)
	rules.RequireIssue(t, second, "todo", named)

	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "restricted", "")
	apitest.SeedExec(t, rig.Database, "give the restricted caller its fixture project",
		`update projects set owner = 'alice' where key = $1`, apitest.RuleProject)
	caller := testserver.NewBrokerCaller(t)
	allowed := apitest.LiveNamedToken(caller.Jkt)
	allowed.Projects = []string{apitest.RuleProject}
	outside := apitest.LiveNamedToken(caller.Jkt)
	outside.Projects = []string{"OTHER"}
	rig.Broker.Says("refusal-other-project", outside)
	readOnly := apitest.PersonScopedTokenAnswer(caller.Jkt)
	readOnly.ProjectScope = "read-person"
	readOnly.Scope = cipheroauth.ScopeRead
	rig.Broker.Says("refusal-read-only", readOnly)
	for _, row := range []struct{ token, code string }{
		{"refusal-other-project", "PROJECT_SCOPE"},
		{"refusal-read-only", "READ_ONLY_TOKEN"},
	} {
		request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", row.token, map[string]any{"body": "Must not be written."})
		request.Header.Set("X-Dispatch-User", "bob")
		response := invoke(request, "outer-"+row.token)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != row.code {
			t.Fatalf("pre-key %s: %d %s, want 403 %s", row.token, response.Code, response.Body, row.code)
		}
		steps(response, []string{"a-partial", "noop", "z-note"}, []int{409, 200, 201})
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from request_invocation_steps where step_key like 'outer-%'`) != 0 {
		t.Fatal("pre-key refusals claimed invocation steps")
	}
	later := invoke(person(http.MethodDelete, target, nil, "alice"), "later-refusal")
	if later.Code != http.StatusForbidden {
		t.Fatalf("later handler refusal: %d %s", later.Code, later.Body)
	}
	steps(later, []string{"a-partial", "noop", "z-note"}, []int{409, 200, 201})
	again := invoke(person(http.MethodDelete, target, nil, "alice"), `"handler-refusal"`)
	if again.Code != refused.Code || !apitest.Replayed(again) || again.Body.String() != refused.Body.String() || again.Header().Get("Idempotency-Key") != `"handler-refusal"` {
		t.Fatalf("saved refusal replay changed its extension: %d %s headers=%v, want %s", again.Code, again.Body, again.Header(), refused.Body)
	}

	foreign := allowed
	foreign.Person = "bob"
	rig.Broker.Says("refusal-foreign-owner", foreign)
	for _, row := range []struct {
		name, token, digest string
		invalid             bool
	}{
		{"foreign owner", "refusal-foreign-owner", digest, false},
		{"foreign digest", "refusal-other-project", strings.Repeat("b", 64), false},
		{"invalid invocation", "refusal-other-project", digest, true},
	} {
		request := caller.Presenting(t, http.MethodDelete, "/api/v2/comments/"+apitest.DecodeBody[model.Comment](t, written).ID, row.token, nil)
		if row.token == "refusal-other-project" {
			request = caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", row.token, map[string]any{"body": "Must not be written."})
		}
		request.Header.Set("Dispatch-Invocation-Id", id)
		request.Header.Set("Dispatch-Invocation-Digest", row.digest)
		request.Header.Set("Idempotency-Key", "isolated")
		if row.invalid {
			request.Header.Add("Dispatch-Invocation-Digest", digest)
		}
		response := rig.Serve(request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s refusal: %d %s, want 403", row.name, response.Code, response.Body)
		}
		noDisclosure(response)
	}
	if stored := testserver.ReadThreadComment(t, rig.Handler, other.ID); stored.Body != "Bob's comment stays." {
		t.Fatalf("refused delete changed Bob's comment: %+v", stored)
	}
}

// TestAProblemRefusalCarriesItsInvocationStepsUnderAMemberOfTheirOwn: a keyed /api/v2 write refused
// under an invocation after a committed step carries that step under invocation_steps, since a
// problem's steps member is the steps of a refused write of several (dispatchwire.ProblemStep). A
// repeat answers the same bytes, also once the invocation has committed a further step. A refusal
// that an earlier build kept in the plain form, with that step under steps, is repeated as a problem
// that carries invocation_steps once. Each differs from the refusal sent outside an invocation by
// that member alone.
func TestAProblemRefusalCarriesItsInvocationStepsUnderAMemberOfTheirOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.RuleProject}, Settle: time.Hour})
	apitest.CreateTestProject(t, rig.Handler, apitest.RuleProject)
	rules := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	issue := rules.File(t, "Problem-form invocation refusal", "in_progress", "")
	other := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "Bob's comment stays."}, "bob")
	digest := strings.Repeat("a", 64)
	person := func(method, path string, body any) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), "alice")
	}
	invoke := func(method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := person(method, path, body)
		request.Header.Set("Dispatch-Invocation-Id", "problem-invocation")
		request.Header.Set("Dispatch-Invocation-Digest", digest)
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	commit := func(key string) {
		t.Helper()
		written := invoke(http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Durable note " + key + "."}, key)
		if written.Code != http.StatusCreated {
			t.Fatalf("the durable write %s: %d %s", key, written.Code, written.Body)
		}
		testserver.AwaitBackgroundWrites(t, rig.Served)
	}
	target := "/api/v2/comments/" + other.ID

	baseline := rig.Serve(person(http.MethodDelete, target, nil))
	if code, _ := testserver.RefusalOf(t, baseline); baseline.Code != http.StatusForbidden || code != "NOT_AUTHOR" ||
		baseline.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("the refusal outside an invocation: %d %s %s, want a 403 NOT_AUTHOR problem", baseline.Code, baseline.Header().Get("Content-Type"), baseline.Body)
	}
	commit("z-note")
	refused := invoke(http.MethodDelete, target, nil, "problem-refusal")
	again := invoke(http.MethodDelete, target, nil, `"problem-refusal"`)
	plain := invoke(http.MethodDelete, target, nil, "plain-refusal")
	if plain.Code != http.StatusForbidden {
		t.Fatalf("the refusal to keep in the plain form: %d %s", plain.Code, plain.Body)
	}
	kept, err := rig.Database.Pool.Exec(t.Context(), `
		update request_keys k set
			response = convert_to($1, 'UTF8'),
			headers = (k.headers - $2::text[]) || '{"Content-Type":["application/json"]}'::jsonb
		from request_invocation_steps s
		where s.login = k.login and s.physical_key = k.idempotency_key and s.login = 'alice' and s.step_key = 'plain-refusal'
	`, `{"code":"NOT_AUTHOR","error":`+string(apitest.DecodeBody[map[string]json.RawMessage](t, baseline)["error"])+
		`,"steps":[{"key":"z-note","state":"answered","status":201}]}`,
		[]string{requestkit.StoredProblemRepresentationForTest, core.StoredOwnRefusalForTest})
	if err != nil || kept.RowsAffected() != 1 {
		t.Fatalf("keep the refusal as an earlier build kept it: %d rows, %v", kept.RowsAffected(), err)
	}
	commit("a-later-note")
	want := apitest.DecodeBody[map[string]any](t, baseline)
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the first answer": refused, "the keyed replay": again,
		"the keyed replay after a further step": invoke(http.MethodDelete, target, nil, "problem-refusal"),
		"the plain refusal repeated":            invoke(http.MethodDelete, target, nil, "plain-refusal"),
	} {
		if response != refused && !apitest.Replayed(response) {
			t.Errorf("%s was not replayed: %d %s", name, response.Code, response.Body)
		}
		if response.Code != http.StatusForbidden || response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
			t.Errorf("%s: %d %s, want a 403 problem", name, response.Code, response.Header().Get("Content-Type"))
		}
		raw := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		if got := string(raw["invocation_steps"]); got != `[{"key":"z-note","state":"answered","status":201}]` ||
			strings.Count(response.Body.String(), `"invocation_steps":`) != 1 {
			t.Errorf("%s's invocation_steps = %s, want the z-note step once: %s", name, got, response.Body)
		}
		if steps, held := raw["steps"]; held {
			t.Errorf("%s carries the problem's own steps member %s: %s", name, steps, response.Body)
		}
		members := apitest.DecodeBody[map[string]any](t, response)
		delete(members, "invocation_steps")
		if !reflect.DeepEqual(members, want) {
			t.Errorf("%s's members but invocation_steps = %v, want the refusal outside an invocation %v", name, members, want)
		}
	}
	if length := refused.Header().Get("Content-Length"); length != fmt.Sprint(refused.Body.Len()) {
		t.Errorf("the first answer's Content-Length = %q for %d bytes", length, refused.Body.Len())
	}
	if stored := testserver.ReadThreadComment(t, rig.Handler, other.ID); stored.Body != "Bob's comment stays." {
		t.Errorf("a refused delete changed Bob's comment: %+v", stored)
	}
}

func TestOnlyAJSONRefusalIsHeldToItsEndOrAFlush(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusCreated, http.StatusTemporaryRedirect, http.StatusInternalServerError} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			response := httptest.NewRecorder()
			answer := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: response}
			answer.Header().Set("Content-Type", "text/plain")
			answer.WriteHeader(status)
			if response.Code != status {
				t.Fatalf("status %d was held, want immediate delivery", status)
			}
			if _, err := answer.Write([]byte("streamed")); err != nil || response.Body.String() != "streamed" || len(requestkit.InvocationRefusalWriterBodyForTest(answer)) != 0 {
				t.Fatalf("streaming answer: body=%q held=%d error=%v", response.Body, len(requestkit.InvocationRefusalWriterBodyForTest(answer)), err)
			}
		})
	}
	t.Run("successful JSON is never held", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusCreated)
		if _, err := answer.Write([]byte(`{"progress":`)); err != nil || response.Code != http.StatusCreated || response.Body.String() != `{"progress":` || requestkit.InvocationRefusalWriterHoldingForTest(answer) {
			t.Fatalf("successful JSON was held: %d %q holding=%t (%v)", response.Code, response.Body, requestkit.InvocationRefusalWriterHoldingForTest(answer), err)
		}
	})
	t.Run("flush releases an incomplete refusal unchanged", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusForbidden)
		_, _ = answer.Write([]byte(`{"error":`))
		if response.Body.Len() != 0 {
			t.Fatal("an unfinished refusal was delivered")
		}
		if err := http.NewResponseController(answer).Flush(); err != nil {
			t.Fatal(err)
		}
		if !response.Flushed || response.Code != http.StatusForbidden || response.Body.String() != `{"error":` || requestkit.InvocationRefusalWriterHoldingForTest(answer) {
			t.Fatalf("flush did not release the original refusal: %d %q flushed=%t holding=%t", response.Code, response.Body, response.Flushed, requestkit.InvocationRefusalWriterHoldingForTest(answer))
		}
		_, _ = answer.Write([]byte(`"refused"}`))
		if response.Body.String() != `{"error":"refused"}` {
			t.Fatalf("write after flush corrupted the response: %q", response.Body)
		}
	})
	t.Run("a refusal of any size is held to its end", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusInternalServerError)
		prefix := `{"error":"`
		_, _ = answer.Write([]byte(prefix))
		chunk := strings.Repeat("x", core.KeyedAnswerKeptForTest)
		if written, err := answer.Write([]byte(chunk)); err != nil || written != len(chunk) {
			t.Fatalf("a write of %d bytes = %d, %v", len(chunk), written, err)
		}
		_, _ = answer.Write([]byte(`"}`))
		if !requestkit.InvocationRefusalWriterHoldingForTest(answer) || string(requestkit.InvocationRefusalWriterBodyForTest(answer)) != prefix+chunk+`"}` || response.Body.Len() != 0 {
			t.Fatalf("a large refusal was let go or corrupted before its end: holding=%t held=%d delivered=%d", requestkit.InvocationRefusalWriterHoldingForTest(answer), len(requestkit.InvocationRefusalWriterBodyForTest(answer)), response.Body.Len())
		}
	})
	t.Run("informational headers do not decide the final answer", func(t *testing.T) {
		response := &invocationRefusalProbe{header: http.Header{}}
		answer := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: response}
		answer.WriteHeader(http.StatusEarlyHints)
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusForbidden)
		_, _ = answer.Write([]byte(`{"error":"refused"}`))
		if !reflect.DeepEqual(response.statuses, []int{http.StatusEarlyHints}) || !requestkit.InvocationRefusalWriterHoldingForTest(answer) {
			t.Fatalf("informational response decided the refusal: statuses=%v holding=%t", response.statuses, requestkit.InvocationRefusalWriterHoldingForTest(answer))
		}
		answer.Flush()
		if !reflect.DeepEqual(response.statuses, []int{http.StatusEarlyHints, http.StatusForbidden}) || response.body.String() != `{"error":"refused"}` || !response.flushed {
			t.Fatalf("final response after 103: statuses=%v body=%q flushed=%t", response.statuses, response.body.String(), response.flushed)
		}
		if answer.Unwrap() != response {
			t.Fatal("the response controller cannot reach the underlying writer")
		}
	})
}

type invocationRefusalProbe struct {
	header   http.Header
	statuses []int
	body     strings.Builder
	flushed  bool
}

func (w *invocationRefusalProbe) Header() http.Header         { return w.header }
func (w *invocationRefusalProbe) WriteHeader(status int)      { w.statuses = append(w.statuses, status) }
func (w *invocationRefusalProbe) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *invocationRefusalProbe) Flush()                      { w.flushed = true }

func TestInvocationRefusalEnriches5xx(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	if _, err := rig.Database.Pool.Exec(t.Context(), `create table invocation_refusal_5xx_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.Runs.Add(1)
		switch r.PathValue("thing") {
		case "ok", "commit-500":
			tx, err := rig.Database.Pool.Begin(r.Context())
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer tx.Rollback(r.Context())
			if _, err := tx.Exec(r.Context(), `insert into invocation_refusal_5xx_writes values ($1)`, run); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := tx.Commit(r.Context()); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if r.PathValue("thing") == "commit-500" {
				core.WriteErrorForTest(w, r, apicode.InternalError, "failed after commit")
				return
			}
			testserver.AnswerRun(run, w, r)
		case "fail-500":
			core.WriteErrorForTest(w, r, apicode.InternalError, "later 500")
		case "nested-write":
			core.AdmitCallerForTest(r, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "bob", Credential: core.PersonCredentialForTest, Proven: true}, Human: true}))
			core.WriteErrorForTest(w, r, apicode.InternalError, "failed after a write of its own")
		case "refused":
			core.WriteErrorForTest(w, r, platform.RequestKeyMalformedRefusalForTest.Code, "stored refusal")
		}
	})
	digest := strings.Repeat("a", 64)
	send := func(thing, id, d, key string) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, "/api/v2/test/"+thing+"/writes", nil, "alice", id, d, key)
	}
	if first := send("ok", "refusal-5xx", digest, "step-1"); first.Code != http.StatusCreated {
		t.Fatalf("first durable step: %d %s", first.Code, first.Body)
	}
	afterCommit := send("commit-500", "refusal-5xx", digest, "step-2")
	if afterCommit.Code != http.StatusInternalServerError {
		t.Fatalf("commit then 500: %d %s", afterCommit.Code, afterCommit.Body)
	}
	if got := string(apitest.DecodeBody[map[string]json.RawMessage](t, afterCommit)["invocation_steps"]); got != `[{"key":"step-1","state":"answered","status":201}]` {
		t.Fatalf("commit then 500 steps = %s, want only earlier step-1", got)
	}
	if length := afterCommit.Header().Get("Content-Length"); length != fmt.Sprint(afterCommit.Body.Len()) {
		t.Fatalf("commit then 500 Content-Length = %q for %d bytes", length, afterCommit.Body.Len())
	}
	later500 := send("fail-500", "refusal-5xx", digest, "step-3")
	if later500.Code != http.StatusInternalServerError {
		t.Fatalf("later 500: %d %s", later500.Code, later500.Body)
	}
	wantLater := `[{"key":"step-1","state":"answered","status":201},{"key":"step-2","state":"committed","status":null}]`
	if got := string(apitest.DecodeBody[map[string]json.RawMessage](t, later500)["invocation_steps"]); got != wantLater {
		t.Fatalf("later 500 steps = %s, want %s", got, wantLater)
	}
	nested := send("nested-write", "refusal-5xx", digest, "step-4")
	if got := string(apitest.DecodeBody[map[string]json.RawMessage](t, nested)["invocation_steps"]); nested.Code != http.StatusInternalServerError || got != wantLater {
		t.Fatalf("a refusal after a write that another caller's gate admitted: %d steps = %s, want the request's own caller's %s", nested.Code, got, wantLater)
	}
}

func commitItsStep(t *testing.T, rig *testserver.KeyedRig, r *http.Request) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(r.Context(), `update request_keys set committed_at = now()
		where login = 'alice' and idempotency_key like '%/' || $1`, r.Header.Get(contracts.IdempotencyKeyHeader)); err != nil {
		t.Error(err)
	}
}

func TestARefusalLargerThanAKeyKeepsNamesTheEarlierSteps(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	problem := func(padding int) []byte {
		body, err := apirefusal.ProblemOf("REFUSED", "Refused", http.StatusConflict,
			[]byte(`{"code":"REFUSED","error":"The write is refused.","padding":"`+strings.Repeat("x", padding)+`"}`))
		if err != nil {
			t.Error(err)
		}
		return body
	}
	write := func(w http.ResponseWriter, r *http.Request) {
		thing := r.PathValue("thing")
		if thing == "ok" {
			testserver.AnswerRun(rig.Runs.Add(1), w, r)
			return
		}
		if thing == "refused-after-write" {
			commitItsStep(t, rig, r)
		}
		if thing == "refused-plainly" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"REFUSED","error":"The write is refused."}`))
			return
		}
		size, err := strconv.Atoi(r.URL.Query().Get("size"))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", apirefusal.ProblemContentType)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write(problem(size - len(problem(0))))
	}
	mux := rig.V2Writes(write)
	send := func(thing, key string, size int) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, fmt.Sprintf("/api/v2/test/%s/writes?size=%d", thing, size), nil, "alice", "a-large-refusal", strings.Repeat("d", 64), key)
	}
	steps := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		if length := response.Header().Get("Content-Length"); response.Code != http.StatusConflict || length != "" && length != fmt.Sprint(response.Body.Len()) {
			t.Fatalf("refusal: status %d, Content-Length %q for %d bytes, want 409 and its own length", response.Code, length, response.Body.Len())
		}
		return string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["invocation_steps"])
	}
	if first := send("ok", "first", 0); first.Code != http.StatusCreated {
		t.Fatalf("the first step: %d %s", first.Code, first.Body)
	}
	const earlier = `[{"key":"first","state":"answered","status":201}]`
	const withItsOwn = `[{"key":"first","state":"answered","status":201},{"key":"wrote","state":"answered","status":409}]`
	plain := send("refused-plainly", "plain", 0)
	if members := apitest.DecodeBody[map[string]json.RawMessage](t, plain); plain.Code != http.StatusConflict || len(members) != 3 || string(members["steps"]) != earlier {
		t.Errorf("a refusal in the plain form: %d %s, want 409 with code, error and the steps %s", plain.Code, plain.Body, earlier)
	}
	for _, row := range []struct {
		thing, key string
		size       int
		code       string
		repeat     string
	}{
		{"refused", "at-the-limit", core.KeyedAnswerKeptForTest, "REFUSED", earlier},
		{"refused", "over-the-limit", core.KeyedAnswerKeptForTest + 1, contracts.IdempotencyAnswerNotKept, earlier},
		{"refused-after-write", "wrote", core.KeyedAnswerKeptForTest + 1, contracts.IdempotencyAnswerNotKept, withItsOwn},
	} {
		t.Run(row.key, func(t *testing.T) {
			refusal := send(row.thing, row.key, row.size)
			if got := steps(refusal); got != earlier || refusal.Body.Len() <= row.size {
				t.Errorf("a refusal of %d bytes names the steps %s in %d bytes, want %s", row.size, got, refusal.Body.Len(), earlier)
			}
			repeat := send(row.thing, row.key, row.size)
			if got, code := steps(repeat), apitest.ResponseCode(t, repeat); got != row.repeat || code != row.code || !apitest.Replayed(repeat) {
				t.Errorf("its repeat is %s and names the steps %s (replayed %t), want %s, %s and true", code, got, apitest.Replayed(repeat), row.code, row.repeat)
			}
		})
	}
	mux = rig.V2Answers(func(core.ApiRouteForTest) http.HandlerFunc { return write })
	if got := steps(send("refused", "wrote", core.KeyedAnswerKeptForTest+1)); got != withItsOwn {
		t.Errorf("a large refusal that tells of an earlier attempt names the steps %s, want %s", got, withItsOwn)
	}
}

func TestARefusalWhoseStepsPassTheSizeAKeyKeepsIsRepeatedWithEveryStep(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("thing") == "refused-after-write" {
			commitItsStep(t, rig, r)
		}
		core.WriteErrorForTest(w, r, platform.RequestKeyMalformedRefusalForTest.Code, "stored refusal")
	})
	const generation = "40000000-0000-4000-8000-000000000099"
	digest := strings.Repeat("c", 64)
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest)
		values ('alice', 'large-refusal', $1::uuid, $2)`, generation, digest); err != nil {
		t.Fatal(err)
	}
	seed := func(keys ...string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(t.Context(), `with keys as (
			insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, committed_at)
			select 'alice', '/' || $1 || '/' || key, 'step-digest', 'POST', '/api/v2/test/ok/writes', null, 201, now()
			from unnest($2::text[]) as key
			returning login, idempotency_key
		)
		insert into request_invocation_steps (login, generation, step_key, physical_key)
		select login, $1::uuid, split_part(idempotency_key, '/', 3), idempotency_key from keys`, generation, keys); err != nil {
			t.Fatal(err)
		}
	}
	send := func(thing, key string) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, "/api/v2/test/"+thing+"/writes", nil, "alice", "large-refusal", digest, key)
	}
	named := func(response *httptest.ResponseRecorder) []string {
		t.Helper()
		if response.Code != http.StatusBadRequest {
			t.Fatalf("refusal: status=%d length=%d, want 400", response.Code, response.Body.Len())
		}
		var refusal struct {
			Code  string `json:"code"`
			Steps []struct {
				Key    string `json:"key"`
				State  string `json:"state"`
				Status int    `json:"status"`
			} `json:"invocation_steps"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || refusal.Code != platform.RequestKeyMalformedRefusalForTest.Code.Name() {
			t.Fatalf("refusal of %d bytes: code=%q, %v", response.Body.Len(), refusal.Code, err)
		}
		keys := make([]string, 0, len(refusal.Steps))
		for _, step := range refusal.Steps {
			if step.State != requestkit.InvocationStateAnsweredForTest || step.Status != http.StatusCreated {
				t.Fatalf("step %q = %s %d, want answered 201", step.Key, step.State, step.Status)
			}
			keys = append(keys, step.Key)
		}
		return keys
	}
	kept := func(key string) (size int, hasSteps bool) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `select octet_length(response), convert_from(response, 'UTF8')::jsonb ? 'invocation_steps'
			from request_keys where login = 'alice' and idempotency_key = '/' || $1 || '/' || $2`, generation, key).Scan(&size, &hasSteps); err != nil {
			t.Fatal(err)
		}
		return size, hasSteps
	}

	empty := send("refused", "no-steps-yet")
	if keys := named(empty); len(keys) != 0 {
		t.Fatalf("refusal of the first step names %q", keys)
	}
	const keyLength = 120
	stepSize := len(`{"key":"","state":"answered","status":201},`)
	room := core.KeyedAnswerKeptForTest - empty.Body.Len() + 1
	count := (room + stepSize + keyLength - 1) / (stepSize + keyLength)
	letters := room - count*stepSize
	filling := make([]string, count)
	for at := range filling {
		length := letters / count
		if at < letters%count {
			length++
		}
		filling[at] = fmt.Sprintf("s-%05d-", at) + strings.Repeat("k", length-8)
	}
	seed(filling...)

	atLimit := send("refused", "at-the-limit")
	if atLimit.Body.Len() != core.KeyedAnswerKeptForTest || !slices.Equal(named(atLimit), filling) {
		t.Fatalf("refusal at the limit: %d bytes, want %d with each of %d steps", atLimit.Body.Len(), core.KeyedAnswerKeptForTest, count)
	}
	whole, _, err := apirefusal.SplitProblem(http.StatusBadRequest, atLimit.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if size, hasSteps := kept("at-the-limit"); size != len(whole) || !hasSteps {
		t.Fatalf("the key keeps %d bytes, steps=%t, want the whole %d", size, hasSteps, len(whole))
	}

	seed("t")
	everyStep := append(slices.Clone(filling), "t")
	over := send("refused-after-write", "over-the-limit")
	if over.Body.Len() <= core.KeyedAnswerKeptForTest || !slices.Equal(named(over), everyStep) {
		t.Fatalf("refusal over the limit: %d bytes, want more than %d with each of %d steps", over.Body.Len(), core.KeyedAnswerKeptForTest, len(everyStep))
	}
	if length := over.Header().Get("Content-Length"); length != fmt.Sprint(over.Body.Len()) {
		t.Fatalf("refusal over the limit: Content-Length = %q for %d bytes", length, over.Body.Len())
	}
	if size, hasSteps := kept("over-the-limit"); size >= empty.Body.Len() || hasSteps {
		t.Fatalf("the key keeps %d bytes, steps=%t, want the route's own refusal alone", size, hasSteps)
	}
	again := send("refused-after-write", "over-the-limit")
	if !apitest.Replayed(again) || again.Body.String() != over.Body.String() {
		t.Fatalf("repeat over the limit: replayed=%t, %d bytes, want the %d bytes of the first refusal", apitest.Replayed(again), again.Body.Len(), over.Body.Len())
	}
	seed("u")
	if keys := named(send("refused-after-write", "over-the-limit")); !slices.Equal(keys, append(everyStep, "u")) {
		t.Fatalf("a repeat after one more step names %d steps, want %d", len(keys), len(everyStep)+1)
	}
	if again := send("refused", "at-the-limit"); !apitest.Replayed(again) || again.Body.String() != atLimit.Body.String() {
		t.Fatalf("repeat at the limit: replayed=%t, %d bytes, want the first refusal", apitest.Replayed(again), again.Body.Len())
	}
}

func TestARepeatedStepWhoseRowItsCallerMayNotReadNamesTheStepsThatCommitted(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "A release that one token stops reading", nil)
	const reworded = "Which way, reworded in an invocation?"
	asks := map[string]string{}
	for _, step := range []string{"first", "second"} {
		asks[step] = testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way for the release?"})
	}
	expires := apiform.Timestamp(testserver.DatabaseNow(t, rig.Database.Pool).Add(24 * time.Hour))
	mint := func(name string, projects []string) string {
		t.Helper()
		minted := rig.AsPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects, "expires_at": expires,
		})
		apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	}
	reader, blind := mint("the token that lists the private project", []string{apitest.PrivateTestProject}), mint("the token that lists no project", nil)
	reword := func(token, step string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/asks/"+asks[step], map[string]any{"question": reworded, "actor": apitest.SessionActor()}, "Bearer "+token, "")
		request.Header.Set(contracts.DispatchInvocationIDHeader, "unreadable-row")
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		request.Header.Set(contracts.IdempotencyKeyHeader, step)
		return rig.Serve(request)
	}
	apitest.RequireTaken(t, "the first step", reword(reader, "first"), http.StatusOK)
	apitest.RequireTaken(t, "the second step", reword(reader, "second"), http.StatusOK)
	rig.MakePrivate(t)

	repeat := reword(blind, "second")
	apitest.RequireTaken(t, "the second step's repeat by a token that may not read its ask", repeat, http.StatusNotFound)
	const want = `[{"key":"first","state":"answered","status":200},{"key":"second","state":"answered","status":200}]`
	if steps := string(apitest.DecodeBody[map[string]json.RawMessage](t, repeat)["invocation_steps"]); steps != want || !apitest.Replayed(repeat) {
		t.Errorf("the repeat names the steps %s (replayed %t), want %s and true", steps, apitest.Replayed(repeat), want)
	}
	if text := repeat.Body.String(); strings.Contains(text, issue) || strings.Contains(text, reworded) {
		t.Errorf("the repeat tells of the ask that its caller may not read: %s", text)
	}
}

type lateInvocation struct {
	database *store.Store
	served   *api.ServerForTest
	clock    *clocktest.Fake
	issue    string
	comment  func(issue string) *http.Request
	end      func()
	lose     func()
}

func newSignInInvocation(t *testing.T) lateInvocation {
	t.Helper()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	return lateInvocation{
		database: pair.Database, served: pair.B.Served, clock: pair.B.Clock, issue: "TEST-1",
		comment: func(issue string) *http.Request {
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "One step."}, "")
			request.Header = pair.Cookie.Clone()
			request.Header.Set("Content-Type", "application/json")
			return request
		},
		end: func() { pair.A.SignOut(t) },
	}
}

func newBrokerInvocation(t *testing.T) lateInvocation {
	t.Helper()
	const token = "a-token-invoking-late"
	fake := clocktest.New(time.Now())
	transport := &lateBroker{clock: fake}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
	})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	return lateInvocation{
		database: rig.Database, served: rig.Served, clock: fake,
		issue: testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Late").Issue,
		comment: func(issue string) *http.Request {
			return caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "One step."})
		},
		end:  func() { rig.Broker.Says(token, ciphertoken.Introspection{Active: false}) },
		lose: func() { transport.down = true },
	}
}

// TestALateRefusalNamesStepsOnlyWhileItsCredentialLives sends the second step of a named invocation
// and changes what its credential is worth once the request was admitted: while its body arrives, or
// between its handler's start and its first storing transaction. A credential that ended gets its
// next request's refusal, which names no step. An outage ends no credential, so that refusal names
// the first step, as one for another reason does.
//
// Controls: a late refusal that keeps the admitted caller names the first step in each row whose
// credential ended, and one that drops the caller on every late refusal names none while the broker
// is down.
func TestALateRefusalNamesStepsOnlyWhileItsCredentialLives(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		as      func(*testing.T) lateInvocation
		late    func(lateInvocation)
		missing bool
		status  int
		code    string
		ended   bool
	}{
		{name: "a sign-in that ended", as: newSignInInvocation, late: func(l lateInvocation) { l.end() }, status: http.StatusUnauthorized, code: "NO_IDENTITY", ended: true},
		{name: "a broker token that was revoked", as: newBrokerInvocation, late: func(l lateInvocation) { l.end() }, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE", ended: true},
		{name: "a broker that went away", as: newBrokerInvocation, late: func(l lateInvocation) { l.lose() }, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "a live sign-in and no such issue", as: newSignInInvocation, late: func(lateInvocation) {}, missing: true, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
	} {
		for _, place := range []string{"while its body arrives", "before it stores"} {
			t.Run(row.name+" "+place, func(t *testing.T) {
				t.Parallel()
				rig := row.as(t)
				var beforeStore func()
				mux := http.NewServeMux()
				for _, route := range api.ServerRoutesForTest(rig.served) {
					if route.Method+" "+route.Pattern != "POST /api/v2/issues/{key}/comments" {
						continue
					}
					own := route.Handler
					route.Handler = func(w http.ResponseWriter, r *http.Request) {
						if meanwhile := beforeStore; meanwhile != nil {
							beforeStore = nil
							meanwhile()
						}
						own(w, r)
					}
					mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.served, route))
				}
				step := func(issue, key string) *http.Request {
					request := rig.comment(issue)
					request.Header.Set("Dispatch-Invocation-Id", "late-invocation")
					request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("a", 64))
					request.Header.Set("Idempotency-Key", key)
					return request
				}
				if first := apitest.ServedBy(mux, step(rig.issue, "first")); first.Code != http.StatusCreated {
					t.Fatalf("the first step: %d %s, want 201", first.Code, first.Body)
				}
				testserver.AwaitBackgroundWrites(t, rig.served)

				issue := rig.issue
				if row.missing {
					issue = "NONE-1"
				}
				meanwhile := func() {
					row.late(rig)
					rig.clock.Advance(apitest.RevokedWithin)
				}
				second := step(issue, "second")
				if place == "before it stores" {
					beforeStore = meanwhile
				} else {
					second = endLate(t, second, 1, meanwhile)
				}
				late := apitest.ServedBy(mux, second)
				if late.Code != row.status || apitest.ResponseCode(t, late) != row.code {
					t.Fatalf("the second step: %d %s, want %d %s", late.Code, late.Body, row.status, row.code)
				}
				if stored := apitest.CountRows(t, rig.database, `select count(*) from comments where body = 'One step.'`); stored != 1 {
					t.Errorf("%d steps wrote a comment, want the first alone", stored)
				}
				named := apitest.DecodeBody[struct {
					Steps *[]struct {
						Key string `json:"key"`
					} `json:"invocation_steps"`
				}](t, late).Steps
				if !row.ended {
					if named == nil || len(*named) != 1 || (*named)[0].Key != "first" {
						t.Errorf("the refusal of a caller whose credential lives: %s, want its first step named", late.Body)
					}
					return
				}
				if named != nil {
					t.Errorf("the refusal of a credential that ended: %s, want no steps", late.Body)
				}
				requireAnsweredAsANewRequest(t, late, apitest.ServedBy(mux, step(issue, "second")), row.status, row.code)
				if held := apitest.CountRows(t, rig.database, `select count(*) from request_invocation_steps where step_key = 'second'`); held != 0 {
					t.Errorf("the refused step holds %d rows of its invocation, want none", held)
				}
			})
		}
	}
}
