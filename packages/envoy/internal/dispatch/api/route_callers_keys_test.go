package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestARefusedKeyedWriteIsAnsweredByWhatItsKeyHolds holds the caller gate's refusal of a keyed
// write to what the request's Idempotency-Key already holds for its caller (answerRefusedKey): a
// write that landed, by its commit mark, its recovery point or its stored success, is 409
// KEY_COMMITTED, and a first request still inside its lease 409 KEY_IN_FLIGHT, each naming the key
// back with no stored body; every other key, a stored refusal with no mark among them, gets the
// rule's own refusal with the key back, and the refusal stores nothing under it. It sends a refusal
// of the early part (a credential that holds person, on a Legion daemon's plan write) and one of
// the late part (a session that is not the path's, on an ask's follower write), through the gate
// the router mounts, the decoder between its two parts, as
// TestTheCallerGateRefusesEveryCallerItsRuleDoesNotAdmit does.
func TestARefusedKeyedWriteIsAnsweredByWhatItsKeyHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	served := &server{deps: Deps{Store: database}}
	routes := map[string]apiRoute{}
	for _, route := range served.routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	refused := []struct {
		why, route string
		caller     resolvedCaller
		path       map[string]string
		body       string
	}{
		{why: "early", route: "PUT /api/v2/issues/{key}/plans/{id}",
			caller: resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}}},
			path:   map[string]string{"key": "ACME-1", "id": "4a3e1c3e-5d6f-4e7a-8b9c-0d1e2f3a4b5c"}, body: `{}`},
		{why: "late", route: "PUT /api/v2/asks/{id}/followers/{session_id}",
			caller: resolvedCaller{actor: model.Actor{Kind: "session", ID: "s-1", Credential: &model.Credential{Session: "s-1"}, Proven: true}},
			path:   map[string]string{"id": "5b4f2d4f-6e7a-4f8b-9cad-1e2f3a4b5c6d", "session_id": "s-2"}, body: `{}`},
	}
	// Each key's row, as the keyed layer leaves it: a seed of "" is no row at all.
	keys := []struct {
		why, seed string
		committed bool
		inFlight  bool
	}{
		{why: "a key that holds nothing"},
		{why: "a first request still inside its lease", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path)
			values ($1, $2, 'd', 'PUT', '/p')`, inFlight: true},
		{why: "a holder gone after its commit, its answer lost", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, committed_at)
			values ($1, $2, 'd', 'PUT', '/p', now() - interval '1 hour', now())`, committed: true},
		{why: "a holder gone with a recovery point", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, recovery)
			values ($1, $2, 'd', 'PUT', '/p', now() - interval '1 hour', '{}'::jsonb)`, committed: true},
		{why: "a stored success", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response)
			values ($1, $2, 'd', 'PUT', '/p', null, 201, '{"secret":"the first answer"}'::bytea)`, committed: true},
		{why: "a stored refusal with a commit mark", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, committed_at)
			values ($1, $2, 'd', 'PUT', '/p', null, 409, now())`, committed: true},
		{why: "a stored refusal with no mark", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response)
			values ($1, $2, 'd', 'PUT', '/p', null, 403, '{"code":"FORBIDDEN"}'::bytea)`},
		{why: "a holder gone with nothing committed", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at)
			values ($1, $2, 'd', 'PUT', '/p', now() - interval '1 hour')`},
		{why: "a stored success past the key's window", seed: `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, created_at)
			values ($1, $2, 'd', 'PUT', '/p', null, 201, now() - make_interval(secs => $3) - interval '1 hour')`},
	}
	for index, write := range refused {
		route, ok := routes[write.route]
		if !ok {
			t.Fatalf("the route table holds no %s", write.route)
		}
		refusal := route.Caller.refusalCode()
		for at, key := range keys {
			t.Run(write.why+"/"+key.why, func(t *testing.T) {
				t.Parallel()
				login := requestKeyLogin(write.caller.actor, write.caller.human)
				name := fmt.Sprintf("refused-key-%d-%d", index, at)
				if key.seed != "" {
					args := []any{login, name}
					if strings.Contains(key.seed, "$3") {
						args = append(args, contracts.IdempotencyKeyTTL.Seconds())
					}
					if _, err := database.Pool.Exec(context.Background(), key.seed, args...); err != nil {
						t.Fatalf("seed the key: %v", err)
					}
				}
				reached := 0
				late := served.gateCallerRuleLate(route, func(http.ResponseWriter, *http.Request) { reached++ })
				if route.decoded() {
					late = served.readV2Body(mustV2Decoder(route), late)
				}
				gate := served.gateCallerScopes(route, served.gateCallerRule(route, late))
				request := httptest.NewRequest(route.Method, route.Pattern, strings.NewReader(write.body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, name)
				for wildcard, value := range write.path {
					request.SetPathValue(wildcard, value)
				}
				request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, write.caller))
				response := httptest.NewRecorder()
				withAPIVersion(route.Version, gate)(response, request)
				if reached != 0 {
					t.Fatalf("the refused write reached the handler %d times", reached)
				}
				want := refusal
				switch {
				case key.inFlight:
					want = apicode.KeyInFlight
				case key.committed:
					want = apicode.KeyCommitted
				}
				wantName, wantStatus, _ := codePair(route.Version, want)
				var body struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != wantStatus || body.Code != wantName {
					t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body.String(), wantStatus, wantName)
				}
				if named := response.Header().Get(contracts.IdempotencyKeyHeader); named != name {
					t.Fatalf("the answer names the key %q back, want %q", named, name)
				}
				if strings.Contains(response.Body.String(), "the first answer") {
					t.Fatalf("the answer replays the key's stored body: %s", response.Body.String())
				}
				var rows int
				if err := database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where login = $1 and idempotency_key = $2`, login, name).Scan(&rows); err != nil {
					t.Fatalf("count the key's rows: %v", err)
				}
				wantRows := 0
				if key.seed != "" {
					wantRows = 1
				}
				if rows != wantRows {
					t.Fatalf("the key holds %d rows after the refusal, want %d", rows, wantRows)
				}
			})
		}
	}
}
