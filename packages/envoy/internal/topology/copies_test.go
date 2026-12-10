package topology_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// requests are the write requests the watch received during a call, read as requireNone reads
// them: a flush of the watch's connection leaves each copy member 0 queued for it in the channel.
func (w *writeWatch) requests(t *testing.T) []*nats.Msg {
	t.Helper()
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the write watch: %v", err)
	}
	var requests []*nats.Msg
	for {
		select {
		case msg := <-w.writes:
			requests = append(requests, msg)
		default:
			return requests
		}
	}
}

// requestedCopies is the copies a create or an update request asks for: a stream's num_replicas,
// or its consumer's configuration's.
func requestedCopies(msg *nats.Msg) (int, error) {
	if strings.HasPrefix(msg.Subject, "$JS.API.STREAM.") {
		var config struct {
			Replicas int `json:"num_replicas"`
		}
		err := json.Unmarshal(msg.Data, &config)
		return config.Replicas, err
	}
	var request struct {
		Config struct {
			Replicas int `json:"num_replicas"`
		} `json:"config"`
	}
	err := json.Unmarshal(msg.Data, &request)
	return request.Config.Replicas, err
}

// On a server in no cluster, as the single-node compose file, aws:NatsService and the VM hub run,
// the table takes one copy of every store (reconcile.Rows): the apply makes every store at one
// copy, each carrying the digest of inputs at one copy, and Check then finds no difference. A
// build that took the table's three copies there fails here: a server in no cluster refuses a
// stream of more than one.
func TestApplyTakesOneCopyOfEveryStoreOnAServerInNoCluster(t *testing.T) {
	t.Parallel()
	// The server's file store holds the table's byte limits whatever the machine's disk: an
	// explicit limit nats-server takes as given (testnats.FileStoreLimit).
	_, uri := testnats.StartConfig(t, fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit)), []string{"-js"}, true)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	updater, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream client: %v", err)
	}
	rows, copies := reconcile.Rows(conn, topology.DefaultInputs())
	if copies != 1 {
		t.Fatalf("the table takes %d copies on a server in no cluster, want 1", copies)
	}
	changes, err := reconcile.Apply(testwait.Context(t), js, updater, rows, reconcile.FixedNames)
	if err != nil {
		t.Fatalf("apply on a server in no cluster: %v", err)
	}
	if want := madeOnEmptyHub(rows, reconcile.FixedNames); !slices.Equal(changes, want) {
		t.Fatalf("the apply returned %v, want %v", changes, want)
	}
	digest := topology.InputsDigest(topology.Inputs{Replicas: 1})
	for _, row := range rows {
		info, err := js.StreamInfo(row.Name())
		if err != nil {
			t.Fatalf("read stream %s: %v", row.Name(), err)
		}
		if info.Config.Replicas != 1 {
			t.Errorf("stream %s holds %d copies, want 1", row.Name(), info.Config.Replicas)
		}
		if got := info.Config.Metadata[topology.InputsMetadataKey]; got != digest {
			t.Errorf("stream %s holds the inputs digest %q, want the digest at one copy %q", row.Name(), got, digest)
		}
	}
	differences, owed, err := reconcile.Check(testwait.Context(t), js, rows, reconcile.FixedNames)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(differences) > 0 || len(owed) > 0 {
		t.Fatalf("after the apply Check returned %v and owed %v, want nothing", differences, owed)
	}
}

// On a server of a three-server cluster the table takes its own three copies of every store
// (reconcile.Rows): the apply makes every store and declared consumer at three copies, each store
// carrying the digest of the table's own inputs, and Check then finds no difference.
func TestApplyTakesThreeCopiesOfEveryStoreOnAThreeServerCluster(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	rows, copies := reconcile.Rows(h.conn, topology.DefaultInputs())
	if copies != topology.Replicas {
		t.Fatalf("the table takes %d copies on a three-server cluster, want %d", copies, topology.Replicas)
	}
	h.applied(t, rows)
	digest := topology.InputsDigest(topology.DefaultInputs())
	for _, row := range rows {
		config := h.stream(t, row.Name())
		if config.Replicas != topology.Replicas {
			t.Errorf("stream %s holds %d copies, want %d", row.Name(), config.Replicas, topology.Replicas)
		}
		if got := config.Metadata[topology.InputsMetadataKey]; got != digest {
			t.Errorf("stream %s holds the inputs digest %q, want the table's own %q", row.Name(), got, digest)
		}
		for _, consumer := range row.Consumers {
			if got := h.consumer(t, row.Name(), consumer.Config.Durable).Replicas; got != topology.Replicas {
				t.Errorf("consumer %s on %s holds %d copies, want %d", consumer.Config.Durable, row.Name(), got, topology.Replicas)
			}
		}
	}
	if differences := h.check(t, rows); len(differences) > 0 {
		t.Fatalf("after the apply Check returned %v, want nothing", differences)
	}
}

