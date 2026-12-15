//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Both evidence readers make their calls on their own reply prefixes, under their real grants, on
// a copy of the declared row. Host subscribes _INBOX.> as a shared host user does, and receives
// none of those replies or watch deliveries. Host, Listener and Dispatch are refused the calls the
// readers' table gives them none of, each on a connection of its own, so an expected refusal
// cannot stand in for a refused allowed call. A read that the webhook listener's grant makes on
// nats.go's default inbox reaches Host, which shows the observer would see a leaked answer.
func TestTheEvidenceReadersMakeTheirCallsAndAnInboxHolderReceivesNone(t *testing.T) {
	t.Parallel()
	ctx := testnats.Context(t)
	webhookSeed, webhookPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	hostSeed, hostPublic := testnats.User(t)
	listenerSeed, listenerPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: webhookPublic, Grant: streamNamesServerGrant(natsgrant.WebhookListener("example-hub"))},
		testnats.GrantedUser{Public: dispatchPublic, Grant: streamNamesServerGrant(natsgrant.Dispatch("example-dispatch"))},
		testnats.GrantedUser{Public: hostPublic, Grant: streamNamesServerGrant(natsgrant.Host("example-host-a"))},
		testnats.GrantedUser{Public: listenerPublic, Grant: streamNamesServerGrant(natsgrant.Listener("example-host-a"))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	var config natsgo.StreamConfig
	for _, row := range topology.Declared() {
		if row.Name() == "KV_envoy_ci_evidence" {
			config = row.Config()
		}
	}
	require.Equal(t, "KV_envoy_ci_evidence", config.Name)
	config.Replicas, config.MaxBytes = 1, 64<<20
	_, err = adminJS.AddStream(&config)
	require.NoError(t, err)

	host, hostErrors := streamNamesConnection(t, server.URL(), hostSeed, "inbox observer")
	observed := make(chan *natsgo.Msg, 128)
	_, err = host.ChanSubscribe("_INBOX.>", observed)
	require.NoError(t, err)
	require.NoError(t, host.FlushWithContext(ctx))

	watched := []byte("private evidence delivered to the ordered watcher")
	for _, reader := range []struct {
		name, seed, prefix string
		watch              bool
	}{
		{"webhook", webhookSeed, natsgrant.ListenerCIEvidenceInbox, true},
		{"dispatch", dispatchSeed, natsgrant.DispatchCIEvidenceInbox, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			conn, violations := evidenceReaderConnection(t, server.URL(), reader.seed, reader.prefix)
			js, err := jetstream.New(conn)
			require.NoError(t, err)
			kv, err := js.KeyValue(evidenceCallContext(t, ctx), "envoy_ci_evidence")
			evidenceAllowed(t, err, violations, "stream info on the reader's private prefix")
			key, value := reader.name, []byte("private evidence from "+reader.name)
			revision, err := kv.Create(evidenceCallContext(t, ctx), key, value)
			evidenceAllowed(t, err, violations, "key write with a publish acknowledgement")
			require.Positive(t, revision)
			message, err := conn.RequestWithContext(evidenceCallContext(t, ctx), "$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence",
				[]byte(`{"last_by_subj":"$KV.envoy_ci_evidence.`+key+`"}`))
			evidenceAllowed(t, err, violations, "leader read, not a direct get")
			require.Equal(t, value, evidenceLeaderRead(t, message.Data, key))
			if reader.watch {
				// A refused direct get still ends in ErrKeyExists, at the call's deadline; the
				// refusal check below names it.
				_, err = kv.Create(evidenceCallContext(t, ctx), key, []byte("must not replace the evidence"))
				require.ErrorIs(t, err, jetstream.ErrKeyExists, "duplicate Create's direct-get fallback")
				watcher, err := kv.Watch(evidenceCallContext(t, ctx), key, jetstream.UpdatesOnly())
				evidenceAllowed(t, err, violations, "the webhook's ordered watcher")
				_, err = kv.Put(evidenceCallContext(t, ctx), key, watched)
				evidenceAllowed(t, err, violations, "a key write the watcher receives")
				entry := testwait.Receive(t, "an ordered evidence-watch delivery", watcher.Updates())
				require.NotNil(t, entry)
				require.Equal(t, watched, entry.Value())
				evidenceAllowed(t, watcher.Stop(), violations, "the watcher's consumer delete")
			}
			// nats.go hands errors on in the order the server sent them, so the first refusal this
			// connection reports is this one only if every call above was allowed.
			evidenceRefusedPublish(t, conn, violations, "$JS.API.STREAM.PURGE.KV_envoy_ci_evidence")
		})
	}

	// The leak check runs before the refusal probes: a prefix that Host's _INBOX.> also admits
	// would let Host subscribe it with no refusal, and that probe is not what names the leak.
	control, controlErrors := streamNamesConnection(t, server.URL(), webhookSeed, "shared-inbox control")
	message, err := control.RequestWithContext(evidenceCallContext(t, ctx), "$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence",
		[]byte(`{"last_by_subj":"$KV.envoy_ci_evidence.webhook"}`))
	require.NoError(t, err)
	require.Equal(t, watched, evidenceLeaderRead(t, message.Data, "webhook"))
	// The server delivers to the observer in the order it routed messages, so a leaked private
	// answer would arrive before this control's copy.
	shared := testwait.Receive(t, "the Host observer's copy of the shared-inbox read", observed)
	require.True(t, strings.HasPrefix(shared.Subject, "_INBOX."), "Host received %s", shared.Subject)
	require.Equal(t, message.Data, shared.Data, "Host received a message before the shared-inbox control")
	require.Empty(t, observed)
	select {
	case err := <-hostErrors:
		t.Fatalf("the Host observer's connection reported %v", err)
	case err := <-controlErrors:
		t.Fatalf("the shared-inbox control's connection reported %v", err)
	default:
	}

	for _, reader := range []struct{ name, seed string }{{"host", hostSeed}, {"plain listener", listenerSeed}} {
		t.Run(reader.name+" is refused", func(t *testing.T) {
			conn, violations := streamNamesConnection(t, server.URL(), reader.seed, reader.name+" denied probes")
			for _, subject := range []string{
				"$KV.envoy_ci_evidence.probe",
				"$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence",
				"$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.webhook",
				"$JS.API.CONSUMER.CREATE.KV_envoy_ci_evidence.probe.$KV.envoy_ci_evidence.>",
			} {
				evidenceRefusedPublish(t, conn, violations, subject)
			}
			for _, prefix := range []string{natsgrant.ListenerCIEvidenceInbox, natsgrant.DispatchCIEvidenceInbox} {
				sub, err := conn.SubscribeSync(prefix + ".>")
				require.NoError(t, err)
				evidenceRefusal(t, violations, "Subscription to", prefix+".>")
				require.NoError(t, sub.Unsubscribe())
			}
		})
	}
	t.Run("Dispatch's watcher and direct get are refused", func(t *testing.T) {
		conn, violations := evidenceReaderConnection(t, server.URL(), dispatchSeed, natsgrant.DispatchCIEvidenceInbox)
		js, err := jetstream.New(conn)
		require.NoError(t, err)
		kv, err := js.KeyValue(evidenceCallContext(t, ctx), "envoy_ci_evidence")
		require.NoError(t, err)
		for _, probe := range []struct {
			name, subject string
			call          func(context.Context) error
		}{
			{"direct get", `"$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.webhook"`, func(ctx context.Context) error {
				_, err := kv.Get(ctx, "webhook")
				return err
			}},
			{"ordered watch", `"$JS.API.CONSUMER.CREATE.KV_envoy_ci_evidence.`, func(ctx context.Context) error {
				watcher, err := kv.Watch(ctx, "webhook")
				if watcher != nil {
					_ = watcher.Stop()
				}
				return err
			}},
		} {
			t.Run(probe.name, func(t *testing.T) {
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- probe.call(callCtx) }()
				evidenceViolation(t, violations, "Publish to "+probe.subject)
				cancel()
				require.Error(t, testwait.Receive(t, "the refused evidence call to return", result))
			})
		}
	})
}

