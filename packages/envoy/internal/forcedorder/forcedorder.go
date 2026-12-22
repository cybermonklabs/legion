//go:build odatrace

// Package forcedorder holds the forced-order rows' servers and holds across the plan's three
// topologies, for the session consumers' rows (internal/bus), the listener durable's (cmd/listener)
// and the protocol's (consumernames), on the hooked nats-server scripts/forced-order.sh builds. It
// is built only under the odatrace tag those rows carry, which the hooked server's measurement
// hooks need (internal/testnats/hooks.go).
//
// On a cluster a consumer's state write is held on every member that stores the consumer, and every
// member restarts together, so whichever replica leads after the restart holds the late write: no
// leader needs pinning.
package forcedorder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Topology is where a row's stream lives: Members servers, the stream at Replicas copies.
type Topology struct {
	Name     string
	Members  int
	Replicas int
}

// Topologies are the plan's three: one copy, an R1 cluster and R3.
var Topologies = []Topology{
	{Name: "one copy", Members: 1, Replicas: 1},
	{Name: "an R1 cluster", Members: 3, Replicas: 1},
	{Name: "R3", Members: 3, Replicas: 3},
}

// Servers are a row's hooked servers in its topology.
type Servers struct {
	Topology Topology
	Servers  []*testnats.Server
	// Cluster is nil for one copy.
	Cluster *testnats.Cluster
	// URL reaches every member.
	URL   string
	Hooks *testnats.Hooks
}

// Start starts topo's servers, with the hooks armed. On a server whose new cluster's first meta
// leader needs every member's vote (electsOnEveryVote), a cluster's members keep their stores in
// memory (testnats.StartClusterOnMemoryFilesystem), so a node's slow disk cannot split that
// election past the rows' deadline. A lone server, and a cluster of any other version, keeps its
// stores on disk.
func Start(t *testing.T, topo Topology) *Servers {
	t.Helper()
	s := &Servers{Topology: topo}
	if topo.Members == 1 {
		srv, uri := testnats.Start(t)
		s.Servers, s.URL = []*testnats.Server{srv}, uri
	} else if electsOnEveryVote[natsserver.VERSION] {
		s.Cluster = testnats.StartClusterOnMemoryFilesystem(t, topo.Members)
		s.Servers, s.URL = s.Cluster.Servers, s.Cluster.URL()
	} else {
		s.Cluster = testnats.StartCluster(t, topo.Members)
		s.Servers, s.URL = s.Cluster.Servers, s.Cluster.URL()
	}
	s.Hooks = testnats.Hook(t)
	return s
}

// electsOnEveryVote are the hooked nats-server versions whose new cluster's JetStream meta group
// elects its first leader only on every member's vote in one term: v2.15.4, which starts that group
// as a recovering one (testnats.StartClusterOnMemoryFilesystem says why that waits on the disk).
// v2.10.29 elects on a quorum's votes (server/raft.go:3038-3045).
var electsOnEveryVote = map[string]bool{"2.15.4": true}

// clampsStartToReplicaLast are the hooked nats-server versions whose replicas clamp a consumer's
// start sequence past their own last stream sequence to that sequence plus one: v2.10.29's
// selectStartingSeqNo (server/consumer.go:4929-4935), which every replica runs when it creates a
// consumer with no stored state (:962-970) and whose start it writes as the consumer's state
// (:4945-4947). v2.15.4 clamps only a consumer with no start sequence (consumer.go:6652), and on a
// cluster proposes the start when a replica becomes the consumer's leader (:6669-6677).
var clampsStartToReplicaLast = map[string]bool{"2.10.29": true}

// ClampsStartToReplicaLast reports whether the linked nats-server's replicas clamp a consumer's
// start sequence to their own last stream sequence plus one (clampsStartToReplicaLast).
func ClampsStartToReplicaLast() bool { return clampsStartToReplicaLast[natsserver.VERSION] }

// findsNoUnappliedConsumer are the hooked nats-server versions whose JetStream API answers a
// consumer's info "consumer not found" while the meta layer has assigned the consumer and no
// member has applied that assignment: v2.15.4's jsConsumerInfoRequest, where a member that has
// not applied the assignment and has not created the consumer's Raft node answers not found
// (server/jetstream_api.go:5620, 5716-5722). v2.10.29 answers it with the assignment's config and
// no cluster information (:4375-4387).
var findsNoUnappliedConsumer = map[string]bool{"2.15.4": true}

