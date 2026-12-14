//go:build odatrace && unix

package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// remakeCycles is how many times TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers
// deletes Dispatch's durable and makes it again on one hub (remakeConsumer); forcedCycle is the one
// cycle in which no member answers AddConsumer's read of the durable; remakeDecoy is the consumer
// whose assignment the proofs hold on the meta leader or every member; stepDownWait bounds each
// step-down request that moves the durable's leadership off the meta leader, as testnats' readWait
// bounds a read; unansweredWait is the longest the forced cycle's unanswered send may take:
// testnats' readWait (10 s), which remakeConsumer gives each send, and 5 s for the scheduler.
const (
	remakeCycles   = 200
	forcedCycle    = 1
	remakeDecoy    = "remake-decoy"
	stepDownWait   = 10 * time.Second
	unansweredWait = 15 * time.Second
)

// Dispatch's durable, deleted and made again 200 times on one three-member hub (remakeConsumer), is
// each time a new consumer: created after the one it replaced, with nothing delivered or
// acknowledged, every copy current, and exactly the configuration the cycle asked for, the last
// one's with a new ack wait and the other storage.
//
// One early cycle forces the order in which no member answers AddConsumer's read of the durable
// after the delete. The durable's leader answers the delete once it has applied the removal
// (nats-server v2.15.1 processClusterDeleteConsumer), and the meta leader can apply it later. Until
// it does, it holds the assignment and its own copy still counts the deleted leader as the group's,
// so it answers no read of the durable, and the other members hold no assignment to answer for
// (jsConsumerInfoRequest). The cycle moves the durable's leadership off the meta leader, so that a
// member the hold does not park answers the delete, and holds the meta leader's apply of an earlier
// entry, a decoy consumer's assignment (testnats.MetaApply): each member applies the meta group's
// entries in order (applyMetaEntries), so the removal waits behind the decoy on the meta leader
// alone, while the meta group still commits and the other members apply. The admin's JetStream
// context traces each request (nats.ClientTrace). Once AddConsumer has drawn no answer within its
// wait, it releases the hold, waits until every member has applied the meta group
// (testnats.Cluster.AwaitMetaApplied) and gives remakeConsumer that send's error, naming the request
// that drew no answer. The cycle then requires that request to be AddConsumer's read of the durable,
// the one request with no answer, its send to have ended within unansweredWait, and the remake to
// have made the durable all the same.
//
// The controls are testnats.AwaitReply without its second send, and remakeConsumer's AddConsumer
// without its bound: the forced cycle then fails, the first once the read's wait (testnats'
// readWait, 10 s) ends, the second once the read has waited past unansweredWait for the test's
// deadline, each naming the read of the durable that drew no answer.
func TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers(t *testing.T) {
	// Not parallel: testnats.Hook installs the linked server's process-wide hook.
	h := startHub(t)
	if os.Getenv("TOPOLOGY_FLAKE_REPRO") == "start" {
		// Repro only: the forced cycle starts after every member's JetStream has run 10 s.
		time.Sleep(10 * time.Second)
	}
	h.applied(t, topology.Declared())
	hooks := testnats.Hook(t)
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
	)
	copies := revisionsRow(t).Consumers[0].Config.Replicas
	setup := h.admin
	conn, traced, trace := tracedAdminOn(t, h.cluster.URL())
	admin := &unansweredRelease{JetStreamContext: traced, t: t, cluster: h.cluster, trace: trace}
	h.admin = admin

	previous := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
	var decoyMade <-chan error
	for cycle := range remakeCycles {
		change := func(c *nats.ConsumerConfig) {
			c.AckWait = time.Minute + time.Duration(cycle)*time.Second
			c.MemoryStorage = cycle%2 == 0
		}
		if cycle == forcedCycle {
			admin.hold, decoyMade = holdTheMetaLeaderBehindADecoy(t, h, hooks, conn, setup, copies)
		}
		h.remakeConsumer(t, revisions, durable, change)
		if cycle == forcedCycle {
			read := "$JS.API.CONSUMER.INFO." + revisions + "." + durable
			if !slices.Equal(admin.unanswered, []string{read}) {
				t.Fatalf("cycle %d: the requests that drew no answer while the meta leader was held were %q, want AddConsumer's read of the durable alone, %s", cycle, admin.unanswered, read)
			}
			if err := testwait.Receive(t, "the decoy's create", decoyMade); err != nil {
				t.Fatalf("make the decoy %s on %s: %v", remakeDecoy, revisions, err)
			}
		}
		remade := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
		if err := checkRemadeConsumer(t, previous, remade, change); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		previous = remade
	}
	t.Logf("made %s on %s again %d times on one hub; in cycle %d no member answered AddConsumer's read of it", durable, revisions, remakeCycles, forcedCycle)
}

