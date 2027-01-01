package redeliver

import (
	"slices"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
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

// The topology table's redelivery row and OpenState make the same bucket but for its byte limit,
// which OpenState leaves unset. Over the row applied on a three-member hub, OpenState at the
// deployment's three copies sends no stream create or update. Over the bucket OpenState made at one
// copy, the apply raises the copies and sets the table's stamps and the limit, since the bucket refuses
// a new record when it is full and holds none.
func TestApplyAndOpenStateAgreeOnTheRedeliveryBucket(t *testing.T) {
	t.Parallel()
	t.Run("the row applied, then OpenState", func(t *testing.T) {
		cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
		url := cluster.Servers[0].URL()
		conn, js := jetStreamOf(t, url)
		if _, err := reconcile.Apply(testwait.Context(t), conn, redeliveryRow(t), reconcile.Options{MakeMissing: true}); err != nil {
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
		cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
		conn, js := jetStreamOf(t, cluster.Servers[0].URL())
		if _, err := OpenState(testwait.Context(t), conn, js, 1); err != nil {
			t.Fatalf("OpenState on an empty hub: %v", err)
		}
		row := redeliveryRow(t)
		changes, err := reconcile.Apply(testwait.Context(t), conn, row, reconcile.Options{MakeMissing: true})
		if err != nil {
			t.Fatalf("apply the row of %s over the bucket OpenState made: %v", redeliveryStream, err)
		}
		limit := reconcile.Change{Stream: redeliveryStream, Field: "max_bytes", From: "-1", To: strconv.FormatInt(row[0].Config().MaxBytes, 10)}
		if !slices.Contains(changes, limit) {
			t.Fatalf("the apply over the bucket OpenState made returned %v, want its first byte limit set: %v", changes, limit)
		}
		var fields []string
		for _, change := range changes {
			fields = append(fields, change.Stream+" "+change.Field)
		}
		if want := []string{redeliveryStream + " num_replicas", redeliveryStream + " max_bytes", redeliveryStream + " metadata.envoy.topology.inputs", redeliveryStream + " metadata.envoy.topology.version"}; !slices.Equal(fields, want) {
			t.Fatalf("the apply over the bucket OpenState made returned %v, want the copies raised and the limit and the table's stamps set alone", changes)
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
