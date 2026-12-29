//go:build unix

package natsgrant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	waitingStream  = "KV_envoy_waiting_items"
	waitingItem    = "$KV.envoy_waiting_items.receiver.item"
	waitingRead    = "$JS.API.STREAM.MSG.GET." + waitingStream
	waitingAnswers = "_INBOX_envoy._waiting_items"
	waitingText    = "a private text"
)

type waitingHub struct {
	server *testnats.Granted
	seeds  map[string]string
	admin  natsgo.JetStreamContext
}

func newWaitingHub(t *testing.T, grants map[string]natsgrant.Permissions) waitingHub {
	t.Helper()
	hub := waitingHub{seeds: map[string]string{}}
	users := make([]testnats.GrantedUser, 0, len(grants))
	for name, grant := range grants {
		seed, public := testnats.User(t)
		hub.seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	hub.server = testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, hub.server.AdminURL)
	t.Cleanup(admin.Close)
	var err error
	hub.admin, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = hub.admin.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	declared := topology.Declared()
	row := slices.IndexFunc(declared, func(store topology.Store) bool { return store.Name() == waitingStream })
	require.GreaterOrEqual(t, row, 0, "the topology declares no %s", waitingStream)
	config := declared[row].Config()
	config.Replicas, config.Storage, config.MaxBytes = 1, natsgo.MemoryStorage, 1<<20
	_, err = hub.admin.AddStream(&config)
	require.NoError(t, err)
	_, err = hub.admin.Publish(waitingItem, []byte(waitingText))
	require.NoError(t, err)
	return hub
}

func (hub waitingHub) connect(t *testing.T, name string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, hub.server.URL(), hub.seeds[name], append(opts,
		natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))...)
	require.NoError(t, err, "connect as %s", name)
	t.Cleanup(conn.Close)
	return conn
}

func (hub waitingHub) requireItem(t *testing.T, text string) {
	t.Helper()
	held, err := hub.admin.GetLastMsg(waitingStream, waitingItem)
	require.NoError(t, err)
	require.Equal(t, text, string(held.Data), "the item that waits")
}

func requireAdmitted(t *testing.T, conn *natsgo.Conn, admitted bool, violation string, act func() error) {
	t.Helper()
	require.NoError(t, act())
	require.NoError(t, conn.Flush())
	err := conn.LastError()
	require.Equal(t, admitted, err == nil || !strings.Contains(err.Error(), "Permissions Violation for "+violation), "the server's last error is %v", err)
}

