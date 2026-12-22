//go:build unix

package topology_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

// TestMain gives cmdtest ownership of the calloutd binary and its cleanup.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// isolationService is one listed service, with the token of its own test account and a reply
// prefix its grant subscribes.
type isolationService struct {
	entry config.NATSService
	token string
	inbox string
}

// isolationStatic is a static user's seed and its allow lists. StaticUser cannot render denies,
// so a static user holds a grant's allow lists alone.
type isolationStatic struct {
	name, seed, inbox string
	user              testnats.StaticUser
}

// staticIdentity makes an nkey user beside the callout with grant's allow lists.
func staticIdentity(t *testing.T, name, inbox string, grant natsgrant.Permissions) isolationStatic {
	t.Helper()
	seed, public := testnats.User(t)
	return isolationStatic{name: name, seed: seed, inbox: inbox,
		user: testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe}}
}

// isolationHub is a three-member hub whose service clients go through the real calloutd process.
// Its admin and the clients a test watches all connect to member zero, so a flush orders their
// observations on that server, not on another member's route.
type isolationHub struct {
	*hub
	adminConn *nats.Conn
	adminUser isolationStatic
}

// isolationBinary builds calloutd from the Envoy module's root, also under Bazel's runfiles.
func isolationBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: testcheckout.In(t, "../.."), Target: "./internal/testnats/cmd/calloutd"})
}

// startIsolationHub starts a hub of its own, writes calloutd's seeds and service tokens, and
// waits for its ready line. Every directory and process belongs to this test alone.
func startIsolationHub(t *testing.T, binary string, services []isolationService, static ...isolationStatic) *isolationHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	keysDir, tokensDir := t.TempDir(), t.TempDir()
	require.NoError(t, keys.WriteSeeds(keysDir))
	admin := staticIdentity(t, "admin", natsgrant.ReplyRoot+".isolation-admin", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})
	users := []testnats.StaticUser{admin.user}
	for _, identity := range static {
		users = append(users, identity.user)
	}
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys, users...)
	var entries []string
	for _, service := range services {
		entries = append(entries, service.entry.Text)
		require.NoError(t, os.WriteFile(filepath.Join(tokensDir, service.entry.Account.Address), []byte(service.token+"\n"), 0o600))
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", cluster.Servers[0].URL(),
		"-services", strings.Join(entries, " "), "-service-tokens", tokensDir))
	process.WaitForOutput(t, "calloutd: ready")
	conn, _ := connectIsolationStatic(t, cluster.Servers[0].URL(), admin)
	js := isolationJetStream(t, conn)
	return &isolationHub{hub: &hub{cluster: cluster, js: js, api: conn, admin: js}, adminConn: conn, adminUser: admin}
}

// applied applies as the admin and waits for the declared copies through authorized clients.
// hub.applied's routing probe connects anonymously, which a callout hub intentionally refuses.
func (h *isolationHub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	require.NoError(t, err)
	h.settle(t, stores)
	return changes
}

// settle waits for each stream's and consumer's copies through the admin's authorized connection.
func (h *isolationHub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumerCopies(store, consumer))
		}
	}
}

// isolationJetStream opens the legacy API with the shared test deadline rather than its default.
func isolationJetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

// isolationErrors records the server's asynchronous errors without dropping one. Each identity
// sends one request at a time, so one refused publish has exactly one error to read.
func isolationErrors() (chan error, nats.Option) {
	errs := make(chan error, 32)
	return errs, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })
}

// connectIsolationStatic connects once as a static user, with the name and cleanup a test owns.
func connectIsolationStatic(t *testing.T, url string, identity isolationStatic) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, identity.seed, nats.Name(t.Name()+"/"+identity.name),
		nats.CustomInboxPrefix(identity.inbox), handler)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// connect connects as this listed service, using the CONNECT user its parsed entry asks for.
func (s isolationService) connect(t *testing.T, url string) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, "", nats.Name(t.Name()+"/"+string(s.entry.Kind)),
		nats.UserInfo(s.entry.User(), s.token), nats.CustomInboxPrefix(s.inbox), handler)
	require.NoError(t, err, "admit %s as CONNECT user %s", s.entry.Text, s.entry.User())
	t.Cleanup(conn.Close)
	return conn, errs
}

