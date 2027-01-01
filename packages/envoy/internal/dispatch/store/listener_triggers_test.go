package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A settings write notifies delivery_changes and delivery_freshness (migration 0100), which reach a
// listener that names them, and an event insert notifies nothing. The notification sent after the
// writes ends what they can have notified, since Postgres delivers in the order of the commits.
//
// The listener runs on a clocktest.Fake that never moves, so no idle period, ping or redial of its
// own comes between its LISTEN and the notifications the row waits for.
func TestTheListenerHearsTheTriggersItListensFor(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	type note struct{ channel, payload string }
	connected, notes, stop := make(chan struct{}, 16), make(chan note, 64), make(chan struct{})
	listener := &pglisten.Listener{
		Dial:     database.Pool.Listener,
		Channels: []string{"delivery_changes", "delivery_freshness", "dispatch_events", "listener_triggers_marker"},
		OnConnected: func() {
			select {
			case connected <- struct{}{}:
			case <-stop:
			}
		},
		OnNotify: func(channel, payload string) {
			select {
			case notes <- note{channel: channel, payload: payload}:
			case <-stop:
			}
		},
		Backoff: func(int) time.Duration { return time.Second },
		Clock:   clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		listener.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		close(stop)
		testwait.Receive(t, "Run's return after its context ended", done)
	})
	testwait.Receive(t, "OnConnected first connection", connected)

	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("PutSettings: %v", err)
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('LIVE', 'Live', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('LIVE-1', 'LIVE', 1, 'x', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify) values ('LIVE-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify('listener_triggers_marker', '')`); err != nil {
		t.Fatalf("mark the end of the writes: %v", err)
	}

	heard := map[string]string{}
	for {
		heardNote := testwait.Receive(t, "OnNotify: the writes followed by their marker", notes)
		if heardNote.channel == "listener_triggers_marker" {
			break
		}
		heard[heardNote.channel] = heardNote.payload
	}
	if payload, notified := heard["dispatch_events"]; notified {
		t.Fatalf("the event write notified dispatch_events with payload %q, want no notification", payload)
	}
	if payload, notified := heard["delivery_changes"]; !notified || payload != "" {
		t.Fatalf("delivery_changes payload = %q (notified %t), want an empty notification", payload, notified)
	}
	var freshness map[string]any
	if err := json.Unmarshal([]byte(heard["delivery_freshness"]), &freshness); err != nil {
		t.Fatalf("delivery_freshness payload %q is not JSON: %v", heard["delivery_freshness"], err)
	}
	for _, key := range []string{"last_event_at", "last_reconcile_at", "last_error"} {
		if _, ok := freshness[key]; !ok {
			t.Fatalf("delivery_freshness payload %q lacks %q", heard["delivery_freshness"], key)
		}
	}
}
