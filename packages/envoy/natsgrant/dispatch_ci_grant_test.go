//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// On a real nats-server holding the CI events stream and Dispatch's durable dispatch-ci as the
// topology row declares them, Dispatch's user publishes a repair answer on a repository's repair
// subject, which the stream stores; reads the stream's info and the durable's; pulls the message
// through the durable; and acknowledges it, which moves the durable's acknowledgement floor. It is
// refused the durable's create, with and without a filter subject, and its delete, each by name:
// the webhook listener alone makes the durable from the row, so Dispatch never changes its filters.
// Each call waits for the server's answer or its refusal, whichever comes, so a grant that lacks a
// call, or holds one it should not, fails at once.
func TestDispatchsUserPublishesTheCILaneAndPullsItsDurable(t *testing.T) {
	t.Parallel()
	const (
		stream  = topology.CIEventsStream
		durable = topology.DispatchCIDurable
	)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.Dispatch("example-dispatch"))})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	config := ciEventsConfig(t)
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("make %s: %v", stream, err)
	}
	consumer, declared := dispatchCIConsumer(t)
	if !declared {
		t.Fatalf("the topology row of %s declares no durable %s", stream, durable)
	}
	if _, err := js.AddConsumer(stream, &consumer); err != nil {
		t.Fatalf("make %s on %s: %v", durable, stream, err)
	}
	conn, refusals := streamNamesConnection(t, server.URL(), seed, "dispatch")

	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubCIRepair)
	repair := []byte(`{"repair":true,"kind":"check_run","repo":"acme/widgets","reason":"overdue"}`)
	if stored := ciEventsAPI(t, "dispatch", conn, refusals, subject, repair); stored.Error != nil {
		t.Fatalf("dispatch: the publish on %s answered %+v", subject, stored.Error)
	}
	for _, call := range []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.CONSUMER.INFO." + stream + "." + durable} {
		if info := ciEventsAPI(t, "dispatch", conn, refusals, call, nil); info.Error != nil {
			t.Fatalf("dispatch: %s answered %+v", call, info.Error)
		}
	}

	next := "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable
	msg := dispatchCIPull(t, conn, refusals, next)
	if string(msg.Data) != string(repair) || !strings.HasPrefix(msg.Reply, "$JS.ACK."+stream+"."+durable+".") {
		t.Fatalf("dispatch: the pull delivered %q to be acknowledged on %q, want the repair answer on $JS.ACK.%s.%s.…", msg.Data, msg.Reply, stream, durable)
	}
	if err := conn.Publish(msg.Reply, []byte("+ACK")); err != nil {
		t.Fatalf("dispatch: acknowledge: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("dispatch: flush: %v", err)
	}
	testwait.Until(t, durable+"'s acknowledgement floor to pass the message", func() (uint64, bool) {
		info, err := js.ConsumerInfo(stream, durable)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream == 1
	})

	create, err := json.Marshal(map[string]any{"stream_name": stream, "config": consumer})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable + ".notifications.ci.acme.widgets.check_run",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + "." + durable,
		"$JS.API.CONSUMER.DELETE." + stream + "." + durable,
	} {
		dispatchCIRefused(t, conn, refusals, call, create)
	}
}

// dispatchCIConsumer is the durable topology.DispatchCIDurable as the CI events row declares it,
// and whether the row declares it.
func dispatchCIConsumer(t *testing.T) (natsgo.ConsumerConfig, bool) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == topology.DispatchCIDurable {
				return consumer.Config, true
			}
		}
	}
	return natsgo.ConsumerConfig{}, false
}

// dispatchCIPull pulls one message through the pull subject next as Dispatch's connection conn,
// and fails at once on a refusal of next.
func dispatchCIPull(t *testing.T, conn *natsgo.Conn, refusals <-chan error, next string) *natsgo.Msg {
	t.Helper()
	inbox := natsgo.NewInbox()
	delivered := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, delivered)
	if err != nil {
		t.Fatalf("dispatch: subscribe its pull inbox: %v", err)
	}
	defer sub.Unsubscribe()
	request, err := json.Marshal(map[string]any{"batch": 1, "expires": (10 * time.Second).Nanoseconds()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	if err := conn.PublishRequest(next, inbox, request); err != nil {
		t.Fatalf("dispatch: request %s: %v", next, err)
	}
	for {
		select {
		case msg := <-delivered:
			return msg
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+next+`"`) {
				t.Fatalf("dispatch: the server refused %s: %v", next, err)
			}
			t.Logf("dispatch: another asynchronous error: %v", err)
		case <-ctx.Done():
			t.Fatalf("dispatch: %s delivered nothing: %v", next, ctx.Err())
		}
	}
}

// dispatchCIRefused sends request on call as Dispatch's connection conn and requires the server's
// refusal of call by name; an answer of any kind fails the test at once.
func dispatchCIRefused(t *testing.T, conn *natsgo.Conn, refusals <-chan error, call string, request []byte) {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	inbox := natsgo.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		t.Fatalf("dispatch: subscribe its reply inbox: %v", err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.PublishRequest(call, inbox, request); err != nil {
		t.Fatalf("dispatch: request %s: %v", call, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("dispatch: flush: %v", err)
	}
	for {
		select {
		case msg := <-answers:
			t.Fatalf("dispatch: the server answered %s with %q, want it refused", call, msg.Data)
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+call+`"`) {
				return
			}
			t.Logf("dispatch: another asynchronous error: %v", err)
		case <-ctx.Done():
			t.Fatalf("dispatch: %s drew neither an answer nor a refusal: %v", call, ctx.Err())
		}
	}
}