// tracedAdminOn opens an admin connection to url, closed when t ends, and traces its JetStream
// requests with the test's own wait.
func tracedAdminOn(t *testing.T, url string) (*nats.Conn, nats.JetStreamContext, *requestTrace) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	trace := &requestTrace{}
	traced, err := conn.JetStream(testnats.MaxWait(t), nats.ClientTrace{RequestSent: trace.sent, ResponseReceived: trace.answered})
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	return conn, traced, trace
}

// checkRemadeConsumer requires the changed configuration, a later creation time and no delivery
// or acknowledgement state. It formats a diagnostic only when an invariant fails.
func checkRemadeConsumer(t *testing.T, previous, remade *nats.ConsumerInfo, change func(*nats.ConsumerConfig)) error {
	t.Helper()
	asked := previous.Config
	change(&asked)
	got := remade.Config
	got.Metadata = bus.OwnMetadata(got.Metadata, 0)
	asked.Metadata = bus.OwnMetadata(asked.Metadata, 0)
	if !reflect.DeepEqual(got, asked) {
		return fmt.Errorf("the remade durable's configuration is %s, want %s", configJSON(t, got), configJSON(t, asked))
	}
	if !remade.Created.After(previous.Created) {
		return fmt.Errorf("the remade durable was created at %s, not after the one it replaced, created at %s", remade.Created, previous.Created)
	}
	if remade.Delivered.Consumer != 0 || remade.AckFloor.Consumer != 0 || remade.NumAckPending != 0 || remade.NumRedelivered != 0 || remade.NumPending != 0 {
		return fmt.Errorf("the remade durable delivered %d, acknowledged to %d, holds %d awaiting acknowledgement, %d redelivered and %d pending, want a new consumer with none",
			remade.Delivered.Consumer, remade.AckFloor.Consumer, remade.NumAckPending, remade.NumRedelivered, remade.NumPending)
	}
	return nil
}

// holdTheMetaLeaderBehindADecoy readies the forced cycle. While the meta leader leads Dispatch's
// durable, it asks the durable's leader to step down for another member, until a member other than
// the meta leader leads it with every copy current, so that a member the hold does not park applies
// the removal and answers the delete. It then holds the meta leader's apply of the decoy's
// assignment (testnats.MetaApply), sends the decoy's create through setup, and returns once the hold
// has parked the meta leader, with the channel the create's answer comes on.
func holdTheMetaLeaderBehindADecoy(t *testing.T, h *hub, hooks *testnats.Hooks, conn *nats.Conn, setup nats.JetStreamContext, copies int) (*testnats.Hold, <-chan error) {
	t.Helper()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
	)
	meta := h.cluster.MetaLeader()
	if meta < 0 {
		t.Fatal("no running member leads the meta group")
	}
	metaName := h.cluster.Name(meta)
	preferred := h.cluster.Name((meta + 1) % len(h.cluster.Servers))
	stepDown, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": preferred}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("durable %s to be led by a member other than the meta leader %s, every copy current", durable, metaName), func() (string, bool) {
		led := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies).Cluster.Leader
		if led != metaName {
			return "led by " + led, true
		}
		_, err := conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+revisions+"."+durable, stepDown, stepDownWait)
		return fmt.Sprintf("led by the meta leader; its step-down for %s drew %v", preferred, err), false
	})
	hold := hooks.Hold(testnats.MetaApply, testnats.OnServer(h.cluster.Servers[meta]), testnats.Stream(revisions), testnats.Consumer(remakeDecoy))
	made := make(chan error, 1)
	go func() {
		_, err := setup.AddConsumer(revisions, &nats.ConsumerConfig{Durable: remakeDecoy, AckPolicy: nats.AckExplicitPolicy})
		made <- err
	}()
	t.Logf("the meta leader %s is held before it applies the assignment of %s: %s", metaName, remakeDecoy, hold.Reached(t))
	return hold, made
}

// unansweredRelease is the admin's JetStream context in the forced row. While hold parks the meta
// leader, an AddConsumer that drew no answer within its wait records the request that drew none
// (requestTrace), releases the hold, waits until every running member has applied the meta group,
// as the meta leader does once it has caught up, and returns that send's error, naming the request.
type unansweredRelease struct {
	nats.JetStreamContext
	t       *testing.T
	cluster *testnats.Cluster
	trace   *requestTrace
	// hold parks the meta leader's apply in the forced cycle, nil before it.
	hold *testnats.Hold
	// unanswered are the subjects of the requests that drew no answer while hold held.
	unanswered []string
}

