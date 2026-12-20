//go:build natslive

package testnats

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWholeDirectReplyStreamIsReplacedWithoutLeakingOriginalMessages(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	writer := legacyJetStream(t, Connect(t, uri))
	const stream = "PROXY_STREAM"
	if _, err := writer.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"proxy.stream.>"}, AllowDirect: true}); err != nil {
		t.Fatal(err)
	}
	store(t, writer, "proxy.stream.a", "actual-a", 1)
	store(t, writer, "proxy.stream.b", "actual-b", 2)
	conn := connectThroughProxy(t, proxy)
	subject := "$JS.API.DIRECT.GET." + stream
	body := []byte(`{"multi_last":["proxy.stream.a","proxy.stream.b"]}`)
	answers := []Answer{
		{Header: []byte("NATS/1.0\r\nNats-Subject: proxy.stream.a\r\n\r\n"), Data: []byte("old-a")},
		{Header: []byte("NATS/1.0\r\nNats-Subject: proxy.stream.b\r\n\r\n"), Data: []byte("old-b")},
		{Header: []byte("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\n\r\n")},
	}
	chosen := proxy.StaleStreamAnswers(t, subject, "multi_last", 1, answers)
	sub, err := conn.SubscribeSync(conn.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(subject, sub.Subject, body); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"old-a", "old-b", ""} {
		msg, err := sub.NextMsgWithContext(Context(t))
		if err != nil || string(msg.Data) != want {
			t.Fatalf("replacement %d = %+v, %v", i, msg, err)
		}
	}
	testwait.Receive(t, "the whole replacement", chosen.Replaced())
	// A subsequent ordinary request follows the original stream in the server's
	// queue; its reply also proves the proxy consumed the original terminator.
	if _, err := conn.RequestWithContext(Context(t), "$JS.API.STREAM.INFO."+stream, nil); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := sub.Pending(); err != nil || pending != 0 {
		t.Fatalf("original replies leaked: %d, %v", pending, err)
	}
	errorStream := proxy.StaleStreamAnswers(t, subject, "multi_last", 1, []Answer{{Header: []byte("NATS/1.0 404 Message Not Found\r\n\r\n")}})
	if err := conn.PublishRequest(subject, sub.Subject, body); err != nil {
		t.Fatal(err)
	}
	msg, err := sub.NextMsgWithContext(Context(t))
	if err != nil || msg.Header.Get("Status") != "404" {
		t.Fatalf("error stream = %+v, %v", msg, err)
	}
	testwait.Receive(t, "the error replacement", errorStream.Replaced())
	errorStream.Release()
	chosen.Release()
	ctx, cancel := context.WithCancel(Context(t))
	cancel()
	if _, err := sub.NextMsgWithContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %v", err)
	}
}
