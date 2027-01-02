//go:build natslive

package publish_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/publish"
)

var start = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

const (
	token             = "infra"
	otherToken        = "acme"
	session           = "ses_publish"
	streamMessageSize = 4 << 10
)

type rig struct {
	cluster   *testnats.Cluster
	seed      string
	adminKey  string
	daemonKey string
	admin     jetstream.JetStream
	ctx       context.Context
}

func daemonGrant() natsgrant.Permissions {
	grant := natsgrant.Daemon()
	grant.Publish = append(slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool { return subject == contracts.LegionStateSubject("*") }),
		contracts.LegionStateSubject(token),
		contracts.LegionWorkerSubject(token),
		"notifications.legion."+token+"."+native.AgentInputSegment+"."+native.AgentInputVersion+".>",
	)
	return grant
}

func userEntry(nkey string, grant natsgrant.Permissions) string {
	rules := func(allow, deny []string) string {
		quoted := func(subjects []string) string {
			out := make([]string, len(subjects))
			for i, subject := range subjects {
				out[i] = fmt.Sprintf("%q", subject)
			}
			return strings.Join(out, ", ")
		}
		if len(deny) == 0 {
			return fmt.Sprintf("{ allow: [%s] }", quoted(allow))
		}
		return fmt.Sprintf("{ allow: [%s], deny: [%s] }", quoted(allow), quoted(deny))
	}
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: %s, subscribe: %s } }",
		nkey, rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny))
}

func startRig(t *testing.T) *rig {
	t.Helper()
	return startRigWith(t, daemonGrant())
}

func startRigWith(t *testing.T, grant natsgrant.Permissions) *rig {
	t.Helper()
	_, adminKey := testnats.User(t)
	daemonSeed, daemonKey := testnats.User(t)
	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	config := fmt.Sprintf("authorization {\n  users = [\n    %s\n    %s\n  ]\n}\nno_auth_user: %q\n",
		userEntry(adminKey, everything), userEntry(daemonKey, grant), adminKey)
	cluster := testnats.StartClusterConfig(t, 3, config)
	conn := testnats.Connect(t, cluster.Servers[1].URL())
	t.Cleanup(conn.Close)
	admin, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return &rig{cluster: cluster, seed: daemonSeed, adminKey: adminKey, daemonKey: daemonKey, admin: admin, ctx: testwait.Context(t)}
}

func narrowedDaemonGrant(t *testing.T) natsgrant.Permissions {
	t.Helper()
	grant := daemonGrant()
	held := len(grant.Publish)
	grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool {
		return subject == "$JS.API.STREAM.INFO."+bus.Stream || subject == "$JS.API.STREAM.MSG.GET."+bus.Stream
	})
	require.Len(t, grant.Publish, held-2, "Daemon() holds STREAM.INFO and STREAM.MSG.GET of %s to take out", bus.Stream)
	return grant
}

func (r *rig) createStream(t *testing.T, change func(*natsgo.StreamConfig), routed ...string) {
	t.Helper()
	r.cluster.CreateStream(t, bustest.DeployedThreeCopyStream(func(config *natsgo.StreamConfig) {
		config.Discard = natsgo.DiscardNew
		if change != nil {
			change(config)
		}
	}))
	for _, subject := range routed {
		r.cluster.AwaitStream(t, bus.Stream, subject)
	}
}

func (r *rig) createStreamWithout(t *testing.T, subjects []string) {
	t.Helper()
	r.createStream(t, func(config *natsgo.StreamConfig) {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(pattern string) bool {
			return slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(pattern, subject) })
		})
	}, contracts.AgentSubject("INFRA", session))
}

func (r *rig) daemon(t *testing.T, member int, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return r.daemonAt(t, r.cluster.Servers[member].URL(), options...)
}

