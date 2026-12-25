//go:build unix

package testnats

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Request names the reply subject and the message of the request a Withhold holds back, the
// client's own, and an answer another client publishes on that reply subject ends the client's
// request while the request itself never reaches the server: a later publish on the same subject,
// which the Withhold does not match, is the first message a subscriber on the server receives. A
// test has a held request answered in the server's place so. Before anything is held, Request
// names nothing. Catches: a Request that names another subject than the held publish's reply-to,
// whose answer the client never takes, or another message than the publish's payload.
func TestAWithheldRequestIsAnsweredOnTheReplySubjectItsRequestNames(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	seen := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.answered", seen); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	withheld := proxy.Withhold("proxy.answered", "ask")
	if reply, message := withheld.Request(); reply != "" || message != nil {
		t.Fatalf("Request named %q and %q before the proxy held anything", reply, message)
	}
	type answer struct {
		msg *natsgo.Msg
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		msg, err := client.RequestWithContext(testwait.Context(t), "proxy.answered", []byte("ask this"))
		answered <- answer{msg: msg, err: err}
	}()
	testwait.Receive(t, "the proxy to hold back the request", withheld.Held())
	reply, message := withheld.Request()
	if string(message) != "ask this" || !strings.HasPrefix(reply, natsgo.InboxPrefix) {
		t.Fatalf("Request named reply subject %q and message %q, want the client's inbox and its request %q", reply, message, "ask this")
	}
	if err := direct.Publish(reply, []byte("answered")); err != nil {
		t.Fatalf("answer on the held request's reply subject: %v", err)
	}
	if got := testwait.Receive(t, "the held request's answer", answered); got.err != nil || string(got.msg.Data) != "answered" {
		t.Fatalf("the held request ended with %v, %v; want the answer published on its reply subject", got.msg, got.err)
	}
	if err := client.Publish("proxy.answered", []byte("later")); err != nil {
		t.Fatalf("publish after the answer: %v", err)
	}
	if msg := testwait.Receive(t, "the publish sent after the answer", seen); string(msg.Data) != "later" {
		t.Fatalf("the subscriber received %q first, want the later publish: the proxy let the held request through", msg.Data)
	}
}

// A message WithholdServerMessage holds back does not reach the client while the server's later
// messages to it do: of what the server delivers, the message on the held subject that contains the
// held text stays back, and a later message on that subject that does not contain it, and one on
// another subject that does, reach the client in the order the server sent them. Release sends the
// held message on, after them.
func TestAWithheldServerMessageReachesTheClientOnlyOnceReleasedWhileOthersCross(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	seen := make(chan *natsgo.Msg, 4)
	if _, err := client.ChanSubscribe("proxy.server.>", seen); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	withheld := proxy.WithholdServerMessage("proxy.server.held", "hold this")
	for _, m := range []*natsgo.Msg{
		{Subject: "proxy.server.held", Data: []byte("hold this one")},
		{Subject: "proxy.server.held", Data: []byte("let this pass")},
		{Subject: "proxy.server.other", Data: []byte("hold this too, on another subject")},
	} {
		if err := direct.PublishMsg(m); err != nil {
			t.Fatalf("publish %s: %v", m.Subject, err)
		}
	}
	testwait.Receive(t, "the proxy to hold back the server's message", withheld.Held())
	for _, want := range []string{"let this pass", "hold this too, on another subject"} {
		if msg := testwait.Receive(t, "a message the withhold does not match", seen); string(msg.Data) != want {
			t.Fatalf("the client received %s %q, want %q: the proxy let the held message through or reordered the others", msg.Subject, msg.Data, want)
		}
	}

	withheld.Release()
	if msg := testwait.Receive(t, "the held message after the release", seen); msg.Subject != "proxy.server.held" || string(msg.Data) != "hold this one" {
		t.Fatalf("the client received %s %q after the release, want the held message", msg.Subject, msg.Data)
	}
}
