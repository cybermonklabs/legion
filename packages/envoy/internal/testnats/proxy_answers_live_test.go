//go:build natslive

package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A stream message get through the proxy is answered with an answer the server gave earlier, which
// the proxy recorded (StaleAnswers), or with the server's no-message error (NoMessageAnswers), and
// nats.go's own js.GetLastMsg and js.GetMsg read what the proxy chose: the older message, and
// ErrMsgNotFound. The server still received each such request and answered it with the newer
// message, as its answers the proxy recorded show. A get the replacement does not match, of another
// subject or of a sequence, and a matching get past its count are answered as the server answers
// them. The no-message answer is, byte for byte, the one the server gives a get of a sequence it
// never stored, here to a request that names next_by_subj. Where LoseAnswers drops the server's
// answer to a get, the proxy still records it.
func TestAStreamMessageGetThroughTheProxyGetsTheAnswerTheTestChose(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	const stream = "PROXY_ANSWERS_GET"
	writer := legacyJetStream(t, Connect(t, uri))
	if _, err := writer.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"proxy.answers.get.>"}}); err != nil {
		t.Fatalf("create stream %s: %v", stream, err)
	}
	store(t, writer, "proxy.answers.get.a", "older", 1)
	store(t, writer, "proxy.answers.get.b", "other", 2)

	through := connectThroughProxy(t, proxy)
	js := legacyJetStream(t, through)
	subject := "$JS.API.STREAM.MSG.GET." + stream
	served := proxy.RecordAnswers(subject, "")
	msg, err := js.GetLastMsg(stream, "proxy.answers.get.a")
	wantMessage(t, "the first get of a's last message", msg, err, 1, "older")
	older := servedAnswer(t, served, 1)
	store(t, writer, "proxy.answers.get.a", "newer", 3)

	stale := proxy.StaleAnswers(subject, `"last_by_subj":"proxy.answers.get.a"`, 1, older)
	msg, err = js.GetLastMsg(stream, "proxy.answers.get.a")
	wantMessage(t, "the get of a's last message the proxy answers with the older answer", msg, err, 1, "older")
	testwait.Receive(t, "the proxy to replace the server's answer to the get of a's last message", stale.Replaced())
	wantStored(t, "the server's answer to the get the proxy answered with the older one", servedAnswer(t, served, 2), 3, "newer")
	msg, err = js.GetLastMsg(stream, "proxy.answers.get.b")
	wantMessage(t, "the get of b's last message, which the replacement does not match", msg, err, 2, "other")
	msg, err = js.GetMsg(stream, 3)
	wantMessage(t, "the get of sequence 3, which the replacement does not match", msg, err, 3, "newer")
	msg, err = js.GetLastMsg(stream, "proxy.answers.get.a")
	wantMessage(t, "the get of a's last message past the replacement's count", msg, err, 3, "newer")
	if requests := stale.Requests(); requests != 2 {
		t.Fatalf("the replacement matched %d gets, want 2: the one it answered and the one past its count", requests)
	}

	missing := proxy.NoMessageAnswers(t, subject, `{"seq":3}`, 1)
	if _, err := js.GetMsg(stream, 3); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the get of sequence 3 the proxy answers with no message: %v, want %v", err, natsgo.ErrMsgNotFound)
	}
	testwait.Receive(t, "the proxy to replace the server's answer to the get of sequence 3", missing.Replaced())
	wantStored(t, "the server's answer to the get the proxy answered with no message", servedAnswer(t, served, 6), 3, "newer")
	msg, err = js.GetMsg(stream, 1)
	wantMessage(t, "the get of sequence 1, which the no-message answer does not match", msg, err, 1, "older")
	msg, err = js.GetMsg(stream, 3)
	wantMessage(t, "the get of sequence 3 past the no-message answer's count", msg, err, 3, "newer")

	if _, err := js.GetMsg(stream, 99); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the get of sequence 99, which the stream never stored: %v, want %v", err, natsgo.ErrMsgNotFound)
	}
	none := servedAnswer(t, served, 9)
	next := proxy.NoMessageAnswers(t, subject, `"next_by_subj"`, 1)
	reply, err := through.RequestWithContext(Context(t), subject, []byte(`{"seq":1,"next_by_subj":"proxy.answers.get.b"}`))
	if err != nil {
		t.Fatalf("the get of the next message on b: %v", err)
	}
	testwait.Receive(t, "the proxy to replace the server's answer to the get of the next message on b", next.Replaced())
	if len(reply.Header) != 0 || string(reply.Data) != string(none.Data) {
		t.Fatalf("the client read the no-message answer as headers %v and data %q, want the server's own answer to a get of a sequence it never stored: no headers and %q", reply.Header, reply.Data, none.Data)
	}
	wantStored(t, "the server's answer to the get of the next message on b", servedAnswer(t, served, 10), 2, "other")

	lost := proxy.LoseAnswers(subject, `{"seq":2}`, 1, 0)
	ctx, cancel := context.WithCancel(Context(t))
	asked := make(chan error, 1)
	go func() {
		_, err := through.RequestWithContext(ctx, subject, []byte(`{"seq":2}`))
		asked <- err
	}()
	testwait.Receive(t, "the proxy to drop the server's answer to the get of sequence 2", lost.Lost())
	wantStored(t, "the server's answer to the get whose answer the proxy dropped", servedAnswer(t, served, 11), 2, "other")
	cancel()
	if err := testwait.Receive(t, "the get whose answer the proxy dropped to end with its context", asked); !errors.Is(err, context.Canceled) {
		t.Fatalf("the get whose answer the proxy dropped: %v, want it unanswered until its context ends", err)
	}
}

