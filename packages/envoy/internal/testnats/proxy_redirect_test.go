package testnats_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheProxyRedirectsTheMessagesThatARuleNames(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	reader, sender := testnats.Connect(t, uri), testnats.Connect(t, proxy.URL())
	messages := make(chan *natsgo.Msg, 8)
	for _, subject := range []string{"copies.kept", "copies.other", "copies.aside"} {
		if _, err := reader.ChanSubscribe(subject, messages); err != nil {
			t.Fatal(err)
		}
	}
	if err := reader.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	rule := proxy.Redirect("copies.kept", "note 7", "copies.aside")
	requireArrival := func(sent, text, want string) {
		t.Helper()
		message := natsgo.NewMsg(sent)
		message.Reply, message.Data = "copies.answer", []byte(text)
		message.Header.Set(natsgo.MsgIdHdr, "id of "+text)
		if err := sender.PublishMsg(message); err != nil {
			t.Fatal(err)
		}
		if err := sender.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the message "+text, messages)
		if got.Subject != want || string(got.Data) != text || got.Reply != message.Reply || got.Header.Get(natsgo.MsgIdHdr) != message.Header.Get(natsgo.MsgIdHdr) {
			t.Errorf("%q sent on %s comes on %s as %q with the reply %q and the id %q, want it on %s with its reply and its id",
				text, sent, got.Subject, got.Data, got.Reply, got.Header.Get(natsgo.MsgIdHdr), want)
		}
	}
	requireArrival("copies.kept", "note 7", "copies.aside")
	testwait.Receive(t, "the rule to take a message", rule.Held())
	requireArrival("copies.kept", "note 8", "copies.kept")
	requireArrival("copies.other", "note 7", "copies.other")
	rule.Release()
	requireArrival("copies.kept", "note 7", "copies.kept")
}