// InfoFindsAnUnappliedConsumer reports whether the linked nats-server answers the info of a
// consumer whose assignment no member has applied (findsNoUnappliedConsumer). It switches a row
// that holds every member's apply of a new consumer (testnats.MetaApply) past its create's wait
// between the two orders that hold can make: where it is true, the call settles the create with
// an info that finds the candidate, unled; where it is false, the info answers not found, the call
// retires the candidate and creates a fresh one, and the held candidate is applied after all.
func InfoFindsAnUnappliedConsumer() bool { return !findsNoUnappliedConsumer[natsserver.VERSION] }

// AwaitEveryCopyStored is the wait a row makes before each create by start sequence on a server
// whose replicas clamp such a start (ClampsStartToReplicaLast): it reads stream's last sequence on
// conn, from the stream's leader, and waits until every copy of stream stores it
// (testnats.Cluster.AwaitStreamStored). Without it a replica that has not yet stored the stream's
// last messages when it creates the consumer starts it at its own last sequence plus one, and once
// it leads the consumer delivers from there: messages before the start again, never fewer, which a
// row's exact assertion reads as a failure (nats-server's, not the protocol's). It waits for
// nothing on one copy, and nothing on a server that takes the start as the create gives it
// (v2.15.4), whose rows keep creating while a replica lags.
func (s *Servers) AwaitEveryCopyStored(t *testing.T, conn *natsgo.Conn, stream string) {
	t.Helper()
	if !ClampsStartToReplicaLast() || s.Topology.Replicas < 2 {
		return
	}
	js, err := conn.JetStream(natsgo.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", stream, err)
	}
	s.Cluster.AwaitStreamStored(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, s.Topology.Replicas, info.State.LastSeq)
}

// RemovalApplied bounds how long RemoveFromOutside reads a removed consumer before the cluster
// answers that it is gone; its wait for every member to apply the removal
// (testnats.Cluster.AwaitMetaApplied) is bounded by the test's deadline instead.
const RemovalApplied = 10 * time.Second

