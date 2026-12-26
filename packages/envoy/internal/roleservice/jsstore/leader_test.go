package jsstore

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestUnclusteredInfoAcceptsMissingClusterWithoutFabricatingLeader(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	if conn.ConnectedClusterName() != "" {
		t.Fatal("fixture is not an unclustered connection")
	}
	request := bucket.connection.requests
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || !strings.Contains(msg.Subject, ".STREAM.INFO.") {
			return answer, err
		}
		var page map[string]json.RawMessage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return nil, err
		}
		delete(page, "cluster")
		answer.Data, err = json.Marshal(page)
		return answer, err
	}
	page, err := bucket.connection.info(t.Context(), bucket.stream, "", 0)
	if err != nil || page.Cluster != nil {
		t.Fatalf("unclustered missing cluster = %+v, %v", page.Cluster, err)
	}
	if absent, err := bucket.Absent(t.Context(), "missing"); err != nil || !absent {
		t.Fatalf("unclustered missing cluster absent = %v, %v", absent, err)
	}
	if got, err := bucket.Leader(t.Context()); err != nil || got.LastSequence != 0 || !got.StampAbsent {
		t.Fatalf("unclustered missing cluster leader = %+v, %v", got, err)
	}
}

func TestLeaderTestRefusesMissingClusterOnClusteredConnections(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		cluster     *jetstream.ClusterInfo
		unclustered bool
	}{
		{"missing", nil, false},
		{"leaderless", &jetstream.ClusterInfo{}, false},
		{"leader is peer", &jetstream.ClusterInfo{Leader: "n1", Replicas: []*jetstream.PeerInfo{{Name: "n1"}}}, false},
		{"malformed unclustered", &jetstream.ClusterInfo{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if err := leader(row.cluster, row.unclustered); err == nil {
				t.Fatal("unsafe stream info accepted")
			}
		})
	}
}
