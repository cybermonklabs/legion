//go:build natslive

package fanoutready_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheSharedReadinessDecoderChecksFreshnessWithoutJudgingOwnerPhases(t *testing.T) {
	stored := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name       string
		partitions int
		service    string
		age        time.Duration
		phases     []listenerwire.FanoutOwnerPhase
		want       bool
	}{
		{name: "no owner phase list", partitions: 2, service: listenerwire.FanoutReadinessService, want: true},
		{name: "damaged owner", partitions: 2, service: listenerwire.FanoutReadinessService, phases: []listenerwire.FanoutOwnerPhase{{Slot: "0", Phase: "damaged"}}, want: true},
		{name: "freshness boundary", partitions: 2, service: listenerwire.FanoutReadinessService, age: fanoutready.Freshness, want: true},
		{name: "stale", partitions: 2, service: listenerwire.FanoutReadinessService, age: fanoutready.Freshness + time.Nanosecond},
		{name: "missing count", service: listenerwire.FanoutReadinessService},
		{name: "largest count", partitions: 256, service: listenerwire.FanoutReadinessService, want: true},
		{name: "count above largest", partitions: 257, service: listenerwire.FanoutReadinessService},
		{name: "another service", partitions: 2, service: "envoy-listener"},
	} {
		t.Run(row.name, func(t *testing.T) {
			data, err := json.Marshal(listenerwire.Health{Partitions: row.partitions, Service: row.service, OwnerPhases: row.phases, Status: listenerwire.HealthHealthy})
			if err != nil {
				t.Fatal(err)
			}
			msg := nats.NewMsg("")
			msg.Data = data
			msg.Header.Set(nats.JSStream, "KV_envoy_fanout")
			msg.Header.Set(nats.JSSubject, "$KV.envoy_fanout.readiness")
			msg.Header.Set(nats.JSSequence, "1")
			msg.Header.Set(nats.JSTimeStamp, stored.Format(time.RFC3339Nano))
			body, reason := fanoutready.Decode(msg, stored.Add(row.age))
			if row.want {
				if reason != "" || body.Partitions != row.partitions {
					t.Fatalf("Decode = %+v, %q", body, reason)
				}
			} else if reason == "" {
				t.Fatalf("Decode = %+v without a refusal", body)
			}
		})
	}
	if body, reason := fanoutready.Decode(nil, stored); reason == "" {
		t.Fatalf("Decode(nil) = %+v without a refusal", body)
	}
	valid, err := json.Marshal(listenerwire.Health{Partitions: 2, Service: listenerwire.FanoutReadinessService, Status: listenerwire.HealthHealthy})
	if err != nil {
		t.Fatal(err)
	}
	if body, reason := fanoutready.DecodeStored(valid, stored, 1, stored.Add(fanoutready.Freshness)); reason != "" || body.Partitions != 2 {
		t.Fatalf("DecodeStored(valid) = %+v, %q", body, reason)
	}
}