// One row for each user of the hub that natsgrant grants and each subject that reaches the waiting items, asked on a
// server that enforces the grants. Each request carries a body that its call refuses, so an admitted one changes nothing.
func TestEachUserReachesTheWaitingItemsAsItsRowSays(t *testing.T) {
	t.Parallel()
	const machine = "waiting-machine"
	grants, err := natsgrant.Grants("waiting-session", []string{machine}, []string{"PRIV"}, tableDaemonAccount, tableGeneration)
	require.NoError(t, err)
	hub := newWaitingHub(t, grants)

	listeners := []string{"Listener(" + machine + ")", "ListenerHost(" + machine + ")", "WebhookListener(" + machine + ")", "WebhookListenerHost(" + machine + ")"}
	readers := []string{"JSRead()", "Measure()"}
	provisioner := []string{"Topology()"}
	held := []string{"Operator(held)", "OperatorHeldIn(" + bus.Stream + ")"}
	publishes := map[string][]string{
		waitingItem: listeners,
		waitingRead: listeners,
		"$JS.API.STREAM.MSG.DELETE." + waitingStream:                          listeners,
		"$JS.API.STREAM.INFO." + waitingStream:                                slices.Concat(listeners, readers, provisioner),
		"$JS.API.STREAM.CREATE." + waitingStream:                              provisioner,
		"$JS.API.STREAM.UPDATE." + waitingStream:                              provisioner,
		"$JS.API.STREAM.DELETE." + waitingStream:                              held,
		"$JS.API.STREAM.PURGE." + waitingStream:                               nil,
		"$JS.API.STREAM.SNAPSHOT." + waitingStream:                            nil,
		"$JS.API.STREAM.RESTORE." + waitingStream:                             nil,
		"$JS.API.DIRECT.GET." + waitingStream:                                 nil,
		"$JS.API.DIRECT.GET." + waitingStream + "." + waitingItem:             nil,
		"$JS.API.CONSUMER.CREATE." + waitingStream:                            nil,
		"$JS.API.CONSUMER.CREATE." + waitingStream + ".reader":                nil,
		"$JS.API.CONSUMER.CREATE." + waitingStream + ".reader." + waitingItem: nil,
		"$JS.API.CONSUMER.DURABLE.CREATE." + waitingStream + ".reader":        nil,
		"$JS.API.CONSUMER.MSG.NEXT." + waitingStream + ".reader":              nil,
		"$JS.API.CONSUMER.DELETE." + waitingStream + ".reader":                held,
		"$JS.API.CONSUMER.LIST." + waitingStream:                              slices.Concat(readers, held),
		waitingAnswers + ".answer":                                            nil,
	}
	subscribes := map[string][]string{
		waitingAnswers + ".>":      listeners,
		waitingAnswers + ".answer": listeners,
		waitingItem:                nil,
	}
	known := func(holders []string) {
		for _, holder := range holders {
			require.Contains(t, grants, holder, "natsgrant grants no user %s", holder)
		}
	}
	for name := range grants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn := hub.connect(t, name)
			for subject, holders := range publishes {
				known(holders)
				t.Run("publish "+subject, func(t *testing.T) {
					requireAdmitted(t, conn, slices.Contains(holders, name), fmt.Sprintf("Publish to %q", subject), func() error { return conn.Publish(subject, []byte("x")) })
				})
			}
			for subject, holders := range subscribes {
				known(holders)
				t.Run("subscribe "+subject, func(t *testing.T) {
					requireAdmitted(t, conn, slices.Contains(holders, name), fmt.Sprintf("Subscription to %q", subject), func() error { _, err := conn.SubscribeSync(subject); return err })
				})
			}
			hub.requireItem(t, waitingText)
		})
	}
}

func TestEveryListenerInTheClusterStoresReadsListsAndDeletesAWaitingItem(t *testing.T) {
	t.Parallel()
	const machine = "waiting-machine"
	grants := map[string]natsgrant.Permissions{
		"listener":              natsgrant.Listener(machine),
		"listener host":         natsgrant.ListenerHost(machine),
		"webhook listener":      natsgrant.WebhookListener(machine),
		"webhook listener host": natsgrant.WebhookListenerHost(machine),
	}
	hub := newWaitingHub(t, grants)
	for name := range grants {
		t.Run(name, func(t *testing.T) {
			js, err := hub.connect(t, name, natsgo.CustomInboxPrefix(waitingAnswers)).JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			items, err := js.KeyValue(bus.WaitingItemsBucket)
			require.NoError(t, err)
			_, err = items.Create("receiver.item", []byte("another text"))
			require.ErrorIs(t, err, natsgo.ErrKeyExists, "an item that waits already")
			hub.requireItem(t, waitingText)

			stored, err := items.Create("receiver.second", []byte(name))
			require.NoError(t, err)
			entry, err := items.Get("receiver.second")
			require.NoError(t, err)
			require.Equal(t, name, string(entry.Value()))
			info, err := js.StreamInfo(waitingStream, &natsgo.StreamInfoRequest{SubjectsFilter: "$KV.envoy_waiting_items.receiver.*"})
			require.NoError(t, err)
			require.Equal(t, map[string]uint64{waitingItem: 1, "$KV.envoy_waiting_items.receiver.second": 1}, info.State.Subjects)
			require.NoError(t, js.DeleteMsg(waitingStream, stored))
			_, err = items.Get("receiver.second")
			require.ErrorIs(t, err, natsgo.ErrKeyNotFound)
		})
	}
}

