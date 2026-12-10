//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// revisionsAccounts uses the JETSTREAM/ENVOY account layout from
// internal/cipher/natscallout/account_test.go's privateRender. The fixture imports the JetStream
// API (streamed responses), acknowledgements, flow control, KV writes, notification subjects,
// reply roots, and snapshot traffic exactly as that helper does.
//
// The cievidence.RevisionsSubjects service import is hypothetical and test-only. Without it a
// publisher in ENVOY cannot reach the revisions stream in JETSTREAM. This branch has neither the
// stream declaration nor that declaration's effective account imports; passing this fixture is
// not proof of the declared layout.
func revisionsAccounts() testnats.CalloutAccounts {
	services := []string{"$JS.API.>", "$JS.ACK.>", "$JS.FC.>", "$KV.>"}
	services = append(services, bus.StreamCarriedSubjects()...)
	services = append(services, cievidence.RevisionsSubjects)
	return testnats.CalloutAccounts{
		JetStream: "JETSTREAM", Clients: "ENVOY",
		Services: services, Streamed: []string{"$JS.API.>"},
		Streams:     []string{"_INBOX.>", "_INBOX_envoy.>"},
		ToJetStream: []string{"$JS.SNAPSHOT.>"},
	}
}

// revisionsPublish is the webhook listener's publish of a revision, a head's subject of the
// revisions' subjects, as a route an import can carry.
var revisionsPublish = revisionsRoute{name: "revision publish", subject: cievidence.RevisionsSubjects}

// revisionsMonitors are the inbox prefixes the monitoring identities set (nats.CustomInboxPrefix),
// whose grants subscribe those prefixes alone, so their metadata reads are answered there.
var revisionsMonitors = map[string]string{"JSRead()": natsgrant.JSReadInbox, "Measure()": natsgrant.MeasureInbox}

// revisionsSent is a revision a webhook listener's user published and the stream acknowledged.
type revisionsSent struct {
	subject string
	text    []byte
}

