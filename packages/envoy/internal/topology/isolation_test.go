//go:build unix

package topology_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	start := testnats.LargeFileStoreLimit.StartClusterWithCallout
	if runtime.GOOS == "linux" {
		start = testnats.LargeFileStoreLimit.StartClusterWithCalloutOnMemoryFilesystem
	}
	cluster := start(t, 3, keys, users...)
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
		if store.Unresolved() {
			continue
		}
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

// Applying as the topology service, under the hold before its stack's cut as the topology Job does,
// creates every declared store and durable but the buckets a listener copies, which the operator
// makes before it and the grant holds no create of. Removing only clickhouse-ci's create permission
// from a copy of the grant makes Apply fail at that publish.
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
	for _, store := range topology.Declared() {
		if store.Copied {
			config := store.CreateConfig().StreamConfig
			_, err := h.admin.AddStream(&config, nats.Context(testwait.Context(t)))
			require.NoError(t, err)
		}
	}
	changes, err := reconcile.Apply(testwait.Context(t), conn, topology.Declared(), reconcile.Options{Hold: true, BeforeCut: true})
	require.NoError(t, err)
	var made []reconcile.Change
	var unresolved, owed []string
	for _, store := range topology.Declared() {
		if store.Copied {
			continue
		}
		if store.Unresolved() {
			unresolved = append(unresolved, store.Name())
			continue
		}
		made = append(made, reconcile.Change{Stream: store.Name()})
		for _, consumer := range store.Consumers {
			made = append(made, reconcile.Change{Stream: store.Name(), Consumer: consumer.Config.Durable})
		}
	}
	changes = slices.DeleteFunc(changes, func(c reconcile.Change) bool {
		if c.Owed != "" && c.Field == "" {
			owed = append(owed, c.Stream)
		}
		return c.Owed != ""
	})
	require.Equal(t, made, changes)
	require.Equal(t, unresolved, owed)
	h.settle(t, topology.Declared())
	differences, err := reconcile.Check(testwait.Context(t), conn, topology.Declared(), nil)
	require.NoError(t, err)
	for _, difference := range differences {
		require.NotEmpty(t, difference.Owed, "Check returned %v, which no input or held step owes", difference)
	}

	require.NoError(t, h.admin.DeleteConsumer(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t))))
	h.cluster.AwaitMetaApplied(t)
	limited, errs := connectIsolationStatic(t, h.cluster.Servers[0].URL(), control)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := reconcile.Apply(ctx, limited, topology.Declared(), reconcile.Options{})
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

func requirePublishRefusal(t *testing.T, err error, subject string) {
	t.Helper()
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.Contains(t, err.Error(), `Permissions Violation for Publish to "`+subject+`"`)
}