func evidenceLeaderRead(t *testing.T, data []byte, key string) []byte {
	t.Helper()
	var answer struct {
		Error   *natsgo.APIError `json:"error"`
		Message struct {
			Subject string `json:"subject"`
			Data    []byte `json:"data"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal(data, &answer), "%s", data)
	require.Nil(t, answer.Error)
	require.Equal(t, "$KV.envoy_ci_evidence."+key, answer.Message.Subject)
	return answer.Message.Data
}

func evidenceReaderConnection(t *testing.T, uri, seed, prefix string) (*natsgo.Conn, <-chan error) {
	t.Helper()
	violations := make(chan error, 32)
	conn, err := testnats.AwaitConnectSeed(t, uri, seed,
		natsgo.Name(t.Name()), natsgo.CustomInboxPrefix(prefix),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { violations <- err }),
	)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, violations
}

func evidenceRefusedPublish(t *testing.T, conn *natsgo.Conn, violations <-chan error, subject string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, []byte("{}")))
	evidenceRefusal(t, violations, "Publish to", subject)
}

func evidenceRefusal(t *testing.T, violations <-chan error, operation, subject string) {
	t.Helper()
	evidenceViolation(t, violations, operation+" "+strconv.Quote(subject))
}

// evidenceCallWait bounds each evidence call and each wait for a refusal. A call that the grant
// allows by mistake draws no refusal, so its wait fails at this bound, naming the call, and not at
// the test binary's deadline.
const evidenceCallWait = 10 * time.Second

// evidenceViolation waits for the connection's next permission violation and requires it to name
// refused, which is the operation and the subject as the server quotes them.
func evidenceViolation(t *testing.T, violations <-chan error, refused string) {
	t.Helper()
	refusal, came := testwait.Within(violations, evidenceCallWait)
	if !came {
		t.Fatalf("the server refused nothing in %s, where the grant must refuse %s", evidenceCallWait, refused)
	}
	require.True(t, errors.Is(refusal, natsgo.ErrPermissionViolation), "%v", refusal)
	require.Contains(t, refusal.Error(), refused)
}

func evidenceCallContext(t *testing.T, parent context.Context) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, evidenceCallWait)
	t.Cleanup(cancel)
	return ctx
}

// evidenceAllowed fails the test when err is set, naming each refusal the connection reported by
// then: a refused request ends at its deadline with no reason of its own.
func evidenceAllowed(t *testing.T, err error, violations <-chan error, what string) {
	t.Helper()
	if err == nil {
		return
	}
	var refusals []string
	for len(violations) > 0 {
		refusals = append(refusals, (<-violations).Error())
	}
	t.Fatalf("%s: %v; the server's refusals: %q", what, err, refusals)
}