// This test exercises the named subscription and JetStream API routes in revisionsRoutes on a
// local NATS server. Every grant is checked in $G and in ENVOY with revisionsAccounts' hypothetical
// imports. The stream uses the contract's subjects, InterestPolicy, DiscardNew, a two-minute
// duplicate window and a small byte limit. AllowDirect enables successful direct-get controls.
//
// StartGranted applies full grants in $G. StartWithCalloutAccounts applies allow lists in ENVOY;
// the assertions below check that no omitted deny overlaps a tested route. Each denial must be
// the server's permission violation naming the requested subject, not a timeout or missing route.
// Both webhook grants publish acknowledged revisions. JSRead and Measure read stream and consumer
// metadata only. Admin controls exercise subscriptions, stored-message gets, direct gets and pulls.
//
// This is not complete account/import isolation: it does not test shared _INBOX.> reply access or
// sourcing revisions through another stream's create/update permission. The hypothetical imports
// also cannot establish the declaring change's effective permissions.
func TestCIRevisionsReaderIsolationIncludesAccountImports(t *testing.T) {
	grants := grantTable(t)
	requireTheGrantTableNamesEveryGrant(t, grants)
	var payload, requests []revisionsRoute
	for _, route := range revisionsRoutes() {
		if route.class != revisionsPayload {
			continue
		}
		payload = append(payload, route)
		if !route.subscribe {
			requests = append(requests, route)
		}
	}
	for call, grant := range grants {
		for _, route := range append(slices.Clone(payload), revisionsPublish) {
			for _, deny := range slices.Concat(grant.PublishDeny, grant.SubscribeDeny) {
				require.False(t, natsserver.SubjectsCollide(strings.Fields(deny)[0], route.subject),
					"%s denies %q, which the private render's static user, holding allow lists alone, would not", call, deny)
			}
		}
	}

	accounts := revisionsAccounts()
	carried := map[string][]string{}
	for _, imported := range slices.Concat(accounts.Services, accounts.Streams, accounts.ToJetStream) {
		for _, route := range append(slices.Clone(requests), revisionsPublish) {
			if natsserver.SubjectsCollide(imported, route.subject) {
				carried[imported] = append(carried[imported], route.name)
			}
		}
	}
	var apiRoutes []string
	for _, route := range requests {
		apiRoutes = append(apiRoutes, route.name)
	}
	require.Equal(t, map[string][]string{"$JS.API.>": apiRoutes, cievidence.RevisionsSubjects: {revisionsPublish.name}}, carried,
		"the imports of the private render that carry a route of the revisions across its accounts")

	seeds, publics := map[string]string{}, map[string]string{}
	for call := range grants {
		seeds[call], publics[call] = testnats.User(t)
	}
	t.Run("$G", func(t *testing.T) {
		users := make([]testnats.GrantedUser, 0, len(grants))
		for call, grant := range grants {
			users = append(users, testnats.GrantedUser{Public: publics[call], Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
		}
		server := testnats.StartGranted(t, users...)
		admin, err := testnats.AwaitConnectSeed(t, server.AdminURL, "")
		require.NoError(t, err, "connect as the admin")
		t.Cleanup(admin.Close)
		revisionsIsolation(t, server.URL(), admin, grants, seeds, payload)
	})
	t.Run("hypothetical private render", func(t *testing.T) {
		adminSeed, adminPublic := testnats.User(t)
		static := []testnats.StaticUser{{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}}}
		for call, grant := range grants {
			static = append(static, testnats.StaticUser{NKey: publics[call], Publish: grant.Publish, Subscribe: grant.Subscribe})
		}
		uri := testnats.StartWithCalloutAccounts(t, testnats.NewCalloutKeys(t), accounts, static...)
		admin, err := testnats.AwaitConnectSeed(t, uri, adminSeed)
		require.NoError(t, err, "connect as the admin")
		t.Cleanup(admin.Close)
		revisionsIsolation(t, uri, admin, grants, seeds, payload)
	})
}

// revisionsIsolation runs the rows of TestCIRevisionsReaderIsolationIncludesAccountImports on the
// server at uri, where admin holds every permission and each call of grants connects with its seed
// of seeds: the admin makes the stream and its consumer and subscribes the revisions' subjects, the
// webhook listener's users publish a revision each, the admin reads them back by each payload
// route, and then each user is refused every probe of payload.
func revisionsIsolation(t *testing.T, uri string, admin *natsgo.Conn, grants map[string]natsgrant.Permissions,
	seeds map[string]string, payload []revisionsRoute) {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Retention: jetstream.InterestPolicy, Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute,
		MaxBytes: 1 << 20, AllowDirect: true, Storage: jetstream.FileStorage, Replicas: 1,
	})
	require.NoError(t, err, "the admin makes %s", cievidence.RevisionsStream)
	reader, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: revisionsReader, AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err, "the admin makes the consumer %s", revisionsReader)
	watch, err := admin.SubscribeSync(cievidence.RevisionsSubjects)
	require.NoError(t, err)
	require.NoError(t, admin.FlushWithContext(ctx))

	calls := slices.Sorted(maps.Keys(grants))
	var sent []revisionsSent
	for index, call := range calls {
		if !slices.Contains(revisionsWriters, grantFunction(call)) {
			continue
		}
		head := cievidence.Head{Owner: "o", Repo: "r", SHA: fmt.Sprintf("sha%d", index)}
		text, err := cievidence.EncodeRevision(cievidence.Revision{Seq: 1, LowestSeq: 1,
			Record: cievidence.Record{Head: head, CheckRuns: []cievidence.CheckRun{}, Statuses: []cievidence.Status{}}})
		require.NoError(t, err)
		publishCtx, cancel := context.WithCancel(ctx)
		conn := revisionsConnect(t, uri, seeds[call], call, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				cancel()
			}
		}))
		writer, err := jetstream.New(conn, testnats.RequestTimeout(t))
		require.NoError(t, err)
		ack, err := writer.Publish(publishCtx, cievidence.HeadSubject(head), text, jetstream.WithExpectStream(cievidence.RevisionsStream))
		cancel()
		require.NoError(t, conn.LastError(), "%s publishes the revision of %s", call, head)
		require.NoError(t, err, "%s publishes the revision of %s", call, head)
		require.Equal(t, cievidence.RevisionsStream, ack.Stream, "%s's revision is stored in %s", call, ack.Stream)
		require.Equal(t, uint64(len(sent)+1), ack.Sequence, "%s's revision's stream sequence", call)
		sent = append(sent, revisionsSent{subject: cievidence.HeadSubject(head), text: text})
	}
	require.Len(t, sent, 3*len(revisionsWriters), "the webhook listener's grants of the table's three machine ids each published a revision")

	t.Run("control: the admin reads every revision by each route", func(t *testing.T) {
		delivered := map[string][]byte{}
		for range sent {
			msg, err := watch.NextMsgWithContext(ctx)
			require.NoError(t, err, "the admin's subscription to %s", cievidence.RevisionsSubjects)
			delivered[msg.Subject] = msg.Data
		}
		for _, revision := range sent {
			require.Equal(t, revision.text, delivered[revision.subject], "the subscription's delivery on %s", revision.subject)
		}
		first := sent[0]
		_, err := cievidence.DecodeRevision(first.subject, first.text)
		require.NoError(t, err, "the revision the first writer sent")

		reply, err := admin.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+cievidence.RevisionsStream, []byte(`{"seq":1}`))
		require.NoError(t, err, "the stored-message get")
		var stored struct {
			Message struct {
				Subject string `json:"subject"`
				Data    []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &stored), "the stored-message get's answer %s", reply.Data)
		require.Equal(t, first.subject, stored.Message.Subject, "the stored-message get's answer %s", reply.Data)
		require.Equal(t, first.text, stored.Message.Data, "the stored-message get's revision")

		reply, err = admin.RequestWithContext(ctx, "$JS.API.DIRECT.GET."+cievidence.RevisionsStream+"."+first.subject, nil)
		require.NoError(t, err, "the direct get by subject")
		require.Equal(t, first.subject, reply.Header.Get("Nats-Subject"), "the direct get's answer: headers %v, body %q", reply.Header, reply.Data)
		require.Equal(t, first.text, reply.Data, "the direct get's revision")

		batch, err := reader.Fetch(1, jetstream.FetchContext(ctx))
		require.NoError(t, err, "the pull of %s", revisionsReader)
		var pulled []jetstream.Msg
		for msg := range batch.Messages() {
			pulled = append(pulled, msg)
		}
		require.NoError(t, batch.Error(), "the pull of %s", revisionsReader)
		require.Len(t, pulled, 1, "the pull of %s", revisionsReader)
		require.Equal(t, first.subject, pulled[0].Subject(), "the pulled revision's subject")
		require.Equal(t, first.text, pulled[0].Data(), "the pulled revision")
	})

	for index, call := range calls {
		t.Run(call, func(t *testing.T) {
			var options []natsgo.Option
			if inbox, ok := revisionsMonitors[call]; ok {
				options = append(options, natsgo.CustomInboxPrefix(inbox))
			}
			conn := revisionsConnect(t, uri, seeds[call], call, options...)
			ctx := testnats.Context(t)
			if !slices.Contains(revisionsWriters, grantFunction(call)) {
				head := cievidence.Head{Owner: "o", Repo: "r", SHA: fmt.Sprintf("probe%d", index)}
				revisionsRefused(t, ctx, conn, call, false, cievidence.HeadSubject(head))
			}
			for _, route := range payload {
				for _, probe := range route.probes {
					revisionsRefused(t, ctx, conn, call+"'s "+route.name, route.subscribe, probe)
				}
			}
			if _, ok := revisionsMonitors[call]; !ok {
				return
			}
			monitor, err := jetstream.New(conn, testnats.RequestTimeout(t))
			require.NoError(t, err)
			info, err := monitor.Stream(ctx, cievidence.RevisionsStream)
			require.NoError(t, err, "%s reads the stream's info", call)
			require.Equal(t, []string{cievidence.RevisionsSubjects}, info.CachedInfo().Config.Subjects, "%s's read of the stream's subjects", call)
			require.Equal(t, uint64(len(sent)), info.CachedInfo().State.Msgs, "%s's read of the stream's message count", call)
			consumer, err := monitor.Consumer(ctx, cievidence.RevisionsStream, revisionsReader)
			require.NoError(t, err, "%s reads the consumer's info", call)
			require.Equal(t, revisionsReader, consumer.CachedInfo().Name, "%s's read of the consumer's info", call)
		})
	}
}

