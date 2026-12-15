//go:build unix

package natsgrant_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// On a real nats-server holding the CI events stream, only the webhook listener's user publishes a
// workflow_job directly on the CI lane. A host's shared user, which every session on the host
// holds, a session's own user, Dispatch's user, a listener's and an edge listener's each send the
// same publish and are refused it by name, and the stream holds the webhook listener's message
// alone. The deny refuses a direct publish and nothing more: a stream update that adds a republish
// into notifications.ci. and a JetStream answer on a CI reply subject still reach the stream (the
// comment on natsgrant's dispatchLane). The host's user, subscribed to notifications.> before the
// publishes, takes the webhook listener's next notification and none of its CI messages, and its own
// subscription to notifications.ci.> is refused by name, so no session on a host reads a raw
// workflow_job body or answers a CI publish.
func TestOnlyTheWebhookListenersUserPublishesOnTheCILaneAndAHostReadsNoneOfIt(t *testing.T) {
	t.Parallel()
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	session, err := natsgrant.Session("ses_ci_lane")
	if err != nil {
		t.Fatal(err)
	}
	edge, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	type user struct {
		role         string
		grant        natsgrant.Permissions
		seed, public string
	}
	users := []*user{
		{role: "webhook listener", grant: natsgrant.WebhookListenerHost("hub")},
		{role: "host", grant: natsgrant.Host("box-a")},
		{role: "session", grant: session},
		{role: "session pattern", grant: natsgrant.SessionPattern()},
		{role: "dispatch", grant: natsgrant.Dispatch("example-dispatch")},
		{role: "listener", grant: natsgrant.Listener("box-b")},
		{role: "edge listener", grant: edge},
	}
	var granted []testnats.GrantedUser
	for _, u := range users {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := js.AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	conns := make(map[string]*natsgo.Conn, len(users))
	refusals := make(map[string]<-chan error, len(users))
	for _, u := range users {
		conns[u.role], refusals[u.role] = streamNamesConnection(t, server.URL(), u.seed, u.role)
	}
	host := conns["host"]
	notifications, err := host.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("host: subscribe notifications.>: %v", err)
	}
	if err := host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("host: flush: %v", err)
	}

	for _, u := range users {
		conn := conns[u.role]
		if err := conn.Publish(subject, []byte(`{"from":"`+u.role+`"}`)); err != nil {
			t.Fatalf("%s: publish %s: %v", u.role, subject, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
		if u.role == "webhook listener" {
			continue
		}
		for {
			err := testwait.Receive(t, u.role+"'s refusal of "+subject, refusals[u.role])
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				break
			}
		}
	}
	// The webhook listener's connection delivers in the order it publishes, so a CI message handed
	// to the host would arrive before this notification.
	agent := "notifications.agent.ses_ci_lane"
	if err := conns["webhook listener"].Publish(agent, []byte(`{"from":"webhook listener"}`)); err != nil {
		t.Fatalf("webhook listener: publish %s: %v", agent, err)
	}
	taken, err := notifications.NextMsgWithContext(testnats.Context(t))
	if err != nil || taken.Subject != agent {
		t.Fatalf("the host's notifications.> subscription took %v (%v) first, want %s and no CI message before it", taken, err, agent)
	}
	// Last: without the deny no refusal comes and this wait runs to the test's bound, so the
	// delivery check above is the one that fails first.
	if _, err := host.SubscribeSync(contracts.CITopicPrefix + ">"); err != nil {
		t.Fatalf("host: subscribe %s>: %v", contracts.CITopicPrefix, err)
	}
	if err := host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("host: flush: %v", err)
	}
	for {
		err := testwait.Receive(t, "the host's refusal of "+contracts.CITopicPrefix+">", refusals["host"])
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Subscription to "`+contracts.CITopicPrefix+`>"`) {
			break
		}
	}
	testwait.Until(t, "the CI events stream to hold the webhook listener's message", func() (uint64, bool) {
		info, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			return 0, false
		}
		return info.State.Msgs, info.State.Msgs == 1
	})
	msg, err := js.GetLastMsg(topology.CIEventsStream, subject)
	if err != nil || string(msg.Data) != `{"from":"webhook listener"}` {
		t.Fatalf("the stream's message is %v (%v), want the webhook listener's", msg, err)
	}
}
