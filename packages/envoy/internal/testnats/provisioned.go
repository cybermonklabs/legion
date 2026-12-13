//go:build unix

package testnats

import (
	"context"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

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
	// names them (the server's own count, reconcile.Copies).
	replicas int
	// maxBytesCap is the largest byte limit a row keeps, 0 for none (WithMaxBytesCap).
	maxBytesCap int64
	// rowChanges are the changes to single rows, in the order their options came, each made after
	// the copies and the cap are set, so a row's own limit wins over the cap.
	rowChanges []func([]topology.Store) error
	// withoutSelection leaves the session consumers' selection bucket out of the table
	// (WithoutSessionConsumersBucket).
	withoutSelection bool
}

// WithInputs declares the table for inputs (topology.DeclaredFor), each unset input at its
// default, in place of topology.DefaultInputs. Its copies are not taken: WithReplicas or the
// server's own count (reconcile.Copies) sets them.
func WithInputs(inputs topology.Inputs) ProvisionOption {
	return func(p *provisioning) { p.inputs = inputs }
}

// WithReplicas gives every store and every declared consumer n copies, at least 1, in place of the
// count the server takes (reconcile.Copies, the count `envoy-infra topology apply` takes): 1 on a
// lone server and the table's three on a cluster. A cluster of other than three servers names its
// own count, since a client reads no count of a cluster's members: this package's members
// advertise no client URL (clusterConfig's no_advertise), and JetStream's account info names none.
// The rows' inputs digest carries the count (topology.InputsDigest).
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

// FixtureMaxBytesCap is the cap (WithMaxBytesCap) a Go test or harness gives a server with a
// disk-backed store and no file store limit of its own, 8 MiB per row. The package's shared server
// (URL) keeps this cap for the reservations of every test that runs beside another on it.
const FixtureMaxBytesCap int64 = 8 << 20

// MemoryFilesystemMaxBytesCap caps each row for StartOnMemoryFilesystem on a 64 MiB /dev/shm.
// nats-server allows 75% of free space: 48 MiB when empty. The 24 rows in topology.Declared
// reserve at most 24 × 1 MiB = 24 MiB at one copy, leaving 24 MiB unreserved.
const MemoryFilesystemMaxBytesCap int64 = 1 << 20

// WithoutSessionConsumersBucket leaves the session consumers' selection bucket
// (topology.SessionConsumersBucket) out of the table, for a fixture of tests that start listeners:
// the operator's create-bucket makes that bucket with its sentinel
// (consumernames.CreateSessionBucket), which a test that needs the bucket calls itself, and a
// listener in the fixed naming mode runs today's names on a server that holds no such bucket but
// waits at its start on one that holds no sentinel (cmd/listener awaitFixedNaming), which the
// table's row alone makes.
func WithoutSessionConsumersBucket() ProvisionOption {
	return func(p *provisioning) { p.withoutSelection = true }
}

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

