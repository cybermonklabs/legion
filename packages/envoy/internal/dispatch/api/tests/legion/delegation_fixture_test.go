//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func delegationWireAnswer(t *testing.T, jkt, session string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"active": true, "sub": session, "session": session,
		"act":    map[string]any{"sub": "legion-daemon:ACME"},
		"person": "alice", "project_scope": "delegated", "projects": []string{"ACME"},
		"scope": "", "exp": time.Now().Add(time.Hour).Unix(),
		"client_id": ciphertoken.ExchangeClientID, "jkt": jkt, "valid_for": 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func requireDelegationRefusal(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	refusal := apitest.GateRefusalOf(response)
	if response.Code != http.StatusForbidden || refusal.Code != apitest.DelegationOnlyCode ||
		!strings.Contains(strings.ToLower(refusal.Error), "delegat") || response.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("%s = %d %s; want 403 %s naming delegation narrowing without a challenge", what, response.Code, response.Body.String(), apitest.DelegationOnlyCode)
	}
}

func requireDelegationReplay(t *testing.T, what string, first, again *httptest.ResponseRecorder) {
	t.Helper()
	var original, replay struct {
		ID     string      `json:"id"`
		Author model.Actor `json:"author"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil || original.ID == "" {
		t.Fatalf("%s: the first answer names no record: %v %s", what, err, first.Body.String())
	}
	if err := json.Unmarshal(again.Body.Bytes(), &replay); err != nil || again.Code != first.Code || !apitest.Replayed(again) ||
		replay.ID != original.ID || !reflect.DeepEqual(replay.Author, original.Author) {
		t.Fatalf("%s = %d %s (replayed %v); want record %s replayed with its original actor", what, again.Code, again.Body.String(), apitest.Replayed(again), original.ID)
	}
}

func delegationKeyCount(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func delegationEffectSnapshot(t *testing.T, rig *testserver.DelegationAPIRig) string {
	t.Helper()
	testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	var state string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'comments', (select jsonb_agg(to_jsonb(c) order by c.id) from comments c),
			'messages', (select jsonb_agg(to_jsonb(m) order by m.id) from messages m),
			'comment_deliveries', (select jsonb_agg(to_jsonb(d) order by d.comment_id, d.target, d.attempt) from comment_deliveries d),
			'message_deliveries', (select jsonb_agg(to_jsonb(d) order by d.message_id, d.attempt) from message_deliveries d),
			'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
			'issues', (select jsonb_agg(to_jsonb(i) order by i.key) from issues i),
			'artifacts', (select jsonb_agg(to_jsonb(a) order by a.id) from artifacts a),
			'versions', (select jsonb_agg(to_jsonb(v) order by v.artifact_id, v.number) from artifact_versions v),
			'events', (select count(*) from events),
			'keys', (select count(*) from request_keys),
			'tokens', (select count(*) from agent_tokens)
		)::text
	`).Scan(&state); err != nil {
		t.Fatalf("snapshot domain effects: %v", err)
	}
	return fmt.Sprintf("%d:%s", rig.Sends.Load(), state)
}
