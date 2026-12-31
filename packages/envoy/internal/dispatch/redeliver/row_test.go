package redeliver

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const redeliveryStream = "KV_" + envoybustest.WebhookRedeliveryBucket

func redeliveryRow(t *testing.T) []topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == redeliveryStream {
			return []topology.Store{store}
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", redeliveryStream)
	return nil
}

func jetStreamOf(t *testing.T, url string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return conn, js
}

// The topology table's redelivery row and OpenState make the same bucket. Over the row applied on
// a three-member hub, OpenState at the deployment's three copies sends no stream create or update.
// Over the bucket OpenState made at one copy, the apply refuses nothing and changes the copies
// alone.
func TestApplyAndOpenStateAgreeOnTheRedeliveryBucket(t *testing.T) {
	t.Parallel()
	t.Run("the row applied, then OpenState", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		url := cluster.Servers[0].URL()
		conn, js := jetStreamOf(t, url)
		if _, err := reconcile.Apply(testwait.Context(t), conn, redeliveryRow(t)); err != nil {
			t.Fatalf("apply the row of %s: %v", redeliveryStream, err)
		}
		cluster.AwaitStream(t, redeliveryStream, "$KV."+envoybustest.WebhookRedeliveryBucket+".topology-settled")
		writes := testnats.WatchStreamWrites(t, url)
		if _, err := OpenState(testwait.Context(t), conn, js, 3); err != nil {
			t.Fatalf("OpenState over the applied row: %v", err)
		}
		if got := writes.Take(t); len(got) > 0 {
			t.Fatalf("OpenState over the applied row sent %v, want no stream create or update", got)
		}
	})
	t.Run("OpenState at one copy, then the row applied", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		conn, js := jetStreamOf(t, cluster.Servers[0].URL())
		if _, err := OpenState(testwait.Context(t), conn, js, 1); err != nil {
			t.Fatalf("OpenState on an empty hub: %v", err)
		}
		changes, err := reconcile.Apply(testwait.Context(t), conn, redeliveryRow(t))
		if err != nil {
			t.Fatalf("apply the row of %s over the bucket OpenState made: %v", redeliveryStream, err)
		}
		if len(changes) != 1 || changes[0].Stream != redeliveryStream || changes[0].Consumer != "" || changes[0].Field != "num_replicas" {
			t.Fatalf("the apply over the bucket OpenState made returned %v, want the copies alone raised", changes)
		}
	})
}

// The redelivery row's age is the sweep's retention, GitHub's horizon, so the bucket the topology
// Job makes forgets an attempt when the sweep stops looking for it.
func TestTheRedeliveryRowKeepsTheSweepsRetention(t *testing.T) {
	t.Parallel()
	row := redeliveryRow(t)[0]
	if row.Bucket == nil {
		t.Fatalf("the row of %s is no bucket row", redeliveryStream)
	}
	if row.Bucket.TTL != retention {
		t.Fatalf("the row of %s has the age %s, want the sweep's retention, %s", redeliveryStream, row.Bucket.TTL, retention)
	}
}
