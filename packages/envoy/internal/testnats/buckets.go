//go:build unix

package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

const readWait = 10 * time.Second

const createSendWait = 10 * time.Second

const bucketSendWait = 4 * createSendWait

// SendCreate sends a test fixture's own create of a stream or a bucket on conn until the cluster
// answers it, and returns the answer: nil once the stream is made, or the cluster's refusal. send
// makes one create on conn, publishing to subjects, and reports a create that drew no answer as
// natsgo.ErrTimeout or context.DeadlineExceeded; sendWait is the longest one send can take:
// createSendWait for a stream's create through a JetStream context, bucketSendWait for a bucket's,
// and its own request's bound for a create a test sends as a raw request. The sends are the shared
// wait's (testwait.Until), and each ends inside the margin that wait leaves before the test
// binary's deadline (sendWithin), so a create never answered fails naming its sends, never in go
// test's timeout panic. A send whose sendWait would end later than createSendWait past the shared
// wait's give-up, and every send in a child whose waits read a step clock, runs on a goroutine of
// its own (sendWithin), so send calls no method of t that ends the test.
//
// nats-server v2.15.1 leaves a stream create unanswered on several paths, which internal/bus's
// sentAgain lists with their source lines, and sends no answer later: a fixture that waited two
// minutes for one failed TestADispatchStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream
// at its first create, in a whole-package run on a loaded machine. The answer to a create the
// cluster took is also lost with the connection it was sent on when that connection drops before
// the stream's first leader answers. A send again recovers that answer only on a connection that
// reconnects, as CreateStream's own does; CreateKeyValue sends on its caller's, and none of its
// callers' connections reconnects (Connect, ConnectSeed, internal/bus's clusterConn), so there the
// drop ends the create with the connection's error.
//
// A second identical create is answered with the stream the first one made: the meta leader
// proposes the equal assignment again (jsClusteredStreamRequest) and each member that holds the
// stream answers it (processClusterCreateStream). So a create that landed costs one more send,
// never a refusal. A publish conn's grant does not cover draws no answer either, as the server
// reports it on the connection and never in the answer; the refusal conn records during the send
// (refusalOf) is then the answer, so a refused create is sent once. The sends end otherwise only on
// an answer, or where the shared wait gives up, whose failure names the sends that drew none.
func SendCreate(t testing.TB, conn *natsgo.Conn, what string, sendWait time.Duration, subjects []string, send func() error) error {
	t.Helper()
	return sendCreate(t, conn, what, sendWait, subjects, send)
}

func sendCreate(t testing.TB, conn *natsgo.Conn, what string, sendWait time.Duration, subjects []string, send func() error) error {
	t.Helper()
	sends := 0
	var answer error
	testwait.Until(t, what+": an answer to one of its sends", func() (string, bool) {
		sends++
		before := conn.LastError()
		err := sendWithin(t, sendWait, send)
		if errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
			if refusal := refusalOf(conn, before, subjects); refusal != nil {
				answer = refusal
				return "", true
			}
			return fmt.Sprintf("%d sends drew no answer, the last %v", sends, err), false
		}
		answer = err
		return "", true
	})
	return answer
}

func sendWithin(t testing.TB, sendWait time.Duration, send func() error) error {
	bound := sendWait
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound = max(min(bound, end.Add(createSendWait).Sub(testwait.Now())), 0)
	}
	if bound == sendWait && !testwait.Stepped() {
		return send()
	}
	answered := make(chan error, 1)
	go func() { answered <- send() }()
	if err, ok := testwait.Within(answered, bound); ok {
		return err
	}
	return fmt.Errorf("%w: no answer %s into the send, which ends %s past the shared wait's give-up at the latest", natsgo.ErrTimeout, bound, createSendWait)
}

func refusalOf(conn *natsgo.Conn, before error, subjects []string) error {
	err := conn.LastError()
	if !errors.Is(err, natsgo.ErrPermissionViolation) {
		return nil
	}
	for _, subject := range subjects {
		if strings.Contains(err.Error(), `Publish to "`+subject+`"`) && err != before {
			return err
		}
	}
	return nil
}

// CreateKeyValue creates the KV bucket config names on conn (CreateKeyValueOn), waits until every
// running member of the cluster answers for the bucket's stream (AwaitBucket), and returns its
// handle opened afresh on conn under MaxWait (openKeyValue), not taken from the create, whose
// JetStream context createSendWait bounds: so each request a caller makes on it is bounded by what
// is left until testDeadline (MaxWait), and not by createSendWait, which bounds only the create's
// own sends. conn is the connection whose grant the create is made under, so a test of a client's
// permissions creates the bucket as that client.
func (c *Cluster) CreateKeyValue(t testing.TB, conn *natsgo.Conn, config *natsgo.KeyValueConfig) natsgo.KeyValue {
	t.Helper()
	CreateKeyValueOn(t, conn, config)
	c.AwaitBucket(t, config.Bucket)
	caller, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return openKeyValue(t, caller, config.Bucket)
}

