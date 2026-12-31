//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

func KVSubject(bucket, key string) string { return "$KV." + bucket + "." + key }

func ServerCopiesKey(t testing.TB, conn *natsgo.Conn, dstBucket, dstKey, srcBucket, srcKey string) uint64 {
	t.Helper()
	request := "$JS.API.DIRECT.GET.KV_" + srcBucket
	data := []byte(`{"last_by_subj":"` + KVSubject(srcBucket, srcKey) + `"}`)
	return ServerWritesKey(t, conn, dstBucket, dstKey, request, data)
}

func ServerCopyRefused(t testing.TB, conn *natsgo.Conn, dstBucket, dstKey, srcBucket, srcKey string) uint64 {
	t.Helper()
	before := LastSequence(t, conn, dstBucket, dstKey)
	request := "$JS.API.DIRECT.GET.KV_" + srcBucket
	data := []byte(`{"last_by_subj":"` + KVSubject(srcBucket, srcKey) + `"}`)
	copies, err := conn.SubscribeSync(KVSubject(dstBucket, dstKey))
	if err != nil {
		t.Fatalf("subscribe to %s: %v", KVSubject(dstBucket, dstKey), err)
	}
	defer func() { _ = copies.Unsubscribe() }()
	if err := conn.PublishRequest(request, KVSubject(dstBucket, dstKey), data); err != nil {
		t.Fatalf("send %s answering to %s: %v", request, KVSubject(dstBucket, dstKey), err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush %s: %v", request, err)
	}
	if _, err := copies.NextMsgWithContext(Context(t)); err != nil {
		t.Fatalf("the server's copy of %s onto %s never reached its subject: %v", KVSubject(srcBucket, srcKey), KVSubject(dstBucket, dstKey), err)
	}
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if info, err := js.StreamInfo("KV_" + dstBucket); err != nil {
		t.Fatalf("read the stream of %s: %v", dstBucket, err)
	} else if info.Config.Replicas > 1 {
		t.Fatalf("ServerCopyRefused proves its order on a stream of one copy; KV_%s has %d", dstBucket, info.Config.Replicas)
	}
	marker := natsgo.ExpectLastSequencePerSubject(before + 1<<40)
	var api *natsgo.APIError
	if _, err := js.Publish(KVSubject(dstBucket, dstKey), nil, marker); err == nil {
		t.Fatalf("the stream stored a marker on %s that expects a sequence it cannot hold", KVSubject(dstBucket, dstKey))
	} else if !errors.As(err, &api) || api.ErrorCode != natsgo.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("the marker on %s after the copy: %v, want the stream's wrong-last-sequence refusal (10071)", KVSubject(dstBucket, dstKey), err)
	}
	if stored := LastSequence(t, conn, dstBucket, dstKey); stored != before {
		t.Fatalf("the server stored a copy of %s under %s at sequence %d, want it refused and %s left at %d",
			KVSubject(srcBucket, srcKey), KVSubject(dstBucket, dstKey), stored, KVSubject(dstBucket, dstKey), before)
	}
	return before
}

func StreamInfo(stream string) string { return "$JS.API.STREAM.INFO." + stream }

func NoWaitPull(t testing.TB, conn *natsgo.Conn, bucket string) (string, []byte) {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	const consumer = "server-write-pull"
	if _, err := js.AddConsumer("KV_"+bucket, &natsgo.ConsumerConfig{
		Durable:       consumer,
		AckPolicy:     natsgo.AckExplicitPolicy,
		FilterSubject: KVSubject(bucket, "server-write-pull-matches-nothing"),
	}); err != nil {
		t.Fatalf("create a pull consumer on KV_%s: %v", bucket, err)
	}
	return "$JS.API.CONSUMER.MSG.NEXT.KV_" + bucket + "." + consumer, []byte(`{"batch":1,"no_wait":true}`)
}

