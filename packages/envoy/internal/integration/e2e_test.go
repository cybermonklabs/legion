package integration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestE2E_InterestReaperCleanup(t *testing.T) {
	t.Parallel()
	env := setupTestEnv(t)
	const topic = "notifications.slack.*.*.mention"
	if _, err := storetest.Upsert(env.registry, store.Interest{SessionID: "ses_stale", MachineID: "test-machine", Dir: "/stale"}, []string{topic}); err != nil {
		t.Fatalf("upsert stale interest: %v", err)
	}

	interest, err := env.registry.Get(context.Background(), "ses_stale")
	if err != nil {
		t.Fatalf("get stale interest: %v", err)
	}
	js, err := env.client.Conn.JetStream(natsgo.MaxWait(5 * time.Second))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open kv bucket: %v", err)
	}
	age := func(row store.Interest, by time.Duration) {
		t.Helper()
		row.UpdatedAt = time.Now().Add(-by).UnixMilli()
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal stale interest: %v", err)
		}
		if _, err := kv.Put("ses_stale", data); err != nil {
			t.Fatalf("put stale interest: %v", err)
		}
		testwait.Eventually(t, "stale cache update", func() bool {
			current, ok := env.registry.Cached("ses_stale")
			return ok && current.UpdatedAt == row.UpdatedAt
		})
	}
	gone := func(string) (bool, error) { return false, nil }
	// The session's last heartbeat is the row's last write as the copy holds it, which age moves
	// back, so each pass sees a session last heard from when its row was written.
	interestLastWrite := func(id string) int64 {
		row, _ := env.registry.Cached(id)
		return row.UpdatedAt
	}
	age(interest, store.InterestReapAllowance(store.InterestReapGrace)+time.Minute)
	if sweep, err := env.registry.Reap(t.Context(), gone, interestLastWrite, store.InterestReapGrace); err != nil || sweep != (store.InterestSweep{Stopped: 1}) {
		t.Fatalf("first Reap = %+v, %v; want one row stopped", sweep, err)
	}
	stopped, err := env.registry.Get(t.Context(), "ses_stale")
	if err != nil || !stopped.Stopped || stopped.MachineID != "" || len(stopped.Topics) != 1 || stopped.Topics[0] != topic {
		t.Fatalf("the stopped row = %+v, %v; want it naming no listener and keeping %s", stopped, err, topic)
	}
	age(stopped, store.StoppedInterestRetention+store.InterestRefreshAge+time.Minute)
	if sweep, err := env.registry.Reap(t.Context(), gone, interestLastWrite, store.InterestReapGrace); err != nil || sweep != (store.InterestSweep{Reaped: 1}) {
		t.Fatalf("second Reap = %+v, %v; want one row deleted", sweep, err)
	}
	testwait.Eventually(t, "stale interest deletion", func() bool {
		_, getErr := env.registry.Get(context.Background(), "ses_stale")
		return getErr != nil && errors.Is(getErr, natsgo.ErrKeyNotFound)
	})
}
