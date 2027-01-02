// Package ciruntest starts a hub that can hold the CI lane, and reads the lane's stream there.
package ciruntest

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// StreamInfoSubject is where a client asks for the settings of the lane's stream.
const StreamInfoSubject = "$JS.API.STREAM.INFO." + StreamName

const (
	// StreamName and the other names here are literals, so that a test sees a change of the declaration.
	StreamName         = "ENVOY_CI_EVENTS"
	Subjects           = "notifications.ci.>"
	ClickHouseDurable  = "clickhouse-ci"
	ClickHouseAckWait  = 60 * time.Second
	clickHouseInFlight = 10_000
)

// RequireClickHousesDurable fails the test where the consumer of ClickHouse does not stand on the lane
// as its reader needs it, with as many copies.
func RequireClickHousesDurable(t *testing.T, js natsgo.JetStreamContext, copies int) {
	t.Helper()
	if _, err := js.ConsumerInfo(StreamName, ClickHouseDurable, testnats.MaxWait(t)); errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the hub holds no %s on %s after the listener's start", ClickHouseDurable, StreamName)
	}
	held := testnats.AwaitConsumerCopies(t, js, StreamName, ClickHouseDurable, copies).Config
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"durable", held.Durable, ClickHouseDurable},
		{"deliver subject (a pull consumer)", held.DeliverSubject, ""},
		{"ack policy", held.AckPolicy, natsgo.AckExplicitPolicy},
		{"deliver policy", held.DeliverPolicy, natsgo.DeliverAllPolicy},
		{"replay policy", held.ReplayPolicy, natsgo.ReplayInstantPolicy},
		{"redelivery limit", held.MaxDeliver, -1},
		{"deliveries unacknowledged at most", held.MaxAckPending, clickHouseInFlight},
		{"ack wait", held.AckWait, ClickHouseAckWait},
		{"filter subject", held.FilterSubject, Subjects},
		{"replicas (none of its own, so its stream's)", held.Replicas, 0},
	} {
		if row.got != row.want {
			t.Errorf("%s's %s is %v, want %v", ClickHouseDurable, row.field, row.got, row.want)
		}
	}
}

func StreamAbsent(t *testing.T, js natsgo.JetStreamContext, stream string) bool {
	t.Helper()
	_, err := js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read %s: %v", stream, err)
	}
	return errors.Is(err, natsgo.ErrStreamNotFound)
}

// DeclaredRow is the lane's row of the topology table.
func DeclaredRow(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == StreamName {
			return store
		}
	}
	t.Fatalf("the topology table declares no %s", StreamName)
	return topology.Store{}
}

// Hub is a cluster of three servers, which the lane's three copies need.
type Hub struct {
	Cluster *testnats.Cluster
	URL     string
	Conn    *natsgo.Conn
	JS      natsgo.JetStreamContext
}

func StartHub(t *testing.T) *Hub {
	t.Helper()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return &Hub{Cluster: cluster, URL: cluster.Servers[0].URL(), Conn: conn, JS: js}
}