func ServerWritesKey(t testing.TB, conn *natsgo.Conn, bucket, key, request string, data []byte) uint64 {
	t.Helper()
	before := LastSequence(t, conn, bucket, key)
	if err := conn.PublishRequest(request, KVSubject(bucket, key), data); err != nil {
		t.Fatalf("send %s answering to %s: %v", request, KVSubject(bucket, key), err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush %s: %v", request, err)
	}
	return awaitStored(t, fmt.Sprintf("the server's answer to %s to be stored under %s past sequence %d", request, KVSubject(bucket, key), before),
		conn, bucket, key, before)
}

type ServerWrite struct {
	Name  string
	Write func(t testing.TB, conn *natsgo.Conn, bucket, key, value string) uint64
}

func ServerWrites() []ServerWrite {
	return []ServerWrite{
		{"a JSON answer", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			return ServerWritesKey(t, conn, bucket, key, StreamInfo("KV_"+bucket), nil)
		}},
		{"an empty answer", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			request, data := NoWaitPull(t, conn, bucket)
			return ServerWritesKey(t, conn, bucket, key, request, data)
		}},
		{"a stored message's text", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			return serverCopiesWrite(t, conn, bucket, key, func(kv natsgo.KeyValue, written string) error {
				_, err := kv.Put(written, []byte("a stored message"))
				return err
			})
		}},
		{"the value that Dispatch would write", func(t testing.TB, conn *natsgo.Conn, bucket, key, value string) uint64 {
			t.Helper()
			return serverCopiesWrite(t, conn, bucket, key, func(kv natsgo.KeyValue, written string) error {
				_, err := kv.Put(written, []byte(value))
				return err
			})
		}},
		{"a deletion", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			return serverCopiesWrite(t, conn, bucket, key, func(kv natsgo.KeyValue, written string) error {
				return kv.Delete(written)
			})
		}},
	}
}

func serverCopiesWrite(t testing.TB, conn *natsgo.Conn, bucket, key string, write func(kv natsgo.KeyValue, written string) error) uint64 {
	t.Helper()
	const source, written = "server-write-source", "written"
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: source, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create %s: %v", source, err)
	}
	if err := write(kv, written); err != nil {
		t.Fatalf("write %s in %s: %v", written, source, err)
	}
	return ServerCopiesKey(t, conn, bucket, key, source, written)
}

func RepublishesKey(t testing.TB, conn *natsgo.Conn, bucket, key string, body []byte) uint64 {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	stream, subject := "REPUBLISH_"+bucket+"_"+key, "republish."+bucket+"."+key
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage,
		RePublish: &natsgo.RePublish{Source: subject, Destination: KVSubject(bucket, key)}}); err != nil {
		t.Fatalf("create the republishing stream %s: %v", stream, err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(stream) })
	before := LastSequence(t, conn, bucket, key)
	if _, err := js.Publish(subject, body); err != nil {
		t.Fatalf("publish the body to %s: %v", subject, err)
	}
	return awaitStored(t, fmt.Sprintf("%s's RePublish to be stored under %s past sequence %d", stream, KVSubject(bucket, key), before),
		conn, bucket, key, before)
}

func awaitStored(t testing.TB, what string, conn *natsgo.Conn, bucket, key string, before uint64) uint64 {
	t.Helper()
	return uint64(until(t, boundOf(t), what, func() (newestSequence, bool) {
		stored := LastSequence(t, conn, bucket, key)
		return newestSequence(stored), stored > before
	}))
}

type newestSequence uint64

func (s newestSequence) String() string { return fmt.Sprintf("newest sequence %d", uint64(s)) }

func LastSequence(t testing.TB, conn *natsgo.Conn, bucket, key string) uint64 {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	message, err := js.GetLastMsg("KV_"+bucket, KVSubject(bucket, key))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the newest message of %s: %v", KVSubject(bucket, key), err)
	}
	return message.Sequence
}
