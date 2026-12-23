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

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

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

func staticIdentity(t *testing.T, name, inbox string, grant natsgrant.Permissions) isolationStatic {
	t.Helper()
	seed, public := testnats.User(t)
	return isolationStatic{name: name, seed: seed, inbox: inbox,
		user: testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe}}
}

type isolationHub struct {
	*hub
	adminConn *nats.Conn
	adminUser isolationStatic
}

func isolationBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: testcheckout.In(t, "../.."), Target: "./internal/testnats/cmd/calloutd"})
}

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

func (h *isolationHub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	require.NoError(t, err)
	h.settle(t, stores)
	return changes
}

func (h *isolationHub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumerCopies(store, consumer))
		}
	}
}

func isolationJetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

func isolationErrors() (chan error, nats.Option) {
	errs := make(chan error, 32)
	return errs, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })
}

func connectIsolationStatic(t *testing.T, url string, identity isolationStatic) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, identity.seed, nats.Name(t.Name()+"/"+identity.name),
		nats.CustomInboxPrefix(identity.inbox), handler)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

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
	default:
		t.Fatalf("no service entry and reply inbox for kind %q", kind)
	}
	account := "system:serviceaccount:envoy:isolation-" + string(kind)
	entries, err := config.ParseNATSServices(fmt.Sprintf("%s/%s/*=%s", kind, machine, account), boot.Settings{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	return isolationService{entry: entries[0], token: "test-token-" + string(kind), inbox: inbox}
}

// Applying as the topology service creates every declared store and durable. Removing only
// clickhouse-ci's create permission from a copy of the grant makes Apply fail at that publish.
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
		{Stream: "KV_envoy_private_projects"},
		{Stream: topology.CIEventsStream},
		{Stream: topology.CIEventsStream, Consumer: topology.ClickHouseCIDurable},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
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