// RemoveFromOutside deletes consumer name of stream on conn as the server's inactivity removal
// would, and returns once the removal is applied, before the row's code reads the consumer: every
// row that removes a consumer from outside removes it here. On a cluster the delete answers once the
// consumer's own leader has applied the removal, and the other members, the meta leader among them,
// apply it later. Until the meta leader has, no member of an R1 cluster answers the consumer's info
// at all, so a read the code sends once, as a registration's read of its current is, waits out its
// whole bound (internal/bus's
// TestForcedOrderARegistrationAfterAnOutsideRemovalReadsTheConsumerOnceTheMetaLeaderAppliedTheRemoval),
// and until each replica has, that replica can still answer the info. So the consumer is read until
// the cluster answers that it is gone, which only a meta leader that has applied the removal
// answers, within RemovalApplied, and then every running member is waited for to apply it. Each
// read is sent again while no member answers it (testnats.ReadAgain), so one send the server leaves
// unanswered does not take the rest of RemovalApplied. opts set the JetStream context of the delete,
// its wait among them, as each row's own delete set it.
func (s *Servers) RemoveFromOutside(t *testing.T, conn *natsgo.Conn, stream, name string, opts ...natsgo.JSOpt) {
	t.Helper()
	js, err := conn.JetStream(opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(stream, name); err != nil {
		t.Fatalf("remove %s from outside: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), RemovalApplied)
	defer cancel()
	reads := testnats.NewReadLimit()
	var last error
	for ; ; time.Sleep(20 * time.Millisecond) {
		_, last = testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(stream, name, natsgo.Context(ctx))
		})
		if errors.Is(last, natsgo.ErrConsumerNotFound) {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("control: %s read %v %s after its removal, want no consumer", name, last, RemovalApplied)
		}
	}
	if s.Cluster != nil {
		s.Cluster.AwaitMetaApplied(t)
	}
}

// HoldTheMetaLeaderBeforeTheRemoval forces, on an R1 cluster, the order a removal from outside
// meets before RemoveFromOutside waits: the delete of consumer is answered by the member that stores
// it once that member has applied the removal (nats-server v2.15.4 processClusterDeleteConsumer),
// and the meta leader, another member, applies it later. Until it does, no member answers a read of
// the consumer (jsConsumerInfoRequest: the storing member holds no assignment of it any more, and
// the meta leader holds the assignment of a group it is no member of), so a read the code sends once
// waits out its whole bound. It moves the meta leader off the storing member if it leads
// (testnats.Cluster.MoveMetaLeader), holds the meta leader before it applies the assignment of a
// decoy consumer it creates on conn, which comes before the removal in the meta group's log, and
// lets it go once the meta leader's API worker has taken a second read of consumer, which only a
// removal that reads the consumer again sends. It answers the hold, which the caller requires
// released once the code's read is answered (a hold never let go means the order was not forced),
// and a count of the meta leader's reads of consumer since the hold.
func (s *Servers) HoldTheMetaLeaderBeforeTheRemoval(t *testing.T, conn *natsgo.Conn, stream, consumer string) (*testnats.Hold, func() int) {
	t.Helper()
	if s.Cluster == nil || s.Topology.Replicas != 1 {
		t.Fatalf("the order is an R1 cluster's; the topology is %s", s.Topology.Name)
	}
	hosts := s.Hosts(t, conn, stream, consumer)
	if len(hosts) != 1 {
		t.Fatalf("consumer %s of the R1 stream %s is stored on %d members, want 1", consumer, stream, len(hosts))
	}
	host := s.Cluster.Member(hosts[0].Name())
	if s.Cluster.MetaLeader() == host {
		s.Cluster.MoveMetaLeader(t, (host+1)%len(s.Cluster.Servers))
		t.Logf("moved the meta leader off %s, the member that stores %s", s.Cluster.Name(host), consumer)
	}
	leader := s.Cluster.MetaLeader()
	if leader < 0 || leader == host {
		t.Fatalf("control: the meta leader is member %d and %s's is %d; want another member to lead the meta group", leader, consumer, host)
	}
	onLeader := testnats.OnServer(s.Servers[leader])
	decoy := consumer + "-decoy"
	meta := s.Hooks.Hold(testnats.MetaApply, onLeader, testnats.Stream(stream), testnats.Consumer(decoy))
	js, err := conn.JetStream(natsgo.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: decoy, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("control: create the decoy %s: %v", decoy, err)
	}
	t.Logf("held the meta leader %s before the decoy's assignment: %s", s.Cluster.Name(leader), meta.Reached(t))
	info := "$JS.API.CONSUMER.INFO." + stream + "." + consumer
	mark := s.Hooks.Mark()
	reads := func() int {
		return len(s.Hooks.Events(testnats.APIWorker, onLeader, testnats.Subject(info), testnats.After(mark)))
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for reads() < 2 {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		meta.Release()
	}()
	return meta, reads
}

// Hosts are the servers that store consumer on stream: the lone server, or the members its cluster
// information names, its leader and its replicas, read on conn. A consumer created a moment ago can
// answer its info before its replica group has formed, with no cluster information or no leader,
// so Hosts reads it again until the group names a leader and every replica the topology stores, to
// the shared wait's give-up (testwait.Until). Each read is sent again while no member answers it
// (testnats.ReadAgain): a new group's info can draw no answer at all.
func (s *Servers) Hosts(t *testing.T, conn *natsgo.Conn, stream, consumer string) []*testnats.Server {
	t.Helper()
	if s.Cluster == nil {
		return s.Servers
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	reads := testnats.NewReadLimit()
	var hosts []*testnats.Server
	testwait.Until(t, consumer+"'s replica group to name a leader and every replica the topology stores", func() (string, bool) {
		var why string
		hosts, why = s.hostsOf(ctx, js, reads, stream, consumer)
		return why, why == ""
	})
	return hosts
}

// hostsOf is one read of Hosts: the members consumer's cluster information names, or why it names
// no leader, a member the cluster does not have, or fewer members than the topology stores.
func (s *Servers) hostsOf(ctx context.Context, js natsgo.JetStreamContext, reads *testnats.ReadLimit, stream, consumer string) ([]*testnats.Server, string) {
	info, err := testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
		return js.ConsumerInfo(stream, consumer, natsgo.Context(ctx))
	})
	switch {
	case err != nil:
		return nil, err.Error()
	case info.Cluster == nil || info.Cluster.Leader == "":
		return nil, "its info names no leader yet"
	}
	names := []string{info.Cluster.Leader}
	for _, peer := range info.Cluster.Replicas {
		names = append(names, peer.Name)
	}
	var hosts []*testnats.Server
	for _, name := range names {
		i := s.Cluster.Member(name)
		if i < 0 {
			return nil, fmt.Sprintf("its host %q is no member of the cluster", name)
		}
		hosts = append(hosts, s.Servers[i])
	}
	if len(hosts) != s.Topology.Replicas {
		return nil, fmt.Sprintf("it names %d members, want %d", len(hosts), s.Topology.Replicas)
	}
	return hosts, ""
}

// StoredState is consumer's state on stream as srv's o.dat holds it, or nil while there is none or
// it does not decode (nats-server v2.10.29 writes o.dat in place).
func StoredState(t *testing.T, srv *testnats.Server, stream, consumer string) *natsserver.ConsumerState {
	t.Helper()
	buf, err := os.ReadFile(filepath.Join(srv.StoreDir(), "jetstream", "$G", "streams", stream, "obs", consumer, "o.dat"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s's o.dat: %v", consumer, err)
	}
	state, err := natsserver.MeasureDecodeConsumerState(buf)
	if err != nil {
		return nil
	}
	return state
}

// AwaitStoredFloor waits, to the shared wait's give-up (testwait.Until), for consumer's o.dat to
// hold ack floor floor on every host.
func (s *Servers) AwaitStoredFloor(t *testing.T, conn *natsgo.Conn, stream, consumer string, floor uint64) {
	t.Helper()
	for _, srv := range s.Hosts(t, conn, stream, consumer) {
		testwait.Until(t, fmt.Sprintf("%s's o.dat on %q to hold ack floor %d", consumer, srv.Name(), floor), func() (*natsserver.ConsumerState, bool) {
			state := StoredState(t, srv, stream, consumer)
			return state, state != nil && state.AckFloor.Stream == floor
		})
	}
}

// Store is one host's store of a consumer, by its generation there.
type Store struct {
	Server *testnats.Server
	Gen    uint64
}

// Stores are consumer's stores, one per host: each host's latest store of consumer once it has
// loaded one. A follower that has not applied the consumer's assignment yet loads its store later
// than the hosts that answered the create, so Stores reads each host's store.loaded events until
// there is one, to the shared wait's give-up (testwait.Until).
func (s *Servers) Stores(t *testing.T, conn *natsgo.Conn, stream, consumer string) []Store {
	t.Helper()
	var stores []Store
	for _, srv := range s.Hosts(t, conn, stream, consumer) {
		events := testwait.Until(t, fmt.Sprintf("the hooked server %q to report a store of %s", srv.Name(), consumer), func() ([]testnats.Event, bool) {
			events := s.Hooks.Events(testnats.Point("store.loaded"), testnats.OnServer(srv), testnats.Consumer(consumer))
			return events, len(events) > 0
		})
		stores = append(stores, Store{Server: srv, Gen: events[len(events)-1].Gen})
	}
	return stores
}

// Held is one hold per store of a consumer.
type Held struct {
	Stores []Store
	holds  []*testnats.Hold
}

// HoldWrites arms, on every store of consumer, the hold at point of the state write that carries
// ack floor floor.
func (s *Servers) HoldWrites(t *testing.T, conn *natsgo.Conn, point testnats.Point, stream, consumer string, floor uint64) Held {
	t.Helper()
	held := Held{Stores: s.Stores(t, conn, stream, consumer)}
	for _, store := range held.Stores {
		held.holds = append(held.holds, s.Hooks.Hold(point, testnats.OnServer(store.Server), testnats.Consumer(consumer),
			testnats.Where(fmt.Sprintf("store %d's write of ack floor %d", store.Gen, floor), func(e testnats.Event) bool {
				return e.Gen == store.Gen && e.State != nil && e.State.AckFloor.Stream == floor
			})))
	}
	return held
}

// Reached waits for every hold, and logs each.
func (h Held) Reached(t *testing.T) {
	t.Helper()
	for _, hold := range h.holds {
		t.Logf("held %s", hold.Reached(t))
	}
}

// HoldNewer arms, on every one of stores' servers, the hold at point of a consumer store of stream
// newer than that server's store: the replacement's.
func (s *Servers) HoldNewer(point testnats.Point, stream string, stores []Store) []*testnats.Hold {
	var holds []*testnats.Hold
	for _, store := range stores {
		holds = append(holds, s.Hooks.Hold(point, testnats.OnServer(store.Server), testnats.Stream(stream),
			testnats.Where(fmt.Sprintf("a store newer than %d", store.Gen), func(e testnats.Event) bool { return e.Gen > store.Gen })))
	}
	return holds
}

// AwaitNewerWrites waits, on every one of stores' servers, for the first completed state write
// after mark of a consumer store of stream newer than that server's store: the replacement's own,
// made before the held one lands.
func (s *Servers) AwaitNewerWrites(t *testing.T, mark int, stream string, stores []Store) {
	t.Helper()
	for _, store := range stores {
		s.Hooks.Await(t, testnats.Point("write.done"), testnats.OnServer(store.Server), testnats.Stream(stream), testnats.After(mark),
			testnats.Where(fmt.Sprintf("a store newer than %d", store.Gen), func(e testnats.Event) bool { return e.Gen > store.Gen && e.Err == "" }))
	}
}

// ReleaseAndLand releases every hold of held and waits for each held write to finish.
func (s *Servers) ReleaseAndLand(t *testing.T, held Held) {
	t.Helper()
	mark := s.Hooks.Mark()
	for _, hold := range held.holds {
		hold.Release()
	}
	for _, store := range held.Stores {
		landed := s.Hooks.Await(t, testnats.Point("write.done"), testnats.OnServer(store.Server), testnats.After(mark),
			testnats.Where(fmt.Sprintf("store %d", store.Gen), func(e testnats.Event) bool { return e.Gen == store.Gen }))
		t.Logf("the held write of store %d on %q finished after its release: err %q", store.Gen, store.Server.Name(), landed.Err)
	}
}

// Restart stops every server and starts them again on their stores, waits for a cluster to be
// ready, and answers a new connection of the test's own (testnats.Connect does not reconnect) on
// which stream answers and every stream of the account is settled (consumersReady). On a cluster it
// has the recovered Raft groups vote while it waits (campaign), and then waits for every running
// member to hold stream's interest (awaitStreamInterest), so a publish on any member reaches the
// stream's leader.
func (s *Servers) Restart(t *testing.T, stream string) *natsgo.Conn {
	t.Helper()
	for _, srv := range s.Servers {
		srv.Stop(t)
	}
	for _, srv := range s.Servers {
		srv.Start(t)
	}
	if s.Cluster != nil {
		defer s.campaign()()
		s.Cluster.AwaitReady(t)
	}
	conn := testnats.Connect(t, s.URL)
	t.Cleanup(conn.Close)
	// The restart is a row's setup, not what it asserts, so the wait for the streams and their
	// consumers is the shared wait, which gives up 30 s before the test binary's deadline and
	// names the state it last read: a loaded machine can take a restart past any span of this
	// helper's own with nothing wrong.
	testwait.Until(t, "every stream of the account and its consumers to be ready after the restart", func() (string, bool) {
		ready, why := s.consumersReady(conn, stream)
		return why, ready
	})
	if s.Cluster != nil {
		s.awaitStreamInterest(t, conn, stream)
	}
	return conn
}

// awaitStreamInterest waits for every running member to hold the interest stream's leader
// subscribes with, one subscription for each subject filter of the stream's configuration. A member
// leads the stream's group before it subscribes to the stream's subjects (processStreamLeaderChange,
// then setLeader and subscribeToStream, nats-server's server/stream.go), and the interest then
// reaches the other members over the routes. A publish through a member that has not heard it yet
// is answered no responders, which nats.go gives as `nats: no response from stream` after its two
// resends.
func (s *Servers) awaitStreamInterest(t *testing.T, conn *natsgo.Conn, stream string) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream after the restart: %v", err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read stream %s after the restart: %v", stream, err)
	}
	for _, filter := range info.Config.Subjects {
		s.Cluster.AwaitInterest(t, filterSubject(filter))
	}
}