// A pull of one delivery whose answer LoseAnswers drops gets nothing. The consumer sends the
// stream's message to the pull's reply subject: on the wire it names the subject the stream stored
// it on and reaches the reply subject by the sid of the client's subscription of it, and the proxy
// drops it there. The consumer, which takes no acknowledgement, counts the message delivered, and
// the client's next pull, past the count, gets the stream's next message.
func TestLoseAnswersDropsTheDeliveryThatAnswersAPull(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	const stream, durable = "PROXY_ANSWERS_PULL", "pulled"
	writer := legacyJetStream(t, Connect(t, uri))
	if _, err := writer.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"proxy.answers.pull.>"}}); err != nil {
		t.Fatalf("create stream %s: %v", stream, err)
	}
	if _, err := writer.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckNonePolicy}); err != nil {
		t.Fatalf("create the durable %s: %v", durable, err)
	}
	store(t, writer, "proxy.answers.pull.a", "lost", 1)
	store(t, writer, "proxy.answers.pull.b", "next", 2)

	js, err := jetstream.New(connectThroughProxy(t, proxy))
	if err != nil {
		t.Fatalf("open JetStream through the proxy: %v", err)
	}
	pulled, err := js.Consumer(Context(t), stream, durable)
	if err != nil {
		t.Fatalf("open the durable %s through the proxy: %v", durable, err)
	}
	lost := proxy.LoseAnswers("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+durable, `"batch":1`, 1, 0)
	if msg, err := pulled.Next(jetstream.FetchMaxWait(time.Second)); err == nil {
		t.Fatalf("the pull whose answer the proxy drops got %q; want no message", msg.Data())
	} else if !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("the pull whose answer the proxy drops ended with %v; want it to expire with no message", err)
	}
	testwait.Receive(t, "the proxy to drop the delivery that answers the pull", lost.Lost())
	if consumer, err := writer.ConsumerInfo(stream, durable); err != nil || consumer.Delivered.Stream != 1 {
		t.Fatalf("the durable after the dropped delivery: %+v, %v; want it to count the message at 1 delivered", consumer, err)
	}
	msg, err := pulled.Next(jetstream.FetchMaxWait(time.Second))
	if err != nil {
		t.Fatalf("the pull past the count: %v, want the message at 2", err)
	}
	if meta, err := msg.Metadata(); err != nil || meta.Sequence.Stream != 2 || string(msg.Data()) != "next" {
		t.Fatalf("the pull past the count got %q at %+v (%v), want %q at 2", msg.Data(), meta, err, "next")
	}
	if requests := lost.Requests(); requests != 2 {
		t.Fatalf("the loss matched %d pulls, want 2", requests)
	}
}

