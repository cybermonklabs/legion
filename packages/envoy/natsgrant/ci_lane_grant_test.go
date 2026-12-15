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

// On a real nats-server holding the CI events stream, only the webhook listener's user stores a
// workflow_job on the CI lane. A host's shared user, which every session on the host holds, a
// session's own user, Dispatch's user, a listener's and an edge listener's each send the same
// publish and are refused it by name, and the stream holds the webhook listener's message alone:
// none of them can put a forged GitHub job where the event store reads GitHub's.
func TestOnlyTheWebhookListenersUserStoresAWorkflowJobOnTheCILane(t *testing.T) {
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

	for _, u := range users {
		conn, errs := streamNamesConnection(t, server.URL(), u.seed, u.role)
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
			err := testwait.Receive(t, u.role+"'s refusal of "+subject, errs)
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				break
			}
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
