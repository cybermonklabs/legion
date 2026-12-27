//go:build unix

package natsgrant_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type listenerLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *listenerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *listenerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

const (
	savedStartSession = "ses_saved_grant"
	savedStartTopic   = "notifications.github.o.r.push"
	noStore           = "the store of saved starts is"
)

func savedStartFilters() []string {
	return []string{contracts.LegacyAgentSubject(savedStartSession), savedStartTopic}
}

type savedStartRig struct {
	uri   string
	owner *bus.Client
	seeds map[string]string
}

func newSavedStartRig(t *testing.T, grants map[string]natsgrant.Permissions) *savedStartRig {
	t.Helper()
	r := &savedStartRig{seeds: map[string]string{}}
	var users []testnats.GrantedUser
	for role, grant := range grants {
		seed, public := testnats.User(t)
		r.seeds[role] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	r.uri = server.URL()
	owner, err := bus.ConnectOwningStream([]string{server.AdminURL})
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	r.owner = owner
	return r
}

func (r *savedStartRig) store(t *testing.T) natsgo.KeyValue {
	t.Helper()
	const first = "ses_first_of_the_store"
	subject := contracts.LegacyAgentSubject(first)
	full := r.listener(t, "full", &listenerLog{})
	start, err := full.Ensure(testwait.Context(t), first, []string{subject}, 0)
	require.NoError(t, err)
	stored, err := r.owner.JS().Publish(subject, []byte("first"))
	require.NoError(t, err)
	r.owe(t, full, first, start.Name, stored.Sequence)
	_, err = full.RestartAtFloor(testwait.Context(t), first, []string{subject})
	require.NoError(t, err)
	kv, err := r.owner.JS().KeyValue(bus.ConsumerRepairsBucket)
	require.NoError(t, err, "the store that a full listener makes at its first save")
	return kv
}

func (r *savedStartRig) listener(t *testing.T, role string, log *listenerLog, options ...bus.ConnectOption) *bus.SessionConsumers {
	t.Helper()
	options = append([]bus.ConnectOption{bus.WithClock(clocktest.New(time.Now()))}, options...)
	options = append(options, bus.WithCredential(testnats.SeedOption(t, r.seeds[role]), nil))
	if role == "edge" {
		options = append(options, bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix("example-edge")), bus.WithSavedStartsMadeElsewhere())
	}
	consumers, err := bus.ConnectSessionConsumers([]string{r.uri}, 0, slog.New(slog.NewJSONHandler(log, nil)), options...)
	require.NoError(t, err)
	t.Cleanup(consumers.Close)
	consumers.SetAckWait(time.Hour)
	return consumers
}

func (r *savedStartRig) publish(t *testing.T, body string) uint64 {
	t.Helper()
	stored, err := r.owner.JS().Publish(savedStartTopic, []byte(body))
	require.NoError(t, err)
	return stored.Sequence
}

func (r *savedStartRig) owe(t *testing.T, consumers *bus.SessionConsumers, session, name string, want uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	pull, err := consumers.Pull(ctx, session, name)
	require.NoError(t, err)
	msg, err := pull.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, want, msg.StreamSeq)
	pull.Stop()
	testwait.Eventually(t, "the message to wait for an ack and no request to wait", func() bool {
		info, err := consumers.Info(ctx, session)
		return err == nil && info.NumAckPending > 0 && info.NumWaiting == 0
	})
	testnats.AwaitConsumerStored(t, r.owner.Connection(), bus.Stream, name)
}

func (r *savedStartRig) register(t *testing.T, consumers *bus.SessionConsumers, start uint64) uint64 {
	t.Helper()
	_, create, err := consumers.Prepare(testwait.Context(t), savedStartSession, savedStartFilters(), start, 0, false)
	require.NoError(t, err)
	require.NotNil(t, create)
	made, err := create.Send(testwait.Context(t))
	require.NoError(t, err)
	return made.StartSeq
}

func savedStarts(t *testing.T, kv natsgo.KeyValue) []string {
	t.Helper()
	keys, err := kv.Keys()
	if !errors.Is(err, natsgo.ErrNoKeysFound) {
		require.NoError(t, err)
	}
	own := "restart." + base64.RawURLEncoding.EncodeToString([]byte(savedStartSession)) + "."
	return slices.DeleteFunc(keys, func(key string) bool { return !strings.HasPrefix(key, own) })
}

func TestAListenerSavesItsRestartsStartUnderItsOwnGrant(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"full", "edge"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			r := newSavedStartRig(t, map[string]natsgrant.Permissions{"full": natsgrant.Listener("example-host-a"), "edge": edge(t, "example-edge", "PRIV")})
			log := &listenerLog{}
			kv := r.store(t)
			ctx := testwait.Context(t)
			fake := clocktest.New(time.Now())
			ending := r.listener(t, role, log, bus.WithClock(fake))
			start, err := ending.Ensure(ctx, savedStartSession, savedStartFilters(), 0)
			require.NoError(t, err)
			unseen := r.publish(t, "unseen")
			r.owe(t, ending, savedStartSession, start.Name, unseen)

			whole, err := ending.RestartAtFloor(ctx, savedStartSession, savedStartFilters())
			require.NoError(t, err)
			require.True(t, whole.Created)
			require.Len(t, savedStarts(t, kv), 1, "the starts saved by a restart that ended well")
			fake.Advance(bus.SavedStartClearAfter)
			require.Empty(t, savedStarts(t, kv), "the starts saved, once their time is over")

			require.NotContains(t, log.String(), noStore)
		})
	}
}

