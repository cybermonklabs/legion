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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

// Start starts topo's servers, with the hooks armed.
func Start(t *testing.T, topo Topology) *Servers {
	t.Helper()
	s := &Servers{Topology: topo}
	if topo.Members == 1 {
		srv, uri := testnats.Start(t)
		s.Servers, s.URL = []*testnats.Server{srv}, uri
	} else {
		s.Cluster = testnats.StartCluster(t, topo.Members)
		s.Servers, s.URL = s.Cluster.Servers, s.Cluster.URL()
	}
	s.Hooks = testnats.Hook(t)
	return s
}

// clampsStartToReplicaLast are the hooked nats-server versions whose replicas clamp a consumer's
// start sequence past their own last stream sequence to that sequence plus one: v2.10.29's
// selectStartingSeqNo (server/consumer.go:4929-4935), which every replica runs when it creates a
// consumer with no stored state (:962-970) and whose start it writes as the consumer's state
// (:4945-4947). v2.15.1 clamps only a consumer with no start sequence (consumer.go:6463), and on a
// cluster proposes the start when a replica becomes the consumer's leader (:6480-6488).
var clampsStartToReplicaLast = map[string]bool{"2.10.29": true}

// ClampsStartToReplicaLast reports whether the linked nats-server's replicas clamp a consumer's
// start sequence to their own last stream sequence plus one (clampsStartToReplicaLast).
func ClampsStartToReplicaLast() bool { return clampsStartToReplicaLast[natsserver.VERSION] }

// findsNoUnappliedConsumer are the hooked nats-server versions whose JetStream API answers a
// consumer's info "consumer not found" while the meta layer has assigned the consumer and no
// member has applied that assignment: v2.15.3's jsConsumerInfoRequest, where a member that has
// not created the consumer's Raft node answers not found (server/jetstream_api.go:5715-5719).
// v2.15.1 answers it with the assignment's config and no cluster information
// (jetstream_api.go:5686-5701), and so does v2.10.29 (:4375-4387).
var findsNoUnappliedConsumer = map[string]bool{"2.15.3": true}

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
// (v2.15.1), whose rows keep creating while a replica lags. An unanswered INFO is resent after
// 30 s; that guard ends only one send. The shared give-up bounds the read; the storage wait
// (testnats.Cluster.AwaitStreamStored) ends at testnats' own deadline, which comes after the
// shared give-up when less than a minute is left.
func (s *Servers) AwaitEveryCopyStored(t *testing.T, conn *natsgo.Conn, stream string) {
	t.Helper()
	if !ClampsStartToReplicaLast() || s.Topology.Replicas < 2 {
		return
	}
	ctx := testwait.Context(t)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var info *natsgo.StreamInfo
	testwait.Until(t, fmt.Sprintf("read %s's last sequence before every copy stores it", stream), func() (error, bool) {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		attempt, cancelAttempt := context.WithTimeout(ctx, 30*time.Second)
		var err error
		info, err = js.StreamInfo(stream, natsgo.Context(attempt))
		attemptErr := attempt.Err()
		cancelAttempt()
		if err == nil {
			err = attemptErr
		}
		if parentErr := ctx.Err(); parentErr != nil {
			return parentErr, false
		}
		if errors.Is(err, context.DeadlineExceeded) && errors.Is(attemptErr, context.DeadlineExceeded) {
			return err, false
		}
		if err != nil {
			t.Fatalf("read %s's last sequence: %v", stream, err)
		}
		return nil, true
	})
	s.Cluster.AwaitStreamStored(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, s.Topology.Replicas, info.State.LastSeq)
}

