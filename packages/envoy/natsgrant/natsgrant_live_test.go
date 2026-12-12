//go:build natslive

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

// The edge's consumer calls reach past its publish list, and this row pins how far, on the
// clustered hub's image (testnats.HubImage, nats-server 2.15.3): a narrowing of that reach fails
// it, and so does a widening of the publish list it reads against. On a stream with the production
// subjects, which a shared listener's user owns:
//   - a direct publish of the edge's on another project's role subject is refused, and a push
//     consumer the edge creates over a message it stored delivers that message on the same subject;
//   - a consumer the edge creates on another project's Dispatch event, which the shared user
//     stored, delivers that event to the edge's own inbox;
//   - a push consumer whose deliver subject the stream carries is refused as a cycle;
//   - the edge updates another listener's durable to deliver to its own inbox, and deletes it;
//   - a subscription to the relay subjects under deliver.> is admitted and delivered a subject of
//     two tokens past the prefix, where a subscription to that subject itself is refused.
func TestTheEdgeGrantsConsumerCallsReachPastItsPublishList(t *testing.T) {
	edgeSeed, edgeKey := testnats.User(t)
	sharedSeed, sharedKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	edge, shared := edge(t, "m", "PRIV"), natsgrant.Listener("shared")
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: sharedKey, Publish: shared.Publish, Subscribe: shared.Subscribe},
		testnats.StaticUser{NKey: readerKey, Publish: []string{"example.unused"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("shared"), bus.WithEnvironment(testnats.SeedOnly(sharedSeed)))
	require.NoError(t, err, "the shared listener's user creates the stream")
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
	t.Run("a subscription under deliver.> is admitted and gets two tokens past the prefix", func(t *testing.T) {
		const twoTokens = "notifications.envoy.deliver.x.y"
		wide, err := edgeConn.SubscribeSync(bus.DeliverSubjectPrefix + ">")
		require.NoError(t, err)
		_, err = edgeConn.SubscribeSync(twoTokens)
		require.NoError(t, err)
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		refusedNaming(t, edgeErrs, `Subscription to "`+twoTokens+`"`)
		require.NoError(t, owner.Conn.Publish(twoTokens, []byte("two tokens")))
		require.NoError(t, owner.Conn.FlushWithContext(ctx))
		msg := nextMsg(t, wide, "a delivery to the edge's subscription under deliver.>")
		require.Equal(t, twoTokens, msg.Subject)
	})
}

// One edge machine answers another machine's relay frame and reads only its own receipts
// (natsgrant.EdgeRelayReplyPrefix), on the clustered hub's image (nats-server 2.15.3): edge-a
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
// notification topics: the agent subjects, project PRIV's role subjects, the relay subjects, the
// relay receipts - another machine's here, which the listener serving a relay socket answers on -,
// the resume lane, and the exception lanes of the agent subjects and of PRIV's role subjects.
var edgeOwnLanes = []string{
	"notifications.agent.x",
	"notifications.role.PRIV.x",
	"notifications.envoy.deliver.x",
	"notifications.envoy.relayreply.other.x",
	"notifications.envoy.resume.x",
	"notifications.envoy.exceptions.notifications.agent.x",
	"notifications.envoy.exceptions.notifications.role.PRIV.x",
}

