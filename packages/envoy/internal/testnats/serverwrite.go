//go:build unix

package testnats

import (
	"encoding/json"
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

// ServerWrites is every form of an entry that a reader of a bucket must take for no client's.
func ServerWrites() []ServerWrite {
	return append([]ServerWrite{
		{"a JSON answer", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			return ServerWritesKey(t, conn, bucket, key, StreamInfo("KV_"+bucket), nil)
		}},
		{"an empty answer", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			request, data := NoWaitPull(t, conn, bucket)
			return ServerWritesKey(t, conn, bucket, key, request, data)
		}},
		{"an empty value without headers", func(t testing.TB, conn *natsgo.Conn, bucket, key, _ string) uint64 {
			t.Helper()
			before := LastSequence(t, conn, bucket, key)
			if err := conn.Publish(KVSubject(bucket, key), nil); err != nil {
				t.Fatalf("publish an empty value on %s: %v", KVSubject(bucket, key), err)
			}
			return awaitStored(t, "an empty value to be stored under "+KVSubject(bucket, key), conn, bucket, key, before)
		}},
	}, serverCopies()...)
}

func serverCopies() (forms []ServerWrite) {
	const (
		deletion   = "KV-Operation: DEL\r\n"
		pastTheEnd = "\r\nX-Note: after the empty line\r\n"
		undecoded  = "no header line\r\n"
		emptyNames = "Nats-Stream: \r\nNats-Subject: \r\nNats-Sequence: \r\nNats-Time-Stamp: \r\n"
	)
	for _, form := range []struct {
		name, headers string
		value         func(value string) string
	}{
		{"a stored message's text", "", func(string) string { return "a stored message" }},
		{"the value that Dispatch would write", "", func(value string) string { return value }},
		{"a deletion", deletion, func(string) string { return "" }},
		{"a value whose header block goes on past its end", "X-Note: first\r\n" + pastTheEnd, func(value string) string { return value }},
		{"a deletion whose header block goes on past its end", deletion + pastTheEnd, func(string) string { return "" }},
		{"a value whose header block does not decode", undecoded, func(value string) string { return value }},
		{"a deletion whose header block does not decode", deletion + undecoded, func(string) string { return "" }},
		{"a value stored with empty headers of the server's names", emptyNames, func(value string) string { return value }},
	} {
		forms = append(forms, ServerWrite{form.name, func(t testing.TB, conn *natsgo.Conn, bucket, key, value string) uint64 {
			t.Helper()
			return serverCopiesMessage(t, conn, bucket, key, form.headers, form.value(value))
		}})
	}
	return forms
}

func serverCopiesMessage(t testing.TB, conn *natsgo.Conn, bucket, key, headers, value string) uint64 {
	t.Helper()
	const source, written = "server-write-source", "written"
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: source, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", source, err)
	}
	before := LastSequence(t, conn, source, written)
	PublishHeaderBlock(t, conn.ConnectedUrl(), "", KVSubject(source, written), []byte("NATS/1.0\r\n"+headers+"\r\n"), []byte(value))
	awaitStored(t, "the message to copy to be stored under "+KVSubject(source, written), conn, source, written, before)
	return ServerCopiesKey(t, conn, bucket, key, source, written)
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
	answer, err := conn.RequestWithContext(Context(t), "$JS.API.STREAM.MSG.GET.KV_"+bucket, []byte(`{"last_by_subj":"`+KVSubject(bucket, key)+`"}`))
	if err != nil {
		t.Fatalf("ask for the newest message of %s: %v", KVSubject(bucket, key), err)
	}
	var newest struct {
		Error   *natsgo.APIError `json:"error"`
		Message struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &newest); err != nil {
		t.Fatalf("decode the newest message of %s: %v", KVSubject(bucket, key), err)
	}
	if newest.Error != nil && !errors.Is(newest.Error, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the newest message of %s: %v", KVSubject(bucket, key), newest.Error)
	}
	return newest.Message.Sequence
}