func (r *rig) daemonAt(t *testing.T, uri string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, r.seed, append([]natsgo.Option{natsgo.Name(t.Name())}, options...)...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func publisher(t *testing.T, conn *natsgo.Conn) (*publish.Publisher, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(start)
	p, err := publish.New(conn, publish.Options{Clock: fake})
	require.NoError(t, err)
	return p, fake
}

func (r *rig) messages(t *testing.T) uint64 {
	t.Helper()
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	return stream.CachedInfo().State.Msgs
}

type row struct {
	subject string
	nonce   publish.Nonce
	id      publish.PublicationID
	env     listenerwire.Envelope
}

func newRow(t *testing.T, subject, dedupeKey string) row {
	t.Helper()
	nonce := publish.NewNonce()
	id, err := publish.NewPublicationID(dedupeKey, subject, nonce)
	require.NoError(t, err)
	return row{subject: subject, nonce: nonce, id: id, env: envelope(subject, dedupeKey)}
}

func envelope(subject, dedupeKey string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID:        "evt-" + dedupeKey,
		Source:         "envoy",
		SourceEventID:  dedupeKey,
		Topic:          subject,
		DedupeKey:      dedupeKey,
		IssuedAt:       start.UnixMilli(),
		PayloadSummary: "the daemon's message",
		TraceID:        "trace-" + dedupeKey,
	}
}

func (row row) stored(ctx context.Context, p *publish.Publisher) (publish.Stored, error) {
	return p.Stored(ctx, row.subject, row.id, row.env)
}

func requireRefused(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var refused *publish.Refused
	require.ErrorAs(t, err, &refused, "the publish's error is no refusal")
	require.Equal(t, reason, refused.Reason, "the refusal's reason, of %v", err)
}

func requireOutage(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var outage *publish.Outage
	require.ErrorAs(t, err, &outage, "the publish's error is no outage")
	require.Equal(t, reason, outage.Reason, "the outage's reason, of %v", err)
}

type lane struct {
	name     string
	subjects func(t *testing.T, token string) []string
}

var stateLane = lane{name: "state", subjects: func(_ *testing.T, token string) []string {
	return []string{contracts.LegionStateSubject(token)}
}}

var agentInputLane = lane{name: "agent-input", subjects: func(t *testing.T, token string) []string {
	var subjects []string
	for _, kind := range []string{native.AgentInputInstruction, native.AgentInputControl} {
		subject, err := native.AgentInputSubject(token, session, kind)
		require.NoError(t, err)
		subjects = append(subjects, subject)
	}
	return subjects
}}

var lanes = []lane{stateLane, agentInputLane}

func onEachLane(t *testing.T, run func(t *testing.T, l lane)) {
	t.Helper()
	for _, l := range lanes {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			run(t, l)
		})
	}
}

func keyOf(key, subject string) string {
	return key + ":" + subject[strings.LastIndexByte(subject, '.')+1:]
}

// The first publish of a state row and of a worker row is stored at a sequence of its own, as the
// envelope's JSON under the row's publication id as its Nats-Msg-Id, and the outbox's retry of the
// row under the same id answers duplicate with that first sequence while the stream keeps one copy.
// It catches a Publisher that publishes under no id or another one, whose retry the stream stores
// again as a second copy, one that answers a duplicate as a failure or with a sequence of its own,
// one that stores a body readers cannot decode as the envelope, and one that refuses the worker
// lane as a subject no builder made.
func TestAStateOrWorkerRowIsStoredOnceAndItsRetryAnswersDuplicateWithTheFirstSequence(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	rows := []row{
		newRow(t, contracts.LegionStateSubject(token), "state:INFRA:1"),
		newRow(t, contracts.LegionWorkerSubject(token), "worker:INFRA:1"),
	}
	r.createStream(t, nil, rows[0].subject, rows[1].subject)
	p, _ := publisher(t, r.daemon(t, 0))
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)

	for _, row := range rows {
		first, err := row.stored(r.ctx, p)
		require.NoError(t, err, row.subject)
		require.Equal(t, publish.ResultStored, first.Result, row.subject)
		require.NotZero(t, first.Sequence, row.subject)

		again, err := row.stored(r.ctx, p)
		require.NoError(t, err, row.subject)
		require.Equal(t, publish.Stored{Result: publish.ResultDuplicate, Sequence: first.Sequence}, again, row.subject)

		held, err := stream.GetMsg(r.ctx, first.Sequence)
		require.NoError(t, err, row.subject)
		require.Equal(t, row.subject, held.Subject)
		require.Equal(t, string(row.id), held.Header.Get(jetstream.MsgIDHeader))
		var body listenerwire.Envelope
		require.NoError(t, json.Unmarshal(held.Data, &body), row.subject)
		require.Equal(t, row.env, body)
	}
	require.Equal(t, uint64(2), r.messages(t))
}

