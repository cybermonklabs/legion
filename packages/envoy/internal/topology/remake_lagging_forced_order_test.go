//go:build odatrace && unix

package topology_test

import (
	"encoding/json"
	"errors"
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
// isGroupLeaderless). The topology reads through member 0, so the new durable's leadership moves
// to the third member, whose answer would otherwise come first on member 0's connection. While the
// member is held, a read through member 0 must draw that 503 (the window is forced) and the remake
// must not have returned; once it is released, the remake returns, and no Check draws the 503.
// A remake that ends at the create's answer returns while the member is still held.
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
	admin0, err := conn0.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member 0: %v", err)
	}
	connLed := testnats.Connect(t, h.cluster.Servers[led].URL())
	jsLed, err := connLed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", h.cluster.Name(led), err)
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

	// While the main goroutine remakes the durable, this one moves the new durable's leadership to
	// member led, waits for a read through member 0 to draw the 503, and releases the held member
	// only after a further 2 s in which the remake must not have returned.
	var remade atomic.Bool
	type window struct {
		saw503, returnedWhileHeld bool
		note                      string
	}
	observed := make(chan window, 1)
	go func() {
		defer hold.Release()
		var w window
		stepDown, _ := json.Marshal(map[string]any{"placement": map[string]string{"preferred": h.cluster.Name(led)}})
		end := time.Now().Add(60 * time.Second)
		for time.Now().Before(end) {
			info, err := jsLed.ConsumerInfo(revisions, durable, nats.MaxWait(2*time.Second))
			if err == nil && info.Cluster != nil && info.Cluster.Leader == h.cluster.Name(led) && info.Cluster.LeaderSince != nil {
				break
			}
			_, _ = conn0.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+revisions+"."+durable, stepDown, 2*time.Second)
			time.Sleep(100 * time.Millisecond)
		}
		for time.Now().Before(end) && !w.saw503 {
			_, err := h.js.ConsumerInfo(revisions, durable, nats.MaxWait(2*time.Second))
			w.saw503 = leaderUnknown(err)
			w.note = errorText(err)
		}
		time.Sleep(2 * time.Second)
		w.returnedWhileHeld = remade.Load()
		observed <- w
	}()
	h.admin = admin0
	h.remakeConsumer(t, revisions, durable, func(c *nats.ConsumerConfig) { c.AckPolicy = nats.AckAllPolicy })
	remade.Store(true)
	w := testwait.Receive(t, "the window's observation", observed)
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
