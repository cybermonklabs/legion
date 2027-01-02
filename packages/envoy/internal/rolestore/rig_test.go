package rolestore_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
)

const (
	leasesStream   = "KV_" + bus.RoleLeasesBucket
	linksStream    = "KV_" + bus.RoleSuccessionBucket
	outcomesStream = "KV_" + bus.RoleOutcomesBucket
	groupsStream   = "KV_" + bus.RoleGroupsBucket
	copyStream     = "KV_" + bus.RoleGroupsCopyBucket
	presenceStream = "KV_" + native.PresenceBucket
	projectsStream = "KV_" + bus.PrivateProjectsBucket
)

func rights() []string {
	allow := []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.CONSUMER.CREATE." + leasesStream + ".>",
		"$JS.API.CONSUMER.DELETE." + leasesStream + ".>",
		"$JS.FC." + leasesStream + ".>",
		"$KV." + bus.RoleLeasesBucket + ".>",
		"$KV." + bus.RoleSuccessionBucket + ".>",
		"$KV." + bus.RoleOutcomesBucket + ".>",
		"$KV." + bus.RoleGroupsBucket + ".>",
		"$KV." + bus.RoleGroupsCopyBucket + ".>",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".*." + bus.HolderFenceSubjectPrefix + ">",
		bus.HolderFenceSubjectPrefix + ">",
		storetest.NoticeSubject,
		testnats.StoreFailureSubject,
	}
	for n := range topology.RoleMailStreams {
		allow = append(allow, "$JS.API.STREAM.INFO."+n.Name())
	}
	for _, stream := range []string{leasesStream, linksStream, groupsStream, copyStream} {
		allow = append(allow, "$JS.API.STREAM.PURGE."+stream)
	}
	for _, bucket := range rolestoretest.Buckets() {
		allow = append(allow, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	}
	return allow
}

func writerRights() []string {
	allow := []string{testnats.StoreFailureSubject}
	for _, bucket := range bothBuckets {
		allow = append(allow, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket, "$KV."+bucket+"."+bus.RoleGroupSmall, "$KV."+bucket+"."+bus.RoleGroupRest)
	}
	return allow
}

func readerRights(buckets ...string) []string {
	allow := []string{"$JS.API.INFO"}
	for _, bucket := range buckets {
		allow = append(allow, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	}
	return allow
}

type rig struct {
	cluster *testnats.Cluster
	conn    *nats.Conn
	calls   *nats.Conn
	js      nats.JetStreamContext
	service string
	reader  string
	half    string
	blind   string
	storage string
	pusher  string
	writer  string
}

func start(t *testing.T) *rig {
	serviceSeed, service := testnats.User(t)
	readerSeed, reader := testnats.User(t)
	halfSeed, half := testnats.User(t)
	blindSeed, blind := testnats.User(t)
	pusherSeed, pusher := testnats.User(t)
	writerSeed, writer := testnats.User(t)
	storageSeed, storage := testnats.User(t)
	_, all := testnats.User(t)
	sightless := slices.DeleteFunc(rights(), func(subject string) bool { return subject == "$JS.API.STREAM.MSG.GET."+leasesStream })
	grant := natsgrant.RoleStorage()
	r := &rig{service: serviceSeed, reader: readerSeed, half: halfSeed, blind: blindSeed, pusher: pusherSeed, writer: writerSeed, storage: storageSeed, cluster: testnats.StartClusterConfig(t, 3, fmt.Sprintf(`
authorization { users = [
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>", "%s.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>", "%s.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["$JS.API.INFO", %q] } } },
  { nkey: %q, permissions: { publish: { allow: ["%s"] }, subscribe: { allow: ["_INBOX.>"] } } },
  { nkey: %q, permissions: { publish: { allow: ["%s"], deny: ["%s"] }, subscribe: { allow: ["%s"] } } },
  { nkey: %q }
] }
no_auth_user: %q
`, service, strings.Join(rights(), `", "`), natsgrant.RoleStorageMarkInbox, reader, strings.Join(readerRights(bothBuckets...), `", "`), half, strings.Join(readerRights(firstBucket), `", "`), blind, strings.Join(sightless, `", "`), natsgrant.RoleStorageMarkInbox, pusher, storetest.PushSubject, writer, strings.Join(writerRights(), `", "`), storage, strings.Join(grant.Publish, `", "`), strings.Join(grant.PublishDeny, `", "`), strings.Join(grant.Subscribe, `", "`), all, all))}
	r.conn = testnats.Connect(t, r.cluster.Servers[0].URL())
	t.Cleanup(r.conn.Close)
	r.calls = r.clientAs(t, r.cluster.Servers[0].URL(), r.pusher)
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

func (r *rig) clientAs(t *testing.T, url, seed string) *nats.Conn {
	t.Helper()
	return testnats.Connect(t, url, testnats.SeedOption(t, seed))
}

func (r *rig) asWriter(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, nats.NoReconnect(), testnats.SeedOption(t, r.writer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (r *rig) open(t *testing.T, client *nats.Conn) roleservice.Stores {
	t.Helper()
	return r.openWith(t, client, nil, slog.New(slog.DiscardHandler))
}

func (r *rig) openWith(t *testing.T, client *nats.Conn, signals *roleservice.Signals, logger *slog.Logger) roleservice.Stores {
	t.Helper()
	stores, end, err := rolestore.Open(testwait.Context(t), client, r.calls, rolestore.NewSeen(time.Now), signals, logger)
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

func (r *rig) takes(t *testing.T, session, process string, modes ...string) {
	t.Helper()
	record := native.Presence{
		SessionID: session, ClientInstanceID: process, Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
		Capabilities: modes,
	}
	if _, err := presence.Write(testwait.Context(t), r.conn, session, record); err != nil {
		t.Fatal(err)
	}
}

func presenceKey(t *testing.T, session, process string) string {
	t.Helper()
	key, err := native.PresenceKey(session, process)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
