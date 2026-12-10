//go:build unix

package testnats

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// ProvisionOption is a setting of Provision, Provisioned and ProvisionedConn: the inputs the table
// is declared for (WithInputs), the copies its stores and declared consumers take (WithReplicas), a
// cap on its byte limits (WithMaxBytesCap), or a change to one row (WithRowMaxBytes,
// WithRowMaxMsgs, WithRowDiscard).
type ProvisionOption func(*provisioning)

// provisioning is what a provisioning's options set.
type provisioning struct {
	// inputs are the inputs the table is declared for (topology.DeclaredFor).
	inputs topology.Inputs
	// replicas is the copies every store and every declared consumer takes, 0 while no option
	// names them (fixtureReplicas).
	replicas int
	// maxBytesCap is the largest byte limit a row keeps, 0 for none (WithMaxBytesCap).
	maxBytesCap int64
	// rowChanges are the changes to single rows, in the order their options came, each made after
	// the copies and the cap are set, so a row's own limit wins over the cap.
	rowChanges []func([]topology.Store) error
}

// WithInputs declares the table for inputs (topology.DeclaredFor), each unset input at its
// default, in place of topology.DefaultInputs.
func WithInputs(inputs topology.Inputs) ProvisionOption {
	return func(p *provisioning) { p.inputs = inputs }
}

// WithReplicas gives every store and every declared consumer n copies, at least 1, in place of the
// fixture's own count (fixtureReplicas): a cluster of other than three servers names its own count.
func WithReplicas(n int) ProvisionOption {
	return func(p *provisioning) { p.replicas = max(n, 1) }
}

// WithMaxBytesCap lowers every row's byte limit above limit to limit, for a server whose file store
// cannot reserve the table's limits: the package's shared server (URL) and a server started with no
// file store limit take 75% of the free disk of their store's directory, which a machine with a
// small disk gives less of than the table's limits sum to (reconcile.FileStore), and nats-server
// refuses a stream whose byte limit its file store cannot reserve. A row with no byte limit keeps
// none, since nats-server reserves nothing for it. A row's own limit (WithRowMaxBytes) wins over
// the cap.
func WithMaxBytesCap(limit int64) ProvisionOption {
	return func(p *provisioning) { p.maxBytesCap = limit }
}

// FixtureMaxBytesCap is the cap (WithMaxBytesCap) a Go test or harness gives a server with no file
// store limit of its own, 8 MiB: every row then reserves at most that much, so the table's rows
// fit the file store of any machine's disk, and the package's shared server (URL) holds the
// reservations of every test that runs beside another on it.
const FixtureMaxBytesCap int64 = 8 << 20

// WithRowMaxBytes sets the byte limit of the row whose stream is name (topology.Store.Name: a
// stream's name, KV_<bucket> for a bucket, OBJ_<store> for an object store) to maxBytes.
func WithRowMaxBytes(name string, maxBytes int64) ProvisionOption {
	return rowChange(name, func(row *topology.Store) error {
		*rowMaxBytes(row) = maxBytes
		return nil
	})
}

// WithRowMaxMsgs sets the message limit of the stream row name to maxMsgs. A bucket's or an object
// store's row is refused: nats.go makes its stream with no message limit, which no field of its row
// sets (topology's bucketStream and objectStoreStream).
func WithRowMaxMsgs(name string, maxMsgs int64) ProvisionOption {
	return rowChange(name, func(row *topology.Store) error {
		if row.Stream == nil {
			return fmt.Errorf("row %s is no stream row: nats.go makes its stream with no message limit, which no field of its row sets", name)
		}
		row.Stream.MaxMsgs = maxMsgs
		return nil
	})
}

// WithRowDiscard sets the discard rule of the stream row name to discard. A bucket's or an object
// store's row is refused: nats.go makes its stream discard new, which no field of its row changes.
func WithRowDiscard(name string, discard natsgo.DiscardPolicy) ProvisionOption {
	return rowChange(name, func(row *topology.Store) error {
		if row.Stream == nil {
			return fmt.Errorf("row %s is no stream row: nats.go makes its stream discard new, which no field of its row changes", name)
		}
		row.Stream.Discard = discard
		return nil
	})
}

// rowChange is the option that makes change to the row whose stream is name, and fails the
// provisioning when the table holds no such row.
func rowChange(name string, change func(*topology.Store) error) ProvisionOption {
	return func(p *provisioning) {
		p.rowChanges = append(p.rowChanges, func(rows []topology.Store) error {
			for i := range rows {
				if rows[i].Name() == name {
					return change(&rows[i])
				}
			}
			return fmt.Errorf("the table holds no row whose stream is %s", name)
		})
	}
}

// rowMaxBytes is the field that holds row's byte limit: its stream's, its bucket's or its object
// store's.
func rowMaxBytes(row *topology.Store) *int64 {
	switch {
	case row.Bucket != nil:
		return &row.Bucket.MaxBytes
	case row.ObjectStore != nil:
		return &row.ObjectStore.MaxBytes
	default:
		return &row.Stream.MaxBytes
	}
}

// setReplicas gives row and each of its declared consumers n copies.
func setReplicas(row *topology.Store, n int) {
	switch {
	case row.Bucket != nil:
		row.Bucket.Replicas = n
	case row.ObjectStore != nil:
		row.ObjectStore.Replicas = n
	default:
		row.Stream.Replicas = n
	}
	for i := range row.Consumers {
		row.Consumers[i].Config.Replicas = n
	}
}