func TestACutRestartUnderAListenersOwnGrantSkipsNoMessage(t *testing.T) {
	t.Parallel()
	ended := errors.New("the process ended")
	fail := func(string) error { return ended }
	for _, role := range []string{"full", "edge"} {
		for _, cut := range []struct {
			name string
			arm  func(*bus.SessionConsumers)
			ends error
		}{
			{"before its delete", func(ending *bus.SessionConsumers) { ending.SetDeleteSendFault(fail) }, ended},
			{"once its delete brought no answer", func(ending *bus.SessionConsumers) { ending.SetDeleteAnswerFault(fail) }, ended},
			{"once its create failed", func(ending *bus.SessionConsumers) { ending.SetCreateFault(fail) }, ended},
			{"after its create", func(*bus.SessionConsumers) {}, nil},
		} {
			t.Run(role+", "+cut.name, func(t *testing.T) {
				t.Parallel()
				r := newSavedStartRig(t, map[string]natsgrant.Permissions{"full": natsgrant.Listener("example-host-a"), "edge": edge(t, "example-edge", "PRIV")})
				log := &listenerLog{}
				kv := r.store(t)
				ctx := testwait.Context(t)
				ending := r.listener(t, role, log)
				start, err := ending.Ensure(ctx, savedStartSession, savedStartFilters(), 0)
				require.NoError(t, err)
				unseen := r.publish(t, "unseen")
				r.owe(t, ending, savedStartSession, start.Name, unseen)
				cut.arm(ending)
				_, err = ending.RestartAtFloor(ctx, savedStartSession, savedStartFilters())
				require.ErrorIs(t, err, cut.ends)
				ending.Close()
				require.Len(t, savedStarts(t, kv), 1, "the start that the ended listener saved")

				later := r.publish(t, "later")
				next := r.listener(t, role, log)
				_, create, err := next.Prepare(ctx, savedStartSession, savedStartFilters(), later, 0, false)
				require.NoError(t, err)
				if create != nil {
					_, err = create.Send(ctx)
					require.NoError(t, err)
				}
				_, err = next.RestartAtFloor(ctx, savedStartSession, savedStartFilters())
				require.NoError(t, err)
				pull, err := next.Pull(ctx, savedStartSession, start.Name)
				require.NoError(t, err)
				defer pull.Stop()
				msg, err := pull.Next(ctx)
				require.NoError(t, err)
				require.Equal(t, unseen, msg.StreamSeq, "the first message that the next listener delivers")
				require.NotContains(t, log.String(), noStore)
			})
		}
	}
}

func TestAListenerWithoutTheStoreServesAsBefore(t *testing.T) {
	t.Parallel()
	without := func(subjects ...string) natsgrant.Permissions {
		grant := natsgrant.Listener("example-host-a")
		kept := slices.DeleteFunc(slices.Clone(grant.Publish), func(allowed string) bool { return slices.Contains(subjects, allowed) })
		require.Len(t, kept, len(grant.Publish)-len(subjects), "the grant without %v", subjects)
		grant.Publish = kept
		return grant
	}
	for _, tc := range []struct {
		name  string
		grant natsgrant.Permissions
		made  bool
		line  string
	}{
		{name: "nobody made it and an edge listener may not", grant: edge(t, "example-edge", "PRIV"), line: "the store of saved starts is missing: this listener may not make its bucket"},
		{name: "nobody made it and the grant refuses its create", grant: without("$JS.API.STREAM.CREATE.KV_" + bus.ConsumerRepairsBucket), line: "the store of saved starts is missing: this listener's grant refuses the create of its bucket"},
		{name: "the grant refuses every call of it", grant: without(natsgrant.ConsumerRepairs()...), made: true, line: "the store of saved starts is not used until this listener starts again: this listener's grant refuses it"},
		{name: "the grant refuses its writes", grant: without("$KV." + bus.ConsumerRepairsBucket + ".>"), made: true, line: "the store of saved starts is not used until this listener starts again: this listener's grant refuses it"},
		{name: "the grant refuses its reads", grant: without("$JS.API.STREAM.MSG.GET.KV_" + bus.ConsumerRepairsBucket), made: true, line: "the store of saved starts is not used until this listener starts again: this listener's grant refuses it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			role := "listener"
			if strings.Contains(tc.name, "an edge listener") {
				role = "edge"
			}
			r := newSavedStartRig(t, map[string]natsgrant.Permissions{role: tc.grant, "full": natsgrant.Listener("example-host-b")})
			if tc.made {
				r.store(t)
			}
			log := &listenerLog{}
			ctx := testwait.Context(t)
			consumers := r.listener(t, role, log)
			start, err := consumers.Ensure(ctx, savedStartSession, savedStartFilters(), 0)
			require.NoError(t, err)
			unseen := r.publish(t, "unseen")
			r.owe(t, consumers, savedStartSession, start.Name, unseen)
			restarted, err := consumers.RestartAtFloor(ctx, savedStartSession, savedStartFilters())
			require.NoError(t, err)
			require.Equal(t, unseen, restarted.StartSeq)
			r.owe(t, consumers, savedStartSession, restarted.Name, unseen)

			require.NoError(t, r.owner.JS().DeleteConsumer(bus.Stream, restarted.Name))
			later := r.publish(t, "later")
			require.Equal(t, later, r.register(t, consumers, later))
			require.Equalf(t, 1, strings.Count(log.String(), noStore), "the lines on the store:\n%s", log.String())
			require.Contains(t, log.String(), tc.line)
			if tc.made {
				return
			}

			kv := r.store(t)
			info, err := consumers.Info(ctx, savedStartSession)
			require.NoError(t, err)
			r.owe(t, consumers, savedStartSession, info.Name, later)
			_, err = consumers.RestartAtFloor(ctx, savedStartSession, savedStartFilters())
			require.NoError(t, err)
			require.Len(t, savedStarts(t, kv), 1, "the starts that the listener saves once another one made the store")
		})
	}
}
