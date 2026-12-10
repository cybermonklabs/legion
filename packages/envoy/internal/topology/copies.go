package topology

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// Copies is the count of copies every store and each declared consumer takes on the server conn
// reaches, read from whether that server is in a cluster (nats.Conn.ConnectedClusterName): 1 on a
// server in no cluster, as the single-node compose file, aws:NatsService and the VM hub run, since
// a standalone nats-server refuses a stream of more than one copy; and the table's own,
// topology.Replicas, on a server in a cluster, with no other count. It never counts the servers
// that run, so an apply while a member is down still asks for the table's copies, which JetStream
// either places, an offline peer among them, or refuses: no store is made or changed at fewer
// (dispatch://INFRA-7052/comment/196c7a32-0ffe-4dac-b97d-1bbf12c8ef9f). No flag, setting or
// environment variable changes it; internal/testnats takes it too, unless a fixture of a cluster
// of another size names its own count.
func Copies(conn *nats.Conn) int {
	if conn.ConnectedClusterName() == "" {
		return 1
	}
	return topology.Replicas
}

// Rows is the table declared for inputs at the copies the server conn reaches takes (Copies), in
// place of any count inputs names, and that count: the rows `envoy-infra topology apply` applies
// and `envoy-infra topology check` compares. Their inputs digest carries any count but the table's
// own (topology.InputsDigest), so on a clustered hub a store made at one copy differs from its row
// in its copies and in its digest, and a serving process reads it as stale.
func Rows(conn *nats.Conn, inputs topology.Inputs) ([]topology.Store, int) {
	inputs.Replicas = Copies(conn)
	return topology.DeclaredFor(inputs), inputs.Replicas
}