// A KV Get, which nats.go sends as a direct get ($JS.API.DIRECT.GET.KV_<bucket>.$KV.<bucket>.<key>)
// to a bucket's stream since every bucket it makes allows one, is answered through the proxy with
// an answer the server gave earlier, its headers and its value, which the proxy recorded
// (StaleAnswers), or with the server's 404 status (NoMessageAnswers), and nats.go's own kv.Get reads
// what the proxy chose: the older revision, and ErrKeyNotFound for each Get until Release. The
// server still received each such request and answered it with the newer revision, as its answers
// the proxy recorded show. A Get of another key and a Get past the replacement's count or after its
// Release are answered as the server answers them. The client reads the 404 as it reads the
// server's own answer to a direct get of a key never written.
func TestADirectGetThroughTheProxyGetsTheAnswerTheTestChose(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	const bucket = "proxy_answers"
	writer := legacyJetStream(t, Connect(t, uri))
	written, err := writer.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	if info, err := writer.StreamInfo("KV_" + bucket); err != nil || !info.Config.AllowDirect {
		t.Fatalf("the bucket's stream: %+v, %v; want one that allows a direct get, which the row reads", info, err)
	}
	put(t, written, "key", "older", 1)
	put(t, written, "other", "kept", 2)

	through := connectThroughProxy(t, proxy)
	kv, err := legacyJetStream(t, through).KeyValue(bucket)
	if err != nil {
		t.Fatalf("bind bucket %s through the proxy: %v", bucket, err)
	}
	subject := "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + ".key"
	served := proxy.RecordAnswers(subject, "")
	entry, err := kv.Get("key")
	wantEntry(t, "the first Get of key", entry, err, 1, "older")
	older := servedAnswer(t, served, 1)
	put(t, written, "key", "newer", 3)

	stale := proxy.StaleAnswers(subject, "", 1, older)
	entry, err = kv.Get("key")
	wantEntry(t, "the Get of key the proxy answers with the older answer", entry, err, 1, "older")
	testwait.Receive(t, "the proxy to replace the server's answer to the Get of key", stale.Replaced())
	wantDirect(t, "the server's answer to the Get the proxy answered with the older one", servedAnswer(t, served, 2), "3", "newer")
	entry, err = kv.Get("other")
	wantEntry(t, "the Get of other, which the replacement does not match", entry, err, 2, "kept")
	entry, err = kv.Get("key")
	wantEntry(t, "the Get of key past the replacement's count", entry, err, 3, "newer")

	missing := proxy.NoMessageAnswers(t, subject, "", UntilReleased)
	for i := range 2 {
		if _, err := kv.Get("key"); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("Get %d of key while the proxy answers it with no message: %v, want %v", i+1, err, natsgo.ErrKeyNotFound)
		}
		wantDirect(t, "the server's answer to a Get the proxy answered with no message", servedAnswer(t, served, 4+i), "3", "newer")
	}
	testwait.Receive(t, "the proxy to replace the server's answer to a Get of key with no message", missing.Replaced())
	entry, err = kv.Get("other")
	wantEntry(t, "the Get of other, which the no-message answer does not match", entry, err, 2, "kept")
	replaced, err := through.RequestWithContext(Context(t), subject, nil)
	if err != nil {
		t.Fatalf("the direct get of key the proxy answers with no message: %v", err)
	}
	absent, err := through.RequestWithContext(Context(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+".absent", nil)
	if err != nil {
		t.Fatalf("the direct get of a key never written: %v", err)
	}
	if !maps.EqualFunc(replaced.Header, absent.Header, slices.Equal) || len(replaced.Data) != 0 || len(absent.Data) != 0 {
		t.Fatalf("the client read the no-message answer as headers %v and data %q, want the server's own answer to a direct get of a key never written: headers %v and data %q", replaced.Header, replaced.Data, absent.Header, absent.Data)
	}
	if requests := missing.Requests(); requests != 3 {
		t.Fatalf("the no-message answer matched %d direct gets, want 3: two Gets of key and one request", requests)
	}

	missing.Release()
	entry, err = kv.Get("key")
	wantEntry(t, "the Get of key after the no-message answer's Release", entry, err, 3, "newer")
	if requests := missing.Requests(); requests != 3 {
		t.Fatalf("the no-message answer matched %d direct gets once released, want still 3", requests)
	}
}