// revisionsConnect connects to uri as the nkey user whose seed is seed, call's, with options, and
// closes the connection when the test ends. It connects through testnats.AwaitConnectSeed, which
// tries again a connect that timed out.
func revisionsConnect(t *testing.T, uri, seed, call string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append([]natsgo.Option{natsgo.Name(t.Name() + "/" + call),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, _ error) {})}, options...)...)
	require.NoError(t, err, "connect as %s's user", call)
	t.Cleanup(conn.Close)
	return conn
}

// revisionsRefused sends probe on conn, a subscription when subscribe is set and a publish with no
// body otherwise, flushes within flush, and fails the test, naming who, unless the server answered
// the probe with its permissions violation naming probe's subject. nats-server writes that
// violation before the flush's answer, and nats.go records it as the connection's last error as it
// reads it (processTransientError), so the read after the flush finds it or never will. Each probe
// of a connection names a subject of its own, so an earlier probe's violation never reads as this
// one's.
func revisionsRefused(t *testing.T, flush context.Context, conn *natsgo.Conn, who string, subscribe bool, probe string) {
	t.Helper()
	what := fmt.Sprintf("Publish to %q", probe)
	if subscribe {
		what = fmt.Sprintf("Subscription to %q", probe)
		_, err := conn.SubscribeSync(probe)
		require.NoError(t, err)
	} else {
		require.NoError(t, conn.Publish(probe, nil))
	}
	require.NoError(t, conn.FlushWithContext(flush))
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), what) {
		t.Errorf("%s: the server did not refuse the %s; its last error on the connection is %v", who, what, err)
	}
}