// Each kind of the daemon's agent-input family, an instruction and a control to one session, is
// stored under its own id, and the retry of each answers duplicate with its own first sequence,
// the stream keeping one copy of each. It catches a Publisher that refuses the family as a subject
// no builder made, or that reads one kind's subject as another's.
func TestAnInstructionAndAControlAreStoredOnceAndTheirRetriesAnswerDuplicate(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	var rows []row
	for _, kind := range []string{native.AgentInputInstruction, native.AgentInputControl} {
		subject, err := native.AgentInputSubject(token, session, kind)
		require.NoError(t, err)
		rows = append(rows, newRow(t, subject, "input:INFRA:"+kind))
	}
	r.createStream(t, nil, rows[0].subject, rows[1].subject)
	p, _ := publisher(t, r.daemon(t, 0))

	for _, input := range rows {
		first, err := input.stored(r.ctx, p)
		require.NoError(t, err, input.subject)
		require.Equal(t, publish.ResultStored, first.Result, input.subject)
		require.NotZero(t, first.Sequence, input.subject)
		again, err := input.stored(r.ctx, p)
		require.NoError(t, err, input.subject)
		require.Equal(t, publish.Stored{Result: publish.ResultDuplicate, Sequence: first.Sequence}, again, input.subject)
	}
	require.Equal(t, uint64(2), r.messages(t))
}

// The daemon's agent-input instruction and its state row, each stored under the daemon's grant, are
// all that the daemon's connection publishes, and the stream holds each once. It catches a Stored
// that asks for a charge of a sender budget before it publishes: nats.go counts that request among
// the connection's publishes, though the server refuses its subject.
func TestAStoredMessageTakesNoCharge(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	instruction, err := native.AgentInputSubject(token, session, native.AgentInputInstruction)
	require.NoError(t, err)
	state := contracts.LegionStateSubject(token)
	r.createStream(t, nil, instruction, state)
	conn := r.daemon(t, 0)
	p, _ := publisher(t, conn)

	sent := conn.Stats().OutMsgs
	for _, row := range []row{newRow(t, instruction, "input:INFRA:uncharged"), newRow(t, state, "state:INFRA:uncharged")} {
		stored, err := row.stored(r.ctx, p)
		require.NoError(t, err, row.subject)
		require.Equal(t, publish.ResultStored, stored.Result, row.subject)
	}
	require.Equal(t, sent+2, conn.Stats().OutMsgs, "the daemon's connection published something beside its two rows")
	require.Equal(t, uint64(2), r.messages(t))
}

// A session that can name a row's dedupe key and destination publishes first, into the stream,
// under the bus's forward id of the two (bus.ForwardMsgID), which carries no nonce. The row's own
// publish is still stored, at a new sequence, as a message whose Nats-Msg-Id is the row's
// PublicationID with its nonce, and the outbox's retry of the row answers duplicate with that
// first sequence while the stream keeps the two messages. It catches a publication id built
// without the row's nonce: the stream would answer the row's publish as a duplicate of the
// session's message, and the outbox would finish the row with nothing of the daemon's stored.
func TestAMessageUnderTheRowsKeyAndSubjectWithoutTheNonceDoesNotTakeTheRowsID(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStream(t, nil, subjects...)
		p, _ := publisher(t, r.daemon(t, 0))
		stream, err := r.admin.Stream(r.ctx, bus.Stream)
		require.NoError(t, err)
		for _, subject := range subjects {
			dedupeKey := keyOf("INFRA:taken", subject)
			row := newRow(t, subject, dedupeKey)
			nonceless := bus.ForwardMsgID(dedupeKey, subject)
			require.NotEqual(t, nonceless, string(row.id), "the row's id carries its nonce")

			body, err := json.Marshal(envelope(subject, dedupeKey))
			require.NoError(t, err)
			taken, err := r.admin.PublishMsg(r.ctx, &natsgo.Msg{Subject: subject, Data: body}, jetstream.WithMsgID(nonceless))
			require.NoError(t, err)
			require.False(t, taken.Duplicate)

			own, err := row.stored(r.ctx, p)
			require.NoError(t, err)
			require.Equal(t, publish.ResultStored, own.Result, subject)
			require.Greater(t, own.Sequence, taken.Sequence)
			held, err := stream.GetMsg(r.ctx, own.Sequence)
			require.NoError(t, err)
			require.Equal(t, string(row.id), held.Header.Get(jetstream.MsgIDHeader), "the id the row's message is stored under")

			again, err := row.stored(r.ctx, p)
			require.NoError(t, err)
			require.Equal(t, publish.Stored{Result: publish.ResultDuplicate, Sequence: own.Sequence}, again)
		}
		require.Equal(t, uint64(2*len(subjects)), r.messages(t))
	})
}

