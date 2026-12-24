//go:build natslive

package natsgrant_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// grantedConnection connects to uri as the nkey user whose seed is seed, with options, and
// returns the connection with the asynchronous errors the server sends it, a refused publish's
// among them. It connects through testnats.AwaitConnectSeed, which makes the connect again when a
// try times out, until the test binary's deadline less testwait's margin, so a handshake a loaded
// machine answers late costs the row time and not its connection; a refusal of the connect fails
// the row, which needs the connection.
func grantedConnection(t *testing.T, uri, seed string, options ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append(options, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// refusedNaming waits for the server's permissions violation naming what, a fragment of its text
// such as `Publish to "x"`, among errs, passing over every other error, and fails the test at
// testwait's bound (testwait.Receive) when none comes.
func refusedNaming(t *testing.T, errs <-chan error, what string) {
	t.Helper()
	for {
		err := testwait.Receive(t, "the server's permissions violation naming "+what, errs)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), what) {
			return
		}
	}
}

// refusedRequest runs request on a goroutine of its own with a context under testnats.Context's,
// waits for the server's permissions violation naming what among errs (refusedNaming), then cancels
// the context and returns request's error. request makes a request the server refuses as a publish,
// and a refused publish gets no reply, so the violation, not a timeout of the request's own, is the
// event that ends it. A request the server accepted is sent no violation, however late its answer,
// so the wait for one fails and the request never reads as refused. request runs off the test
// goroutine, so it calls no method of t.
func refusedRequest(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	refusedNaming(t, errs, what)
	cancel()
	return testwait.Receive(t, "the refused request to return once its context was cancelled", returned)
}

// present reports whether the stream name exists on admin, read within ctx, failing the test on any
// read error but a not-found, so a stream nothing could read never reads as gone.
func present(t *testing.T, ctx context.Context, admin natsgo.JetStreamContext, name string) bool {
	t.Helper()
	_, err := admin.StreamInfo(name, natsgo.Context(ctx))
	require.True(t, err == nil || errors.Is(err, natsgo.ErrStreamNotFound), "read %s: %v", name, err)
	return err == nil
}

// nextMsg waits for sub's next message until the test binary's deadline less testwait's margin
// (testwait.Context), and fails the test naming what, the message it waited for, when none comes.
func nextMsg(t *testing.T, sub *natsgo.Subscription, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "gave up waiting for %s", what)
	return msg
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// awaitGone waits through testwait.Until for the stream name to be gone from admin, and fails the
// test naming what, the fact that deletes it, with the stream's last reading. A read that fails but
// for a not-found fails the test at once (present), so a stream nothing could read never reads as
// gone.
func awaitGone(t *testing.T, admin natsgo.JetStreamContext, name, what string) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, what, func() (string, bool) {
		if present(t, ctx, admin, name) {
			return name + " present", false
		}
		return name + " gone", true
	})
}

=======
// awaitGone waits through testwait.Until for the stream name to be gone from admin, and fails the
// test naming what, the fact that deletes it, with the stream's last reading. A read that fails but
// for a not-found fails the test at once (present), so a stream nothing could read never reads as
// gone.
func awaitGone(t *testing.T, admin natsgo.JetStreamContext, name, what string) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, what, func() (string, bool) {
		if present(t, ctx, admin, name) {
			return name + " present", false
		}
		return name + " gone", true
	})
}

// provisionedMaxBytes caps each store's byte limit when a row applies the topology: a test
// server's file store takes 75% of its disk's free space, which on a small disk is less than the
// table's limits add up to, and nats-server refuses a stream whose limit it cannot reserve.
const provisionedMaxBytes = 8 << 20

