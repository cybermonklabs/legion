package testnats

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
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

// AwaitHeard waits until each push consumer of the stream has a subscriber at the address that it
// sends to, in whichever account, and has sent every message it holds.
func (c *ConsumerCreates) AwaitHeard(t testing.TB) {
	t.Helper()
	js, err := jetstream.New(c.conn, jetstream.WithDefaultTimeout(left(t)))
	if err != nil {
		t.Fatalf("read the consumers of %s: %v", c.stream, err)
	}
	stream, err := js.Stream(Context(t), c.stream)
	if err != nil {
		t.Fatalf("read the consumers of %s: %v", c.stream, err)
	}
	testwait.Until(t, "each push consumer of "+c.stream+" to be heard", func() (string, bool) {
		var unheard []string
		consumers := stream.ListConsumers(Context(t))
		for info := range consumers.Info() {
			if info.Config.DeliverSubject != "" && (!info.PushBound || info.NumPending > 0) {
				unheard = append(unheard, fmt.Sprintf("%s sends to %s: bound %t, %d messages to send", info.Name, info.Config.DeliverSubject, info.PushBound, info.NumPending))
			}
		}
		if err := consumers.Err(); err != nil {
			return fmt.Sprintf("list the consumers of %s: %v", c.stream, err), false
		}
		return strings.Join(unheard, "; "), len(unheard) == 0
	})
}