// A message past the server's max payload is refused by nats.go before it is sent, and one below
// it that is past the stream's largest message is refused by the stream; each is a refusal for its
// size, on the state lane and on the agent-input family's instruction and control alike, each lane
// a subtest, and the stream holds none of them. It catches a Publisher that reads either as an
// outage, which the outbox would send again for as long as the row lives.
func TestAPayloadTooLargeForTheServerOrTheStreamIsRefused(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStream(t, func(config *natsgo.StreamConfig) { config.MaxMsgSize = streamMessageSize }, subjects...)
		conn := r.daemon(t, 0)
		p, _ := publisher(t, conn)

		for _, subject := range subjects {
			server := newRow(t, subject, keyOf("INFRA:past-the-server", subject))
			server.env.Payload = strings.Repeat("x", int(conn.MaxPayload())+1)
			_, err := server.stored(r.ctx, p)
			requireRefused(t, err, publish.ReasonTooLarge)
			require.ErrorIs(t, err, natsgo.ErrMaxPayload)

			stream := newRow(t, subject, keyOf("INFRA:past-the-stream", subject))
			stream.env.Payload = strings.Repeat("x", 2*streamMessageSize)
			_, err = stream.stored(r.ctx, p)
			requireRefused(t, err, publish.ReasonTooLarge)
			var answered *jetstream.APIError
			require.ErrorAs(t, err, &answered)
			require.Equal(t, jetstream.JSErrCodeStreamMessageExceedsMaximum, answered.ErrorCode)
		}
		require.Zero(t, r.messages(t))
	})
}

// A publish to another project's state lane or agent-input family, subjects the daemon's grant
// leaves out, is refused for the grant: the server's permissions violation of the subject, which
// reaches the connection's error handler and never the publish, ends the publish at once, with its
// acknowledgement wait on a fake that nothing moves, and the stream holds nothing. Each lane is a
// subtest, the family's instruction and control alike. The handler the connection had before the
// Publisher still hears each violation. It catches a Publisher that waits out the acknowledgement
// wait and answers an outage, which the outbox would send again for as long as the row lives, one
// that installs no handler and so never hears the violation, and one that replaces the caller's
// handler rather than calling it.
func TestASubjectOutsideTheGrantIsRefusedAtTheServersPermissionsViolation(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, otherToken)
		r.createStream(t, nil, subjects...)
		heard := make(chan error, len(subjects))
		p, _ := publisher(t, r.daemon(t, 0, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case heard <- err:
			default:
			}
		})))

		for _, subject := range subjects {
			_, err := newRow(t, subject, keyOf("ACME:1", subject)).stored(r.ctx, p)
			requireRefused(t, err, publish.ReasonOutsideGrant)
			require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
			callers := testwait.Receive(t, "the connection's own error handler to hear the violation of "+subject, heard)
			require.ErrorIs(t, callers, natsgo.ErrPermissionViolation)
			require.Contains(t, callers.Error(), `Publish to "`+subject+`"`)
		}
		require.Zero(t, r.messages(t))
	})
}

