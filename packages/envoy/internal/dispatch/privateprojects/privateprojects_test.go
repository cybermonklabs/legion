//go:build unix

package privateprojects

import (
	"context"
	"errors"
	"log/slog"
	"math"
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
	"github.com/sjawhar/envoy/internal/goroutinetest"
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
	conn     *nats.Conn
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
	r := &rig{database: database, conn: admin, admin: js, logs: &logtest.Buffer{}, server: server.URL(), seed: seed}
	r.bucket = r.connect(t, "writer")
	return r
}

func (r *rig) connect(t *testing.T, name string) *envoybus.PrivateProjects {
	t.Helper()
	bucket, err := envoybus.ConnectPrivateProjects(name, []string{r.server}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: r.seed, SeedVariable: natscred.NkeySeedEnvVar})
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

// TestAPublicProjectsDeletionThatTheLeaderDoesNotGiveIsWrittenAgain: a key that is written in place of the
// deletion would make the next pass turn the project private.
func TestAPublicProjectsDeletionThatTheLeaderDoesNotGiveIsWrittenAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key string
		deletes   func(t *testing.T, r *rig)
		left      []string
	}{
		{"a person made it public", "PRIV", func(t *testing.T, r *rig) {
			r.setVisibility(t, "PRIV", "public")
			r.writer(time.Hour, nil).pass(t.Context())
		}, nil},
		{"it never had a switch", "PUB", func(t *testing.T, r *rig) {
			kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
			require.NoError(t, err)
			require.NoError(t, kv.Delete("PUB"))
		}, []string{"PRIV"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, dispatchAnswer())
			r.provision(t)
			r.writer(time.Hour, nil).pass(t.Context())
			r.requireKeys(t, "PRIV")
			row.deletes(t, r)
			r.requireKeys(t, row.left...)
			said, deletion := r.databaseSays(t, row.key), r.stored(t, row.key)
			require.Equal(t, "public", r.visibility(t, row.key))
			unread := bustest.StartUnreadableKeys(t, r.server, topology.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(topology.PrivateProjectsBucket, row.key), -1)
			r.server = unread.URL()
			r.bucket = r.connect(t, "beside an unread deletion")
			writer := r.writer(time.Hour, nil)
			for range 2 {
				writer.pass(t.Context())
				after := r.stored(t, row.key)
				require.Greater(t, after.Sequence, deletion.Sequence)
				require.Equal(t, "DEL", after.Header.Get("KV-Operation"))
				require.Equal(t, said, r.databaseSays(t, row.key))
				r.requireKeys(t, row.left...)
			}
			require.Contains(t, r.logs.Lines("wrote a project's entry"), "project="+row.key)
		})
	}
}

func TestARefusedEntryIsNamedOnceWhileItLasts(t *testing.T) {
	t.Parallel()
	writer := &Writer{}
	for i, pass := range []struct {
		synced envoybus.PrivateProjectsSync
		named  []string
	}{
		{envoybus.PrivateProjectsSync{Compared: true, Refused: []string{"PRIV"}}, []string{"PRIV"}},
		{envoybus.PrivateProjectsSync{Compared: true, Refused: []string{"PRIV", envoybustest.PrivateProjectsSyncedKey}}, []string{envoybustest.PrivateProjectsSyncedKey}},
		{envoybus.PrivateProjectsSync{}, nil},
		{envoybus.PrivateProjectsSync{Compared: true, Refused: []string{"PRIV", envoybustest.PrivateProjectsSyncedKey}}, nil},
		{envoybus.PrivateProjectsSync{Compared: true}, nil},
		{envoybus.PrivateProjectsSync{Overtaken: true, Refused: []string{"PRIV"}}, []string{"PRIV"}},
		{envoybus.PrivateProjectsSync{Compared: true, Refused: []string{"PRIV"}}, nil},
	} {
		logs := &logtest.Buffer{}
		writer.Logger = slog.New(slog.NewTextHandler(logs, nil))
		writer.logKeys(pass.synced)
		lines := logs.Lines("refused a write")
		require.Equal(t, len(pass.named), strings.Count(lines, "level=WARN"), "pass %d: %s", i, lines)
		for _, key := range pass.named {
			require.Contains(t, lines, "key="+key, "pass %d", i)
		}
	}
}

