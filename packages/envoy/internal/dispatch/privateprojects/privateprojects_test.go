//go:build unix

package privateprojects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// rig is a database holding two projects, PRIV private and PUB public, and a NATS server on which
// the writer connects as a user holding grant, with the test's own administrator beside it.
type rig struct {
	database *store.Store
	bucket   *envoybus.PrivateProjects
	admin    nats.JetStreamContext
	logs     *logtest.Buffer
}

// dispatchAnswer is what the auth service answers Dispatch with: natsgrant.Dispatch, then the
// private-projects bucket's writes.
func dispatchAnswer() natsgrant.Permissions {
	grant := natsgrant.Dispatch("example-dispatch")
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	return grant
}

func newRig(t *testing.T, grant natsgrant.Permissions) *rig {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice'), ('PUB', 'Public', 'alice')`,
		`update projects set visibility = 'private' where key = 'PRIV'`,
	} {
		_, err := database.Pool.Exec(t.Context(), statement)
		require.NoError(t, err, statement)
	}
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	bucket, err := envoybus.ConnectPrivateProjects(t.Name(), []string{server.URL()}, func(name string) (string, bool) {
		if name == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	})
	require.NoError(t, err)
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "the writer's connection to come up", bucket.Connected)
	return &rig{database: database, bucket: bucket, admin: js, logs: &logtest.Buffer{}}
}

func (r *rig) provision(t *testing.T) {
	t.Helper()
	require.NoError(t, bustest.ProvisionPrivateProjects(r.admin, 1))
}

// writer is a Writer of the rig's bucket and database, passing each interval and on wake, its
// lines in the rig's log.
func (r *rig) writer(interval time.Duration, wake <-chan struct{}) *Writer {
	return &Writer{Bucket: r.bucket, DB: r.database.Pool, Wake: wake, Interval: interval, Logger: slog.New(slog.NewTextHandler(r.logs, nil))}
}

// run runs a Writer of the rig's bucket, passing each interval and on wake, until the test ends.
func (r *rig) run(t *testing.T, interval time.Duration, wake <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.writer(interval, wake).Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
}

// keys are the project keys the bucket holds - every key but the writer's completion marker
// (bus.PrivateProjectsSyncedKey) - and false where there is no bucket.
func (r *rig) keys(t *testing.T) ([]string, bool) {
	t.Helper()
	kv, err := r.admin.KeyValue(bus.PrivateProjectsBucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		return nil, false
	}
	require.NoError(t, err)
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return []string{}, true
	}
	require.NoError(t, err)
	keys = slices.DeleteFunc(keys, func(key string) bool { return key == bus.PrivateProjectsSyncedKey })
	slices.Sort(keys)
	return keys, true
}

// awaitKeys waits until the bucket holds exactly want.
func (r *rig) awaitKeys(t *testing.T, want ...string) {
	t.Helper()
	testwait.Eventually(t, "the private-projects bucket to hold exactly "+strings.Join(want, ", "), func() bool {
		keys, ok := r.keys(t)
		return ok && slices.Equal(keys, append([]string{}, want...))
	})
}

func (r *rig) exec(t *testing.T, statement string) {
	t.Helper()
	_, err := r.database.Pool.Exec(t.Context(), statement)
	require.NoError(t, err, statement)
}

// A provisioned bucket receives the private project's key and no key for the public project.
func TestAPrivateProjectGetsItsKeyInTheProvisionedBucket(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.run(t, 20*time.Millisecond, nil)
	r.awaitKeys(t, "PRIV")
	kv, err := r.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	entry, err := kv.Get("PRIV")
	require.NoError(t, err)
	require.Equal(t, "private", string(entry.Value()))
	info, err := r.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	require.Equal(t, nats.FileStorage, info.Config.Storage)
	require.Equal(t, int64(1), info.Config.MaxMsgsPerSubject)
	require.Zero(t, info.Config.MaxAge)
	require.Equal(t, 1, info.Config.Replicas)
	testwait.Eventually(t, "the line naming the key put", func() bool {
		return strings.Contains(r.logs.Lines("marked a private project"), "project=PRIV")
	})
}

// A project made public by a statement alone, which appends no event and wakes no pass, loses its
// key at the writer's next timed pass.
func TestAProjectSwitchedPublicLosesItsKey(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.run(t, 20*time.Millisecond, nil)
	r.awaitKeys(t, "PRIV")
	r.exec(t, `update projects set visibility = 'public' where key = 'PRIV'`)
	r.awaitKeys(t)
	logtest.AwaitLogged(t, r.logs, "the line naming the key removed", "removed a project that is not private", "project=PRIV")
}