// provisionAsOperator applies the topology to the server at uri (testnats.ProvisionedConn) as the
// operator, the nkey user whose seed is seed and whose grant is everything: no grant of a listener,
// of Dispatch or of a host makes or changes a stream, so the notification stream and every bucket
// are there before a row's users connect, as the deployment's provisioning makes them. Each
// store's byte limit is capped at provisionedMaxBytes.
func provisionAsOperator(t *testing.T, uri, seed string) {
	t.Helper()
	conn, _ := grantedConnection(t, uri, seed)
	testnats.ProvisionedConn(t, conn, testnats.WithMaxBytesCap(provisionedMaxBytes))
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// The edge's consumer calls reach past its publish list, and this row pins how far, on the
// clustered hub's image (testnats.HubImage, nats-server 2.15.4): a narrowing of that reach fails
// it, and so does a widening of the publish list it reads against. On a stream with the production
// subjects, which the topology makes (provisionAsOperator) and a shared listener's user writes:
//   - a direct publish of the edge's on another project's role subject is refused, and a push
//     consumer the edge creates over a message it stored delivers that message on the same subject;
//   - a consumer the edge creates on another project's Dispatch event, which the shared user
//     stored, delivers that event to the edge's own inbox;
//   - a push consumer whose deliver subject the stream carries is refused as a cycle;
//   - the edge updates another listener's durable to deliver to its own inbox, and deletes it;
//   - a subscription to the relay subjects under deliver.> is refused, and so is one to a subject
//     two tokens past the prefix, while one to a single session's relay subject is admitted and
//     receives what is published there. nats-server 2.15.4 checks a subscription against the
//     allow list as a filter (client.go:3474-3480, Sublist.MatchFilter at sublist.go:565-596), and
//     the entry notifications.envoy.deliver.* covers one token past the prefix, not ">".
func TestTheEdgeGrantsConsumerCallsReachPastItsPublishList(t *testing.T) {
	edgeSeed, edgeKey := testnats.User(t)
	sharedSeed, sharedKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	edge, shared := edge(t, "m", "PRIV"), natsgrant.Listener("shared")
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: sharedKey, Publish: shared.Publish, Subscribe: shared.Subscribe},
		testnats.StaticUser{NKey: readerKey, Publish: []string{"example.unused"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	provisionAsOperator(t, uri, adminSeed)
	owner, err := bus.Connect([]string{uri}, bus.WithName("shared"), bus.WithEnvironment(testnats.SeedOnly(sharedSeed)))
	require.NoError(t, err, "the shared listener's user connects")
	t.Cleanup(owner.Close)
	const durable = "listener-shared"
	ownerJS, err := owner.Conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = ownerJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: durable, DeliverSubject: owner.Conn.NewInbox(), FilterSubjects: []string{"notifications.dispatch.>"}, AckPolicy: natsgo.AckExplicitPolicy,
	}, natsgo.Context(ctx))
	require.NoError(t, err, "the shared listener's user creates its durable")
	reader, _ := grantedConnection(t, uri, readerSeed)
	edgeConn, edgeErrs := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	edgeJS, err := edgeConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	t.Run("a push consumer delivers on a subject the grant does not publish", func(t *testing.T) {
		const target, own = "notifications.role.INFRA.x", "notifications.agent.ses_edge_own"
		received, err := reader.SubscribeSync(target)
		require.NoError(t, err)
		require.NoError(t, reader.FlushWithContext(ctx))
		require.NoError(t, edgeConn.Publish(target, []byte("published directly")))
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		refusedNaming(t, edgeErrs, `Publish to "`+target+`"`)
		_, err = edgeJS.Publish(own, []byte("stored by the edge"), natsgo.Context(ctx))
		require.NoError(t, err, "the edge stores a message on its own agent subject")
		_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Name: "edge-reach", FilterSubject: own, DeliverSubject: target, AckPolicy: natsgo.AckNonePolicy,
		}, natsgo.Context(ctx))
		require.NoError(t, err, "the edge creates a push consumer delivering on %s", target)
		msg := nextMsg(t, received, "the edge's push consumer's delivery on "+target)
		require.Equal(t, "stored by the edge", string(msg.Data), "the reader received the edge's direct publish, which the server refused")
	})
	t.Run("it reads another project's stored Dispatch event", func(t *testing.T) {
		const event = "notifications.dispatch.issue.INFRA.INFRA-1.comment.created"
		_, err := ownerJS.Publish(event, []byte("another project's event"), natsgo.Context(ctx))
		require.NoError(t, err, "the shared user stores another project's Dispatch event")
		inbox := natsgrant.EdgeInboxPrefix("m") + ".read"
		read, err := edgeConn.SubscribeSync(inbox)
		require.NoError(t, err)
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Name: "edge-read", FilterSubject: event, DeliverSubject: inbox, AckPolicy: natsgo.AckNonePolicy,
		}, natsgo.Context(ctx))
		require.NoError(t, err, "the edge creates a consumer on %s", event)
		msg := nextMsg(t, read, "the delivery of "+event+" to the edge's inbox by the edge's consumer")
		require.Equal(t, "another project's event", string(msg.Data))
	})
	t.Run("a deliver subject the stream carries is refused as a cycle", func(t *testing.T) {
		_, err := edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Name: "edge-cycle", FilterSubject: "notifications.agent.ses_edge_own", DeliverSubject: "notifications.dispatch.issue.INFRA.INFRA-1.comment.created", AckPolicy: natsgo.AckNonePolicy,
		}, natsgo.Context(ctx))
		require.Error(t, err)
		require.Contains(t, err.Error(), "cycle")
	})
	t.Run("it updates and deletes another listener's durable", func(t *testing.T) {
		stolen := natsgrant.EdgeInboxPrefix("m") + ".stolen"
		_, err := edgeJS.UpdateConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Durable: durable, DeliverSubject: stolen, FilterSubjects: []string{"notifications.dispatch.>"}, AckPolicy: natsgo.AckExplicitPolicy,
		}, natsgo.Context(ctx))
		require.NoError(t, err, "the edge updates %s", durable)
		info, err := ownerJS.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		require.NoError(t, err)
		require.Equal(t, stolen, info.Config.DeliverSubject, "%s delivers to the edge's inbox", durable)
		require.NoError(t, edgeJS.DeleteConsumer(bus.Stream, durable, natsgo.Context(ctx)), "the edge deletes %s", durable)
		_, err = ownerJS.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		require.ErrorIs(t, err, natsgo.ErrConsumerNotFound, "%s is still there", durable)
	})
	t.Run("a subscription under deliver.> is refused", func(t *testing.T) {
		const wide, twoTokens, oneToken = bus.DeliverSubjectPrefix + ">", bus.DeliverSubjectPrefix + "x.y", bus.DeliverSubjectPrefix + "x"
		_, err := edgeConn.SubscribeSync(wide)
		require.NoError(t, err)
		_, err = edgeConn.SubscribeSync(twoTokens)
		require.NoError(t, err)
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		refusedNaming(t, edgeErrs, `Subscription to "`+wide+`"`)
		refusedNaming(t, edgeErrs, `Subscription to "`+twoTokens+`"`)
		// Control: a subscription to one session's relay subject is admitted and receives a frame
		// published there.
		relay, err := edgeConn.SubscribeSync(oneToken)
		require.NoError(t, err)
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		require.NoError(t, owner.Conn.Publish(oneToken, []byte("one token")))
		require.NoError(t, owner.Conn.FlushWithContext(ctx))
		msg := nextMsg(t, relay, "a frame on "+oneToken+" at the edge's subscription to it")
		require.Equal(t, "one token", string(msg.Data))
	})
}