func TestADelayedPermissionDenialDoesNotRefuseALaterPublishAfterAGrantChange(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(otherToken)
	r.createStream(t, nil, subject)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	blocked := make(chan struct{})
	released := make(chan struct{})
	processed := make(chan struct{}, 2)
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	const sentinel = "permission.block.dispatcher"
	conn := r.daemonAt(t, proxy.URL(), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		if strings.Contains(err.Error(), sentinel) {
			close(blocked)
			<-released
		}
		processed <- struct{}{}
	}))
	require.NoError(t, conn.Publish(sentinel, nil))
	testwait.Receive(t, "the caller's error handler blocking the callback dispatcher", blocked)
	p, fake := publisher(t, conn)
	first := newRow(t, subject, "denied-before-grant")
	firstResult := make(chan error, 1)
	go func() {
		_, err := first.stored(r.ctx, p)
		firstResult <- err
	}()
	testwait.Until(t, "the denied publish's error parsed behind the caller's blocked callback", func() (error, bool) {
		err := conn.LastError()
		return err, err != nil && strings.Contains(err.Error(), subject)
	})
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireOutage(t, testwait.Receive(t, "the expired first publish", firstResult), publish.ReasonNoAcknowledgement)
	require.Zero(t, r.messages(t))

	grant := daemonGrant()
	grant.Publish = append(slices.Clone(grant.Publish), subject)
	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	config := fmt.Sprintf("authorization {\n  users = [\n    %s\n    %s\n  ]\n}\nno_auth_user: %q\n",
		userEntry(r.adminKey, everything), userEntry(r.daemonKey, grant), r.adminKey)
	require.NoError(t, r.cluster.ReloadMember(t, 0, config))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	second := newRow(t, subject, "allowed-after-grant")
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	sequence := stream.CachedInfo().State.LastSeq + 1
	ack := proxy.WithholdPublishAck(bus.Stream, sequence)
	type result struct {
		stored publish.Stored
		err    error
	}
	secondResult := make(chan result, 1)
	go func() {
		stored, err := second.stored(r.ctx, p)
		secondResult <- result{stored: stored, err: err}
	}()
	testwait.Receive(t, "the granted second publish's stored acknowledgement", ack.Held())
	release()
	testwait.Receive(t, "the original sentinel callback", processed)
	testwait.Receive(t, "the expired first publish's permission callback", processed)
	ack.Release()
	got := testwait.Receive(t, "the granted second publish", secondResult)
	var refused *publish.Refused
	if errors.As(got.err, &refused) {
		t.Errorf("the first publish's denial permanently refused the second: %v", got.err)
	}
	held, err := stream.GetLastMsgForSubject(r.ctx, subject)
	require.NoError(t, err)
	require.Equal(t, second.id, publish.PublicationID(held.Header.Get(jetstream.MsgIDHeader)))
	require.Equal(t, uint64(1), r.messages(t))
	require.NoError(t, got.err, "the granted second publish must receive its own stored answer")
	require.Equal(t, publish.ResultStored, got.stored.Result)
	require.Equal(t, held.Sequence, got.stored.Sequence)
	require.Empty(t, processed, "each original error reaches the caller once")
}

// A publish to the state lane or the agent-input family of a stream configured without them draws
// "no responders", and the read of the stream's configuration confirms the stream does not capture
// the subject: a refusal, with nothing stored. Each lane is a subtest, the family's instruction
// and control alike; the stream's configuration leaves out every pattern that captures a subject
// of the lane. It catches a Publisher that reads every "no responders" answer as an outage, which
// the outbox would send again for as long as the row lives.
func TestASubjectTheStreamsConfigurationConfirmsItDoesNotCaptureIsRefused(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStreamWithout(t, subjects)
		p, _ := publisher(t, r.daemon(t, 0))

		for _, subject := range subjects {
			_, err := newRow(t, subject, keyOf("INFRA:uncaptured", subject)).stored(r.ctx, p)
			requireRefused(t, err, publish.ReasonUncaptured)
			require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
		}
		require.Zero(t, r.messages(t))
	})
}

// The daemon's user holds Daemon() with its two lanes' publishes and neither STREAM.INFO nor
// STREAM.MSG.GET of the notification stream (narrowedDaemonGrant). A publish to the state lane or
// the agent-input family of a stream configured without them draws "no responders", and the server
// refuses the read of the stream's configuration that would confirm the subject uncaptured: an
// outage the read could not confirm, never a refusal, with nothing stored. The read ends at the
// server's refusal of it, with the publish's acknowledgement wait on a fake that nothing moves.
// Each lane is a subtest, the family's instruction and control alike. Catches: a Stored that takes
// a "no responders" answer as a refusal with no read that confirms it, which would drop a row the
// stream takes once it captures the subject, and one whose refused read waits out the
// acknowledgement wait.
func TestUnderTheNarrowedDaemonGrantANoRespondersAnswerIsAnUnconfirmedOutage(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRigWith(t, narrowedDaemonGrant(t))
		subjects := l.subjects(t, token)
		r.createStreamWithout(t, subjects)
		p, _ := publisher(t, r.daemon(t, 0))

		for _, subject := range subjects {
			_, err := newRow(t, subject, keyOf("INFRA:narrowed", subject)).stored(r.ctx, p)
			requireOutage(t, err, publish.ReasonUnconfirmed)
			require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
			require.ErrorIs(t, err, natsgo.ErrPermissionViolation, "the read's refusal by the server")
		}
		require.Zero(t, r.messages(t))
	})
}