// TestTheBucketIsCalledWholeOnlyWhereItsMarkerStands: a write that the relay turns away gets the answer of a
// leader that finds no number for the entry.
func TestTheBucketIsCalledWholeOnlyWhereItsMarkerStands(t *testing.T) {
	t.Parallel()
	const (
		whole, partial = "holds the private projects", "does not hold the whole list of private projects"
		turnedAway     = "test.refused"
	)
	provisioned := func(t *testing.T) *rig {
		grant := dispatchAnswer()
		grant.Publish = append(grant.Publish, turnedAway)
		r := newRig(t, grant)
		r.provision(t)
		testnats.RespondOn(t, r.conn, turnedAway, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`)
		return r
	}
	refused := func(t *testing.T, r *rig, key string) (*Writer, *testnats.UnansweredRelay) {
		relay := testnats.StartUnansweredRelayOn(t, r.server, testnats.KVSubject(topology.PrivateProjectsBucket, key))
		relay.Misdirect(0, math.MaxInt, turnedAway)
		behind := *r
		behind.server = relay.URL()
		writer := r.writer(time.Hour, nil)
		writer.Bucket = behind.connect(t, "refused")
		return writer, relay
	}
	for name, key := range map[string]string{
		"the key of a private project is refused": "PRIV",
		"the completion marker is refused":        envoybustest.PrivateProjectsSyncedKey,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := provisioned(t)
			writer, relay := refused(t, r, key)
			for range 2 {
				writer.pass(t.Context())
			}
			require.Empty(t, r.logs.Lines(whole))
			require.Equal(t, 1, strings.Count(r.logs.Lines(partial), "level=WARN"), r.logs.String())
			relay.Misdirect(0, 0, "")
			writer.pass(t.Context())
			require.Equal(t, 1, strings.Count(r.logs.Lines(whole), "level=INFO"), r.logs.String())
		})
	}
	t.Run("the key of a public project is refused", func(t *testing.T) {
		t.Parallel()
		r := provisioned(t)
		r.writer(time.Hour, nil).pass(t.Context())
		r.setVisibility(t, "PRIV", "public")
		r.logs = &logtest.Buffer{}
		writer, _ := refused(t, r, "PRIV")
		writer.pass(t.Context())
		require.Contains(t, r.logs.Lines("refused a write"), "key=PRIV")
		require.Equal(t, 1, strings.Count(r.logs.Lines(whole), "level=INFO"), r.logs.String())
		require.Empty(t, r.logs.Lines(partial))
	})
	t.Run("another writer moved the marker", func(t *testing.T) {
		t.Parallel()
		r := provisioned(t)
		writer, held := r.withheldWriter(t, envoybustest.PrivateProjectsSyncedKey)
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			writer.pass(t.Context())
		}()
		testwait.Receive(t, "the pass to send the marker", held.Held())
		other := r.writer(time.Hour, nil)
		other.Logger = slog.New(slog.DiscardHandler)
		other.pass(t.Context())
		held.Release()
		testwait.Receive(t, "the pass to end", passed)
		require.True(t, writer.overtaken)
		require.Empty(t, r.logs.Lines(whole))
		require.Empty(t, r.logs.Lines(partial))
		writer.pass(t.Context())
		require.Equal(t, 1, strings.Count(r.logs.Lines(whole), "level=INFO"), r.logs.String())
	})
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

type wait struct {
	visibility string
	err        error
}

func await(t *testing.T, writer *Writer, project string) <-chan wait {
	ended := make(chan wait, 1)
	go func() {
		visibility, err := writer.AwaitListed(t.Context(), project)
		ended <- wait{visibility, err}
	}()
	return ended
}

func awaitGoingOn(t *testing.T, what string, listed <-chan wait) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what, "the wait", listed, func() ([]string, bool) {
		parked := goroutinetest.AllParkedAt("select", "privateprojects.(*Writer).AwaitListed(")
		return parked, len(parked) > 0
	})
}

var (
	listedPrivate = wait{visibility: "private"}
	foundPublic   = wait{visibility: "public"}
	notListed     = wait{"private", errNotListed}
)

// A person's switch to private is awaited until the bucket holds the key of that very switch: not
// while the key of an earlier one stands, and an error where no pass writes it in time. The same
// switch sent again after that error stores none of its own, and its wait ends on the first one's key.
func TestASwitchIsAwaitedUntilItsKeyStands(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	wake := make(chan struct{}, 1)
	writer := r.writer(time.Hour, wake)
	writer.listenersRead = time.Millisecond
	start(t, writer)
	r.awaitKeys(t, "PRIV")

	require.NoError(t, switchTo(t.Context(), r.database, "PRIV", "public", "private"))
	writer.listWait = 200 * time.Millisecond
	require.Equal(t, notListed, testwait.Receive(t, "the wait whose key is the switch before's", await(t, writer, "PRIV")))

	first := r.newestRow(t, "PRIV")
	r.setVisibility(t, "PRIV", "private")
	require.Equal(t, first, r.newestRow(t, "PRIV"), "the newest switch after the same one was sent again")
	writer.listWait = time.Minute
	listed := await(t, writer, "PRIV")
	awaitGoingOn(t, "the wait to go on with no pass to write the key", listed)
	wake <- struct{}{}
	require.Equal(t, listedPrivate, testwait.Receive(t, "the wait to end once the key stands", listed))
	require.Equal(t, first, r.value(t, "PRIV"))

	require.NoError(t, r.admin.DeleteKeyValue(topology.PrivateProjectsBucket))
	r.setVisibility(t, "PUB", "private")
	wake <- struct{}{}
	writer.listWait = 200 * time.Millisecond
	require.Equal(t, notListed, testwait.Receive(t, "the wait with no bucket", await(t, writer, "PUB")))
	writer.listWait = time.Minute
	listed = await(t, writer, "PUB")
	awaitGoingOn(t, "the wait to go on with no bucket and the project private", listed)
	r.setVisibility(t, "PUB", "public")
	require.Equal(t, foundPublic, testwait.Receive(t, "the wait to end with no pass, once the project is public", listed))
}

// While the listeners' time to read the key runs, a switch by somebody else still counts: one to
// public ends the wait, and one to public and back to private starts that time again once the key of
// the newest switch stands.
func TestASwitchDuringTheListenersReadIsAwaitedToo(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	wake := make(chan struct{}, 1)
	writer := r.writer(time.Hour, wake)
	writer.listWait, writer.listenersRead = time.Minute, time.Minute
	reads := new(storetest.StatementCounter)
	writer.DB = storetest.Traced(t, r.database.Pool, reads, nil)
	start(t, writer)
	r.awaitKeys(t, "PRIV")
	testwait.Until(t, "the writer to note the key that it wrote", func() (map[string]int64, bool) {
		listed, _ := writer.lastListed()
		_, noted := listed["PRIV"]
		return listed, noted
	})
	pass := func(what, visibility string) {
		t.Helper()
		_, passed := writer.lastListed()
		r.setVisibility(t, "PRIV", visibility)
		wake <- struct{}{}
		testwait.Receive(t, what, passed)
	}

	listed := await(t, writer, "PRIV")
	awaitGoingOn(t, "the wait to give the listeners their time", listed)
	r.setVisibility(t, "PRIV", "public")
	require.Equal(t, foundPublic, testwait.Receive(t, "the wait to end once the project is public", listed))

	const read = 2 * time.Second
	pass("the pass after the switch to private", "private")
	writer.listenersRead = read
	listed = await(t, writer, "PRIV")
	awaitGoingOn(t, "the wait to give the listeners their time", listed)
	judged := reads.Count()
	require.NoError(t, switchTo(t.Context(), r.database, "PRIV", "public", "private"))
	testwait.UntilBeforeAnswer(t, "the wait to read the project again until the time of the key before the newest is over", "the wait", listed, func() (int64, bool) {
		again := reads.Count() - judged
		return again, again >= int64(read/readAgain)
	})
	awaitGoingOn(t, "the wait to go on past the time of the key before the newest", listed)
	woken := time.Now()
	wake <- struct{}{}
	require.Equal(t, listedPrivate, testwait.Receive(t, "the wait to end once the newest key has stood", listed))
	require.GreaterOrEqual(t, time.Since(woken), read, "the time that the listeners have to read the newest key")
	require.Equal(t, r.newestRow(t, "PRIV"), r.value(t, "PRIV"))
}

// With the timed pass an hour away, only the pass that follows a lost write at once can tell the wait
// that the key stands.
func TestAPassThatAnotherProcessOvertookRunsAgainAtOnce(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	writer, held := r.withheldWriter(t, "PRIV")
	writer.listenersRead = time.Millisecond
	start(t, writer)
	testwait.Receive(t, "the pass to send its key", held.Held())
	r.writer(time.Hour, nil).pass(t.Context())
	r.awaitKeys(t, "PRIV")
	held.Release()
	require.Equal(t, listedPrivate, testwait.Receive(t, "the wait to end", await(t, writer, "PRIV")))
}

// A pass that another process overtook does not mark the bucket synced, and a listener holds nobody
// to a bucket without that mark: no wait may end on a pass that leaves the bucket without it.
func TestAPassThatLeavesTheBucketUnmarkedEndsNoWait(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.setVisibility(t, "PRIV", "private")
	r.setVisibility(t, "PUB", "private")
	writer, held := r.withheldWriter(t, "PUB")
	compared := make(chan error, 1)
	go func() {
		_, err := writer.sync(t.Context())
		compared <- err
	}()
	testwait.Receive(t, "the comparison to send its key", held.Held())
	r.putByHand(t, "PUB")
	held.Release()
	require.NoError(t, testwait.Receive(t, "the comparison to end", compared))
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.ErrorIs(t, err, nats.ErrKeyNotFound, "the mark after the overtaken comparison")
	listed, _ := writer.lastListed()
	require.Empty(t, listed, "what the overtaken comparison told the waits")

	_, err = writer.sync(t.Context())
	require.NoError(t, err)
	_, err = kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.NoError(t, err, "the mark after the next comparison")
	listed, _ = writer.lastListed()
	require.Contains(t, listed, "PRIV")
}

func TestAPrivateProjectWhoseKeySomebodyDeletedEndsNoWait(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	writer := r.writer(time.Hour, nil)
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete("PUB"))
	r.exec(t, `update projects set visibility = 'private' where key = 'PUB'`)
	synced, err := writer.sync(t.Context())
	require.NoError(t, err)
	require.True(t, synced.Marked, "control: the comparison told the waits what the bucket holds")
	require.Equal(t, []envoybus.UnexplainedProject{{Project: "PUB"}}, synced.Unexplained)
	writer.listWait, writer.listenersRead = 200*time.Millisecond, time.Millisecond
	require.Equal(t, notListed, testwait.Receive(t, "the wait for a project without its key", await(t, writer, "PUB")))
}

func TestAKeyThatAPassLostEndsNoWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.setVisibility(t, "PRIV", "private")
	r.writer(time.Hour, nil).pass(t.Context())
	require.Equal(t, r.newestRow(t, "PRIV"), r.value(t, "PRIV"))
	unread := bustest.StartUnreadableKeys(t, r.server, topology.PrivateProjectsBucket)
	unread.Fail(bustest.LastRead, testnats.KVSubject(topology.PrivateProjectsBucket, "PRIV"), -1)
	r.server = unread.URL()
	writer, held := r.withheldWriter(t, "PRIV")
	type answer struct {
		synced envoybus.PrivateProjectsSync
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		synced, err := writer.sync(t.Context())
		answered <- answer{synced, err}
	}()
	testwait.Receive(t, "the write of the key as it stood", held.Held())
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete("PRIV"))
	held.Release()
	got := testwait.Receive(t, "the comparison", answered)
	require.NoError(t, got.err)
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Overtaken: true, Marked: true, Lost: []string{"PRIV"}}, got.synced)
	writer.listWait, writer.listenersRead = 200*time.Millisecond, time.Millisecond
	require.Equal(t, notListed, testwait.Receive(t, "the wait for a key that somebody deleted", await(t, writer, "PRIV")))
}

func TestARewriteWithoutAnAnswerHoldsUpNoWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	r.writer(time.Hour, nil).pass(t.Context())
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete("PUB"))
	require.NoError(t, switchTo(t.Context(), r.database, "PRIV", "public", "private"))
	writer, held := r.withheldWriter(t, "PUB")
	synced, err := writer.sync(t.Context())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	testwait.Receive(t, "the write of the deletion", held.Held())
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: true, RewritesFailed: true, Put: []string{"PRIV"}}, synced)
	writer.listWait, writer.listenersRead = 200*time.Millisecond, time.Millisecond
	require.Equal(t, listedPrivate, testwait.Receive(t, "the wait for the key that the pass wrote", await(t, writer, "PRIV")))
}

func (r *rig) withheldWriter(t *testing.T, key string) (*Writer, *testnats.Withheld) {
	t.Helper()
	proxy := testnats.StartProxy(t, r.server)
	held := proxy.Withhold("$KV."+topology.PrivateProjectsBucket+"."+key, "")
	behind := *r
	behind.server = proxy.URL()
	writer := r.writer(time.Hour, nil)
	writer.Bucket = behind.connect(t, "overtaken")
	return writer, held
}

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
					writer.report(outcomeOf(envoybus.PrivateProjectsSync{}, row.cause), row.cause)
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

// The key's delete marker is the record that NATS lists and no copy of the stream gives, so the pass ends at
// its listing.
func TestAKeyWhoseRecordNATSCannotReadIsNotWrittenAndIsCounted(t *testing.T) {
	r := newRig(t, dispatchAnswer())
	r.provision(t)
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Put("PRIV", []byte("1 committed"))
	require.NoError(t, err)
	require.NoError(t, kv.Delete("PRIV"))
	stored := func() uint64 {
		t.Helper()
		info, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
		require.NoError(t, err)
		return info.State.LastSeq
	}
	before := stored()
	reads := envoybustest.StartUnreadableCopies(t, r.server, topology.PrivateProjectsBucket)
	reads.Fail(envoybustest.LastRead, testnats.KVSubject(topology.PrivateProjectsBucket, "PRIV"), -1)
	r.server = reads.URL()
	r.bucket = r.connect(t, "unread")
	writer := r.writer(time.Hour, nil)
	var counted int64
	writer.Unreadable = func(keys int64) { counted += keys }

	writer.pass(t.Context())
	require.Equal(t, failed, writer.state)
	require.Contains(t, r.logs.Lines("was not brought up to date"), envoybustest.ErrUnreadableSubject.Error()+": PRIV")
	require.Equal(t, before, stored(), "the pass wrote to the bucket")
	require.Equal(t, int64(1), counted)

	reads.Heal()
	writer.pass(t.Context())
	r.awaitKeys(t, "PRIV")
	require.Equal(t, synced, writer.state)
	require.Equal(t, int64(1), counted, "a pass that wrote the key counted it")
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