// Hosts are the servers that store consumer on stream: the lone server, or the members its cluster
// information names, its leader and its replicas, read on conn. A consumer created a moment ago can
// answer its info before its replica group has formed, with no cluster information or no leader,
// so Hosts reads it again through the shared wait until the group names a leader and every replica
// the topology stores (testwait.Until). Each read is sent again while no member answers it
// (testnats.ReadAgain): a new group's info can draw no answer at all.
func (s *Servers) Hosts(t *testing.T, conn *natsgo.Conn, stream, consumer string) []*testnats.Server {
	t.Helper()
	if s.Cluster == nil {
		return s.Servers
	}
	ctx := testwait.Context(t)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	reads := testnats.NewReadLimit()
	var hosts []*testnats.Server
	testwait.Until(t, fmt.Sprintf("%s's replica group to name a leader and all %d known hosts", consumer, s.Topology.Replicas), func() (string, bool) {
		var why string
		hosts, why = s.hostsOf(ctx, js, reads, stream, consumer)
		return why, why == ""
	})
	return hosts
}

// hostsOf is one read of Hosts: the members consumer's cluster information names, or why it names
// no leader, an unknown member, or a different number of members than the topology stores.
// Each send is bounded by reads' adaptive wait, clipped at 30 s and ctx's unchanged give-up.
// An answer arriving with cancellation is not a formed replica group.
func (s *Servers) hostsOf(ctx context.Context, js natsgo.JetStreamContext, reads *testnats.ReadLimit, stream, consumer string) ([]*testnats.Server, string) {
	if err := ctx.Err(); err != nil {
		return nil, err.Error()
	}
	info, err := testnats.ReadAgain(ctx, reads, func(send context.Context) (*natsgo.ConsumerInfo, error) {
		attempt, cancelAttempt := context.WithTimeout(send, 30*time.Second)
		defer cancelAttempt()
		info, err := js.ConsumerInfo(stream, consumer, natsgo.Context(attempt))
		if ended := attempt.Err(); ended != nil {
			err = ended
		}
		return info, err
	})
	if err := ctx.Err(); err != nil {
		return nil, err.Error()
	}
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
	if err := ctx.Err(); err != nil {
		return nil, err.Error()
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

// AwaitStoredFloor waits for consumer's o.dat to hold an ack floor equal to floor on every host,
// through the shared wait (testwait.Until).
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

// Stores are consumer's stores, one per host.
func (s *Servers) Stores(t *testing.T, conn *natsgo.Conn, stream, consumer string) []Store {
	t.Helper()
	var stores []Store
	for _, srv := range s.Hosts(t, conn, stream, consumer) {
		events := s.Hooks.Events(testnats.Point("store.loaded"), testnats.OnServer(srv), testnats.Consumer(consumer))
		if len(events) == 0 {
			t.Fatalf("the hooked server %q reported no store of %s", srv.Name(), consumer)
		}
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
// which stream and every consumer answer, with a complete consumer listing. On a cluster it has
// the recovered Raft groups vote while it waits (campaign).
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
	ctx := testwait.Context(t)
	testwait.Until(t, fmt.Sprintf("%s's stream and every consumer to answer after the restart", stream), func() (string, bool) {
		ready, why := s.consumersReady(ctx, t, conn, stream)
		return why, ready
	})
	return conn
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
// with a leader on a cluster: until then a row's read of a consumer after the restart would time
// out on a replica group still electing, and read as nothing delivered. The consumers it reads must
// number what the stream's own state counts. Each INFO and consumer-name page send has a 5 s
// resend guard, clipped by ctx's unchanged give-up. Page retries keep completed pages and the
// current offset; API errors, incomplete pages and repeated identities are not readiness.
// why says what is not ready.
func (s *Servers) consumersReady(ctx context.Context, t *testing.T, conn *natsgo.Conn, stream string) (bool, string) {
	if err := ctx.Err(); err != nil {
		return false, err.Error()
	}
	js, err := conn.JetStream()
	if err != nil {
		return false, err.Error()
	}
	attempt, cancelAttempt := context.WithTimeout(ctx, 5*time.Second)
	info, err := js.StreamInfo(stream, natsgo.Context(attempt))
	if err == nil {
		err = attempt.Err()
	}
	cancelAttempt()
	if parentErr := ctx.Err(); parentErr != nil {
		return false, "the stream: " + parentErr.Error()
	}
	if err != nil {
		return false, "the stream: " + err.Error()
	}
	read := 0
	seen := make(map[string]bool)
	for offset := 0; ; {
		request, err := json.Marshal(struct {
			Offset int `json:"offset"`
		}{offset})
		if err != nil {
			return false, "list consumers: " + err.Error()
		}
		var reply *natsgo.Msg
		// The wait completes on either an answer or a terminal error, not only on success.
		// In particular, cancellation of the supplied parent must leave this inner wait.
		testwait.Until(t, fmt.Sprintf("list %s's consumers at offset %d", stream, offset), func() (error, bool) {
			if err = ctx.Err(); err != nil {
				return err, true
			}
			attempt, cancelAttempt := context.WithTimeout(ctx, 5*time.Second)
			reply, err = conn.RequestWithContext(attempt, "$JS.API.CONSUMER.NAMES."+stream, request)
			attemptErr := attempt.Err()
			cancelAttempt()
			if err == nil {
				err = attemptErr
			}
			if parentErr := ctx.Err(); parentErr != nil {
				err = parentErr
				return err, true
			}
			unanswered := errors.Is(err, context.DeadlineExceeded) && errors.Is(attemptErr, context.DeadlineExceeded)
			return err, !unanswered
		})
		if err != nil {
			return false, "list consumers: " + err.Error()
		}
		var page struct {
			Total     *int             `json:"total"`
			Offset    *int             `json:"offset"`
			Limit     *int             `json:"limit"`
			Consumers []string         `json:"consumers"`
			Error     *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &page); err != nil {
			return false, "list consumers: " + err.Error()
		}
		if page.Error != nil {
			return false, "list consumers: " + page.Error.Error()
		}
		if page.Total == nil || page.Offset == nil || page.Limit == nil {
			return false, "list consumers: missing pagination metadata"
		}
		if *page.Offset != offset || *page.Total < offset || *page.Limit <= 0 ||
			len(page.Consumers) > *page.Limit || len(page.Consumers) > *page.Total-offset {
			return false, fmt.Sprintf("list consumers: invalid page at offset %d (offset %d, total %d, limit %d, names %d)",
				offset, *page.Offset, *page.Total, *page.Limit, len(page.Consumers))
		}
		if len(page.Consumers) == 0 && offset < *page.Total {
			return false, fmt.Sprintf("list consumers: empty nonterminal page at offset %d of %d", offset, *page.Total)
		}
		for _, name := range page.Consumers {
			if seen[name] {
				return false, fmt.Sprintf("list consumers: repeated consumer %q at offset %d", name, offset)
			}
			seen[name] = true
			if err := ctx.Err(); err != nil {
				return false, err.Error()
			}
			attempt, cancelAttempt := context.WithTimeout(ctx, 5*time.Second)
			consumer, err := js.ConsumerInfo(stream, name, natsgo.Context(attempt))
			if err == nil {
				err = attempt.Err()
			}
			cancelAttempt()
			if parentErr := ctx.Err(); parentErr != nil {
				return false, fmt.Sprintf("consumer %s: %v", name, parentErr)
			}
			if err != nil {
				return false, fmt.Sprintf("consumer %s: %v", name, err)
			}
			if s.Cluster != nil && (consumer.Cluster == nil || consumer.Cluster.Leader == "") {
				return false, fmt.Sprintf("consumer %s has no leader yet", name)
			}
			read++
		}
		offset += len(page.Consumers)
		if offset == *page.Total {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err.Error()
	}
	if read != info.State.Consumers {
		return false, fmt.Sprintf("read %d consumers of the %d the stream counts", read, info.State.Consumers)
	}
	return true, ""
}
