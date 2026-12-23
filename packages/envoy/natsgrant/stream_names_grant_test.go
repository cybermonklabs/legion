//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// The grant natsgrant.Listener renders now, not the saved listener-grant fixture, lets its user
// publish $JS.API.STREAM.NAMES to the embedded server's JetStream API and read back the stream
// names filtered by the interest bucket's subjects, which list that bucket's own stream alone,
// while a Session grant's publish to it is refused. The session sends with Publish rather than
// Request: a Session grant holds no reply-inbox subscription, so a request's refused inbox
// subscription would not show that the STREAM.NAMES publish itself was refused.
func TestAListenerGrantReadsTheAssignedStreamNamesButASessionGrantIsRefused(t *testing.T) {
	t.Parallel()

	listenerSeed, listenerPublic := testnkeys.User(t)
	sessionSeed, sessionPublic := testnkeys.User(t)
	sessionGrant, err := natsgrant.Session("stream-names-session")
	if err != nil {
		t.Fatalf("build the session-only grant: %v", err)
	}
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerPublic, Grant: streamNamesServerGrant(natsgrant.Listener("stream-names-machine"))},
		testnats.GrantedUser{Public: sessionPublic, Grant: streamNamesServerGrant(sessionGrant)},
	)

	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the fixture administrator's JetStream client: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create the real listener bucket: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: "PROOF_NAMES_DECOY", Subjects: []string{"proof.names.decoy.>"}, Storage: natsgo.MemoryStorage,
	}); err != nil {
		t.Fatalf("create a stream the assignment filter must exclude: %v", err)
	}
	request, err := json.Marshal(struct {
		Subject string `json:"subject"`
	}{Subject: "$KV." + bus.InterestBucket + ".>"})
	if err != nil {
		t.Fatalf("encode the production-shaped stream-name filter: %v", err)
	}

	const api = "$JS.API.STREAM.NAMES"
	session, sessionErrors := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	if err := session.Publish(api, request); err != nil {
		t.Fatalf("send the session-only user's STREAM.NAMES publish: %v", err)
	}
	refusal := testwait.Receive(t, "the server to refuse the session-only STREAM.NAMES publish", sessionErrors)
	if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), `Publish to "`+api+`"`) {
		t.Fatalf("session-only authorization assertion: got %v, want a publish permissions violation naming %s", refusal, api)
	}

	listener, listenerErrors := streamNamesConnection(t, server.URL(), listenerSeed, "listener")
	answers := make(chan *natsgo.Msg, 1)
	reply := natsgo.NewInbox()
	sub, err := listener.ChanSubscribe(reply, answers)
	if err != nil {
		t.Fatalf("subscribe the listener's granted reply inbox: %v", err)
	}
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe the listener's reply inbox: %v", err)
		}
	}()
	ctx := testnats.Context(t)
	if err := listener.FlushWithContext(ctx); err != nil {
		t.Fatalf("install the listener's reply-inbox subscription: %v", err)
	}
	if err := listener.PublishRequest(api, reply, request); err != nil {
		t.Fatalf("send the listener's STREAM.NAMES request: %v", err)
	}
	var message *natsgo.Msg
	select {
	case message = <-answers:
	case err := <-listenerErrors:
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+api+`"`) {
			t.Fatalf("listener authorization assertion: real Listener grant refused $JS.API.STREAM.NAMES: %v", err)
		}
		t.Fatalf("listener STREAM.NAMES returned an unrelated asynchronous error: %v", err)
	case <-ctx.Done():
		t.Fatalf("listener STREAM.NAMES returned neither its assignment result nor a server authorization refusal: %v", ctx.Err())
	}

	var answer struct {
		Type    string           `json:"type"`
		Error   *natsgo.APIError `json:"error"`
		Total   int              `json:"total"`
		Streams []string         `json:"streams"`
	}
	if err := json.Unmarshal(message.Data, &answer); err != nil {
		t.Fatalf("decode the server's STREAM.NAMES answer %q: %v", message.Data, err)
	}
	want := []string{"KV_" + bus.InterestBucket}
	if answer.Type != "io.nats.jetstream.api.v1.stream_names_response" || answer.Error != nil || answer.Total != 1 || !slices.Equal(answer.Streams, want) {
		t.Fatalf("listener STREAM.NAMES assignment assertion: got %s, want the real server's successful filtered names response with total=1 and streams=%q (not PROOF_NAMES_DECOY)", message.Data, want)
	}
}

// streamNamesServerGrant is grant in the server-authorization shape testnats.StartGranted takes.
// It keeps all four lists, queue-scoped subscribes and deny entries included, so neither user is
// granted more than natsgrant renders.
func streamNamesServerGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// streamNamesConnection connects to uri as the nkey user seed signs for, named after the test and
// role, and returns the connection with the channel its asynchronous errors, a permissions
// violation among them, arrive on.
func streamNamesConnection(t *testing.T, uri, seed, role string, opts ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 8)
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append(opts,
		natsgo.Name(t.Name()+"/"+role),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }),
	)...)
	if err != nil {
		t.Fatalf("connect the %s as its ephemeral granted nkey user: %v", role, err)
	}
	t.Cleanup(conn.Close)
	return conn, errs
}
