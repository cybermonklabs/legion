package testnats

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// ConsumerCreate is one consumer create a server took, as its request names it: the subject it was
// sent on (`$JS.API.CONSUMER.CREATE.<stream>.<name>`, with `.<filter>` when the consumer has one
// filter subject), how the consumer starts delivering ("last_per_subject" for a new KV watch,
// "by_start_sequence" at OptStartSeq for nats.go's ordered consumer made again), and its filter
// subjects.
type ConsumerCreate struct {
	Subject        string
	DeliverPolicy  string
	OptStartSeq    uint64
	FilterSubject  string
	FilterSubjects []string
}

// ConsumerCreates is every consumer create of one stream that the account of a connection sends,
// from the moment FollowConsumerCreates subscribed.
type ConsumerCreates struct {
	conn   *natsgo.Conn
	stream string
	sub    *natsgo.Subscription
}

// FollowConsumerCreates subscribes, on conn, to every consumer create of stream that conn's account
// sends: each is a request to the server's JetStream API, which a subscriber of the API's subject is
// sent a copy of. It returns once the server has the subscription, so a create sent after it is not
// missed, and a stall of the test leaves the creates queued on the connection.
func FollowConsumerCreates(t testing.TB, conn *natsgo.Conn, stream string) *ConsumerCreates {
	t.Helper()
	sub, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE." + stream + ".>")
	if err != nil {
		t.Fatalf("follow the consumer creates on %s: %v", stream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("follow the consumer creates on %s: %v", stream, err)
	}
	return &ConsumerCreates{conn: conn, stream: stream, sub: sub}
}

// Take answers every create the server sent before a round trip made now that no Take answered
// before, in the order the server sent them. nats.go's flush takes only a context that carries a
// deadline: Context gives it the test's, and under -timeout 0, where there is none, the farthest
// deadline, which bounds nothing a test reaches.
func (c *ConsumerCreates) Take(t testing.TB) []ConsumerCreate {
	t.Helper()
	if err := c.conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("read the consumer creates on %s: %v", c.stream, err)
	}
	pending, _, err := c.sub.Pending()
	if err != nil {
		t.Fatalf("read the consumer creates pending on %s: %v", c.stream, err)
	}
	creates := make([]ConsumerCreate, 0, pending)
	for range pending {
		// The flush brought each of them, so none waits.
		msg, err := c.sub.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("read a consumer create on %s that the flush brought: %v", c.stream, err)
		}
		var request struct {
			Config struct {
				DeliverPolicy  string   `json:"deliver_policy"`
				OptStartSeq    uint64   `json:"opt_start_seq"`
				FilterSubject  string   `json:"filter_subject"`
				FilterSubjects []string `json:"filter_subjects"`
			} `json:"config"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Fatalf("read a consumer create on %s (%s): %v", c.stream, msg.Subject, err)
		}
		config := request.Config
		creates = append(creates, ConsumerCreate{
			Subject:        msg.Subject,
			DeliverPolicy:  config.DeliverPolicy,
			OptStartSeq:    config.OptStartSeq,
			FilterSubject:  config.FilterSubject,
			FilterSubjects: config.FilterSubjects,
		})
	}
	return creates
}