// fixtureReplicas is the copies every store takes on the server conn reaches when no option names
// them: 1 on a lone server, which refuses a create of more than one copy (stream_replicas_test.go
// in internal/bus, TestARefusedStreamNamesTheSettingsItCarried), and 0, the table's own three
// copies, on a cluster: every cluster of this module's tests that takes the table has three
// servers. A cluster of another size names its count (WithReplicas), since a client reads no count
// of a cluster's members: this package's members advertise no client URL (clusterConfig's
// no_advertise), and JetStream's account info names none.
func fixtureReplicas(conn *natsgo.Conn) int {
	if conn.ConnectedClusterName() == "" {
		return 1
	}
	return 0
}

// rows are the table's rows for p on the server conn reaches: declared for p's inputs, at p's
// copies or the fixture's own (fixtureReplicas), each byte limit under p's cap, and then each of
// p's row changes made in its order.
func (p *provisioning) rows(conn *natsgo.Conn) (rows []topology.Store, replicas int, err error) {
	rows = topology.DeclaredFor(p.inputs)
	replicas = p.replicas
	if replicas == 0 {
		replicas = fixtureReplicas(conn)
	}
	for i := range rows {
		if replicas > 0 {
			setReplicas(&rows[i], replicas)
		}
		if limit := rowMaxBytes(&rows[i]); p.maxBytesCap > 0 && *limit > p.maxBytesCap {
			*limit = p.maxBytesCap
		}
	}
	for _, change := range p.rowChanges {
		if err := change(rows); err != nil {
			return nil, 0, err
		}
	}
	return rows, replicas, nil
}

// Provisioned applies the table (topology.DeclaredFor) to the server at url, through a connection
// of its own (Connect) that it closes before it returns, as ProvisionedConn does. url names the
// credential the server asks for, as URL's account does.
func Provisioned(t testing.TB, url string, opts ...ProvisionOption) {
	t.Helper()
	conn := Connect(t, url)
	defer conn.Close()
	ProvisionedConn(t, conn, opts...)
}

// ProvisionedConn applies the table to the server conn reaches, as Provision does with opts, and
// fails t on any error. It makes the stores a program's start no longer makes
// (dispatch://INFRA-7052, s-topology), and connects no bus client: the internal tests of package
// bus call it, which internal/bus/bustest's Provisioned cannot serve, since that package imports
// internal/bus. So this package imports topology and internal/topology, and neither of them
// imports this package or internal/bus (topology's TestTopologyImportsNoServingPackage). Each
// request waits until the end of a wait on a server's own fact (Context).
func ProvisionedConn(t testing.TB, conn *natsgo.Conn, opts ...ProvisionOption) {
	t.Helper()
	if _, err := Provision(Context(t), conn, opts...); err != nil {
		t.Fatalf("%v (the server at %s)", err, conn.ConnectedUrlRedacted())
	}
}

// Provision applies the table (topology.DeclaredFor), with opts' changes, to the server conn
// reaches, through internal/topology's Apply in the fixed consumer-name mode, and returns the
// changes Apply made: every stream, bucket and object store the server lacks, and each declared
// consumer, each store at the fixture's server count of copies (fixtureReplicas, WithReplicas) on
// file storage, and each store the server holds moved toward its row as Apply moves one: it
// lowers no age, message limit or copy count, sets no byte limit below the bytes a store holds,
// and deletes nothing, and refuses each such difference in its error. So a second run with the
// same options changes nothing, a run with a longer session age (WithInputs) raises the session
// bucket's age and stamps the new inputs' digest on every store, and a run with a shorter one is
// refused. It is the provisioning step of a fixture outside a test too: the fixturebuckets command
// runs it on a script's own server, and natsd on its own behind the auth callout. Its error names
// no part of the server's URL, which can carry a credential.
//
// ctx bounds each request: where ctx reports a deadline, the JetStream context Apply makes the
// missing stores through and the jetstream client it reads and updates the others through each
// wait for an answer until that deadline, in place of nats.go's five seconds.
//
// A cluster's stores are there once Apply returns, but a member that does not host one may route
// no publish to it yet: a test that publishes through any member waits for that first
// (Cluster.AwaitStream). A server's file store must reserve every byte limit the rows keep: three
// copies of the table's limits fit LargeFileStoreLimit, and a server with no file store limit of
// its own takes WithMaxBytesCap.
func Provision(ctx context.Context, conn *natsgo.Conn, opts ...ProvisionOption) ([]reconcile.Change, error) {
	p := provisioning{inputs: topology.DefaultInputs()}
	for _, opt := range opts {
		opt(&p)
	}
	rows, replicas, err := p.rows(conn)
	if err != nil {
		return nil, fmt.Errorf("provision the table: %w", err)
	}
	var legacyOpts []natsgo.JSOpt
	var clientOpts []jetstream.JetStreamOpt
	if deadline, bounded := ctx.Deadline(); bounded {
		wait := time.Until(deadline)
		legacyOpts = append(legacyOpts, natsgo.MaxWait(wait))
		clientOpts = append(clientOpts, jetstream.WithDefaultTimeout(wait))
	}
	js, err := conn.JetStream(legacyOpts...)
	if err != nil {
		return nil, fmt.Errorf("provision the table: open JetStream: %w", err)
	}
	updater, err := jetstream.New(conn, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("provision the table: open the jetstream client: %w", err)
	}
	changes, err := reconcile.Apply(ctx, js, updater, rows, reconcile.FixedNames)
	if err != nil {
		copies := fmt.Sprint(replicas)
		if replicas == 0 {
			copies = "the table's own"
		}
		return changes, fmt.Errorf("provision the table at %s copies: %w", copies, err)
	}
	return changes, nil
}
