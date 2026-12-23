//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The hub lets the user of the listener that receives GitHub's webhook create its repairs durable
// (bus.ListenerCIRepairsDurable) with the listener's own declaration, read it, pull Dispatch's
// repair answers from it and acknowledge them. Control: a host's user (natsgrant.Host), which holds
// no call of the durable, is refused the create by name. A listener's own set holds the session
// consumers' calls on every consumer of the stream (sessionConsumerCalls), so it is no control.
func TestTheWebhookListenerPullsItsRepairsDurable(t *testing.T) {
	t.Parallel()
	const durable = bus.ListenerCIRepairsDurable
	webhookSeed, webhookPublic := testnats.User(t)
	plainSeed, plainPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: webhookPublic, Grant: streamNamesServerGrant(natsgrant.WebhookListener("example-hub"))},
		testnats.GrantedUser{Public: plainPublic, Grant: streamNamesServerGrant(natsgrant.Host("example-host-a"))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 1, Storage: natsgo.FileStorage,
	}); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	create, err := json.Marshal(struct {
		Stream string                `json:"stream_name"`
		Config natsgo.ConsumerConfig `json:"config"`
		Action string                `json:"action"`
	}{Stream: bus.Stream, Config: bus.ListenerCIRepairsDurableConfig(), Action: "create"})
	if err != nil {
		t.Fatal(err)
	}
	createSubject := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + durable

	host, hostRefusals := streamNamesConnection(t, server.URL(), plainSeed, "a host's user")
	if err := host.PublishRequest(createSubject, natsgo.NewInbox(), create); err != nil {
		t.Fatalf("a host's user: create %s: %v", durable, err)
	}
	if err := host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("a host's user: flush: %v", err)
	}
	awaitRefused(t, hostRefusals, createSubject, "the create of "+durable+" by a host's user")

	conn, refusals := streamNamesConnection(t, server.URL(), webhookSeed, "the webhook listener")
	var made dispatchCIConsumerAnswer
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, createSubject, create), &made)
	if made.Error != nil {
		t.Fatalf("the create of %s answered %+v", durable, made.Error)
	}
	if info := dispatchCIInfo(t, conn, refusals, durable); info.Config.FilterSubject != contracts.GithubCIRepairFilter() {
		t.Fatalf("%s filters %q, want %q", durable, info.Config.FilterSubject, contracts.GithubCIRepairFilter())
	}

	repair := contracts.GithubCIRepairSubject("acme", "widgets")
	body := []byte(`{"from":"dispatch"}`)
	if _, err := js.Publish(repair, body); err != nil {
		t.Fatalf("publish %s: %v", repair, err)
	}
	pulled := dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+durable, []byte(`{"batch":1,"expires":10000000000}`))
	if status := pulled.Header.Get("Status"); status != "" {
		t.Fatalf("the pull of %s answered status %s %s, want the repair message", durable, status, pulled.Header.Get("Description"))
	}
	if string(pulled.Data) != string(body) || !strings.HasPrefix(pulled.Reply, "$JS.ACK."+bus.Stream+"."+durable+".") {
		t.Fatalf("the pull of %s delivered %q with reply %q, want %q acknowledged on %s's own subjects", durable, pulled.Data, pulled.Reply, body, durable)
	}
	dispatchCIRequest(t, conn, refusals, pulled.Reply, []byte("+ACK"))
	testwait.Until(t, durable+" to show its acknowledgement", func() (natsgo.ConsumerInfo, bool) {
		info := dispatchCIInfo(t, conn, refusals, durable)
		return info, info.NumAckPending == 0 && info.AckFloor.Consumer == 1
	})
}

// awaitRefused waits for the permissions violation that names subject among refusals, the
// asynchronous errors of one connection, logging any other.
func awaitRefused(t *testing.T, refusals <-chan error, subject, what string) {
	t.Helper()
	for {
		err := testwait.Receive(t, what+" to be refused", refusals)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+subject+`"`) {
			return
		}
		t.Logf("another asynchronous error: %v", err)
	}
}