// edgeRefusedLanes are notification topics the edge's grant does not publish: the kept role lane
// and its drain cursors, a role of another project, a role in the form that names no project, the
// Legion wake topic, a Slack topic, and the exception lane of a GitHub topic.
var edgeRefusedLanes = []string{
	"notifications.envoy.kept.role.x",
	"notifications.envoy.kept.cursor.x",
	"notifications.role.INFRA.x",
	"notifications.role.legion-infra-controller",
	"notifications.legion.wake",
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
// (nats-server 2.15.3), publishes each of its own lanes and is refused every other notification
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

// The Legion state snapshot travels under the grants as they are, so it needs no new one: with
// users holding natsgrant.Dispatch, natsgrant.Daemon and natsgrant.Listener, on the hub's image and
// a stream the listener's user owns,
//   - the daemon's user creates its request durable, a pull consumer filtered on its project's
//     request subject alone (contracts.LegionStateRequestedSubject), as the daemon opens it;
//   - Dispatch's user publishes a snapshot request on Dispatch's lane as the Legion intake does,
//     an Envoy envelope stored under the request's id (bus.Client.PublishStoredAck), and the
//     stream acknowledges it;
//   - the daemon's user pulls the request from its durable and acknowledges it;
//   - Dispatch's user creates the Legion intake's durable (bus.DispatchLegionStateDurable) over
//     every state lane, delivering to an inbox of its own;
//   - the listener's user publishes a part of the answer on the daemon's state lane as the
//     listener's publish route does, and Dispatch's durable delivers it to Dispatch's user, who
//     acknowledges it.
//
// The server's configuration renders each grant's allows, as the rows above do, and not its
// denies: the row reads those apart, and neither the request subject nor the state lane is denied
// to the user that publishes it.
func TestTheSnapshotPathNeedsNoNewGrant(t *testing.T) {
	listenerSeed, listenerKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	daemonSeed, daemonKey := testnats.User(t)
	listener, dispatch, daemon := natsgrant.Listener("m"), natsgrant.Dispatch("d"), natsgrant.Daemon()
	const project, token, requestID = "INFRA", "infra", "5b0e8c1d-2f3a-4b6c-8d9e-0a1b2c3d4e5f"
	request, lane := contracts.LegionStateRequestedSubject(project), contracts.LegionStateSubject(token)
	for _, denied := range dispatch.PublishDeny {
		require.False(t, server.SubjectMatchesFilter(request, denied), "Dispatch's grant denies %s by %q", request, denied)
	}
	for _, denied := range listener.PublishDeny {
		require.False(t, server.SubjectMatchesFilter(lane, denied), "the listener's grant denies %s by %q", lane, denied)
	}
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: dispatchKey, Publish: dispatch.Publish, Subscribe: dispatch.Subscribe},
		testnats.StaticUser{NKey: daemonKey, Publish: daemon.Publish, Subscribe: daemon.Subscribe},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener"), seedEnvironment(listenerSeed))
	require.NoError(t, err, "the listener's user creates the stream")
	t.Cleanup(owner.Close)

	daemonConn, daemonErrs := grantedConnection(t, uri, daemonSeed)
	daemonJS, err := daemonConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	durable := "legion-go-" + project + "-state-requests"
	_, err = daemonJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: request, DeliverPolicy: natsgo.DeliverNewPolicy, AckPolicy: natsgo.AckExplicitPolicy,
		InactiveThreshold: time.Hour,
	}, natsgo.Context(ctx))
	require.NoError(t, err, "the daemon's user creates its request durable on %s", request)
	requests, err := daemonJS.PullSubscribe(request, durable, natsgo.Bind(bus.Stream, durable))
	require.NoError(t, err, "the daemon's user binds its request durable")

	dispatchClient, err := bus.Connect([]string{uri}, bus.WithName("dispatch"), seedEnvironment(dispatchSeed))
	require.NoError(t, err, "Dispatch's user connects")
	t.Cleanup(dispatchClient.Close)
	payload, err := json.Marshal(map[string]string{"project": project, "requestId": requestID, "requestedAt": time.Now().UTC().Format(time.RFC3339Nano)})
	require.NoError(t, err)
	ack, err := dispatchClient.PublishStoredAck(ctx, request, contracts.Envelope{
		EventID: requestID, Source: "dispatch", SourceEventID: requestID, Topic: request, DedupeKey: requestID,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: project + " legion_state.requested", Payload: string(payload), TraceID: requestID,
	}, requestID)
	require.NoError(t, err, "Dispatch's user publishes the snapshot request on %s", request)
	require.NotZero(t, ack.Sequence, "the stream acknowledged the request with no sequence")

	fetched, err := requests.Fetch(1, natsgo.Context(ctx))
	require.NoError(t, err, "the daemon's user pulls the request")
	require.Len(t, fetched, 1)
	require.Equal(t, request, fetched[0].Subject)
	require.Equal(t, requestID, fetched[0].Header.Get(natsgo.MsgIdHdr), "the request's message id")
	require.NoError(t, fetched[0].AckSync(natsgo.Context(ctx)), "the daemon's user acknowledges the request")

	dispatchJS, err := dispatchClient.Conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	inbox := dispatchClient.Conn.NewInbox()
	parts, err := dispatchClient.Conn.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, dispatchClient.Conn.FlushWithContext(ctx))
	_, err = dispatchJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: bus.DispatchLegionStateDurable, DeliverSubject: inbox,
		FilterSubject: contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix,
		DeliverPolicy: natsgo.DeliverNewPolicy, AckPolicy: natsgo.AckExplicitPolicy, AckWait: 2 * time.Minute, MaxAckPending: 256,
	}, natsgo.Context(ctx))
	require.NoError(t, err, "Dispatch's user creates the Legion intake's durable")

	part := fmt.Sprintf(`{"project":%q,"run":"8d1e5b2a-6c3f-4a97-b0e4-2f7c9a1d5e63","stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47","at":"2026-12-11T21:04:12.345678Z","snapshot":{"requestId":%q,"part":0}}`,
		project, requestID)
	_, err = owner.PublishAckWithin(ctx, contracts.Envelope{
		EventID: "part-0", Source: "agent", SourceEventID: "part-0", Topic: lane, DedupeKey: "legion-state-snapshot:" + requestID + ":part-0",
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: project + " state snapshot " + requestID + " part-0", Payload: part, TraceID: "part-0",
	})
	require.NoError(t, err, "the listener's user publishes the part on %s", lane)
	delivered := nextMsg(t, parts, "the part at Dispatch's durable")
	require.Equal(t, lane, delivered.Subject)
	var envelope contracts.Envelope
	require.NoError(t, json.Unmarshal(delivered.Data, &envelope))
	require.Equal(t, part, envelope.Payload)
	require.NoError(t, delivered.AckSync(natsgo.Context(ctx)), "Dispatch's user acknowledges the part")
	select {
	case err := <-daemonErrs:
		t.Fatalf("the server told the daemon's connection %v", err)
	default:
	}
}