// filterSubject is a literal subject that filter matches, each wildcard token made a plain one: an
// account's interest is read for a literal subject (SubscriptionInterest), and a member that holds
// the leader's subscription to filter holds interest in it.
func filterSubject(filter string) string {
	tokens := strings.Split(filter, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = "restart"
		}
	}
	return strings.Join(tokens, ".")
}

// campaign has the cluster's Raft groups that know no leader vote now (testnats.Cluster.Campaign),
// and again each second, until the func it answers is called. Each member recovers its groups at
// its start, and a recovered group votes first when its 4 to 9 s election timeout runs out: with
// the meta group's, each stream's and each consumer's group waiting for it, that wait was most of a
// cluster's restart. A second is longer than a campaign's longest timeout (800 ms), so a group's
// vote has begun before it is asked again, and a group a member recovers after one call is asked
// at the next.
func (s *Servers) campaign() (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			s.Cluster.Campaign()
			select {
			case <-done:
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// consumersReady reports whether stream answers and every one of its consumers answers its info,
// and, on a cluster, whether every stream of the account and each of stream's consumers is settled
// (unsettled): until then a row's read of a consumer after the restart would time out on a replica
// group still electing, and read as nothing delivered, and a write could reach a leader that a
// member with a later term deposes. The cluster's wait restarts a member no other member hears
// (testnats.Cluster.AwaitReady), and that member comes back with the terms it raised while unheard,
// so each of its groups elects again after the meta group is ready. The streams and consumers it
// reads must number what the account and the stream count, so a listing cut short is not read as
// every one. why says what is not ready.
func (s *Servers) consumersReady(conn *natsgo.Conn, stream string) (bool, string) {
	js, err := conn.JetStream(natsgo.MaxWait(5 * time.Second))
	if err != nil {
		return false, err.Error()
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		return false, "the stream: " + err.Error()
	}
	if s.Cluster != nil {
		account, err := js.AccountInfo()
		if err != nil {
			return false, "the account: " + err.Error()
		}
		read := 0
		for name := range js.StreamNames() {
			other, err := js.StreamInfo(name)
			if err != nil {
				return false, fmt.Sprintf("stream %s: %v", name, err)
			}
			if why := unsettled(other.Cluster); why != "" {
				return false, fmt.Sprintf("stream %s %s", name, why)
			}
			read++
		}
		if read != account.Streams {
			return false, fmt.Sprintf("read %d streams of the %d the account counts", read, account.Streams)
		}
	}
	read := 0
	for name := range js.ConsumerNames(stream) {
		consumer, err := js.ConsumerInfo(stream, name)
		if err != nil {
			return false, fmt.Sprintf("consumer %s: %v", name, err)
		}
		if s.Cluster != nil {
			if why := unsettled(consumer.Cluster); why != "" {
				return false, fmt.Sprintf("consumer %s %s", name, why)
			}
		}
		read++
	}
	if read != info.State.Consumers {
		return false, fmt.Sprintf("read %d consumers of the %d the stream counts", read, info.State.Consumers)
	}
	return true, ""
}

// unsettled says why a stream's or a consumer's group, as its leader reports it in cluster, is not
// settled, or "" when it is: led, with every other copy current, which a copy is once the leader
// has heard it acknowledge what the leader applied. The leader lists every copy of the group but
// its own.
func unsettled(cluster *natsgo.ClusterInfo) string {
	if cluster == nil || cluster.Leader == "" {
		return "has no leader yet"
	}
	for _, peer := range cluster.Replicas {
		if !peer.Current || peer.Offline {
			return fmt.Sprintf("has its copy on %s not current with its leader %s (offline %t)", peer.Name, cluster.Leader, peer.Offline)
		}
	}
	return ""
}