// Each outsider asks for the item with the listeners' answer address, and watches the ordinary inboxes while a listener
// reads it. The control gives each the listener's grant beside its own. A read of the listener's on an ordinary inbox shows
// that the host and Dispatch do see such an answer.
func TestOnlyAUserWithAListenersGrantReadsAWaitingItem(t *testing.T) {
	t.Parallel()
	const machine = "waiting-machine"
	session, err := natsgrant.Session("waiting-session")
	require.NoError(t, err)
	listener := natsgrant.Listener(machine)
	outsiders := map[string]natsgrant.Permissions{"session": session, "host": natsgrant.Host(machine), "edge": edge(t, "waiting-edge", "PRIV"), "dispatch": natsgrant.Dispatch(machine)}
	grants := map[string]natsgrant.Permissions{"listener": listener}
	for name, own := range outsiders {
		grants[name] = own
		grants[name+" with the listener's grant"] = natsgrant.Permissions{
			Publish: slices.Concat(own.Publish, listener.Publish), Subscribe: slices.Concat(own.Subscribe, listener.Subscribe),
			PublishDeny: own.PublishDeny, SubscribeDeny: own.SubscribeDeny,
		}
	}
	hub := newWaitingHub(t, grants)
	request := []byte(`{"last_by_subj":"` + waitingItem + `"}`)
	read := func(t *testing.T, opts ...natsgo.Option) {
		t.Helper()
		conn := hub.connect(t, "listener", opts...)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		held, err := js.GetLastMsg(waitingStream, waitingItem)
		require.NoError(t, err)
		require.Equal(t, waitingText, string(held.Data))
		require.NoError(t, conn.Flush())
	}
	for name := range outsiders {
		t.Run(name, func(t *testing.T) {
			conn := hub.connect(t, name)
			const stolen = waitingAnswers + ".stolen"
			requireAdmitted(t, conn, false, fmt.Sprintf("Subscription to %q", stolen), func() error { _, err := conn.SubscribeSync(stolen); return err })
			requireAdmitted(t, conn, false, fmt.Sprintf("Publish to %q", waitingRead), func() error { return conn.PublishRequest(waitingRead, stolen, request) })

			seen, err := conn.SubscribeSync("_INBOX.>")
			require.NoError(t, err)
			require.NoError(t, conn.Flush())
			ordinary := conn.LastError() == nil || !strings.Contains(conn.LastError().Error(), `Subscription to "_INBOX.>"`)
			require.Equal(t, name == "host" || name == "dispatch", ordinary, "%s watches the ordinary inboxes", name)
			read(t, natsgo.CustomInboxPrefix(waitingAnswers))
			require.NoError(t, conn.Flush())
			if ordinary {
				count, _, err := seen.Pending()
				require.NoError(t, err)
				require.Zero(t, count, "answers to the listener that %s saw", name)
				read(t)
				answer, err := seen.NextMsgWithContext(testnats.Context(t))
				require.NoError(t, err)
				require.Contains(t, string(answer.Data), waitingItem, "%s sees a read on an ordinary inbox, else the count before it proves nothing", name)
			}
		})
		t.Run("control: "+name+" with the listener's grant", func(t *testing.T) {
			conn := hub.connect(t, name+" with the listener's grant")
			answers, err := conn.SubscribeSync(waitingAnswers + ".stolen")
			require.NoError(t, err)
			require.NoError(t, conn.PublishRequest(waitingRead, waitingAnswers+".stolen", request))
			answer, err := answers.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err)
			require.Contains(t, string(answer.Data), waitingItem)
			require.NotContains(t, string(answer.Data), `"error"`)
		})
	}
}

// While the hub's clients share one account, the server stores a text of a host's choice in this store: it answers a direct
// get of what the host wrote in a bucket of its own on whatever address the host names. Such a text takes a free key, and
// carries no header of a create. It never takes the place of an item that waits.
func TestAHostsTextTakesNoWaitingItemsPlace(t *testing.T) {
	t.Parallel()
	hub := newWaitingHub(t, map[string]natsgrant.Permissions{"host": natsgrant.Host("waiting-machine")})
	_, err := hub.admin.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	host := hub.connect(t, "host")
	const own, free = "$KV." + bus.InterestBucket + ".forged", "$KV.envoy_waiting_items.receiver.free"
	_, err = host.RequestWithContext(testnats.Context(t), own, []byte("forged"))
	require.NoError(t, err)
	for _, subject := range []string{waitingItem, free} {
		require.NoError(t, host.PublishRequest("$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+own, subject, []byte(`{"no_hdr":true}`)))
	}
	planted := testwait.Until(t, "the server to store the host's text under the free key", func() (*natsgo.RawStreamMsg, bool) {
		held, err := hub.admin.GetLastMsg(waitingStream, free)
		return held, err == nil
	})
	require.Equal(t, "forged", string(planted.Data))
	require.Empty(t, planted.Header)
	hub.requireItem(t, waitingText)
}
