//go:build unix

package privateprojects

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

type rig struct {
	database *store.Store
	bucket   *envoybus.PrivateProjects
	admin    nats.JetStreamContext
	logs     *logtest.Buffer
	server   string
	seed     string
}

func dispatchAnswer() natsgrant.Permissions {
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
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
	_, err = js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	r := &rig{database: database, admin: js, logs: &logtest.Buffer{}, server: server.URL(), seed: seed}
	r.bucket = r.connect(t, "writer")
	return r
}

func (r *rig) connect(t *testing.T, name string) *envoybus.PrivateProjects {
	t.Helper()
	bucket, err := envoybus.ConnectPrivateProjects(name, []string{r.server}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: r.seed, SeedVariable: natscred.NkeySeedEnvVar, SeedSet: true})
	require.NoError(t, err)
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "the writer's connection to come up", bucket.Connected)
	return bucket
}

func (r *rig) provision(t *testing.T) {
	t.Helper()
	require.NoError(t, envoybustest.ProvisionPrivateProjects(r.admin, 1))
}

func (r *rig) writer(interval time.Duration, wake <-chan struct{}) *Writer {
	return &Writer{
		Bucket: r.bucket, DB: r.database.Pool, Events: events.NewBroker(), Admins: []string{firstAdmin, secondAdmin},
		Wake: wake, Interval: interval, Logger: slog.New(slog.NewTextHandler(r.logs, nil)),
	}
}

func (r *rig) run(t *testing.T, interval time.Duration, wake <-chan struct{}) {
	t.Helper()
	start(t, r.writer(interval, wake))
}

func start(t *testing.T, writer *Writer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { writer.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
}

func (r *rig) keys(t *testing.T) ([]string, bool) {
	t.Helper()
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		return nil, false
	}
	require.NoError(t, err)
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return []string{}, true
	}
	require.NoError(t, err)
	keys = slices.DeleteFunc(keys, func(key string) bool { return key == envoybustest.PrivateProjectsSyncedKey })
	slices.Sort(keys)
	return keys, true
}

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
	require.Regexp(t, `^[1-9][0-9]* committed$`, r.value(t, "PRIV"))
	info, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.Equal(t, nats.FileStorage, info.Config.Storage)
	require.Equal(t, int64(1), info.Config.MaxMsgsPerSubject)
	require.Zero(t, info.Config.MaxAge)
	require.Equal(t, 1, info.Config.Replicas)
	testwait.Eventually(t, "the line naming the key put", func() bool {
		return strings.Contains(r.logs.Lines("marked a private project"), "project=PRIV")
	})
}

// A project a person makes public loses its key at the writer's next timed pass.
func TestAProjectSwitchedPublicLosesItsKey(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.run(t, 20*time.Millisecond, nil)
	r.awaitKeys(t, "PRIV")
	r.setVisibility(t, "PRIV", "public")
	r.awaitKeys(t)
	logtest.AwaitLogged(t, r.logs, "the line naming the key removed", "removed a project from the private-projects bucket", "project=PRIV")
}

func TestAPublicProjectsDeletionThatTheLeaderDoesNotGiveIsWrittenAgain(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.writer(time.Hour, nil).pass(t.Context())
	r.awaitKeys(t, "PRIV")
	r.setVisibility(t, "PRIV", "public")
	r.writer(time.Hour, nil).pass(t.Context())
	r.awaitKeys(t)
	unread := bustest.StartUnreadableKeys(t, r.server, topology.PrivateProjectsBucket)
	unread.Fail(bustest.LastRead, testnats.KVSubject(topology.PrivateProjectsBucket, "PRIV"), -1)
	r.server = unread.URL()
	r.bucket = r.connect(t, "beside an unread deletion")
	r.writer(time.Hour, nil).pass(t.Context())
	require.Contains(t, r.logs.Lines("wrote a project's entry"), "project=PRIV")
}

func TestARefusedEntryIsNamedOnceWhileItLasts(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	writer := &Writer{Logger: slog.New(slog.NewTextHandler(logs, nil))}
	for _, synced := range []envoybus.PrivateProjectsSync{
		{Compared: true, Refused: []string{"PRIV"}},
		{Compared: true, Refused: []string{"PRIV", envoybustest.PrivateProjectsSyncedKey}},
		{},
		{Compared: true, Refused: []string{"PRIV", envoybustest.PrivateProjectsSyncedKey}},
		{Compared: true},
		{Compared: true, Refused: []string{"PRIV"}},
	} {
		writer.logKeys(synced)
	}
	lines := logs.Lines("refused a write")
	require.Equal(t, 2, strings.Count(lines, "key=PRIV"), lines)
	require.Equal(t, 1, strings.Count(lines, "key="+envoybustest.PrivateProjectsSyncedKey), lines)
	require.Equal(t, 3, strings.Count(lines, "level=WARN"), lines)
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

// A deleted bucket stays missing until the provisioner creates it again.
func TestADeletedBucketWaitsForProvisioning(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	writer := r.writer(time.Hour, nil)
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
	require.NoError(t, r.admin.DeleteKeyValue(topology.PrivateProjectsBucket))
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
	r := newRig(t, natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords()))
	writer := r.writer(time.Hour, nil)
	compared := make(chan error, 1)
	writer.Compared = compared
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
	require.ErrorIs(t, <-compared, envoybus.ErrRefused)
}

// Missing provisioning is logged once per state change, and a later provision lets the writer run.
func TestAMissingBucketIsRetriedAndLoggedOncePerChange(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	writer := r.writer(Interval, nil)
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
	require.NoError(t, r.admin.DeleteKeyValue(topology.PrivateProjectsBucket))
	writer.pass(t.Context())
	require.Equal(t, 2, strings.Count(r.logs.String(), missing))
}

func TestTheWriterNamesAMissingBucketAgainEachMinute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		cause error
		line  string
		want  []time.Duration
	}{
		{"a missing bucket", nats.ErrBucketNotFound, "waits for topology provisioning", []time.Duration{0, time.Minute, 2 * time.Minute}},
		{"a refused bucket, which is not missing", envoybus.ErrRefused, "refuses Dispatch the private-projects bucket", []time.Duration{0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &logtest.Buffer{}
				writer := &Writer{Logger: slog.New(slog.NewTextHandler(logs, nil))}
				start := time.Now()
				var named []time.Duration
				for written := 0; time.Since(start) <= 2*time.Minute; synctest.Sleep(Interval) {
					writer.report(outcomeOf(row.cause), row.cause)
					if got := strings.Count(logs.String(), row.line); got > written {
						written = got
						named = append(named, time.Since(start))
					}
				}
				require.Equal(t, row.want, named, logs.String())
			})
		})
	}
}

// With the timed pass an hour away, a pass that found no connection is followed by one as soon as
// the connection is there.
func TestANewConnectionStartsAPassAtOnce(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	bucket := r.connect(t, "late")
	r.bucket = bucket
	proxy.Freeze()
	proxy.Cut()
	testwait.Eventually(t, "the writer's connection to be gone", func() bool { return !bucket.Connected() })
	r.run(t, time.Hour, nil)
	logtest.AwaitLogged(t, r.logs, "the pass that found no connection", "waits for NATS to connect")
	proxy.Restore()
	r.awaitKeys(t, "PRIV")
}
