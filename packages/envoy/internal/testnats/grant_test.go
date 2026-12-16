package testnats

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheGrantFixturesNameTheMachine(t *testing.T) {
	t.Parallel()
	for name, grant := range map[string]Grant{
		"listener": ListenerGrant(t, "box-a"), "host": HostGrant(t, "box-a"), "webhook listener": WebhookListenerGrant(t, "box-a"),
	} {
		for _, want := range []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-box-a",
			"$KV.envoy_listener.lease.listener-box-a",
		} {
			if !slices.Contains(grant.Publish.Allow, want) {
				t.Errorf("the %s grant does not allow publishing to %s: %q", name, want, grant.Publish.Allow)
			}
		}
		if !slices.Contains(grant.Subscribe.Allow, "notifications.role.> envoy-listener-box-a") {
			t.Errorf("the %s grant does not allow the machine's role-lane queue: %q", name, grant.Subscribe.Allow)
		}
		for _, subject := range slices.Concat(grant.Publish.Allow, grant.Subscribe.Allow) {
			if strings.Contains(subject, MachinePlaceholder) {
				t.Errorf("the %s grant still names the placeholder: %q", name, subject)
			}
		}
	}
	if host := HostGrant(t, "box-a"); !slices.Contains(host.Subscribe.Allow, "notifications.>") {
		t.Errorf("the host grant does not allow the sessions' subscription to every topic: %q", host.Subscribe.Allow)
	}
	webhook := WebhookListenerGrant(t, "box-a")
	if !slices.Contains(webhook.Publish.Allow, "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS") {
		t.Errorf("the webhook listener grant does not allow the read of the CI events stream its CI publish makes after no stream answered: %q", webhook.Publish.Allow)
	}
	if !slices.Contains(webhook.Publish.Allow, "$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS") {
		t.Errorf("the webhook listener grant does not allow the read of the record a CI publish's duplicate answer names: %q", webhook.Publish.Allow)
	}
}

// authErrorEvent is the subject on which nats-server publishes, into a refused client's account,
// the event of each refusal of that client's credential (nats-server v2.15.1 server/events.go:65,
// sent from server/auth.go:702).
const authErrorEvent = "$SYS.ACCOUNT.CLIENT.AUTH.ERR"

// authErrorClientName reads, from the data of the server's authErrorEvent for a refusal, the name
// the refused client gave its connect (client.name). The server leaves the key out for a client
// that gave no name, as StartGranted's awaitAuth gives none, and that event reads as the empty
// string.
func authErrorClientName(data []byte) (string, error) {
	var event struct {
		Client struct {
			Name string `json:"name"`
		} `json:"client"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return "", err
	}
	return event.Client.Name, nil
}

// A granted user may publish what its grant allows and is refused anything else, while the admin
// publishes anything; a client with no credential is refused, and the server publishes the event
// of that refusal into the account, where the admin's subscription to every subject reads it.
//
// The server queues that event and its own goroutine publishes it later (sendInternalAccountSysMsg,
// server/events.go:737-751), so it can reach the admin after any publish the row makes next. The
// admin therefore subscribes before the refused connect and reads the refusal's own event, the one
// that carries the refused client's name, before the user publishes. Each refusal's event is
// published in the order of the refusals, so an event read before it with no such name is an
// earlier refusal's: StartGranted's own wait for the server to refuse a client with no credential
// (awaitAuth) makes one.
//
// The admin and granted-user connects retry their own timeouts (AwaitConnectSeed), since they
// set up the row. The named refusal makes one ConnectSeed attempt, bounded by the test's wait,
// so the event identifies that attempt.
func TestAGrantedServerHoldsEachUserToItsGrant(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	granted := StartGranted(t, GrantedUser{Public: public, Grant: Grant{
		Publish:   GrantRules{Allow: []string{"allowed.>"}},
		Subscribe: GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	if strings.Contains(granted.URL(), "@") {
		t.Fatalf("the server's URL %s names a user", granted.URL())
	}

	// The admin's credential is in its URL, so the connect presents no seed of its own.
	admin, err := AwaitConnectSeed(t, granted.AdminURL, "")
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	watch, err := admin.SubscribeSync(">")
	if err != nil {
		t.Fatalf("the admin's subscription: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the admin: %v", err)
	}

	const refusedName = "the client with no credential"
	if _, err := ConnectSeed(t, granted.URL(), "", natsgo.Name(refusedName)); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("a client with no credential: %v, want refused", err)
	}
	for {
		msg, err := watch.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the admin's read of the server's event for the refused client: %v", err)
		}
		if msg.Subject != authErrorEvent {
			t.Fatalf("the admin received %s before the server's %s for the refused client", msg.Subject, authErrorEvent)
		}
		name, err := authErrorClientName(msg.Data)
		if err != nil {
			t.Fatalf("the server's %s: %v: %s", authErrorEvent, err, msg.Data)
		}
		if name == refusedName {
			break
		}
	}

	errs := make(chan error, 4)
	user, err := AwaitConnectSeed(t, granted.URL(), seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(user.Close)

	for _, subject := range []string{"allowed.one", "refused.one"} {
		if err := user.Publish(subject, nil); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	if err := user.Flush(); err != nil {
		t.Fatalf("flush the user: %v", err)
	}
	err = testwait.Receive(t, "the server to refuse the publish outside the grant", errs)
	if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Publish to "refused.one"`) {
		t.Fatalf("the server's answer to the refused publish: %v", err)
	}
	if err := admin.Publish("refused.admin", nil); err != nil {
		t.Fatalf("the admin's publish: %v", err)
	}
	var got []string
	for range 2 {
		msg, err := watch.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the admin received %q, then: %v", got, err)
		}
		got = append(got, msg.Subject)
	}
	if want := []string{"allowed.one", "refused.admin"}; !slices.Equal(got, want) {
		t.Fatalf("the admin received %q, want %q", got, want)
	}
}

// The fixtures in testdata/ are nats-server v2.15.1 authErrorEvent data captured from refused
// connects with no credential to a granted server, one by a client that gave a name and one by a
// client that gave none. TestAGrantedServerHoldsEachUserToItsGrant's wait reads both kinds: it
// identifies its own refused client by that client's exact name, and an unnamed event, such as
// the one StartGranted's awaitAuth makes, must decode without error for the wait to skip it.
func TestTheCapturedAuthErrorEventsNameTheirRefusedClient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fixture string
		name    string
	}{
		{fixture: "auth-err-named.json", name: "fixture-named"},
		{fixture: "auth-err-unnamed.json", name: ""},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join("testdata", row.fixture))
			if err != nil {
				t.Fatalf("read the captured event: %v", err)
			}
			name, err := authErrorClientName(data)
			if err != nil {
				t.Fatalf("the captured %s: %v", authErrorEvent, err)
			}
			if name != row.name {
				t.Fatalf("the captured %s names the client %q, want %q", authErrorEvent, name, row.name)
			}
		})
	}
}