// In a bucket that is already there, the writer deletes the key of a project that is public and the
// key of one the database does not hold, and keeps the private project's.
func TestAKeyOfAProjectThatIsNotPrivateIsRemoved(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	kv, err := r.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	for _, key := range []string{"PUB", "STRAY"} {
		_, err := kv.Put(key, []byte("private"))
		require.NoError(t, err)
	}
	r.awaitKeys(t, "PUB", "STRAY")
	r.run(t, 20*time.Millisecond, nil)
	r.awaitKeys(t, "PRIV")
}

// A wake brings a switch to the bucket at once: with the timed pass an hour away, a project made
// private after the first pass gets its key on the wake that follows.
func TestAWakeBringsASwitchToTheBucket(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	wake := make(chan struct{}, 1)
	r.run(t, time.Hour, wake)
	r.awaitKeys(t, "PRIV")
	r.exec(t, `update projects set visibility = 'private' where key = 'PUB'`)
	wake <- struct{}{}
	r.awaitKeys(t, "PRIV", "PUB")
}

// A person made limited while every project is public puts no key into the bucket, and its marker says that something may be hidden,
// on the wake that follows the change. It stops saying so once nobody is limited.
func TestTheMarkerSaysThatAPersonIsLimited(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.exec(t, `update projects set visibility = 'public' where key = 'PRIV'`)
	wake := make(chan struct{}, 1)
	r.run(t, time.Hour, wake)
	awaitMarker := func(mayHide bool) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("the marker to say whether something may be hidden: %t", mayHide), func() bool {
			kv, err := r.admin.KeyValue(bus.PrivateProjectsBucket)
			require.NoError(t, err)
			entry, err := kv.Get(bus.PrivateProjectsSyncedKey)
			return err == nil && bus.SyncedMarkerMayHide(entry.Value()) == mayHide
		})
		r.awaitKeys(t)
	}
	awaitMarker(false)
	for _, step := range []struct {
		kind    string
		mayHide bool
	}{{"restricted", true}, {"full", false}} {
		r.exec(t, `insert into people (email, member_kind) values ('limited@example.com', '`+step.kind+`')
			on conflict (email) do update set member_kind = excluded.member_kind`)
		wake <- struct{}{}
		awaitMarker(step.mayHide)
	}
}

// A deleted bucket stays missing until the provisioner creates it again.
func TestADeletedBucketWaitsForProvisioning(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	writer := r.writer(time.Hour, nil)
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
	require.NoError(t, r.admin.DeleteKeyValue(bus.PrivateProjectsBucket))
	writer.pass(t.Context())
	writer.pass(t.Context())
	require.Equal(t, missing, writer.state, "a retry must not recreate the bucket")
	_, exists := r.keys(t)
	require.False(t, exists)
	r.provision(t)
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
}

// A writer whose NATS user holds only Dispatch's static grant logs the refusal once.
func TestARefusedBucketIsLoggedOnceAndTheWriterRunsOn(t *testing.T) {
	r := newRig(t, natsgrant.Dispatch("example-dispatch"))
	writer := r.writer(time.Hour, nil)
	for pass := range 10 {
		writer.pass(t.Context())
		require.Equal(t, refused, writer.state, "pass %d", pass)
	}
	const refusal = "the NATS hub's grant refuses Dispatch the private-projects bucket"
	require.Equal(t, 1, strings.Count(r.logs.String(), refusal), "the refusal's lines: %s", r.logs.Lines(refusal))
	require.Equal(t, 1, strings.Count(r.logs.String(), "\n"), "the writer logged more than the refusal: %s", r.logs.String())
	require.Contains(t, r.logs.Lines(refusal), "level=INFO")
	_, ok := r.keys(t)
	require.False(t, ok, "a refused writer made the bucket")
}

// Missing provisioning is logged once per state change, and a later provision lets the writer run.
func TestAMissingBucketIsRetriedAndLoggedOncePerChange(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	writer := r.writer(time.Hour, nil)
	for range 3 {
		writer.pass(t.Context())
	}
	const missing = "dispatch: the private-projects bucket waits for topology provisioning"
	require.Equal(t, 1, strings.Count(r.logs.String(), missing))
	_, exists := r.keys(t)
	require.False(t, exists)

	var provisioned bool
	for _, row := range topology.Declared() {
		if row.Name() == "KV_envoy_private_projects" {
			config := row.Config()
			config.Replicas = 1
			_, err := r.admin.AddStream(&config)
			require.NoError(t, err)
			provisioned = true
			break
		}
	}
	require.True(t, provisioned)
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
	require.NoError(t, r.admin.DeleteKeyValue(bus.PrivateProjectsBucket))
	writer.pass(t.Context())
	require.Equal(t, 2, strings.Count(r.logs.String(), missing))
}
