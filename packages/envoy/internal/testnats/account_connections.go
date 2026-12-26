//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// EndConnections ends each client connection open on the server whose account and user's public
// nkey end picks, as an operator's kick of a connection ends it, and returns the server's id of
// each it ended. A stopped server has none.
func (s *Server) EndConnections(t testing.TB, end func(account, user string) bool) []uint64 {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		return nil
	}
	connz, err := srv.Connz(&natsserver.ConnzOptions{Username: true, Limit: math.MaxInt})
	if err != nil {
		t.Fatalf("testnats: list the connections of the server at %s: %v", s.url, err)
	}
	var ended []uint64
	for _, connection := range connz.Conns {
		if connection.Kind != clientKind || !end(connection.Account, connection.AuthorizedUser) {
			continue
		}
		// A connection that closed since the listing is gone already, which is what the kick does.
		if srv.DisconnectClientByID(connection.Cid) == nil {
			ended = append(ended, connection.Cid)
		}
	}
	return ended
}

// MoveStreamLeaderOn makes the member named want the leader of stream, a stream of more than one
// copy, asking through conn, a connection of the account that holds the stream whose user may ask
// for its information and its leader's step-down; Cluster.MoveStreamLeader asks through it too. It
// asks a leader to step down only once that leader serves and every copy is current: a leader just
// elected answers no step-down, and a step-down while a copy lags makes an election that can keep
// the old leader. Each read and step-down of a round waits leaderMoveWait for its answer, since one
// sent while the stream elects a leader gets none, and the next round asks again. The whole move
// waits until the test binary's deadline (testDeadline), and fails there naming its last read.
func MoveStreamLeaderOn(t testing.TB, conn *natsgo.Conn, stream, want string) {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	awaitInfo(t, fmt.Sprintf("stream %s to be led by %s with every copy current", stream, want),
		func() (*natsgo.StreamInfo, error) {
			info, err := js.StreamInfo(stream, natsgo.MaxWait(leaderMoveWait))
			if err != nil || info.Cluster == nil || info.Cluster.Leader == want || !settled(info.Cluster, info.Config.Replicas) {
				return info, err
			}
			if _, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, leaderMoveWait); err != nil {
				return info, fmt.Errorf("ask %s to step down: %w", info.Cluster.Leader, err)
			}
			return info, nil
		},
		func(info *natsgo.StreamInfo) bool {
			return info.Cluster != nil && info.Cluster.Leader == want && settled(info.Cluster, info.Config.Replicas)
		},
		describeStream)
}

const leaderMoveWait = time.Second
