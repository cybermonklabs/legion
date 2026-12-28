package rolestore_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	leasesStream   = "KV_" + bus.RoleLeasesBucket
	linksStream    = "KV_" + bus.RoleSuccessionBucket
	outcomesStream = "KV_" + bus.RoleOutcomesBucket
	groupsStream   = "KV_" + bus.RoleGroupsBucket
	presenceStream = "KV_" + native.PresenceBucket
	projectsStream = "KV_" + bus.PrivateProjectsBucket
)

// rights is all that the service may send, so a case fails at a request that no grant names: a direct get,
// since a server that is behind answers it too, or a consumer on another stream than the leases'.
func rights() []string {
	allow := []string{
		"$JS.API.INFO", // bustest.Client alone asks it
		"$JS.API.STREAM.INFO." + native.RoleMailboxStream,
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.CONSUMER.CREATE." + leasesStream + ".>",
		"$JS.API.CONSUMER.DELETE." + leasesStream + ".>",
		"$JS.FC." + leasesStream + ".>",
		"$KV." + bus.RoleLeasesBucket + ".>",
		"$KV." + bus.RoleSuccessionBucket + ".>",
		"$KV." + bus.RoleOutcomesBucket + ".>",
		"$KV." + bus.RoleGroupsBucket + ".>",
		storetest.NoticeSubject,
		storetest.PushSubject,
	}
	for _, bucket := range rolestoretest.Buckets() {
		allow = append(allow, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	}
	return allow
}

// rig is three servers with every store. Its own connection may do everything, that of the service has
// the rights alone, and that of the reader may only read the groups, as a listener does.
type rig struct {
	cluster *testnats.Cluster
	conn    *nats.Conn
	js      nats.JetStreamContext
	service string
	reader  string
}

func start(t *testing.T) *rig {
	serviceSeed, service := testnats.User(t)
	readerSeed, reader := testnats.User(t)
	_, all := testnats.User(t)
	r := &rig{service: serviceSeed, reader: readerSeed, cluster: testnats.StartClusterConfig(t, 3, fmt.Sprintf(`
authorization { users = [
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["$JS.API.INFO", "$JS.API.STREAM.INFO.%s", "$JS.API.STREAM.MSG.GET.%s"] }, subscribe: { allow: ["_INBOX.>"] } } },
  { nkey: %q }
] }
no_auth_user: %q
`, service, strings.Join(rights(), `", "`), reader, groupsStream, groupsStream, all, all))}
	r.conn = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.conn.Close)
	var err error
	if r.js, err = r.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	rolestoretest.Provision(t, r.cluster, r.conn)
	return r
}

func (r *rig) lose(t *testing.T, stream string) {
	t.Helper()
	rolestoretest.Lose(t, r.cluster, r.conn, stream)
}

func (r *rig) empty(t *testing.T, streams ...string) {
	t.Helper()
	for _, stream := range streams {
		if err := r.js.PurgeStream(stream); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *rig) put(t *testing.T, bucket, key string, value []byte) {
	t.Helper()
	rolestoretest.Put(t, r.conn, bucket, key, value)
}

func (r *rig) drop(t *testing.T, bucket, key string) {
	t.Helper()
	rolestoretest.Drop(t, r.conn, bucket, key)
}

func (r *rig) client(t *testing.T, url string) *nats.Conn {
	t.Helper()
	return r.clientAs(t, url, r.service)
}

// clientAs keeps the limit that a deployed client has for the read of a bucket. With a limit as long as the
// test, a read that nobody answers would stop the watch of the leases until the test ends.
func (r *rig) clientAs(t *testing.T, url, seed string) *nats.Conn {
	t.Helper()
	return bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...).Connection()
}

func (r *rig) open(t *testing.T, client *nats.Conn) roleservice.Stores {
	t.Helper()
	return r.openWith(t, client, nil, slog.New(slog.DiscardHandler))
}

func (r *rig) openWith(t *testing.T, client *nats.Conn, signals *roleservice.Signals, logger *slog.Logger) roleservice.Stores {
	t.Helper()
	stores, end, err := rolestore.Open(testwait.Context(t), client, signals, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	return stores
}

func (r *rig) seen(t *testing.T, session, process string) {
	t.Helper()
	r.put(t, native.PresenceBucket, presenceKey(t, session, process), []byte("{}"))
}

func presenceKey(t *testing.T, session, process string) string {
	t.Helper()
	key, err := native.PresenceKey(session, process)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