// A stream info through the proxy is answered with an answer the server gave earlier, which the
// proxy recorded (StaleAnswers), and nats.go's own js.StreamInfo reads its older state, first and
// last sequences and message count, for each read until Release, while the server, which received
// each such request, answered it with the newer state, as its answers the proxy recorded show, by
// a RecordAnswers made before the replacement and by one made after it. Another stream's info is
// answered as the server answers it, and so is the stream's own once released. NoMessageAnswers on
// a stream info, which has no no-message answer, fails its test and replaces nothing.
func TestAStreamInfoThroughTheProxyGetsTheAnswerTheTestChose(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	const stream, other = "PROXY_ANSWERS_INFO", "PROXY_ANSWERS_OTHER"
	writer := legacyJetStream(t, Connect(t, uri))
	for name, subjects := range map[string]string{stream: "proxy.answers.info.>", other: "proxy.answers.other.>"} {
		if _, err := writer.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{subjects}}); err != nil {
			t.Fatalf("create stream %s: %v", name, err)
		}
	}
	store(t, writer, "proxy.answers.info.a", "one", 1)

	js := legacyJetStream(t, connectThroughProxy(t, proxy))
	subject := "$JS.API.STREAM.INFO." + stream
	served := proxy.RecordAnswers(subject, "")
	older := natsgo.StreamState{Msgs: 1, FirstSeq: 1, LastSeq: 1}
	wantState(t, "the first info of the stream", info(t, js, stream), older)
	stale := servedAnswer(t, served, 1)
	store(t, writer, "proxy.answers.info.a", "two", 2)
	store(t, writer, "proxy.answers.info.a", "three", 3)
	if err := writer.PurgeStream(stream, &natsgo.StreamPurgeRequest{Sequence: 2}); err != nil {
		t.Fatalf("purge stream %s below sequence 2: %v", stream, err)
	}
	newer := natsgo.StreamState{Msgs: 2, FirstSeq: 2, LastSeq: 3}

	replacement := proxy.StaleAnswers(subject, "", UntilReleased, stale)
	after := proxy.RecordAnswers(subject, "")
	for i := range 2 {
		wantState(t, "an info of the stream the proxy answers with the older answer", info(t, js, stream), older)
		for _, recorded := range []struct {
			answer Answer
			when   string
		}{{servedAnswer(t, served, 2+i), "before"}, {servedAnswer(t, after, 1+i), "after"}} {
			var answered natsgo.StreamInfo
			if err := json.Unmarshal(recorded.answer.Data, &answered); err != nil {
				t.Fatalf("decode the server's answer, recorded %s the replacement, to an info the proxy answered with the older one: %v", recorded.when, err)
			}
			wantState(t, "the server's answer, recorded "+recorded.when+" the replacement, to an info the proxy answered with the older one", &answered, newer)
		}
	}
	testwait.Receive(t, "the proxy to replace the server's answer to an info of the stream", replacement.Replaced())
	if answered := info(t, js, other); answered.Config.Name != other || answered.State.Msgs != 0 {
		t.Fatalf("the info of stream %s, which the replacement does not match: %+v, want its own, with no message", other, answered)
	}

	refused := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		proxy.NoMessageAnswers(refused, subject, "", 1)
	}()
	testwait.Receive(t, "NoMessageAnswers on a stream info to fail its test", done)
	if !strings.Contains(refused.message, messageGetSubjects) || !strings.Contains(refused.message, directGetSubjects) {
		t.Fatalf("NoMessageAnswers on a stream info failed with %q, want a failure naming the reads that have a no-message answer", refused.message)
	}

	replacement.Release()
	wantState(t, "the info of the stream once the replacement is released", info(t, js, stream), newer)
	if requests := replacement.Requests(); requests != 2 {
		t.Fatalf("the replacement matched %d infos, want 2: those before its Release", requests)
	}
}

// legacyJetStream is conn's legacy JetStream context, with the test's wait (MaxWait); conn is closed
// when the test ends.
func legacyJetStream(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the connection to %s: %v", conn.ConnectedUrlRedacted(), err)
	}
	return js
}

