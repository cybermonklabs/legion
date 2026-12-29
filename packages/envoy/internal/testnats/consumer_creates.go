package testnats

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

type ConsumerCreate struct {
	Subject        string
	DeliverSubject string
	DeliverPolicy  string
	HeadersOnly    bool
	OptStartSeq    uint64
	FilterSubject  string
	FilterSubjects []string
}

type ConsumerCreates struct {
	conn   *natsgo.Conn
	stream string
	sub    *natsgo.Subscription
}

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
		msg, err := c.sub.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("read a consumer create on %s that the flush brought: %v", c.stream, err)
		}
		var request struct {
			Config struct {
				DeliverSubject string   `json:"deliver_subject"`
				DeliverPolicy  string   `json:"deliver_policy"`
				HeadersOnly    bool     `json:"headers_only"`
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
			DeliverSubject: config.DeliverSubject,
			DeliverPolicy:  config.DeliverPolicy,
			HeadersOnly:    config.HeadersOnly,
			OptStartSeq:    config.OptStartSeq,
			FilterSubject:  config.FilterSubject,
			FilterSubjects: config.FilterSubjects,
		})
	}
	return creates
}