func (a *unansweredRelease) AddConsumer(stream string, config *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	forced := a.hold != nil && !a.hold.Released()
	if forced && os.Getenv("TOPOLOGY_FLAKE_REPRO") == "read" {
		// Repro only: the meta leader's copy of the deleted group passes its election timeout.
		time.Sleep(10 * time.Second)
		reproView(a.t, a.cluster, "before AddConsumer's read")
	}
	sent := time.Now()
	info, err := a.JetStreamContext.AddConsumer(stream, config, opts...)
	if forced {
		reproView(a.t, a.cluster, fmt.Sprintf("after AddConsumer returned %v in %s", err, time.Since(sent).Round(time.Millisecond)))
	}
	if a.hold == nil || a.hold.Released() {
		return info, err
	}
	if !errors.Is(err, nats.ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
		a.hold.Release()
		a.t.Fatalf("AddConsumer returned %v while the meta leader's apply was held, want its consumer-info request to draw no answer", err)
	}
	subject := a.trace.pending()
	a.unanswered = append(a.unanswered, subject)
	waited := time.Since(sent)
	if waited > unansweredWait {
		a.hold.Release()
		a.t.Fatalf("AddConsumer's request %s drew no answer and its send ended after %s, past %s: each send of the remake must wait testnats' readWait at most, not the test's deadline",
			subject, waited.Round(time.Millisecond), unansweredWait)
	}
	a.t.Logf("AddConsumer's request %s drew no answer; its bounded wait ended after %s (%v); releasing the meta leader's apply", subject, waited.Round(time.Millisecond), err)
	a.hold.Release()
	a.cluster.AwaitMetaApplied(a.t)
	return info, fmt.Errorf("%s drew no answer: %w", subject, err)
}

// requestTrace is the subject of the JetStream API request a context sent last, while that request
// has had no answer, and "" once it has (nats.ClientTrace).
type requestTrace struct {
	subject string
}

func (r *requestTrace) sent(subject string, _ []byte) {
	r.subject = subject
}

func (r *requestTrace) answered(string, []byte, nats.Header) {
	r.subject = ""
}

func (r *requestTrace) pending() string {
	return r.subject
}

// configJSON is config as the consumer API writes it, for a failure.
func configJSON(t *testing.T, config nats.ConsumerConfig) string {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("encode a consumer configuration: %v", err)
	}
	return string(data)
}

// reproView logs, for each member, its uptime, whether it holds Dispatch's durable, the durable's
// leader as that member's copy names it, and its Raft state of the durable's group.
func reproView(t *testing.T, cluster *testnats.Cluster, when string) {
	t.Helper()
	get := func(url string, into any) error {
		resp, err := http.Get(url)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		return json.Unmarshal(body, into)
	}
	meta := cluster.MetaLeader()
	for i, srv := range cluster.Servers {
		base := srv.MonitorURL()
		var varz struct {
			Start time.Time `json:"start"`
			Now   time.Time `json:"now"`
		}
		varzErr := get(base+"/varz", &varz)
		var jsz struct {
			Accounts []struct {
				Name    string `json:"name"`
				Streams []struct {
					Name      string `json:"name"`
					Consumers []struct {
						Name    string `json:"name"`
						Cluster *struct {
							Leader string `json:"leader"`
						} `json:"cluster"`
					} `json:"consumer_detail"`
					Groups []struct {
						Name  string `json:"name"`
						Group string `json:"raft_group"`
					} `json:"consumer_raft_groups"`
				} `json:"stream_detail"`
			} `json:"account_details"`
		}
		jszErr := get(base+"/jsz?accounts=true&streams=true&consumers=true&raft=true", &jsz)
		held, leader, group := false, "", ""
		for _, acc := range jsz.Accounts {
			for _, stream := range acc.Streams {
				if stream.Name != topology.CIRevisionsStream {
					continue
				}
				for _, c := range stream.Consumers {
					if c.Name == topology.DispatchCIRevisionsDurable {
						held = true
						if c.Cluster != nil {
							leader = c.Cluster.Leader
						}
					}
				}
				for _, g := range stream.Groups {
					if g.Name == topology.DispatchCIRevisionsDurable {
						group = g.Group
					}
				}
			}
		}
		raft := "no group"
		if group != "" {
			for _, acc := range []string{"%24G", ""} {
				var raftz map[string]map[string]struct {
					State         string `json:"state"`
					Leader        string `json:"leader"`
					EverHadLeader bool   `json:"ever_had_leader"`
					Term          uint64 `json:"term"`
					Vote          string `json:"voted_for"`
				}
				if err := get(base+"/raftz?acc="+acc+"&group="+group, &raftz); err != nil {
					raft = "raftz: " + err.Error()
					continue
				}
				for _, groups := range raftz {
					if g, ok := groups[group]; ok {
						raft = fmt.Sprintf("state=%s leader=%q ever_had_leader=%t term=%d voted_for=%q", g.State, g.Leader, g.EverHadLeader, g.Term, g.Vote)
					}
				}
			}
		}
		t.Logf("repro %s: %s meta_leader=%t uptime=%s (varz %v) holds_durable=%t its_leader=%q group=%s (jsz %v) raft: %s",
			when, cluster.Name(i), i == meta, varz.Now.Sub(varz.Start).Round(time.Millisecond), varzErr, held, leader, group, jszErr, raft)
	}
}
