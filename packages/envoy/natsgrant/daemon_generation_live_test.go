//go:build natslive

package natsgrant_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The live half of the generation grant (daemon_generation_test.go), on the image the hub runs
// (testnats.HubImage) behind the auth service (natscallout.Start, deciding with its own Decide and
// scopeGrant), whose broker answers are the test's, as the reach test's are
// (TestEachConnectionReceivesOnlyItsTokensProjects): heldAccount's exchange entry lists PRIV for
// reachPerson, whom Dispatch answers a full member who sees PRIV. The auth service reads each
// connection's name from its CONNECT. A connection named for one generation of PRIV's private
// Dispatch consumer creates that fresh name on its filter, reads its info, pulls the message
// stored for it and acknowledges it. On the same connection the server refuses, each by name and
// with no answer: another generation's create, OTHER's consumer of that generation, and the fresh
// name's create with no filter and on OTHER's filter. A connection named for one generation of
// that consumer's probe creates that probe and is refused another generation's. The controls: a
// connection with no generation's name creates the fixed name and is refused the fresh one, and
// one named for OTHER's generation is refused it.
//
// CI's envoy-go (natslive) step runs this test; it needs docker.
func TestTheDaemonsGenerationConnectionReachesThatGenerationAloneOnTheHub(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url, _, _ := startReachServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	token := unsignedPlatformToken(heldAccount, time.Now().Add(time.Hour))
	startReachService(t, url, keys, string(config.NATSDaemon)+"/-/-="+heldAccount, natscallout.Deps{
		ServiceToken: verifyPlatformTokens(token),
		Exchange: func(account string) (string, []string, bool) {
			if account == heldAccount {
				return reachPerson, []string{reachPrivate}, true
			}
			return "", nil, false
		},
		Access: reachDispatchAccess,
		MemberKind: func(_ context.Context, person string) (string, time.Time, error) {
			if person == reachPerson {
				return projectaccess.MemberFull, time.Now(), nil
			}
			return projectaccess.MemberNone, time.Now(), nil
		},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})

	adminConn, _ := grantedConnection(t, url, adminSeed)
	h := &reachHub{url: url, admin: &reachClient{who: "the static admin", conn: adminConn}}
	h.adminJS = newReachJetStream(t, h.admin)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := h.adminJS.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
	}); err != nil {
		t.Fatalf("create %s: %v", bus.Stream, err)
	}
	// The private Dispatch consumer of issues: of the two private Dispatch kinds, the one named
	// -private-dispatch, beside -private-project.
	privateDispatch := func(c natsgrant.DaemonConsumer) bool {
		return c.Dispatch && c.Private && strings.HasSuffix(c.Name, "-private-dispatch")
	}
	consumer := tableConsumer(t, reachPrivate, privateDispatch)
	foreign := tableConsumer(t, reachOther, privateDispatch)
	h.store(t, ctx, sampleOf(t, consumer), reachPrivate+"'s message for "+consumer.Name)

	own, other := consumer.Name+"~"+ownGeneration, consumer.Name+"~"+otherGeneration
	foreignOwn := foreign.Name + "~" + ownGeneration
	for _, name := range []string{own, consumer.Name} {
		t.Cleanup(func() { h.deleteConsumer(t, name) })
	}

	generation := connectNamedDaemon(t, url, natsgrant.DaemonGenerationConnection(own), token)
	h.requirePulled(t, ctx, generation, newReachJetStream(t, generation), natsgrant.DaemonConsumer{Name: own, Filter: consumer.Filter})
	generation.requireUnanswered(t, generation.subscribe(t, generation.conn.NewInbox()),
		consumerCall(t, other, consumer.Filter, "create", ""),
		consumerCall(t, foreignOwn, foreign.Filter, "create", ""),
		consumerCall(t, own, "", "create", ""),
		consumerCall(t, own, foreign.Filter, "create", ""),
	)
	for _, name := range []string{other, foreignOwn} {
		if _, err := h.adminJS.Consumer(ctx, bus.Stream, name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("after the generation's refused creates, %s is there, or unread: %v", name, err)
		}
	}
	made, err := h.adminJS.Consumer(ctx, bus.Stream, own)
	if err != nil {
		t.Fatalf("the admin's read of %s: %v", own, err)
	}
	if filter := made.CachedInfo().Config.FilterSubject; filter != consumer.Filter {
		t.Fatalf("after the generation's refused creates, %s filters %s, want %s", own, filter, consumer.Filter)
	}

	probe, otherProbe := consumer.Probe+"~"+ownGeneration, consumer.Probe+"~"+otherGeneration
	prober := connectNamedDaemon(t, url, natsgrant.DaemonGenerationConnection(probe), token)
	requireProbeCreated(t, ctx, prober, probe, consumer.Filter)
	prober.requireUnanswered(t, prober.subscribe(t, prober.conn.NewInbox()),
		probeCall(t, prober.conn.NewInbox(), otherProbe, consumer.Filter))

	fixed := connectNamedDaemon(t, url, "legion-daemon "+reachPrivate, token)
	h.requirePulled(t, ctx, fixed, newReachJetStream(t, fixed), consumer)
	fixed.requireUnanswered(t, fixed.subscribe(t, fixed.conn.NewInbox()), consumerCall(t, own, consumer.Filter, "create", ""))

	elsewhere := connectNamedDaemon(t, url, natsgrant.DaemonGenerationConnection(foreignOwn), token)
	elsewhere.requireUnanswered(t, elsewhere.subscribe(t, elsewhere.conn.NewInbox()), consumerCall(t, foreignOwn, foreign.Filter, "create", ""))
}

// tableConsumer is the one consumer of project's table that is.
func tableConsumer(t *testing.T, project string, is func(natsgrant.DaemonConsumer) bool) natsgrant.DaemonConsumer {
	t.Helper()
	var found []natsgrant.DaemonConsumer
	for _, c := range daemonTable(t, project) {
		if is(c) {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s's table has %d consumers of the kind asked for, want one: %v", project, len(found), found)
	}
	return found[0]
}

// connectNamedDaemon connects to url as the Legion daemon does with its service token
// (connectReachDaemon), on a connection named name, as a daemon on fresh consumer names names the
// connection it makes every call on one generation on, until the server admits the connection.
// connectReach names every connection itself, so this one dials on its own.
func connectNamedDaemon(t *testing.T, url, name, token string) *reachClient {
	t.Helper()
	account, err := natscred.Identity(token)
	if err != nil {
		t.Fatal(err)
	}
	credential, _ := natscred.Service(projectaccesstest.StaticAccount(token))
	client := &reachClient{who: "the daemon's connection " + name}
	options := []natsgo.Option{
		credential, natsgo.CustomInboxPrefix(natsgrant.InboxPrefix(account)), natsgo.Name(name),
		natsgo.Timeout(5 * time.Second), natsgo.NoReconnect(),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			client.mu.Lock()
			client.violations = append(client.violations, err.Error())
			client.mu.Unlock()
		}),
	}
	var last error
	testwait.Eventually(t, "the hub to admit "+client.who, func() bool {
		client.conn, last = natsgo.Connect(url, options...)
		if last != nil {
			t.Logf("%s not admitted yet: %v", client.who, last)
		}
		return last == nil
	})
	t.Cleanup(client.conn.Close)
	return client
}
