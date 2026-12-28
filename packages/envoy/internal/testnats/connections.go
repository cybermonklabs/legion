//go:build unix

package testnats

import (
	"fmt"
	"math"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const clientKind = "Client"

func (s *Server) Connections(t *testing.T) []*natsserver.ConnInfo {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		t.Fatalf("testnats: the server at %s is stopped, and keeps no record of its connections until it starts again", s.url)
	}
	what := fmt.Sprintf("the server at %s to list each client connection it took exactly once, open or closed", s.url)
	return testwait.Until(t, what, func() (connectionRecord, bool) {
		taken := takenConnections(t, srv)
		connz, err := srv.Connz(&natsserver.ConnzOptions{State: natsserver.ConnAll, Limit: math.MaxInt})
		if err != nil {
			t.Fatalf("testnats: list the connections of the server at %s: %v", s.url, err)
		}
		record := connectionRecord{taken: taken, listed: map[uint64]int{}}
		for _, connection := range connz.Conns {
			if connection.Kind != clientKind {
				continue
			}
			record.listed[connection.Cid]++
			if record.listed[connection.Cid] == 1 {
				record.connections = append(record.connections, connection)
			}
		}
		settled := uint64(len(record.connections)) == taken && len(record.twice()) == 0 &&
			takenConnections(t, srv) == taken
		return record, settled
	}).connections
}

func (s *Server) CloseConnection(t testing.TB, cid uint64) {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		t.Fatalf("testnats: the server at %s is stopped, and holds no connection", s.url)
	}
	if err := srv.DisconnectClientByID(cid); err != nil {
		t.Fatalf("testnats: close connection %d at the server at %s: %v", cid, s.url, err)
	}
}

func takenConnections(t *testing.T, srv *natsserver.Server) uint64 {
	t.Helper()
	varz, err := srv.Varz(nil)
	if err != nil {
		t.Fatalf("testnats: read the server's varz: %v", err)
	}
	return varz.TotalConnections
}

type connectionRecord struct {
	taken       uint64
	listed      map[uint64]int
	connections []*natsserver.ConnInfo
}

func (r connectionRecord) twice() []uint64 {
	var ids []uint64
	for _, connection := range r.connections {
		if r.listed[connection.Cid] > 1 {
			ids = append(ids, connection.Cid)
		}
	}
	return ids
}

func (r connectionRecord) String() string {
	return fmt.Sprintf("the server had taken %d client connections and listed %d, %v of them twice", r.taken, len(r.connections), r.twice())
}
