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
	// A send may run on past the shared wait's give-up by createSendWait, or by half the margin
	// where that is shorter, so it still ends before go test's alarm.
	past := min(createSendWait, testwait.Margin()/2)
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound = max(min(bound, end.Add(past).Sub(testwait.Now())), 0)
	}
	if bound == sendWait && !testwait.Stepped() {
		return send()
	}
	answered := make(chan error, 1)
	go func() { answered <- send() }()
	if err, ok := testwait.Within(answered, bound); ok {
		return err
	}
	return fmt.Errorf("%w: no answer %s into the send, which ends %s past the shared wait's give-up at the latest", natsgo.ErrTimeout, bound, past)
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

func (c *Cluster) AwaitBucket(t testing.TB, bucket string) {
	t.Helper()
	c.AwaitStream(t, "KV_"+bucket, "$KV."+bucket+".a")
}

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