// The server answers "no responders", so nothing took the publish, and the call's wait ends while
// the read of the stream's configuration is still unanswered. The stream does not capture the
// subject, so that read would have made a refusal. It catches a call that answers its ended wait as
// a publish that the stream may hold.
func TestAWaitThatEndsDuringTheConfirmingReadIsAnUnconfirmedOutage(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStreamWithout(t, subjects)
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		p, fake := publisher(t, r.daemonAt(t, proxy.URL()))
		for _, subject := range subjects {
			held := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
			answered := make(chan error, 1)
			go func() {
				_, err := newRow(t, subject, keyOf("INFRA:slow-read", subject)).stored(r.ctx, p)
				answered <- err
			}()
			testwait.Receive(t, "the read of the stream's configuration held", held.Held())
			fake.Advance(publish.DefaultAcknowledgementWait)
			err := testwait.Receive(t, "the publish to "+subject+" to end at its wait", answered)
			requireOutage(t, err, publish.ReasonUnconfirmed)
			require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
			held.Release()
		}
		require.Zero(t, r.messages(t))
	})
}

// A publish while the cluster holds no notification stream draws "no responders", and the read of
// the stream's configuration that would confirm the subject uncaptured finds no stream, or gets the
// answer about another one: an outage, since a stream created again takes the same publish. It
// catches a Publisher that reads a "no responders" answer as a refusal without the confirmation,
// which would drop every row sent while the stream is away.
func TestANoRespondersAnswerNoReadOfTheStreamConfirmsIsAnOutage(t *testing.T) {
	t.Parallel()
	const other = "OTHER"
	grant := daemonGrant()
	grant.Publish = append(grant.Publish, "$JS.API.STREAM.INFO."+other)
	r := startRigWith(t, grant)
	r.cluster.CreateStream(t, natsgo.StreamConfig{Name: other, Subjects: []string{"other"}, Replicas: 3})
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+bus.Stream)
	p, _ := publisher(t, r.daemonAt(t, relay.URL()))

	_, err := newRow(t, contracts.LegionStateSubject(token), "state:INFRA:no-stream").stored(r.ctx, p)
	requireOutage(t, err, publish.ReasonUnconfirmed)
	require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	require.ErrorIs(t, err, jetstream.ErrStreamNotFound)

	relay.Misdirect(0, math.MaxInt, "$JS.API.STREAM.INFO."+other)
	_, err = newRow(t, contracts.LegionStateSubject(token), "state:INFRA:another-stream").stored(r.ctx, p)
	requireOutage(t, err, publish.ReasonUnconfirmed)
	require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	require.ErrorIs(t, err, bus.ErrOtherAnswer)
}

// A stream at its one-message limit under its discard-new rule refuses the next row's publish: an
// outage, since the same publish is taken once age has made room, and the stream keeps the one
// message it held. Each lane is a subtest, the agent-input family's instruction and control alike
// past the limit its instruction filled. It catches a Publisher that reads the stream's store
// failure as a refusal, which would drop the row.
func TestAFullStreamUnderItsDiscardNewRuleIsAnOutage(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStream(t, func(config *natsgo.StreamConfig) { config.MaxMsgs = 1 }, subjects...)
		p, _ := publisher(t, r.daemon(t, 0))

		first, err := newRow(t, subjects[0], keyOf("INFRA:fills", subjects[0])).stored(r.ctx, p)
		require.NoError(t, err)
		require.Equal(t, publish.ResultStored, first.Result)

		for _, subject := range subjects {
			_, err = newRow(t, subject, keyOf("INFRA:past-the-limit", subject)).stored(r.ctx, p)
			requireOutage(t, err, publish.ReasonStreamFull)
		}
		require.Equal(t, uint64(1), r.messages(t))
	})
}