// One edge machine answers another machine's relay frame and reads only its own receipts
// (natsgrant.EdgeRelayReplyPrefix), on the clustered hub's image (nats-server 2.15.4): edge-a
// publishes a frame on a session's relay subject with a reply subject of its own family, as the
// machine holding the session's consumer does; edge-b, serving the session's relay socket, reads
// the frame and answers it, and edge-a receives the answer. edge-b's subscription to edge-a's
// receipt family is refused naming the family, and edge-b reads its own family's receipt, the
// control that a subscription edge-b holds is delivered.
func TestAnEdgeMachineAnswersAnotherMachinesFrameAndReadsOnlyItsOwnReceipts(t *testing.T) {
	aSeed, aKey := testnats.User(t)
	bSeed, bKey := testnats.User(t)
	a, b := edge(t, "edge-a", "PRIV"), edge(t, "edge-b", "PRIV")
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: aKey, Publish: a.Publish, Subscribe: a.Subscribe},
		testnats.StaticUser{NKey: bKey, Publish: b.Publish, Subscribe: b.Subscribe},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	aConn, _ := grantedConnection(t, uri, aSeed)
	bConn, bErrs := grantedConnection(t, uri, bSeed)
	familyOf := func(machine string) string { return natsgrant.EdgeRelayReplyPrefix(machine) + ".>" }
	receiptOf := func(machine string) string { return natsgrant.EdgeRelayReplyPrefix(machine) + ".n1.t1" }
	const session = "notifications.envoy.deliver.ses_s"
	receipts, err := aConn.SubscribeSync(familyOf("edge-a"))
	require.NoError(t, err)
	ownOfB, err := bConn.SubscribeSync(familyOf("edge-b"))
	require.NoError(t, err)
	frames, err := bConn.SubscribeSync(session)
	require.NoError(t, err)
	require.NoError(t, aConn.FlushWithContext(ctx))
	require.NoError(t, bConn.FlushWithContext(ctx))

	require.NoError(t, aConn.PublishRequest(session, receiptOf("edge-a"), []byte("a frame")))
	require.NoError(t, aConn.FlushWithContext(ctx))
	frame := nextMsg(t, frames, "edge-b's read of the frame on "+session)
	require.Equal(t, receiptOf("edge-a"), frame.Reply)
	require.NoError(t, frame.Respond([]byte("done")))
	require.NoError(t, bConn.FlushWithContext(ctx))
	answer := nextMsg(t, receipts, "edge-b's answer at edge-a on "+receiptOf("edge-a"))
	require.Equal(t, "done", string(answer.Data))

	_, err = bConn.SubscribeSync(familyOf("edge-a"))
	require.NoError(t, err)
	require.NoError(t, bConn.FlushWithContext(ctx))
	refusedNaming(t, bErrs, `Subscription to "`+familyOf("edge-a")+`"`)
	require.NoError(t, bConn.Publish(receiptOf("edge-b"), []byte("edge-b's own")))
	require.NoError(t, bConn.FlushWithContext(ctx))
	own := nextMsg(t, ownOfB, "edge-b's read of its own receipt")
	require.Equal(t, "edge-b's own", string(own.Data))
}

