//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// On a real nats-server holding the CI events stream as its topology row declares it, a
// workflow_job published directly on the CI lane is stored only under the webhook listener's two
// grants and Dispatch's. A listener's, a listener host's, an edge listener's and a host's shared
// user, which every session on the host holds, send the same publish and are refused it by name.
// The refused users publish first, each flushed before the next user publishes, so a stream that
// holds more than the three accepted messages fails the test before it waits for any refusal. The
// host's user, subscribed to notifications.> before the publishes, takes the webhook listener's
// next notification and none of the CI messages, and its own subscription to notifications.ci.>
// is refused by name.
func TestOnlyTheWebhookListenersAndDispatchsUsersPublishOnTheCILaneAndAHostSubscribesToNoneOfIt(t *testing.T) {
	t.Parallel()
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	edge, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	type user struct {
		role         string
		grant        natsgrant.Permissions
		stored       bool
		seed, public string
	}
	users := []*user{
		{role: "listener", grant: natsgrant.Listener("box-a")},
		{role: "listener host", grant: natsgrant.ListenerHost("box-b")},
		{role: "edge listener", grant: edge},
		{role: "host", grant: natsgrant.Host("box-c")},
		{role: "webhook listener", grant: natsgrant.WebhookListener("hook-a"), stored: true},
		{role: "webhook listener host", grant: natsgrant.WebhookListenerHost("hook-b"), stored: true},
		{role: "dispatch", grant: natsgrant.Dispatch("example-dispatch"), stored: true},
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
	config := ciEventsConfig(t)
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("make %s: %v", topology.CIEventsStream, err)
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

	var want []string
	for _, u := range users {
		body := `{"from":"` + u.role + `"}`
		if u.stored {
			want = append(want, body)
		}
		if err := conns[u.role].Publish(subject, []byte(body)); err != nil {
			t.Fatalf("%s: publish %s: %v", u.role, subject, err)
		}
		if err := conns[u.role].FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
	}
	held := testwait.Until(t, "the CI events stream to hold the webhook listeners' and Dispatch's messages", func() ([]string, bool) {
		info, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			return nil, false
		}
		var held []string
		for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
			msg, err := js.GetMsg(topology.CIEventsStream, seq)
			if err != nil {
				return nil, false
			}
			held = append(held, string(msg.Data))
		}
		for _, body := range want {
			if !slices.Contains(held, body) {
				return held, false
			}
		}
		return held, true
	})
	slices.Sort(held)
	sorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(held, sorted) {
		t.Fatalf("the CI events stream holds %q, want only the accepted users' %q", held, sorted)
	}
	for _, u := range users {
		if u.stored {
			continue
		}
		for {
			err := testwait.Receive(t, u.role+"'s refusal of "+subject, refusals[u.role])
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				break
			}
			t.Logf("%s: another asynchronous error: %v", u.role, err)
		}
	}

	// The server queues each delivery to the host in the order the publishes reached it, so a CI
	// message handed to the host would arrive before this notification.
	agent := "notifications.agent.ses_ci_lane"
	if err := conns["webhook listener"].Publish(agent, []byte(`{"from":"webhook listener"}`)); err != nil {
		t.Fatalf("webhook listener: publish %s: %v", agent, err)
	}
	taken, err := notifications.NextMsgWithContext(testnats.Context(t))
	if err != nil || taken.Subject != agent {
		t.Fatalf("the host's notifications.> subscription took %v (%v) first, want %s and no CI message before it", taken, err, agent)
	}
	// Last: without the deny no refusal comes and this wait runs to the test's bound, so the
	// checks above fail first.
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
		t.Logf("host: another asynchronous error: %v", err)
	}
}

// ciEventsConfig is the CI events stream as its row of topology.Declared() declares it, on one
// replica and with a byte limit of 1 MiB, which a single test server takes.
func ciEventsConfig(t *testing.T) natsgo.StreamConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			return config
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", topology.CIEventsStream)
	return natsgo.StreamConfig{}
}

