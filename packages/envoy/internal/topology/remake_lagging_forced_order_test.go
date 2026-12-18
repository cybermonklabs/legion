//go:build odatrace && unix

package topology_test

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// laggingDecoy is the consumer whose assignment TestForcedOrderTheRemakeWaitsForAMemberBehindTheMetaLog
// holds one member before it applies; laggingChecks is how many Check calls it makes once the
// remake has returned.
const (
	laggingDecoy  = "remake-lagging-decoy"
	laggingChecks = 40
)

// The remake returns only once every member has applied the meta group's log. One member, held
// before it applies a decoy consumer's assignment, still holds the deleted durable's assignment
// after the new durable's first leader has answered the create, and, once its copy of the deleted
// group knows no leader and its JetStream has run 10 s, it answers every read of the durable at
// once with the 503 of error code 10008 (nats-server v2.15.1 jsConsumerInfoRequest,
// isGroupLeaderless). The old durable is led by member 0 before the hold, so a member the hold
// does not block applies the removal and answers the delete. The topology reads through member 0,
// so once the create is answered the new durable's leadership moves to the third member, whose
// answer would otherwise come first on member 0's connection. While the member is held, a read
// through member 0 must draw that 503 (the window is forced) and the remake must not have
// returned; once it is released, the remake returns, and no Check draws the 503. A remake that
// ends at the create's answer returns while the member is still held.
func TestForcedOrderTheRemakeWaitsForAMemberBehindTheMetaLog(t *testing.T) {
	started := time.Now()
	h := startHub(t)
	h.applied(t, topology.Declared())
	hooks := testnats.Hook(t)
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		held, led = 1, 2
	)
	copies := revisionsRow(t).Consumers[0].Config.Replicas
	h.cluster.MoveMetaLeader(t, 0)
	conn0 := testnats.Connect(t, h.cluster.Servers[0].URL())
	t.Cleanup(conn0.Close)
	admin0, err := conn0.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member 0: %v", err)
	}
	connLed := testnats.Connect(t, h.cluster.Servers[led].URL())
	t.Cleanup(connLed.Close)
	jsLed, err := connLed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", h.cluster.Name(led), err)
	}
	if ok, last := leadDurable(conn0, admin0, revisions, durable, h.cluster.Name(0), time.Now().Add(60*time.Second)); !ok {
		t.Fatalf("move the old durable's leadership to member %s: %s", h.cluster.Name(0), last)
	}
	testnats.AwaitConsumerCopies(t, admin0, revisions, durable, copies)

	hold := hooks.Hold(testnats.MetaApply, testnats.OnServer(h.cluster.Servers[held]), testnats.Stream(revisions), testnats.Consumer(laggingDecoy))
	decoyMade := make(chan error, 1)
	go func() {
		_, err := admin0.AddConsumer(revisions, &nats.ConsumerConfig{Durable: laggingDecoy, AckPolicy: nats.AckExplicitPolicy})
		decoyMade <- err
	}()
	t.Logf("member %s is held before it applies %s: %s", h.cluster.Name(held), laggingDecoy, hold.Reached(t))
	if err := testwait.Receive(t, "the decoy's create", decoyMade); err != nil {
		t.Fatalf("make the decoy: %v", err)
	}
	if wait := 11*time.Second - time.Since(started); wait > 0 {
		time.Sleep(wait) // isGroupLeaderless counts a lost leader only once JetStream has run 10 s
	}

	// While the main goroutine remakes the durable, this one waits for the create's answer, moves
	// the new durable's leadership to member led, waits for a read through member 0 to draw the
	// 503, and releases the held member only after a further 3 s in which the remake must not have
	// returned.
	created := &createAnswered{JetStreamContext: admin0, durable: durable, answered: make(chan struct{})}
	var remade atomic.Bool
	type window struct {
		led, saw503, returnedWhileHeld bool
		note                           string
	}
	observed := make(chan window, 1)
	go func() {
		defer hold.Release()
		var w window
		select {
		case <-created.answered:
		case <-time.After(90 * time.Second):
			w.note = "the create was not answered in 90 s"
			observed <- w
			return
		}
		end := time.Now().Add(60 * time.Second)
		w.led, w.note = leadDurable(conn0, jsLed, revisions, durable, h.cluster.Name(led), end)
		for w.led && time.Now().Before(end) && !w.saw503 {
			_, err := h.js.ConsumerInfo(revisions, durable, nats.MaxWait(2*time.Second))
			w.saw503 = leaderUnknown(err)
			w.note = errorText(err)
		}
		time.Sleep(3 * time.Second)
		w.returnedWhileHeld = remade.Load()
		observed <- w
	}()
	h.admin = created
	h.remakeConsumer(t, revisions, durable, func(c *nats.ConsumerConfig) { c.AckPolicy = nats.AckAllPolicy })
	remade.Store(true)
	w := testwait.Receive(t, "the window's observation", observed)
	if !w.led {
		t.Fatalf("the new durable's leadership did not move to member %s while member %s was held (last: %s)", h.cluster.Name(led), h.cluster.Name(held), w.note)
	}
	if !w.saw503 {
		t.Fatalf("no read through member 0 drew the 503 of error code 10008 while member %s was held (last: %s): the window was not forced", h.cluster.Name(held), w.note)
	}
	if w.returnedWhileHeld {
		t.Fatalf("the remake returned while member %s had not applied the meta log, whose copy of the deleted durable answered a read through member 0 with the 503", h.cluster.Name(held))
	}
	drew := 0
	for range laggingChecks {
		if _, _, err := reconcile.Check(testwait.Context(t), h.api, topology.Declared(), reconcile.FixedNames); leaderUnknown(err) {
			drew++
		}
	}
	if drew > 0 {
		t.Fatalf("%d of %d Check calls after the remake drew the 503 of error code 10008", drew, laggingChecks)
	}
}

