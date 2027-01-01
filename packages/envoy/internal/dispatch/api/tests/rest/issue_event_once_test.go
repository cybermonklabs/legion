//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAnIssueEventReachesEachFollowerOnce(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	listener := listenerservertest.Start(t, listenerservertest.WithBroker(broker.Server.URL))
	client := envoybustest.TestClient(t, listener.NATSURL())
	dispatch, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Relay: true, OutboxPublisher: client})
	issue := apitest.CreateInteractionIssue(t, dispatch, "TEST", "Each follower hears a comment once", "before")
	const comments, text = "comment.created", "Each follower reads this comment once"
	canonical := contracts.DispatchIssueSubject("TEST", issue.Key, comments)

	sessions := &dispatchListenerReplyRig{
		dispatchSendRig: &dispatchSendRig{server: listener}, broker: broker, caller: ciphertokentest.NewCaller(t),
	}
	followers := map[string]*listenerservertest.Session{}
	for id, topic := range map[string]string{
		"ses_follows_the_old_name":      contracts.LegacyDispatchIssueSubject(issue.Key, ">"),
		"ses_follows_the_projects_name": contracts.DispatchIssueSubject("TEST", issue.Key, ">"),
	} {
		session, token := sessions.receiver(t, id, "alice")
		listener.Follow(t, sessions.present(t, token), session, topic)
		followers[id] = session
	}
	const durable, everyIssue = "every-issue-event", contracts.DispatchIssueTopicPrefix + ">"
	if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: everyIssue, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("make the durable that reads every issue event: %v", err)
	}

	apitest.RequireTaken(t, "comment on the issue", apitest.PostMentionedComment(t, dispatch, issue.Key, map[string]any{"body": text}), http.StatusCreated)
	var event int64
	testwait.Until(t, "the outbox to publish the comment", func() (string, bool) {
		var published bool
		err := database.Pool.QueryRow(t.Context(), `
			select id, published_at is not null from events where issue_key = $1 and type = $2
		`, issue.Key, comments).Scan(&event, &published)
		return fmt.Sprintf("event %d published %t (%v)", event, published, err), err == nil && published
	})

	for id, session := range followers {
		frames := session.Heard(t, []string{text})[text]
		if len(frames) != 1 || frames[0].Envelope.Topic != canonical {
			t.Errorf("%s heard %+v, want the comment once on %s", id, frames, canonical)
		}
	}

	consumer, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
	if err != nil {
		t.Fatalf("read what the durable holds: %v", err)
	}
	sub, err := client.JS().PullSubscribe(everyIssue, "", natsgo.Bind(testnatsstream.NotificationsStream, durable))
	if err != nil {
		t.Fatalf("bind to the durable: %v", err)
	}
	messages, err := sub.Fetch(int(consumer.NumPending), natsgo.Context(testwait.Context(t)))
	if err != nil || len(messages) != int(consumer.NumPending) {
		t.Fatalf("the durable gave %d of %d issue events: %v", len(messages), consumer.NumPending, err)
	}
	var subjects []string
	for _, message := range messages {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the event on %s: %v", message.Subject, err)
		}
		if key, legacy, ok := contracts.IssueEventKey(message.Subject); !ok || legacy || key != issue.Key {
			t.Errorf("%s reads as an event of %q (old name %t, known %t), want %s under its project's name", message.Subject, key, legacy, ok, issue.Key)
		}
		if item.SourceEventID == fmt.Sprint(event) {
			subjects = append(subjects, message.Subject)
		}
	}
	if !slices.Equal(subjects, []string{canonical}) {
		t.Errorf("the stream holds the comment on %q, want once on %s", subjects, canonical)
	}
}
