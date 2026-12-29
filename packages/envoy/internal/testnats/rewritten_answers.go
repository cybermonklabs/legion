package testnats

import (
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// StartRewritingAnswers starts a server without JetStream that hands each request to the JetStream API on to hub, and
// each answer through rewrite.
func StartRewritingAnswers(t testing.TB, hub *natsgo.Conn, rewrite func(request, answer []byte) []byte) (url string) {
	t.Helper()
	ctx := testwait.Context(t)
	front, _ := StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true})
	relay, err := natsgo.Connect(front.ClientURL())
	if err != nil {
		t.Fatalf("connect to the server without JetStream: %v", err)
	}
	t.Cleanup(relay.Close)
	_, err = relay.Subscribe("$JS.API.>", func(request *natsgo.Msg) {
		answer, err := hub.RequestWithContext(ctx, request.Subject, request.Data)
		if err == nil {
			err = request.Respond(rewrite(request.Data, answer.Data))
		}
		if err != nil && ctx.Err() == nil {
			t.Errorf("hand on %s: %v", request.Subject, err)
		}
	})
	if err == nil {
		err = relay.Flush()
	}
	if err != nil {
		t.Fatalf("hand on requests to the JetStream API: %v", err)
	}
	return front.ClientURL()
}