// leaderUnknown reports whether err is the 503 of error code 10008, from nats.go's legacy context
// or the topology package's own APIError.
func leaderUnknown(err error) bool {
	var legacy nats.JetStreamError
	if errors.As(err, &legacy) && legacy.APIError() != nil && legacy.APIError().ErrorCode == 10008 {
		return true
	}
	var answer *reconcile.APIError
	return errors.As(err, &answer) && answer.ErrCode == 10008
}

func errorText(err error) string {
	if err == nil {
		return "an answer"
	}
	return err.Error()
}

// leadDurable moves consumer's leadership on stream to preferred, sending step-down requests
// through conn, until a read through read names preferred as a leader that serves, and reports
// whether one did before end, with the last state it read.
func leadDurable(conn *nats.Conn, read nats.JetStreamContext, stream, consumer, preferred string, end time.Time) (bool, string) {
	stepDown, _ := json.Marshal(map[string]any{"placement": map[string]string{"preferred": preferred}})
	last := ""
	for time.Now().Before(end) {
		info, err := read.ConsumerInfo(stream, consumer, nats.MaxWait(2*time.Second))
		if err == nil && info.Cluster != nil && info.Cluster.Leader == preferred && info.Cluster.LeaderSince != nil {
			return true, "led by " + preferred
		}
		if err != nil {
			last = err.Error()
		} else if info.Cluster != nil {
			last = "led by " + info.Cluster.Leader
		}
		_, _ = conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+stream+"."+consumer, stepDown, 2*time.Second)
		time.Sleep(100 * time.Millisecond)
	}
	return false, last
}

// createAnswered is the admin's JetStream context whose AddConsumer closes answered once the
// create of durable is answered without an error.
type createAnswered struct {
	nats.JetStreamContext
	durable  string
	answered chan struct{}
	once     sync.Once
}

func (c *createAnswered) AddConsumer(stream string, config *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := c.JetStreamContext.AddConsumer(stream, config, opts...)
	if err == nil && config.Durable == c.durable {
		c.once.Do(func() { close(c.answered) })
	}
	return info, err
}