// serviceOfKind writes one widest valid entry of kind, and fails for a kind no test here lists.
// This switch supplies entry syntax and inboxes only; the grants themselves come from calloutd.
func serviceOfKind(t *testing.T, kind config.NATSServiceKind) isolationService {
	t.Helper()
	machine, inbox := "-", "_INBOX"
	switch kind {
	case config.NATSListener:
		machine = "isolation-" + string(kind)
	case config.NATSTopology:
		inbox = natsgrant.TopologyInbox
	case config.NATSConsumerAge:
		inbox = natsgrant.ConsumerAgeInbox
	case config.NATSCaptureRead:
		inbox = natsgrant.CaptureReadInbox
	case config.NATSOperator:
		inbox = natsgrant.OperatorInbox
	case config.NATSProbe:
		inbox = natsgrant.HoldProbe().Subscribe[0]
		reply = inbox
	default:
		t.Fatalf("no service entry and reply inbox for kind %q", kind)
	}
	account := "system:serviceaccount:envoy:isolation-" + string(kind)
	entries, err := config.ParseNATSServices(fmt.Sprintf("%s/%s/*=%s", kind, machine, account), boot.Settings{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	return isolationService{entry: entries[0], token: "test-token-" + string(kind), inbox: inbox}
}

// Applying as the listed topology service creates every store and the one declared durable,
// clickhouse-ci. Removing only clickhouse-ci's creates from a static copy of the grant stops the
// same Apply at that publish.
func TestApplyUnderTheTopologyGrantAloneSucceeds(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	service := serviceOfKind(t, config.NATSTopology)
	restricted := natsgrant.Topology()
	createPrefix := "$JS.API.CONSUMER.CREATE." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
	before := len(restricted.Publish)
	restricted.Publish = slices.DeleteFunc(restricted.Publish, func(subject string) bool {
		return subject == createPrefix || strings.HasPrefix(subject, createPrefix+".")
	})
	require.Equal(t, 2, before-len(restricted.Publish), "remove both declared consumer-create entries and no other call")
	control := staticIdentity(t, "topology-without-consumer-create", natsgrant.TopologyInbox, restricted)
	h := startIsolationHub(t, binary, []isolationService{service}, control)
	conn, _ := service.connect(t, h.cluster.Servers[0].URL())
	changes, err := reconcile.Apply(testwait.Context(t), conn, topology.Declared())
	require.NoError(t, err)
	require.Equal(t, []reconcile.Change{
		{Stream: "KV_" + topology.ListenerStateBucket},
		{Stream: topology.MeasureStream},
		{Stream: "KV_legion_tasks"},
		{Stream: topology.CIEventsStream},
		{Stream: topology.CIEventsStream, Consumer: topology.ClickHouseCIDurable},
	}, changes)
	h.settle(t, topology.Declared())
	differences, err := reconcile.Check(testwait.Context(t), conn, topology.Declared())
	require.NoError(t, err)
	require.Empty(t, differences)

	// Leave every stream in place and only the durable absent, so the control must reach its
	// consumer create rather than fail on a stream request or on an unreadable inbox.
	require.NoError(t, h.admin.DeleteConsumer(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t))))
	// The durable's leader answered the delete once it applied the removal; Apply's read of the
	// durable is Apply's own, which no member answers until the meta leader has applied it too.
	h.cluster.AwaitMetaApplied(t)
	limited, errs := connectIsolationStatic(t, h.cluster.Servers[0].URL(), control)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := reconcile.Apply(ctx, limited, topology.Declared())
		returned <- err
	}()
	create := createPrefix + "." + topology.CIEventsSubjects
	testwait.Until(t, "Apply's consumer-create permissions violation", func() (string, bool) {
		select {
		case err := <-errs:
			requirePublishRefusal(t, err, create)
			return err.Error(), true
		case err := <-returned:
			t.Fatalf("Apply without the durable's CONSUMER.CREATE returned before a permissions violation: %v", err)
		default:
		}
		return "Apply has not received its consumer-create refusal", false
	})
	cancel()
	require.Error(t, testwait.Receive(t, "the refused Apply to return", returned))
	_, err = h.admin.ConsumerInfo(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrConsumerNotFound)
}

