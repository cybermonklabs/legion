//go:build testhooks

package routes_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestV2Retries is c-retry of dispatch://INFRA-4071: every /api/v2 write the rules of /api/v2 bind
// is keyed (R8, keyedMethod), the PUT and DELETE of the INFRA-979 rows staying unkeyed, a repeat
// under one key answers the first answer marked a replay and writes nothing, and an equal PUT by
// the caller who set what it sets is answered 200 and writes nothing (decision 8,
// putChangesNothing), while a PUT that changes a field is a change. A case whose route /api/v2
// does not serve fails (requireMounted).
// If this test fails because it is brittle, delete it.
func TestV2Retries(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice, bob := testserver.TourPerson("alice"), testserver.TourPerson("bob")

	t.Run("an ask's answer", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/asks/{id}/state")
		issue := tour.Issue(t)
		ask := tour.Ask(t, issue)
		answer := testserver.TourRequest{
			Path: map[string]string{"id": ask},
			Body: map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}, As: alice,
		}
		key := uuid.NewString()
		first, again := tour.Send(t, route, answer, key), tour.Send(t, route, answer, key)
		if first.Code != http.StatusOK || again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Fatalf("the answer twice under one key: %d then %d %s (replayed %v), want the first answer twice, the second a replay",
				first.Code, again.Code, again.Body.String(), apitest.Replayed(again))
		}
		if answered := tour.EventCount(t, issue.Key, "ask.answered"); answered != 1 {
			t.Fatalf("the answer twice under one key wrote %d ask.answered events, want one", answered)
		}

		var at string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select answer->>'at' from asks where id = $1`, ask).Scan(&at); err != nil {
			t.Fatalf("read the answer's at: %v", err)
		}
		replacing := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": ask},
			Body: map[string]any{"state": "answered", "text": "No, the other way.", "expected_edited_at": nil, "expected_answer_at": at},
			As:   alice,
		}, uuid.NewString())
		if replacing.Code != http.StatusOK {
			t.Fatalf("an answer that replaces the first: %d %s, want 200", replacing.Code, replacing.Body.String())
		}
		if answered := tour.EventCount(t, issue.Key, "ask.answered"); answered != 2 {
			t.Fatalf("the replacing answer left %d ask.answered events, want its own beside the first", answered)
		}

		second := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": ask},
			Body: map[string]any{"state": "answered", "text": "Bob's view.", "expected_edited_at": nil}, As: bob,
		}, uuid.NewString())
		if code, _ := testserver.RefusalOf(t, second); second.Code != http.StatusConflict || code != "ASK_ANSWERED" {
			t.Fatalf("a first answer from a second person: %d %s, want 409 ASK_ANSWERED", second.Code, second.Body.String())
		}
	})

	t.Run("a comment's resolve", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/comments/{id}/state")
		issue := tour.Issue(t)
		comment := tour.Comment(t, issue)
		resolve := func(as testserver.TourCaller) {
			t.Helper()
			response := tour.Send(t, route, testserver.TourRequest{
				Path: map[string]string{"id": comment}, Body: map[string]any{"state": "resolved"}, As: as,
			}, "")
			if response.Code != http.StatusOK {
				t.Fatalf("a resolve as %+v: %d %s, want 200", as, response.Code, response.Body.String())
			}
		}
		resolve(alice)
		events := tour.EventCount(t, issue.Key, "")
		resolve(alice)
		if after := tour.EventCount(t, issue.Key, ""); after != events {
			t.Fatalf("the resolve again by the caller who resolved it appended %d events, want none", after-events)
		}
		resolve(bob)
		if after := tour.EventCount(t, issue.Key, ""); after == events {
			t.Fatal("the resolve by another caller appended no event, want its own")
		}
	})

	t.Run("a grant's revoke", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodDelete, "/credential-grants/{id}")
		grant := uuid.NewString()
		key := uuid.NewString()
		revoke := testserver.TourRequest{Path: map[string]string{"id": grant}, As: alice}
		first, again := tour.Send(t, route, revoke, key), tour.Send(t, route, revoke, key)
		if first.Code/100 != 2 || !apitest.Replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
			t.Fatalf("the revoke twice under one key: %d %s then %d (replayed %v), want the first answer replayed",
				first.Code, first.Body.String(), again.Code, apitest.Replayed(again))
		}
		if revokes := tour.Secrets.CallsTo(http.MethodPost, "/v1/grants/"+grant+"/revoke-by-approver"); revokes != 1 {
			t.Fatalf("the broker was asked to revoke %d times, want once", revokes)
		}
	})

	t.Run("an agent token's mint", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPost, "/me/agent-tokens")
		count := func() int {
			var tokens int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from agent_tokens where name = 'tour retry'`).Scan(&tokens); err != nil {
				t.Fatalf("count agent tokens: %v", err)
			}
			return tokens
		}
		mint := testserver.TourRequest{Body: map[string]any{"name": "tour retry", "scopes": []string{}}, As: alice}
		key := uuid.NewString()
		if first := tour.Send(t, route, mint, key); first.Code != http.StatusCreated {
			t.Fatalf("the mint: %d %s, want 201", first.Code, first.Body.String())
		}
		again := tour.Send(t, route, mint, key)
		if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != "KEY_COMMITTED" {
			t.Fatalf("the mint again under its key: %d %s, want 409 KEY_COMMITTED", again.Code, again.Body.String())
		}
		if tokens := count(); tokens != 1 {
			t.Fatalf("the mint twice under one key stored %d tokens, want one", tokens)
		}
	})

	t.Run("a keyed upload above the JSON limit", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPost, "/issues/{key}/artifacts")
		issue := tour.Issue(t)
		content := bytes.Repeat([]byte("a file the tour uploads\n"), int(core.MaxJSONRequestBytesForTest)/24+1)
		upload := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": issue.Key},
			Body: apitest.TourUpload{Fields: map[string]string{"name": "big.txt"}, Filename: "big.txt", ContentType: "text/plain", Content: content},
			As:   alice,
		}, uuid.NewString())
		if upload.Code != http.StatusCreated {
			t.Fatalf("a keyed upload of %d bytes: %d %s, want it stored", len(content), upload.Code, upload.Body.String())
		}
	})

	t.Run("a credential request's decision by its approver", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/credential-requests/{id}/state")
		record := "retry-record-" + uuid.NewString()
		tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, map[string]any{
			"record_id": record, "kind": "launcher_credential", "state": "approved", "approver": "alice",
		})
		decide := testserver.TourRequest{Path: map[string]string{"id": record}, Body: map[string]any{"state": "approved", "code": "ABCD-1234"}, As: alice}
		approvals := func() int { return tour.Secrets.CallsTo(http.MethodPost, "/v1/credential-requests/"+record+"/approve") }
		if equal := tour.Send(t, route, decide, ""); equal.Code != http.StatusOK || !strings.Contains(equal.Body.String(), record) {
			t.Fatalf("the approval of a request its approver approved: %d %s, want 200 with the request", equal.Code, equal.Body.String())
		}
		if relayed := approvals(); relayed != 0 {
			t.Fatalf("the approval its approver already made was relayed %d times, want never", relayed)
		}
		withScopes := decide
		withScopes.Body = map[string]any{"state": "approved", "code": "ABCD-1234", "scopes": []string{"person"}}
		if named := tour.Send(t, route, withScopes, ""); named.Code != http.StatusOK {
			t.Fatalf("the approval with scopes of a request its approver approved: %d %s, want the broker's answer relayed", named.Code, named.Body.String())
		}
		if relayed := approvals(); relayed != 1 {
			t.Fatalf("the approval with scopes was relayed %d times, want once: the lookup does not say which scopes were approved", relayed)
		}
		decide.As = bob
		if other := tour.Send(t, route, decide, ""); other.Code != http.StatusOK {
			t.Fatalf("bob's approval of alice's request: %d %s, want the broker's answer relayed", other.Code, other.Body.String())
		}
		if relayed := approvals(); relayed != 2 {
			t.Fatalf("the approvals were relayed %d times after bob's, want his too: he is not the request's approver", relayed)
		}
	})

	for _, change := range []struct {
		name, method, pattern string
		request               func(t *testing.T) (testserver.TourRequest, testserver.TourCaller)
	}{
		{"an issue's claim by its holder", http.MethodPut, "/issues/{key}/claim", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Body: map[string]any{}, As: alice}, alice
		}},
		{"an ask's follower by any caller", http.MethodPut, "/asks/{id}/followers/{session_id}", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t)), "session_id": apitest.TourSession}, As: alice}, bob
		}},
		{"a comment thread's follower by any caller", http.MethodPut, "/comments/{id}/followers/{session_id}", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{Path: map[string]string{"id": tour.Comment(t, tour.Issue(t)), "session_id": apitest.TourSession}, As: alice}, bob
		}},
		{"an architecture source by any caller", http.MethodPut, "/projects/{key}/architecture-sources/{owner}/{repo}", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			owner, name, _ := strings.Cut(tour.ArchitectureRepo(t), "/")
			return testserver.TourRequest{
				Path: map[string]string{"key": tour.Project(t), "owner": owner, "repo": name}, Body: map[string]any{"branch": "main"}, As: alice,
			}, bob
		}},
		{"a spec source by any caller", http.MethodPut, "/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			owner, name, _ := strings.Cut(tour.ArchitectureRepo(t), "/")
			return testserver.TourRequest{
				Path: map[string]string{"key": tour.Project(t), "owner": owner, "repo": name}, Body: map[string]any{"branch": "main"}, As: alice,
			}, bob
		}},
		{"a suggestion's accept by the person who accepted it", http.MethodPut, "/comments/{id}/state", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{
				Path: map[string]string{"id": tour.Suggestion(t, tour.Issue(t), true)}, Body: map[string]any{"state": "accepted"}, As: alice,
			}, alice
		}},
		{"a delivery's accept by the session that accepted it", http.MethodPut, "/messages/{id}/deliveries/{attempt}/state", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			recipient := testserver.TourBearer("agent-token")
			return testserver.TourRequest{
				Path: map[string]string{"id": tour.DirectMessage(t), "attempt": "1"},
				Body: map[string]any{"state": "accepted", "actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}},
				As:   recipient,
			}, recipient
		}},
		{"a decision's keep by the person who kept it", http.MethodPut, "/issues/{key}/decisions/{block_id}/state", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			issue := tour.Issue(t)
			block, sum := tour.Decision(t, issue)
			return testserver.TourRequest{
				Path: map[string]string{"key": issue.Key, "block_id": block}, Body: map[string]any{"state": "kept", "text_sha256": sum}, As: alice,
			}, alice
		}},
		{"a result's retraction by the caller who retracted it", http.MethodPut, "/results/{id}/state", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{
				Path: map[string]string{"id": tour.Result(t, tour.Issue(t))},
				Body: map[string]any{"state": "retracted", "reason": "Recorded at the wrong commit."}, As: alice,
			}, alice
		}},
		{"a result's retraction at its own address by the caller who retracted it", http.MethodPatch, "/results/{id}", func(t *testing.T) (testserver.TourRequest, testserver.TourCaller) {
			return testserver.TourRequest{
				Path: map[string]string{"id": tour.Result(t, tour.Issue(t))},
				Body: map[string]any{"retracted": true, "reason": "Recorded at the wrong commit."}, As: alice,
			}, alice
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			route := tour.RequireMounted(t, change.method, change.pattern)
			request, repeater := change.request(t)
			if first := tour.Send(t, route, request, ""); first.Code != http.StatusOK {
				t.Fatalf("the %s: %d %s, want 200", change.method, first.Code, first.Body.String())
			}
			events := tour.EventCount(t, "", "")
			request.As = repeater
			if again := tour.Send(t, route, request, ""); again.Code != http.StatusOK {
				t.Fatalf("the equal %s again: %d %s, want 200 with the object", change.method, again.Code, again.Body.String())
			}
			if after := tour.EventCount(t, "", ""); after != events {
				t.Fatalf("the equal %s again appended %d events, want none", change.method, after-events)
			}
		})
	}
}