// rows are the table's rows for p on the server conn reaches: declared for p's inputs at p's copies
// or the server's own (reconcile.Copies), each byte limit under p's cap, and then each of p's row
// changes made in its order; and the copies they take.
func (p *provisioning) rows(conn *natsgo.Conn) (rows []topology.Store, replicas int, err error) {
	inputs := p.inputs
	inputs.Replicas = p.replicas
	if inputs.Replicas == 0 {
		inputs.Replicas = reconcile.Copies(conn)
	}
	rows = topology.DeclaredFor(inputs)
	if p.withoutSelection {
		rows = slices.DeleteFunc(rows, func(row topology.Store) bool {
			return row.Bucket != nil && row.Bucket.Bucket == topology.SessionConsumersBucket
		})
	}
	for i := range rows {
		if limit := rowMaxBytes(&rows[i]); p.maxBytesCap > 0 && *limit > p.maxBytesCap {
			*limit = p.maxBytesCap
		}
	}
	for _, change := range p.rowChanges {
		if err := change(rows); err != nil {
			return nil, 0, err
		}
	}
	return rows, inputs.Replicas, nil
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
// fails t on any error. It makes the stores a program's start no longer makes and connects no bus
// client: the internal tests of package bus call it, which internal/bus/bustest's Provisioned cannot
// serve, since that package imports internal/bus. So this package imports topology and
// internal/topology. Neither imports this package or internal/bus, as
// topology's TestTopologyImportsNoServingPackage checks.
// Each request waits until the end of a wait on a server's own fact (Context).
func ProvisionedConn(t testing.TB, conn *natsgo.Conn, opts ...ProvisionOption) {
	t.Helper()
	if _, err := Provision(Context(t), conn, opts...); err != nil {
		t.Fatalf("%v (the server at %s)", err, conn.ConnectedUrlRedacted())
	}
}

// Provision applies the table (topology.DeclaredFor), with opts' changes, to the server conn
// reaches, through internal/topology's Apply in the fixed consumer-name mode, and returns the
// changes Apply made: every stream, bucket and object store the server lacks, and each declared
// consumer, each store at the copies the server takes (reconcile.Copies) or WithReplicas names, on
// file storage, and each store the server holds moved toward its row as Apply moves one: it
// lowers no age, message limit or copy count, sets no byte limit below the bytes a store holds,
// and deletes nothing, and refuses each such difference in its error. So a second run with the
// same options changes nothing, a run with a longer session age (WithInputs) raises the session
// bucket's age and stamps the new inputs' digest on every store, and a run with a shorter one is
// refused. It is the provisioning step of a fixture outside a test too: the fixturebuckets command
// runs it on a script's own server, and natsd on its own behind the auth callout. Its error names
// no part of the server's URL, which can carry a credential.
//
// Each raw JetStream API request is bounded within ctx by the reconciler.
//
// A cluster's stores are there once Apply returns, but a member that does not host one may route
// no publish to it yet: a test that publishes through any member waits for that first
// (Cluster.AwaitStream). A server's file store must reserve every byte limit the rows keep: each
// member holds one copy of each store it hosts, so a member of a three-server cluster at the
// table's three copies reserves one copy of the table's limits, which fits LargeFileStoreLimit, and
// a server with no file store limit of its own takes WithMaxBytesCap.
func Provision(ctx context.Context, conn *natsgo.Conn, opts ...ProvisionOption) ([]reconcile.Change, error) {
	p := provisioning{inputs: topology.DefaultInputs()}
	for _, opt := range opts {
		opt(&p)
	}
	rows, replicas, err := p.rows(conn)
	if err != nil {
		return nil, fmt.Errorf("provision the table: %w", err)
	}
	changes, err := reconcile.Apply(ctx, conn, rows, reconcile.FixedNames)
	if err != nil {
		return changes, fmt.Errorf("provision the table at %d copies: %w", replicas, err)
	}
	return changes, nil
}

// The names of SourceRows' rows: the origin bucket, its stream, the destination stream and its
// one subject, and the prefixes of each epoch's consumer and deliver subject.
const (
	SourceOriginBucket   = "envoy_test_context_records"
	SourceOrigin         = "KV_" + SourceOriginBucket
	SourceDestination    = "ENVOY_TEST_CONTEXT"
	SourceSubjects       = "test.context.>"
	SourceConsumerPrefix = "test_context_heads_"
	SourceDeliverPrefix  = "_test_source.context_heads"
)

// SourceRows are a test's rows of a consumer source (topology.ConsumerSource), at replicas copies
// and 1 MiB each: the bucket SourceOriginBucket, one record per key, and the stream
// SourceDestination on SourceSubjects, which takes the bucket's head and sync keys through each
// epoch's consumer with two transforms shaped like the notification stream's, $KV.<bucket>.h.*.*
// to test.context.{{wildcard(1)}}.{{wildcard(2)}} and $KV.<bucket>.h.sync to test.context.sync,
// at a MaxAckPending of 1000. The origin opts into HeldSourceRestore and comes first, so Apply
// makes it before the destination.
// No row of topology.Declared is either, and the deliver subjects overlap no stream's subjects.
func SourceRows(replicas int) []topology.Store {
	origin := topology.Store{
		Bucket:            &natsgo.KeyValueConfig{Bucket: SourceOriginBucket, History: 1, MaxBytes: 1 << 20, Storage: natsgo.FileStorage, Replicas: replicas},
		HeldSourceRestore: true,
		Owner:             "test", Source: "a test's origin of a consumer source",
	}
	destination := topology.Store{
		Stream: &natsgo.StreamConfig{
			Name: SourceDestination, Subjects: []string{SourceSubjects}, MaxBytes: 1 << 20,
			Storage: natsgo.FileStorage, Discard: natsgo.DiscardNew, Replicas: replicas,
		},
		ConsumerSource: &topology.ConsumerSource{
			Origin: SourceOrigin, ConsumerPrefix: SourceConsumerPrefix, DeliverPrefix: SourceDeliverPrefix,
			Transforms: []natsgo.SubjectTransformConfig{
				{Source: "$KV." + SourceOriginBucket + ".h.*.*", Destination: "test.context.{{wildcard(1)}}.{{wildcard(2)}}"},
				{Source: "$KV." + SourceOriginBucket + ".h.sync", Destination: "test.context.sync"},
			},
			MaxAckPending: 1000,
		},
		Owner: "test", Source: "a test's destination of a consumer source",
	}
	return []topology.Store{origin, destination}
}