// requirePublishRefusal accepts only nats-server's permission error for this exact publish.
func requirePublishRefusal(t *testing.T, err error, subject string) {
	t.Helper()
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.Contains(t, err.Error(), `Permissions Violation for Publish to "`+subject+`"`)
}

// sendIsolationRequest subscribes a reply subject under the connection's configured inbox prefix
// before publishing the request on subject.
func sendIsolationRequest(t *testing.T, conn *nats.Conn, subject string, body []byte) <-chan *nats.Msg {
	t.Helper()
	replies := make(chan *nats.Msg, 32)
	reply := conn.NewInbox()
	sub, err := conn.ChanSubscribe(reply, replies)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	require.NoError(t, conn.PublishRequest(subject, reply, body))
	return replies
}

// A listener's shared _INBOX subscription sees none of a pull answered under ReplyRoot, but it
// sees every CI event when the reader uses the shared _INBOX prefix instead.
func TestAPullOnItsOwnInboxReachesNoSharedInboxSubscriber(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	listener := serviceOfKind(t, config.NATSListener)
	h := startIsolationHub(t, binary, []isolationService{listener})
	h.applied(t, topology.Declared())
	observer, _ := listener.connect(t, h.cluster.Servers[0].URL())
	shared, err := observer.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, observer.FlushWithContext(testnats.Context(t)))
	subject := strings.TrimSuffix(topology.CIEventsSubjects, ">") + "example.widgets.workflow_job"
	pull := "$JS.API.CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
	for _, row := range []struct {
		name, prefix string
		shared       int
	}{
		{"own reply root", natsgrant.ReplyRoot + ".isolation-reader", 0},
		// CustomInboxPrefix takes no trailing dot; nats.go adds it before the inbox suffix.
		{"shared inbox control", "_INBOX", 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			readerUser := h.adminUser
			readerUser.inbox = row.prefix
			reader, _ := connectIsolationStatic(t, h.cluster.Servers[0].URL(), readerUser)
			for n := 1; n <= 10; n++ {
				_, err := h.admin.Publish(subject, fmt.Appendf(nil, "CI event %d", n), nats.Context(testwait.Context(t)))
				require.NoError(t, err)
			}
			replies := sendIsolationRequest(t, reader, pull, []byte(`{"batch":10}`))
			var received []string
			for range 10 {
				msg := testwait.Receive(t, "the reader's waiting pull of ten CI events", replies)
				require.Empty(t, msg.Header.Get("Status"), "%s", msg.Data)
				received = append(received, string(msg.Data))
				require.NoError(t, reader.Publish(msg.Reply, []byte("+ACK")))
			}
			want := make([]string, 10)
			for n := range 10 {
				want[n] = fmt.Sprintf("CI event %d", n+1)
			}
			require.ElementsMatch(t, want, received)
			testwait.Until(t, topology.ClickHouseCIDurable+" to hold no unacknowledged and no undelivered CI event", func() (string, bool) {
				info, err := h.admin.ConsumerInfo(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t)))
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("%d unacknowledged, %d undelivered", info.NumAckPending, info.NumPending),
					info.NumAckPending == 0 && info.NumPending == 0
			})
			// Each reply was already routed through member zero to the reader. This marker,
			// published afterwards on that same member, follows any copy to its shared subscriber.
			const marker = "_INBOX.isolation-marker"
			require.NoError(t, h.adminConn.Publish(marker, nil))
			var observed []string
			for {
				msg, err := shared.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				if msg.Subject == marker {
					break
				}
				observed = append(observed, string(msg.Data))
			}
			require.Len(t, observed, row.shared, "shared inbox subscriber received %v", observed)
			if row.shared != 0 {
				require.ElementsMatch(t, want, observed)
			}
		})
	}
}