// store publishes data on subject and fails t unless the stream stored it at seq.
func store(t *testing.T, js natsgo.JetStreamContext, subject, data string, seq uint64) {
	t.Helper()
	ack, err := js.Publish(subject, []byte(data))
	if err != nil || ack.Sequence != seq {
		t.Fatalf("publish %q on %s: %+v, %v; want it stored at %d", data, subject, ack, err, seq)
	}
}

// put writes value to key and fails t unless the bucket stored it at revision.
func put(t *testing.T, kv natsgo.KeyValue, key, value string, revision uint64) {
	t.Helper()
	if stored, err := kv.Put(key, []byte(value)); err != nil || stored != revision {
		t.Fatalf("put %q to %s: revision %d, %v; want revision %d", value, key, stored, err, revision)
	}
}

// info is the stream info of stream js reads.
func info(t *testing.T, js natsgo.JetStreamContext, stream string) *natsgo.StreamInfo {
	t.Helper()
	answered, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the info of stream %s: %v", stream, err)
	}
	return answered
}

// servedAnswer fails t unless recorded holds count answers, and returns the last of them.
func servedAnswer(t *testing.T, recorded *RecordedAnswers, count int) Answer {
	t.Helper()
	answers := recorded.Answers()
	if len(answers) != count {
		t.Fatalf("the proxy recorded %d of the server's answers, want %d", len(answers), count)
	}
	return answers[count-1]
}

// wantMessage fails t unless msg and err, what a stream message get read, are the message at seq,
// which holds data.
func wantMessage(t *testing.T, what string, msg *natsgo.RawStreamMsg, err error, seq uint64, data string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v, want the message at %d", what, err, seq)
	}
	if msg.Sequence != seq || string(msg.Data) != data {
		t.Fatalf("%s read the message at %d holding %q, want the one at %d holding %q", what, msg.Sequence, msg.Data, seq, data)
	}
}

// wantStored fails t unless answer, the server's answer to a stream message get, holds the message
// at seq, which holds data.
func wantStored(t *testing.T, what string, answer Answer, seq uint64, data string) {
	t.Helper()
	var got struct {
		Message *struct {
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil || got.Message == nil {
		t.Fatalf("%s, %q, holds no message (%v), want the one at %d", what, answer.Data, err, seq)
	}
	if got.Message.Sequence != seq || string(got.Message.Data) != data {
		t.Fatalf("%s holds the message at %d holding %q, want the one at %d holding %q", what, got.Message.Sequence, got.Message.Data, seq, data)
	}
}

// wantEntry fails t unless entry and err, what a KV Get read, are the value at revision.
func wantEntry(t *testing.T, what string, entry natsgo.KeyValueEntry, err error, revision uint64, value string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v, want revision %d", what, err, revision)
	}
	if entry.Revision() != revision || string(entry.Value()) != value {
		t.Fatalf("%s read revision %d holding %q, want revision %d holding %q", what, entry.Revision(), entry.Value(), revision, value)
	}
}

// wantDirect fails t unless answer, the server's answer to a direct get, is the message at seq,
// which holds data.
func wantDirect(t *testing.T, what string, answer Answer, seq, data string) {
	t.Helper()
	header, err := natsgo.DecodeHeadersMsg(answer.Header)
	if err != nil {
		t.Fatalf("%s: decode its headers %q: %v", what, answer.Header, err)
	}
	if got := header.Get(natsgo.JSSequence); got != seq || string(answer.Data) != data {
		t.Fatalf("%s is the message at %q holding %q, want the one at %s holding %q", what, got, answer.Data, seq, data)
	}
}

// wantState fails t unless answered holds the state want in its first and last sequences and its
// message count.
func wantState(t *testing.T, what string, answered *natsgo.StreamInfo, want natsgo.StreamState) {
	t.Helper()
	got := answered.State
	if got.Msgs != want.Msgs || got.FirstSeq != want.FirstSeq || got.LastSeq != want.LastSeq {
		t.Fatalf("%s holds %d messages from %d to %d, want %d from %d to %d", what, got.Msgs, got.FirstSeq, got.LastSeq, want.Msgs, want.FirstSeq, want.LastSeq)
	}
}
