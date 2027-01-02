package listenerwire_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheHealthAnswerKeepsItsWireFields(t *testing.T) {
	t.Parallel()
	failing, completedAt, age, read, unread, cutover := int64(0), "2026-11-19T00:00:00Z", 0.5, true, false, ""
	full := listenerwire.Health{
		ActiveInstance:       "pod-a",
		Bucket:               "envoy_sessions",
		CICache:              "not_applicable",
		ConsumerNames:        "UNKNOWN",
		ConsumerNamesUnknown: "the durable consumer's read failed",
		Cutover:              &cutover,
		DispatchEndpoints:    &unread,
		Error:                "durable consumer unavailable: refused",
		Google:               &unread,
		Key:                  "envoy.bucket",
		Lease:                "unavailable: missing NATS grant for KV bucket envoy_listener",
		MissingBuckets:       []string{"envoy_known_sessions"},
		DurableLag:           &listenerwire.DurableLag{NumAckPending: 2, NumPending: 3},
		OIDC:                 &read,
		Reason:               "cutover not done",
		Receive:              "preparing the durable",
		ReceiveFailingMS:     &failing,
		Role:                 listenerwire.RoleStandby,
		RoleClaimRepair:      &listenerwire.RoleClaimRepair{CompletedAt: &completedAt, AgeSeconds: &age, BoundSeconds: 120, PutBack: 4, TookOut: 5},
		ServiceEnds:          &unread,
		SessionCache:         &listenerwire.SessionCache{SessionGoneHorizon: "1h0m0s", SessionMaxAge: "2h0m0s"},
		Status:               listenerwire.HealthDegraded,
	}
	got, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	contract := map[string]string{
		"active_instance":        `"pod-a"`,
		"bucket":                 `"envoy_sessions"`,
		"ci_cache":               `"not_applicable"`,
		"consumer_names":         `"UNKNOWN"`,
		"consumer_names_unknown": `"the durable consumer's read failed"`,
		"cutover":                `""`,
		"dispatch_endpoints":     `false`,
		"error":                  `"durable consumer unavailable: refused"`,
		"google":                 `false`,
		"key":                    `"envoy.bucket"`,
		"lease":                  `"unavailable: missing NATS grant for KV bucket envoy_listener"`,
		"missing_buckets":        `["envoy_known_sessions"]`,
		"num_ack_pending":        `2`,
		"num_pending":            `3`,
		"oidc":                   `true`,
		"reason":                 `"cutover not done"`,
		"receive":                `"preparing the durable"`,
		"receive_failing_ms":     `0`,
		"role":                   `"standby"`,
		"role_claim_repair":      `{"completed_at":"2026-11-19T00:00:00Z","age_seconds":0.5,"bound_seconds":120,"put_back":4,"took_out":5}`,
		"service_ends":           `false`,
		"session_cache_ready":    `false`,
		"session_cache_size":     `0`,
		"session_gone_horizon":   `"1h0m0s"`,
		"session_max_age":        `"2h0m0s"`,
		"session_watch_error":    `""`,
		"status":                 `"degraded"`,
	}
	assertHealthFields(t, got, contract)
	const waiting = `{"error":"waiting for NATS stores","google":null,"oidc":null,"status":"starting"}`
	var consumer listenerwire.Health
	if err := json.Unmarshal([]byte(waiting), &consumer); err != nil {
		t.Fatalf("decode the starting answer: %v", err)
	}
	if consumer.Status != listenerwire.HealthStarting || consumer.Error != "waiting for NATS stores" || consumer.Google != nil || consumer.OIDC != nil {
		t.Fatalf("the consumer lost the starting reason or null checks: %+v", consumer)
	}
	starting, err := json.Marshal(consumer)
	if err != nil {
		t.Fatal(err)
	}
	assertHealthFields(t, starting, map[string]string{
		"error": `"waiting for NATS stores"`, "google": `null`, "oidc": `null`, "status": `"starting"`,
	})
}

func assertHealthFields(t *testing.T, raw []byte, contract map[string]string) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", raw, err)
	}
	for key, encoded := range contract {
		var want any
		if err := json.Unmarshal([]byte(encoded), &want); err != nil {
			t.Fatalf("bad fixture for %s: %v", key, err)
		}
		if got, present := fields[key]; !present || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v (present %t), want %#v", key, got, present, want)
		}
	}
}