func TestALostAcknowledgementIsAnOutageAndTheRetryKeepsOneCopy(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStream(t, nil, subjects...)
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		p, fake := publisher(t, r.daemonAt(t, proxy.URL()))
		var rows []row
		for _, subject := range subjects {
			row := newRow(t, subject, keyOf("INFRA:lost-acknowledgement", subject))
			rows = append(rows, row)
			stream, err := r.admin.Stream(r.ctx, bus.Stream)
			require.NoError(t, err)
			ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
			answered := make(chan error, 1)
			go func() {
				_, err := row.stored(r.ctx, p)
				answered <- err
			}()
			testwait.Receive(t, "the stored publish's acknowledgement held", ack.Held())
			fake.Advance(publish.DefaultAcknowledgementWait)
			err = testwait.Receive(t, "the publish to "+subject+" to end at its acknowledgement wait", answered)
			requireOutage(t, err, publish.ReasonNoAcknowledgement)
			ack.Release()
		}

		stream, err := r.admin.Stream(r.ctx, bus.Stream)
		require.NoError(t, err)
		for _, row := range rows {
			again, err := row.stored(r.ctx, p)
			require.NoError(t, err)
			require.Equal(t, publish.ResultDuplicate, again.Result, row.subject)
			held, err := stream.GetLastMsgForSubject(r.ctx, row.subject)
			require.NoError(t, err)
			require.Equal(t, held.Sequence, again.Sequence, row.subject)
		}
		require.Equal(t, uint64(len(rows)), r.messages(t))
	})
}

// A connection lost after a publish went out, while the publish waits for the stream's
// acknowledgement, is an outage of no acknowledgement, since the stream may hold the message: the
// connection's close ends the wait, and so does a reconnect its holder forces, and the stream
// holds each message. A connection closed before the publish is an outage of unavailable, and the
// stream holds nothing more. It catches a connection lost after the publish named unavailable,
// which tells the caller that the stream holds nothing of a message it stored.
func TestAConnectionLostWhileAPublishWaitsForItsAcknowledgementIsNoAcknowledgement(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	r.createStream(t, nil, subject)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	for i, c := range []struct {
		name string
		lose func(*natsgo.Conn)
	}{
		{"closed", func(conn *natsgo.Conn) { conn.Close() }},
		{"forced to reconnect", func(conn *natsgo.Conn) { require.NoError(t, conn.ForceReconnect()) }},
	} {
		conn := r.daemonAt(t, proxy.URL())
		p, _ := publisher(t, conn)
		stream, err := r.admin.Stream(r.ctx, bus.Stream)
		require.NoError(t, err)
		ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
		row := newRow(t, subject, fmt.Sprintf("INFRA:lost-connection:%d", i))
		answered := make(chan error, 1)
		go func() { _, err := row.stored(r.ctx, p); answered <- err }()
		testwait.Receive(t, "the stored publish's acknowledgement held", ack.Held())
		c.lose(conn)
		requireOutage(t, testwait.Receive(t, "the publish whose connection was "+c.name, answered), publish.ReasonNoAcknowledgement)
		require.Equal(t, uint64(i+1), r.messages(t))
	}
	conn := r.daemonAt(t, proxy.URL())
	p, _ := publisher(t, conn)
	conn.Close()
	_, err := newRow(t, subject, "INFRA:closed-before").stored(r.ctx, p)
	requireOutage(t, err, publish.ReasonUnavailable)
	require.Equal(t, uint64(2), r.messages(t))
}