// CreateKeyValueOn creates the KV bucket config names on conn, sent until the cluster answers it
// (SendCreate), and returns its handle as soon as the create is answered: CreateKeyValue without
// AwaitBucket's wait, which reads each member on a connection of its own that carries no
// credential. A bucket whose stream the cluster already holds with another configuration fails
// the test with both: the stream the cluster holds, and the bucket the create asked for. A create
// conn's grant does not cover fails the test with the server's refusal after one send.
func CreateKeyValueOn(t testing.TB, conn *natsgo.Conn, config *natsgo.KeyValueConfig) natsgo.KeyValue {
	t.Helper()
	js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := "KV_" + config.Bucket
	subjects := []string{"$JS.API.INFO", "$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream}
	var kv natsgo.KeyValue
	err = sendCreate(t, conn, "create KV bucket "+config.Bucket, bucketSendWait, subjects, func() error {
		var err error
		kv, err = js.CreateKeyValue(config)
		return err
	})
	if errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		asked, _ := json.Marshal(config)
		t.Fatalf("create KV bucket %s: the cluster holds its stream with another configuration: it holds %s, the create asked for the bucket %s",
			config.Bucket, heldStream(js, stream), asked)
	}
	if err != nil {
		t.Fatalf("create KV bucket %s: %v", config.Bucket, err)
	}
	return kv
}

func openKeyValue(t testing.TB, js natsgo.JetStreamContext, bucket string) natsgo.KeyValue {
	t.Helper()
	return until(t, boundOf(t), fmt.Sprintf("an open of KV bucket %s to be answered with its handle", bucket), func() (bucketOpen, bool) {
		answer := make(chan bucketOpen, 1)
		go func() {
			kv, err := js.KeyValue(bucket)
			answer <- bucketOpen{kv: kv, err: err}
		}()
		unanswered := time.NewTimer(readWait)
		defer unanswered.Stop()
		select {
		case open := <-answer:
			return open, open.err == nil
		case <-unanswered.C:
			return bucketOpen{err: fmt.Errorf("no answer within %s", readWait)}, false
		}
	}).kv
}

type bucketOpen struct {
	kv  natsgo.KeyValue
	err error
}

func (o bucketOpen) String() string {
	if o.err == nil {
		return "opened"
	}
	return o.err.Error()
}

// AwaitBucket is AwaitStream for the stream of bucket and a subject of its keys: it returns once
// a lookup of the bucket's stream through every running member is answered and each member routes
// a write to the bucket.
func (c *Cluster) AwaitBucket(t testing.TB, bucket string) {
	t.Helper()
	c.AwaitStream(t, "KV_"+bucket, "$KV."+bucket+".a")
}

// AwaitStream waits until a lookup of stream through every running member of the cluster is
// answered and each member holds the interest a publish to subject, one of the stream's subjects,
// is routed by, each member until the end of a wait on a server's own fact (testDeadline), read as
// its wait begins. The lookup is answered by whichever server answers for the stream (this file's
// opening comment), so it says the stream is there, not that this member has applied it. The
// member's own part is the interest: the subscription the stream holds on its subjects, which
// reaches a member that does not host the stream over the cluster's routes. A publish through a
// member that holds no such interest yet is answered "no responders", which nats.go gives a caller
// as `nats: no response from stream`. After a create, that interest is a leader's that serves
// writes, since a stream subscribes to its subjects only once it leads (server/stream.go:1479).
// After a raise from one copy it is not: the old member keeps its subscription while its new
// group elects, so this wait says nothing of a publish sent just after a raise. A create's answer
// proves neither the lookup nor the interest, so a test that publishes through any member after
// a create waits here first.
func (c *Cluster) AwaitStream(t testing.TB, stream, subject string) {
	t.Helper()
	for i, server := range c.Servers {
		if !server.running() {
			continue
		}
		c.awaitStreamOn(t, i, server, stream, subject)
	}
}

func (c *Cluster) awaitStreamOn(t testing.TB, i int, server *Server, stream, subject string) {
	t.Helper()
	conn := Connect(t, server.URL())
	defer conn.Close()
	js, err := conn.JetStream(natsgo.MaxWait(readWait))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", c.Name(i), err)
	}
	until(t, boundOf(t), fmt.Sprintf("member %s to answer for stream %s and route %s", c.Name(i), stream, subject),
		func() (string, bool) {
			_, err := js.StreamInfo(stream)
			routed := false
			if srv := server.natsServer(); srv != nil {
				routed = srv.GlobalAccount().SubscriptionInterest(subject)
			}
			return fmt.Sprintf("%v (routed %t)", err, routed), err == nil && routed
		})
}

// CreateObjectStoreOn creates config's object store through the fixture's bounded
// create path, as CreateKeyValueOn does, and reports a conflicting stream.
func CreateObjectStoreOn(t testing.TB, conn *natsgo.Conn, config *natsgo.ObjectStoreConfig) natsgo.ObjectStore {
	t.Helper()
	js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := "OBJ_" + config.Bucket
	var store natsgo.ObjectStore
	err = sendCreate(t, conn, "create object store "+config.Bucket, createSendWait, []string{"$JS.API.STREAM.CREATE." + stream}, func() error {
		var err error
		store, err = js.CreateObjectStore(config)
		return err
	})
	if errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		asked, _ := json.Marshal(config)
		t.Fatalf("create object store %s: conflicting stream %s, requested %s", config.Bucket, heldStream(js, stream), asked)
	}
	if err != nil {
		t.Fatalf("create object store %s: %v", config.Bucket, err)
	}
	return store
}