// A publish of a Dispatch event on the edge listener's connection is refused by the server: the
// event never reaches a subscriber, the connection is told of the violation naming the subject,
// and the server logs it. The same publish under the listener's grant is accepted and reaches the
// subscriber, which shows the subscriber would have seen the edge's had the server let it through.
// That the edge's event reached no subscriber is read off a marker the edge publishes after it on
// its own agent subject: a connection's messages reach a subscriber in the order they were
// published (publishOutcome), so the subscriber, which takes every notification topic, receives
// the marker with nothing before it.
func TestTheEdgeCannotPublishADispatchEvent(t *testing.T) {
	const subject = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const marker = "notifications.agent.marker"
	edgeSeed, edgeKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("example-hub")
	server, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: readerKey, Publish: []string{"example.unused"}, Subscribe: []string{"notifications.>"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)

	reader, _ := grantedConnection(t, uri, readerSeed)
	events, err := reader.SubscribeSync("notifications.>")
	require.NoError(t, err)
	require.NoError(t, reader.FlushWithContext(ctx))

	accepted, acceptedErrs := grantedConnection(t, uri, listenerSeed)
	require.NoError(t, accepted.Publish(subject, []byte("from the listener")))
	require.NoError(t, accepted.FlushWithContext(ctx))
	msg := nextMsg(t, events, "the listener's publish of "+subject+" at the subscriber")
	require.Equal(t, subject, msg.Subject, "the subscriber's first message")
	require.Equal(t, "from the listener", string(msg.Data))
	select {
	case err := <-acceptedErrs:
		t.Fatalf("the server refused the listener's publish of %s: %v", subject, err)
	default:
	}

	refused, refusedErrs := grantedConnection(t, uri, edgeSeed)
	require.NoError(t, refused.Publish(subject, []byte("from the edge")))
	require.NoError(t, refused.Publish(marker, []byte("the edge's marker")))
	require.NoError(t, refused.FlushWithContext(ctx))
	told := testwait.Receive(t, "the server's refusal of the edge's publish of "+subject, refusedErrs)
	require.True(t, errors.Is(told, natsgo.ErrPermissionViolation), "the edge's connection was told %v, want a permissions violation", told)
	require.Contains(t, told.Error(), `Publish to "`+subject+`"`)
	next := nextMsg(t, events, "the edge's marker on "+marker+" at the subscriber, without which nothing shows its publish of "+subject+" did not reach it")
	if next.Subject != marker {
		t.Fatalf("the edge's publish reached the subscriber before its marker: %s %q", next.Subject, next.Data)
	}
	// nats-server writes the violation's log line as it refuses the publish, before it reads the
	// marker, but the line reaches the docker daemon the log is read from through the container's
	// output, which the marker's delivery does not wait for, so the read waits for the line.
	testwait.Until(t, "the server's log line of a publish violation naming "+subject, func() (string, bool) {
		logs, err := server.Logs(context.Background())
		require.NoError(t, err)
		defer logs.Close()
		logged, err := io.ReadAll(logs)
		require.NoError(t, err)
		return string(logged), strings.Contains(string(logged), `Publish Violation`) && strings.Contains(string(logged), `Subject "`+subject+`"`)
	})
}

// edgeOwnLanes is one subject of each lane natsgrant.Edge("m", ["PRIV"]) publishes among the
// notification topics: the agent subjects, project PRIV's role subjects and its Legion report
// subject, the relay subjects, the relay receipts - another machine's here, which the listener
// serving a relay socket answers on -, the resume lane, and the exception lanes of the agent
// subjects and of PRIV's role subjects.
var edgeOwnLanes = []string{
	"notifications.agent.x",
	"notifications.role.PRIV.x",
	"notifications.legion.PRIV.reports",
	"notifications.envoy.deliver.x",
	"notifications.envoy.relayreply.other.x",
	"notifications.envoy.resume.x",
	"notifications.envoy.exceptions.notifications.agent.x",
	"notifications.envoy.exceptions.notifications.role.PRIV.x",
}

