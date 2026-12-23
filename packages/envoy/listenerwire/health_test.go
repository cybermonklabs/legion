package listenerwire_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// GET /healthz's answer was a map, whose keys encoding/json writes sorted, and Health declares its
// fields, the embedded groups' among them, in that order: an answer that carries every field writes
// each key of the contract at the value set on it, in the same bytes as the map of those fields,
// and a group set at its zero values still writes each of its keys. The issuer fields are on every
// answer, the starting one too, null when not set.
func TestTheHealthAnswerWritesItsKeysInTheOrderTheMapDid(t *testing.T) {
	t.Parallel()
	failing, completedAt, age, read, unread, cutover := int64(0), "2026-11-19T00:00:00Z", 0.5, true, false, ""
	full := listenerwire.Health{
		ActiveInstance:       "pod-a",
		Bucket:               "envoy_sessions",
		CICache:              "not_applicable",
		ConsumerNames:        "UNKNOWN",
		ConsumerNamesUnknown: "the durable consumer's read failed",
		Cutover:              &cutover,
		Error:                "durable consumer unavailable: refused",
		Google:               &unread,
		Key:                  "envoy.bucket",
		Lease:                "unavailable: missing NATS grant for KV bucket envoy_listener",
		MissingBuckets:       []string{"envoy_known_sessions"},
		DurableLag:           &listenerwire.DurableLag{},
		OIDC:                 &read,
		Reason:               "cutover not done",
		Receive:              "preparing the durable",
		ReceiveFailingMS:     &failing,
		Role:                 listenerwire.RoleStandby,
		RoleClaimRepair:      &listenerwire.RoleClaimRepair{CompletedAt: &completedAt, AgeSeconds: &age, BoundSeconds: 120},
		SessionCache:         &listenerwire.SessionCache{SessionGoneHorizon: "1h0m0s", SessionMaxAge: "2h0m0s"},
		Status:               listenerwire.HealthDegraded,
	}
	got, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", got, err)
	}
	// Every key of the contract with the value set on it: DurableLag's zero values, and the two
	// durations of SessionCache set apart from each other and from its zero fields, so each value is
	// read under its own key. role_claim_repair is as its own type writes it.
	repair, err := json.Marshal(full.RoleClaimRepair)
	if err != nil {
		t.Fatalf("encode the role claim repair: %v", err)
	}
	contract := map[string]string{
		"active_instance":        `"pod-a"`,
		"bucket":                 `"envoy_sessions"`,
		"ci_cache":               `"not_applicable"`,
		"consumer_names":         `"UNKNOWN"`,
		"consumer_names_unknown": `"the durable consumer's read failed"`,
		"cutover":                `""`,
		"error":                  `"durable consumer unavailable: refused"`,
		"google":                 `false`,
		"key":                    `"envoy.bucket"`,
		"lease":                  `"unavailable: missing NATS grant for KV bucket envoy_listener"`,
		"missing_buckets":        `["envoy_known_sessions"]`,
		"num_ack_pending":        `0`,
		"num_pending":            `0`,
		"oidc":                   `true`,
		"reason":                 `"cutover not done"`,
		"receive":                `"preparing the durable"`,
		"receive_failing_ms":     `0`,
		"role":                   `"standby"`,
		"role_claim_repair":      string(repair),
		"session_cache_ready":    `false`,
		"session_cache_size":     `0`,
		"session_gone_horizon":   `"1h0m0s"`,
		"session_max_age":        `"2h0m0s"`,
		"session_watch_error":    `""`,
		"status":                 `"degraded"`,
	}
	for key, value := range contract {
		if field, ok := fields[key]; !ok {
			t.Errorf("the answer %s carries no %s", got, key)
		} else if string(field) != value {
			t.Errorf("the answer's %s is %s, want %s", key, field, value)
		}
	}
	for key := range fields {
		if _, ok := contract[key]; !ok {
			t.Errorf("the answer %s carries %s, which is no key of the contract", got, key)
		}
	}
	want, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the map: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("the answer is\n%s\nwhere the map of its fields is\n%s", got, want)
	}
	if starting, _ := json.Marshal(listenerwire.Health{Status: listenerwire.HealthStarting}); string(starting) != `{"google":null,"oidc":null,"status":"starting"}` {
		t.Fatalf("the starting answer is %s, want {\"google\":null,\"oidc\":null,\"status\":\"starting\"}", starting)
	}
	// A consumer decodes the starting reason without a service-local health type. Checks
	// that do not apply stay null, and the reason survives another encoding of the value.
	const waiting = `{"error":"waiting for NATS stores","google":null,"oidc":null,"status":"starting"}`
	var consumer listenerwire.Health
	if err := json.Unmarshal([]byte(waiting), &consumer); err != nil {
		t.Fatalf("decode the starting answer: %v", err)
	}
	if consumer.Status != listenerwire.HealthStarting || consumer.Error != "waiting for NATS stores" || consumer.Google != nil || consumer.OIDC != nil {
		t.Fatalf("the consumer lost the starting reason or null checks: %+v", consumer)
	}
	if starting, err := json.Marshal(consumer); err != nil || string(starting) != waiting {
		t.Fatalf("the consumer writes %s, %v; want %s", starting, err, waiting)
	}
}