// A subject no builder made, an id NewPublicationID did not make for the subject and an
// envelope that does not validate or names another topic are each refused before anything is
// published: the connection's count of publishes stands still until Stored takes a row. It catches
// a Publisher that publishes any subject the stream captures under notifications.legion., one that
// takes an id without its nonce or for another destination, which a session could take first, and
// one that stores an envelope its readers would refuse.
func TestASubjectNoBuilderMadeOrAMalformedIDIsRefusedWithNothingPublished(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	state := contracts.LegionStateSubject(token)
	r.createStream(t, nil, state)
	conn := r.daemon(t, 0)
	p, _ := publisher(t, conn)
	const dedupeKey = "state:INFRA:refused"
	good := newRow(t, state, dedupeKey)
	nonce, err := publish.ParseNonce("00112233445566778899aabbccddeeff")
	require.NoError(t, err)

	sent := conn.Stats().OutMsgs
	for _, subject := range []string{
		contracts.LegionWakeSubject(token),
		"notifications.legion.INFRA.state",
		"notifications.legion." + token + ".state.more",
		"notifications.legion.INFRA.worker",
		"notifications.legion." + token + ".worker.more",
		contracts.LegionWorkerSubject("*"),
		"notifications.legion." + token + ".input.v2." + session + "." + native.AgentInputInstruction,
		"notifications.legion." + token + ".input.v1." + session + ".note",
		"notifications.legion._.input.v1." + session + "." + native.AgentInputControl,
		contracts.AgentSubject("INFRA", session),
		contracts.LegionStateSubject(strings.Repeat("a", native.SubjectMaxBytes)),
		"",
	} {
		_, err := p.Stored(r.ctx, subject, good.id, envelope(subject, dedupeKey))
		requireRefused(t, err, publish.ReasonSubject)
		_, err = publish.NewPublicationID(dedupeKey, subject, nonce)
		require.Error(t, err, "NewPublicationID made an id for %q", subject)
	}

	other, err := publish.NewPublicationID(dedupeKey, contracts.LegionStateSubject(otherToken), nonce)
	require.NoError(t, err)
	for _, id := range []publish.PublicationID{
		"",
		publish.PublicationID(bus.ForwardMsgID(dedupeKey, state)),
		publish.PublicationID(bus.ForwardMsgID(dedupeKey, state) + ":" + strings.ToUpper(string(nonce))),
		publish.PublicationID(bus.ForwardMsgID(dedupeKey, state) + ":" + string(nonce)[1:]),
		publish.PublicationID(":" + state + ":" + string(nonce)),
		other,
	} {
		_, err := p.Stored(r.ctx, state, id, good.env)
		requireRefused(t, err, publish.ReasonPublicationID)
	}

	retopic := good.env
	retopic.Topic = contracts.LegionStateSubject(otherToken)
	unnamed := good.env
	unnamed.EventID = ""
	newer := good.env
	newer.Format = 2
	short := good.env
	short.GithubBody = "x"
	for _, env := range []listenerwire.Envelope{retopic, unnamed, newer, short} {
		_, err := p.Stored(r.ctx, state, good.id, env)
		requireRefused(t, err, publish.ReasonEnvelope)
	}

	for _, refused := range []struct {
		dedupeKey string
		nonce     publish.Nonce
	}{{"", nonce}, {"state:INFRA:\nline", nonce}, {dedupeKey, ""}, {dedupeKey, nonce[:30]}} {
		_, err := publish.NewPublicationID(refused.dedupeKey, state, refused.nonce)
		require.Error(t, err, "NewPublicationID made an id of dedupe key %q and nonce %q", refused.dedupeKey, refused.nonce)
	}
	_, err = publish.ParseNonce(strings.ToUpper(string(nonce)))
	require.Error(t, err)

	require.Equal(t, sent, conn.Stats().OutMsgs, "the daemon's connection published something for a refused row")
	_, err = good.stored(r.ctx, p)
	require.NoError(t, err)
	require.Equal(t, sent+1, conn.Stats().OutMsgs, "the row that Stored takes is one publish")
	require.Equal(t, uint64(1), r.messages(t))
}

// A subscriber that answers in the stream's place is not the stream: an answer that names another
// stream, or no sequence, is an outage of no acknowledgement. It catches a Publisher that takes any
// answer with no error in it as stored, so the outbox drops a row that nothing holds.
func TestAnAnswerThatIsNotTheStreamsIsNoAcknowledgement(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p, _ := publisher(t, r.daemon(t, 0))
	subject := contracts.LegionStateSubject(token)
	answers := []string{`{"stream":"OTHER"}`, `{"stream":"OTHER","seq":7}`, `{"stream":"` + bus.Stream + `"}`, `{}`, `stored`}
	next := make(chan string, 1)
	conn := r.admin.Conn()
	_, err := conn.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Respond([]byte(<-next)) })
	require.NoError(t, err)
	r.cluster.AwaitInterest(t, subject)
	for i, answer := range answers {
		next <- answer
		stored, err := newRow(t, subject, fmt.Sprintf("INFRA:not-the-stream:%d", i)).stored(r.ctx, p)
		require.Zero(t, stored, answer)
		requireOutage(t, err, publish.ReasonNoAcknowledgement)
	}
}
