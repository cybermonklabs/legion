//go:build odatrace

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

type Topology struct {
	Name     string
	Members  int
	Replicas int
}

var Topologies = []Topology{
	{Name: "one copy", Members: 1, Replicas: 1},
	{Name: "an R1 cluster", Members: 3, Replicas: 1},
	{Name: "R3", Members: 3, Replicas: 3},
}

type Servers struct {
	Topology Topology
	Servers  []*testnats.Server
	Cluster  *testnats.Cluster
	URL      string
	Hooks    *testnats.Hooks
}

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

var electsOnEveryVote = map[string]bool{"2.15.4": true}

var clampsStartToReplicaLast = map[string]bool{"2.10.29": true}

func replicasClampStart() bool { return clampsStartToReplicaLast[natsserver.VERSION] }

var findsNoUnappliedConsumer = map[string]bool{"2.15.4": true}

func InfoFindsAnUnappliedConsumer() bool { return !findsNoUnappliedConsumer[natsserver.VERSION] }

func (s *Servers) AwaitEveryCopyStored(t *testing.T, conn *natsgo.Conn, stream string) {
	t.Helper()
	if !replicasClampStart() || s.Topology.Replicas < 2 {
		return
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", stream, err)
	}
	s.Cluster.AwaitStreamStored(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, s.Topology.Replicas, info.State.LastSeq)
}

const RemovalApplied = 10 * time.Second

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
	js, err := conn.JetStream(testnats.MaxWait(t))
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

func (s *Servers) AwaitStoredFloor(t *testing.T, conn *natsgo.Conn, stream, consumer string, floor uint64) {
	t.Helper()
	for _, srv := range s.Hosts(t, conn, stream, consumer) {
		testwait.Until(t, fmt.Sprintf("%s's o.dat on %q to hold ack floor %d", consumer, srv.Name(), floor), func() (*natsserver.ConsumerState, bool) {
			state := StoredState(t, srv, stream, consumer)
			return state, state != nil && state.AckFloor.Stream == floor
		})
	}
}

type Store struct {
	Server *testnats.Server
	Gen    uint64
}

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

type Held struct {
	Stores []Store
	holds  []*testnats.Hold
}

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

func (h Held) Reached(t *testing.T) {
	t.Helper()
	for _, hold := range h.holds {
		t.Logf("held %s", hold.Reached(t))
	}
}

func (s *Servers) HoldNewer(point testnats.Point, stream string, stores []Store) []*testnats.Hold {
	var holds []*testnats.Hold
	for _, store := range stores {
		holds = append(holds, s.Hooks.Hold(point, testnats.OnServer(store.Server), testnats.Stream(stream),
			testnats.Where(fmt.Sprintf("a store newer than %d", store.Gen), func(e testnats.Event) bool { return e.Gen > store.Gen })))
	}
	return holds
}

func (s *Servers) AwaitNewerWrites(t *testing.T, mark int, stream string, stores []Store) {
	t.Helper()
	for _, store := range stores {
		s.Hooks.Await(t, testnats.Point("write.done"), testnats.OnServer(store.Server), testnats.Stream(stream), testnats.After(mark),
			testnats.Where(fmt.Sprintf("a store newer than %d", store.Gen), func(e testnats.Event) bool { return e.Gen > store.Gen && e.Err == "" }))
	}
}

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
	testwait.Until(t, "every stream of the account and its consumers to be ready after the restart", func() (string, bool) {
		ready, why := s.consumersReady(conn, stream)
		return why, ready
	})
	if s.Cluster != nil {
		s.awaitStreamInterest(t, conn, stream)
	}
	return conn
}

// awaitStreamInterest waits for every running member to hold the interest of each of stream's
// subject filters; testnats.Cluster.AwaitStream's doc says why a publish needs that interest.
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