// On a real nats-server with no CI events stream, the webhook listener's user reads that the
// stream is absent and creates it from its topology row, and the webhook listener host's user
// reads it and sends the same create, which the server answers with the stream it holds, as the
// listener's start does. Each then raises the stream's byte limit with an update, which the server
// applies, as the listener's start raises a held stream to its row, and each is refused the update
// of the CI revisions stream, another stream of the table, by name. A listener's user, the
// control, is refused the CI events stream's info and create by name. Each request waits for its
// answer or its refusal, whichever the server sends, so a grant that lacks a call fails at the
// refusal.
func TestTheWebhookListenersUsersCreateAndRaiseTheCIEventsStreamAlone(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	type user struct {
		role         string
		grant        natsgrant.Permissions
		seed, public string
	}
	users := []*user{
		{role: "webhook listener", grant: natsgrant.WebhookListener("hook-a")},
		{role: "webhook listener host", grant: natsgrant.WebhookListenerHost("hook-b")},
		{role: "listener", grant: natsgrant.Listener("box-a")},
	}
	var granted []testnats.GrantedUser
	for _, u := range users {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	held := ciEventsConfig(t)
	refused := func(role string, refusals <-chan error, subject string) {
		t.Helper()
		for {
			err := testwait.Receive(t, role+"'s refusal of "+subject, refusals)
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		}
	}
	for i, u := range users[:2] {
		conn, refusals := streamNamesConnection(t, server.URL(), u.seed, u.role)
		info := ciEventsAPI(t, u.role, conn, refusals, "$JS.API.STREAM.INFO."+stream, nil)
		if i == 0 && (info.Error == nil || info.Error.ErrorCode != natsgo.JSErrCodeStreamNotFound) {
			t.Fatalf("%s: the info of the absent %s answered %+v, want the stream-not-found error", u.role, stream, info.Error)
		}
		if i == 1 && info.Error != nil {
			t.Fatalf("%s: the info of %s answered %+v", u.role, stream, info.Error)
		}
		create, err := json.Marshal(held)
		if err != nil {
			t.Fatal(err)
		}
		if made := ciEventsAPI(t, u.role, conn, refusals, "$JS.API.STREAM.CREATE."+stream, create); made.Error != nil {
			t.Fatalf("%s: the create of %s answered %+v", u.role, stream, made.Error)
		}
		raise := held
		raise.MaxBytes += 1 << 20
		body, err := json.Marshal(raise)
		if err != nil {
			t.Fatal(err)
		}
		if raised := ciEventsAPI(t, u.role, conn, refusals, "$JS.API.STREAM.UPDATE."+stream, body); raised.Error != nil {
			t.Fatalf("%s: the raise of %s answered %+v", u.role, stream, raised.Error)
		}
		held = raise
		other := "$JS.API.STREAM.UPDATE." + topology.CIRevisionsStream
		if answer, _ := ciEventsCall(t, u.role, conn, refusals, other, body); answer != nil {
			t.Fatalf("%s: the server answered %s (%+v), want it refused by name", u.role, other, answer.Error)
		}
	}
	listener := users[2]
	conn, refusals := streamNamesConnection(t, server.URL(), listener.seed, listener.role)
	for _, subject := range []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream} {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("%s: publish %s: %v", listener.role, subject, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", listener.role, err)
		}
		refused(listener.role, refusals, subject)
	}
}

// ciEventsAnswer is the part of a JetStream API answer ciEventsAPI reads.
type ciEventsAnswer struct {
	Type  string           `json:"type"`
	Error *natsgo.APIError `json:"error"`
}

// ciEventsAPI sends request on the JetStream API subject as role's connection conn and returns
// the server's answer. A permissions violation naming subject on refusals fails the test at once,
// rather than at the end of a wait for an answer that never comes.
func ciEventsAPI(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, subject string, request []byte) ciEventsAnswer {
	t.Helper()
	answer, refusal := ciEventsCall(t, role, conn, refusals, subject, request)
	if answer == nil {
		t.Fatalf("%s: the server refused %s: %v", role, subject, refusal)
	}
	return *answer
}

// ciEventsCall sends request on the JetStream API subject as role's connection conn and returns
// the server's answer, or no answer and the permissions violation naming subject that refusals
// carries where the server refused it. The server sends one or the other at once, so neither
// outcome waits for the test's deadline.
func ciEventsCall(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, subject string, request []byte) (*ciEventsAnswer, error) {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	reply := natsgo.NewInbox()
	sub, err := conn.ChanSubscribe(reply, answers)
	if err != nil {
		t.Fatalf("%s: subscribe its reply inbox: %v", role, err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("%s: flush: %v", role, err)
	}
	if err := conn.PublishRequest(subject, reply, request); err != nil {
		t.Fatalf("%s: request %s: %v", role, subject, err)
	}
	for {
		select {
		case msg := <-answers:
			var answer ciEventsAnswer
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				t.Fatalf("%s: decode the answer to %s %q: %v", role, subject, msg.Data, err)
			}
			return &answer, nil
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+subject+`"`) {
				return nil, err
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		case <-ctx.Done():
			t.Fatalf("%s: %s drew neither an answer nor a refusal: %v", role, subject, ctx.Err())
		}
	}
}
