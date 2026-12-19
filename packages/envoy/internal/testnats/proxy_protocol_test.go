//go:build unix

package testnats

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A proxy observes client SUB operations while withholding a specific JetStream publish
// acknowledgement from the server without corrupting concurrent header-bearing HMSGs or mistaking
// control-line-shaped payload bytes in either direction for NATS protocol operations.
func TestAProxyObservesSubscriptionsWithoutCorruptingHeaderBearingReplies(t *testing.T) {
	t.Parallel()

	ctx := Context(t)
	uri := URL(t)

	admin := Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, RequestTimeout(t))
	if err != nil {
		t.Fatalf("open admin JetStream: %v", err)
	}

	const (
		streamName    = "PROXY_PROTO"
		streamSubject = "proxy.proto.js.commit"
		hmsgSubject   = "proxy.proto.hmsg.reply"
		hmsgReply     = "proxy.proto.hmsg.replyto"
		queueSubject  = "proxy.proto.app.queue"
		afterSubject  = "proxy.proto.app.after"
	)

	stream, err := adminJS.CreateStream(ctx, jetstream.StreamConfig{
		Name:     streamName,
		Subjects: []string{streamSubject},
	})
	if err != nil {
		t.Fatalf("create stream %s: %v", streamName, err)
	}

	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	clientJS, err := jetstream.New(client, RequestTimeout(t))
	if err != nil {
		t.Fatalf("open proxied JetStream: %v", err)
	}

	hmsgCh := make(chan *natsgo.Msg, 4)
	if _, err := client.ChanSubscribe(hmsgSubject, hmsgCh); err != nil {
		t.Fatalf("subscribe to %s: %v", hmsgSubject, err)
	}
	queueSub, err := client.QueueSubscribeSync(queueSubject, "workers")
	if err != nil {
		t.Fatalf("queue-subscribe to %s: %v", queueSubject, err)
	}
	if err := client.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush initial subscriptions: %v", err)
	}

	ackGate := proxy.WithholdPublishAck(streamName, 1)
	defer ackGate.Release()

	storedBody := []byte(
		"stored-jetstream-payload\r\n" +
			"SUB spoofed.client.pub 99\r\n" +
			"MSG spoofed.server.ack 1 4\r\nfake\r\n",
	)

	type publishOutcome struct {
		ack *jetstream.PubAck
		err error
	}
	published := make(chan publishOutcome, 1)
	go func() {
		ack, pubErr := clientJS.Publish(ctx, streamSubject, storedBody)
		published <- publishOutcome{ack: ack, err: pubErr}
	}()

	testwait.Receive(t, "the proxy to withhold the JetStream publish acknowledgement", ackGate.Held())

	storedWhileHeld, err := stream.GetMsg(ctx, 1)
	if err != nil {
		t.Fatalf("read sequence 1 from %s while ack is held: %v", streamName, err)
	}
	if storedWhileHeld.Subject != streamSubject || !bytes.Equal(storedWhileHeld.Data, storedBody) {
		t.Fatalf("stored message while ack is held = (%q, %q), want (%q, %q)",
			storedWhileHeld.Subject, storedWhileHeld.Data, streamSubject, storedBody)
	}

	// Publish a header-bearing message through the proxy back to the proxied client so both the
	// client-to-server HPUB and the server-to-client HMSG frame control-line-shaped payload bytes
	// while the JetStream publish acknowledgement is withheld.
	hmsgHeaders := natsgo.Header{}
	hmsgHeaders.Set("X-Trace-Id", "trace-proxy-protocol")
	hmsgHeaders.Add("X-Multi-Val", "first")
	hmsgHeaders.Add("X-Multi-Val", "second")
	hmsgHeaders.Set("X-Controlish", "SUB spoofed.header.sub 42")
	hmsgBody := []byte(
		"header-bearing-body\r\n" +
			"SUB spoofed.client.hpub 77\r\n" +
			"MSG spoofed.server.msg 2 5\r\nhello\r\n" +
			"HMSG spoofed.server.hmsg 3 12 17\r\nNATS/1.0\r\n\r\nworld\r\n" +
			`{"stream":"` + streamName + `","seq":1}` + "\r\n",
	)
	if err := client.PublishMsg(&natsgo.Msg{
		Subject: hmsgSubject,
		Reply:   hmsgReply,
		Header:  hmsgHeaders,
		Data:    hmsgBody,
	}); err != nil {
		t.Fatalf("publish header-bearing message through proxy: %v", err)
	}

	gotHMSG := testwait.Receive(t, "the header-bearing HMSG while the publish ack is held", hmsgCh)
	if gotHMSG.Subject != hmsgSubject {
		t.Fatalf("HMSG subject = %q, want %q", gotHMSG.Subject, hmsgSubject)
	}
	if gotHMSG.Reply != hmsgReply {
		t.Fatalf("HMSG reply = %q, want %q", gotHMSG.Reply, hmsgReply)
	}
	if !maps.EqualFunc(gotHMSG.Header, hmsgHeaders, slices.Equal) {
		t.Fatalf("HMSG headers = %v, want %v", gotHMSG.Header, hmsgHeaders)
	}
	if !bytes.Equal(gotHMSG.Data, hmsgBody) {
		t.Fatalf("HMSG body = %q, want %q", gotHMSG.Data, hmsgBody)
	}

	// Send a second header-bearing message without a reply subject from the direct admin connection
	// to the queue-subscribed subject while the ack is still held.
	queueHeaders := natsgo.Header{}
	queueHeaders.Set("X-Origin", "direct-admin")
	queueBody := []byte(
		"queue-hmsg-body\r\n" +
			"SUB spoofed.queue.sub 88\r\n" +
			"MSG spoofed.queue.msg 4 3\r\nabc\r\n",
	)
	if err := admin.PublishMsg(&natsgo.Msg{
		Subject: queueSubject,
		Header:  queueHeaders,
		Data:    queueBody,
	}); err != nil {
		t.Fatalf("publish header-bearing queue message from admin: %v", err)
	}

	gotQueue, err := queueSub.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("receive header-bearing queue HMSG while ack is held: %v", err)
	}
	if gotQueue.Subject != queueSubject {
		t.Fatalf("queue HMSG subject = %q, want %q", gotQueue.Subject, queueSubject)
	}
	if gotQueue.Reply != "" {
		t.Fatalf("queue HMSG reply = %q, want empty", gotQueue.Reply)
	}
	if !maps.EqualFunc(gotQueue.Header, queueHeaders, slices.Equal) {
		t.Fatalf("queue HMSG headers = %v, want %v", gotQueue.Header, queueHeaders)
	}
	if !bytes.Equal(gotQueue.Data, queueBody) {
		t.Fatalf("queue HMSG body = %q, want %q", gotQueue.Data, queueBody)
	}

	if err := client.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush while publish ack is held: %v", err)
	}
	select {
	case outcome := <-published:
		t.Fatalf("JetStream publish completed before Release: ack=%+v err=%v", outcome.ack, outcome.err)
	default:
	}

	ackGate.Release()

	outcome := testwait.Receive(t, "the original JetStream publish to finish after releasing its acknowledgement", published)
	if outcome.err != nil {
		t.Fatalf("original JetStream publish failed after Release: %v", outcome.err)
	}
	if outcome.ack == nil {
		t.Fatal("original JetStream publish returned nil ack after Release")
	}
	if outcome.ack.Stream != streamName || outcome.ack.Sequence != 1 || outcome.ack.Duplicate {
		t.Fatalf("original JetStream publish ack = %+v, want stream=%q seq=1 duplicate=false", outcome.ack, streamName)
	}

	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read stream %s info after Release: %v", streamName, err)
	}
	if info.State.Msgs != 1 || info.State.FirstSeq != 1 || info.State.LastSeq != 1 {
		t.Fatalf("stream %s state = (msgs=%d first=%d last=%d), want (1, 1, 1)",
			streamName, info.State.Msgs, info.State.FirstSeq, info.State.LastSeq)
	}
	storedAfterRelease, err := stream.GetMsg(ctx, 1)
	if err != nil {
		t.Fatalf("read sequence 1 from %s after Release: %v", streamName, err)
	}
	if storedAfterRelease.Subject != streamSubject || !bytes.Equal(storedAfterRelease.Data, storedBody) {
		t.Fatalf("stored message after Release = (%q, %q), want (%q, %q)",
			storedAfterRelease.Subject, storedAfterRelease.Data, streamSubject, storedBody)
	}

	// Subscribe again after all control-line-shaped payloads have crossed to prove the client-side
	// parser stayed synchronized and continues recording SUB operations.
	if _, err := client.SubscribeSync(afterSubject); err != nil {
		t.Fatalf("subscribe to %s after Release: %v", afterSubject, err)
	}
	if err := client.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush post-release subscription: %v", err)
	}

	wantEOFs := proxy.ClientEOFs() + 1
	client.Close()
	if err := proxy.WaitClientEOF(ctx, wantEOFs); err != nil {
		t.Fatalf("wait for proxied client EOF: %v", err)
	}

	observed := proxy.Subscriptions()
	var appSubs []string
	for _, subj := range observed {
		if strings.HasPrefix(subj, "_INBOX.") {
			continue
		}
		appSubs = append(appSubs, subj)
	}
	wantAppSubs := []string{hmsgSubject, queueSubject, afterSubject}
	if !slices.Equal(appSubs, wantAppSubs) {
		t.Fatalf("observed non-inbox SUB subjects = %v (all observed = %v), want %v", appSubs, observed, wantAppSubs)
	}
}