// With one server of three stopped, the apply of a declared store still missing asks for the
// table's three copies in every create and update it sends, and every store the hub holds after it
// holds three, whether JetStream took the create (nats-server 2.15 places a new three-copy stream
// on an online quorum, the stopped server among its peers) or refused it: the apply never lowers
// the count to the servers that run. The fault control is a build that counts the live servers
// (two here), which passes the two cases above and fails this one: its create asks for two.
func TestApplyAsksThreeCopiesWithOneServerOfThreeStopped(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	rows, _ := reconcile.Rows(h.conn, topology.DefaultInputs())
	h.applied(t, rows)
	missing := "KV_" + topology.SessionBucket
	if err := h.admin.DeleteStream(missing); err != nil {
		t.Fatalf("delete stream %s: %v", missing, err)
	}
	// Stop a member that neither leads the JetStream meta group nor takes the topology's
	// connection, so the members left keep their leader and the connection its server.
	h.cluster.AwaitReady(t)
	stopped := 1
	if h.cluster.MetaLeader() == stopped {
		stopped = 2
	}
	h.cluster.Servers[stopped].Stop(t)
	h.cluster.AwaitReady(t)

	watch := h.watchWrites(t)
	rows, copies := reconcile.Rows(h.conn, topology.DefaultInputs())
	_, applyErr := reconcile.Apply(testwait.Context(t), h.js, h.updater, rows, reconcile.FixedNames)
	requests := watch.requests(t)
	created := false
	for _, msg := range requests {
		if strings.Contains(msg.Subject, ".DELETE.") {
			t.Errorf("the apply sent the delete %s", msg.Subject)
			continue
		}
		asked, err := requestedCopies(msg)
		if err != nil {
			t.Fatalf("read the request %s: %v", msg.Subject, err)
		}
		if asked != topology.Replicas {
			t.Errorf("with %s stopped the apply sent %s asking %d copies, want the table's %d", h.cluster.Name(stopped), msg.Subject, asked, topology.Replicas)
		}
		created = created || msg.Subject == "$JS.API.STREAM.CREATE."+missing
	}
	if !created {
		t.Fatalf("with %s stopped the apply (at %d copies) sent no create of the missing %s, only %d requests; it returned %v", h.cluster.Name(stopped), copies, missing, len(requests), applyErr)
	}
	t.Logf("with %s stopped JetStream answered the apply's create of %s: %v", h.cluster.Name(stopped), missing, applyErr)
	admin := jetStreamOn(t, h.cluster.Servers[0].URL())
	for _, row := range rows {
		info, err := admin.StreamInfo(row.Name())
		if row.Name() == missing && errors.Is(err, nats.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read stream %s: %v", row.Name(), err)
		}
		if info.Config.Replicas != topology.Replicas {
			t.Errorf("with %s stopped stream %s holds %d copies, want the table's %d", h.cluster.Name(stopped), row.Name(), info.Config.Replicas, topology.Replicas)
		}
	}
}

// A store made at one copy on a clustered hub, as an apply that read a server in no cluster would
// make it, reads stale: Check of the table on that hub names its copies and its inputs digest,
// which carries the count, and nothing of any other store. A build whose digest left the count out
// would name the copies alone.
func TestAStoreMadeAtOneCopyReadsStaleOnAClusteredHub(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	rows, _ := reconcile.Rows(h.conn, topology.DefaultInputs())
	stale := "KV_" + topology.SessionBucket
	i := rowIndex(t, rows, stale)
	h.applied(t, slices.Delete(slices.Clone(rows), i, i+1))
	single := topology.DeclaredFor(topology.Inputs{Replicas: 1})
	h.applied(t, []topology.Store{single[rowIndex(t, single, stale)]})
	if got := h.stream(t, stale).Replicas; got != 1 {
		t.Fatalf("stream %s holds %d copies, want the one it was made at", stale, got)
	}
	differences := h.check(t, rows)
	want := []reconcile.Difference{
		{Stream: stale, Field: "num_replicas", Declared: strconv.Itoa(topology.Replicas), Deployed: "1"},
		{Stream: stale, Field: "metadata." + topology.InputsMetadataKey,
			Declared: strconv.Quote(topology.InputsDigest(topology.DefaultInputs())), Deployed: strconv.Quote(topology.InputsDigest(topology.Inputs{Replicas: 1}))},
	}
	if !slices.Equal(differences, want) {
		t.Fatalf("Check of the table returned %v, want %v: the store made at one copy reads stale and no other differs", differences, want)
	}
}