// edgeRefusedLanes are notification topics the edge's grant does not publish: the kept role lane
// and its drain cursors, a role of another project, a role in the form that names no project, the
// Legion wake topic, the Legion report subject of a project it does not serve, a Slack topic, and
// the exception lane of a GitHub topic.
var edgeRefusedLanes = []string{
	"notifications.envoy.kept.role.x",
	"notifications.envoy.kept.cursor.x",
	"notifications.role.INFRA.x",
	"notifications.role.legion-infra-controller",
	"notifications.legion.wake",
	"notifications.legion.INFRA.reports",
	"notifications.slack.x",
	"notifications.envoy.exceptions.notifications.github.acme.pub.pr.1.opened",
}

// publishOutcome publishes once on each of subjects, in order, as the nkey user whose seed is
// seed, and then once on a sentinel, and returns the subjects reader received before the sentinel
// and the subjects the server refused naming them. A connection's messages reach a subscriber in
// the order they were published, so a publish the reader has not received by the time the
// sentinel arrives was not accepted; each such subject must then be named by a permissions
// violation, and one that is neither received nor refused fails the test naming it.
func publishOutcome(t *testing.T, uri, seed string, reader *natsgo.Subscription, subjects []string) (accepted, refused []string) {
	t.Helper()
	const sentinel = "notifications.agent.sentinel"
	conn, errs := grantedConnection(t, uri, seed)
	for _, subject := range append(slices.Clone(subjects), sentinel) {
		require.NoError(t, conn.Publish(subject, []byte(subject)))
	}
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	for {
		msg := nextMsg(t, reader, "the sentinel "+sentinel+" at the reader, without which no publish reads as accepted")
		if msg.Subject == sentinel {
			break
		}
		accepted = append(accepted, msg.Subject)
	}
	pending := map[string]bool{}
	for _, subject := range subjects {
		if !slices.Contains(accepted, subject) {
			pending[subject] = true
		}
	}
	for len(pending) > 0 {
		err := testwait.Receive(t, fmt.Sprintf("the server's refusal of each publish the reader did not receive; neither delivered nor refused yet: %v", pending), errs)
		_, quoted, found := strings.Cut(err.Error(), `Publish to "`)
		subject, _, closed := strings.Cut(quoted, `"`)
		if errors.Is(err, natsgo.ErrPermissionViolation) && found && closed && pending[subject] {
			delete(pending, subject)
			refused = append(refused, subject)
		}
	}
	return accepted, refused
}

// An edge listener's user, rendered natsgrant.Edge("m", ["PRIV"]) on the clustered hub's image
// (nats-server 2.15.4), publishes each of its own lanes and is refused every other notification
// topic named here, each refusal naming its subject. The same publishes as a listener's user
// (natsgrant.Listener) are each accepted and received, which shows the reader sees an accepted
// publish on every one of these subjects: a refusal of the edge's is its grant's, not a subject the
// reader cannot see.
func TestTheEdgeGrantPublishesOnlyItsOwnLanes(t *testing.T) {
	edgeSeed, edgeKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("m")
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: readerKey, Publish: []string{"example.unused"}, Subscribe: []string{"notifications.>"}},
	), []string{"-js"}, false)
	reader, _ := grantedConnection(t, uri, readerSeed)
	received, err := reader.SubscribeSync("notifications.>")
	require.NoError(t, err)
	require.NoError(t, reader.FlushWithContext(testnats.Context(t)))
	subjects := slices.Concat(edgeOwnLanes, edgeRefusedLanes)

	accepted, refused := publishOutcome(t, uri, listenerSeed, received, subjects)
	require.Empty(t, refused, "the listener's grant was refused publishes, so the reader cannot show an accepted one")
	require.Equal(t, subjects, accepted, "the reader did not receive every publish the listener's grant accepted")

	accepted, refused = publishOutcome(t, uri, edgeSeed, received, subjects)
	var wrongly []string
	for _, subject := range edgeRefusedLanes {
		if slices.Contains(accepted, subject) {
			wrongly = append(wrongly, subject)
		}
	}
	if len(wrongly) > 0 {
		t.Errorf("the edge's grant accepted the publishes on %s, which it must refuse", strings.Join(wrongly, ", "))
	}
	var lost []string
	for _, subject := range edgeOwnLanes {
		if slices.Contains(refused, subject) {
			lost = append(lost, subject)
		}
	}
	if len(lost) > 0 {
		t.Errorf("the edge's grant refused the publishes on %s, its own lanes", strings.Join(lost, ", "))
	}
	require.Equal(t, edgeOwnLanes, accepted, "the edge's accepted publishes, in order")
}
