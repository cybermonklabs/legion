//go:build natslive

package publish_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// start is where every test's fake clock begins. No test but the lost acknowledgement's moves its
// fake, so every other publish's acknowledgement wait never ends on its own, and the test's own
// bound (testnats.Context) is what ends a publish that is never answered.
var start = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

const (
	// token is the daemon's Legion project token, INFRA's, whose state lane and agent-input family
	// its grant publishes, and otherToken another project's, whose lanes that grant leaves out.
	token      = "infra"
	otherToken = "acme"
	// session is the session the agent-input family's subjects address.
	session = "ses_publish"
	// leaderlessReadWait bounds each read holdWithoutLeader makes of the copy it leaves running,
	// which it sends again when it draws no answer. It is a wait on the wall clock because what
	// it waits for runs on the NATS server's own timers: a copy that does not lead answers
	// STREAM.INFO only once it holds the group leaderless (nats-server v2.15.4
	// jsStreamInfoRequest, isGroupLeaderless), which takes the follower's election timeout, 4 to
	// 9 s (minElectionTimeout, maxElectionTimeout), and its JetStream start or the group's
	// creation 10 s past (startupThreshold, lostQuorumInterval). No server option sets any of
	// them, and the copy drops each read it cannot answer yet, so the test sends the read again
	// on this bound.
	leaderlessReadWait = 2 * time.Second
	// streamMessageSize is the largest message the stream of the size test takes, well below the
	// server's max payload, so a message between the two reaches the stream and is refused there.
	streamMessageSize = 4 << 10
)

// rig is a three-server cluster in this process whose global account stands for the store
// account: it holds the notification stream, and the daemon's user is one of its users. An admin
// user holds every permission and is the account's no_auth_user, so the cluster's own readiness
// checks and the test's reads connect with no credential; the daemon's user holds daemonGrant
// alone. ctx is the test's own bound, testnats.Context, under which every call of a test is made.
type rig struct {
	cluster   *testnats.Cluster
	seed      string
	adminKey  string
	daemonKey string
	admin     jetstream.JetStream
	ctx       context.Context
}

// daemonGrant is the daemon's grant as the store account renders it for its publishes: Daemon(),
// whose STREAM.INFO of the notification stream is the read a "no responders" answer's confirmation
// makes, with the daemon's two publish rows beside it, its own project's state lane and its own
// agent-input family. These two rows stand in for the rows the auth service's grant table adds to
// the daemon's grant for its native publishes; Daemon() holds no publish on either yet.
func daemonGrant() natsgrant.Permissions {
	grant := natsgrant.Daemon()
	grant.Publish = append(slices.Clone(grant.Publish),
		contracts.LegionStateSubject(token),
		"notifications.legion."+token+"."+native.AgentInputSegment+"."+native.AgentInputVersion+".>",
	)
	return grant
}

// userEntry is one nkey user of a server's configuration, holding exactly grant.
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

// startRig starts the rig's cluster with no stream in it, its daemon's user holding daemonGrant, and
// connects the admin to member n2.
func startRig(t *testing.T) *rig {
	t.Helper()
	return startRigWith(t, daemonGrant())
}

// startRigWith is startRig with the daemon's user holding grant.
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
	return &rig{cluster: cluster, seed: daemonSeed, adminKey: adminKey, daemonKey: daemonKey, admin: admin, ctx: testnats.Context(t)}
}

// narrowedDaemonGrant is daemonGrant less the two reads of the notification stream the daemon's
// grant does not hold once its account narrows it: STREAM.INFO, the read of the stream's
// configuration that confirms a "no responders" answer, and STREAM.MSG.GET.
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

// createStream creates the notification stream with three copies, as a deployment holds it
// (bustest.DeployedThreeCopyStream), refusing a new message when full, as the stream the bus
// creates does, changed by change when it is not nil. It returns once every member answers for the
// stream and routes each of routed, the subjects the test publishes on that the stream captures.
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

// daemon is a connection of the daemon's user to member alone, with options.
func (r *rig) daemon(t *testing.T, member int, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return r.daemonAt(t, r.cluster.Servers[member].URL(), options...)
}

// daemonAt is a connection of the daemon's user to the client URL uri, a member's or a proxy's in
// front of one, with options.
func (r *rig) daemonAt(t *testing.T, uri string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, r.seed, append([]natsgo.Option{natsgo.Name(t.Name())}, options...)...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// publisher is a Publisher on conn whose acknowledgement wait, the default, runs on the fake it
// returns.
func publisher(t *testing.T, conn *natsgo.Conn) (*publish.Publisher, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(start)
	p, err := publish.New(conn, publish.Options{Clock: fake})
	require.NoError(t, err)
	return p, fake
}

// messages is how many messages the notification stream holds, read by the admin.
func (r *rig) messages(t *testing.T) uint64 {
	t.Helper()
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	return stream.CachedInfo().State.Msgs
}

// row is one outbox row's publication: its subject, the nonce of its own its id is made under, its
// id, and its envelope.
type row struct {
	subject string
	nonce   publish.Nonce
	id      publish.PublicationID
	env     listenerwire.Envelope
}

// newRow is the row whose dedupe key is dedupeKey, published to subject.
func newRow(t *testing.T, subject, dedupeKey string) row {
	t.Helper()
	nonce := publish.NewNonce()
	id, err := publish.NewPublicationID(dedupeKey, subject, nonce)
	require.NoError(t, err)
	return row{subject: subject, nonce: nonce, id: id, env: envelope(subject, dedupeKey)}
}

// envelope is a valid envelope to subject under dedupeKey.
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

// stored publishes r through p.
func (row row) stored(ctx context.Context, p *publish.Publisher) (publish.Stored, error) {
	return p.Stored(ctx, row.subject, row.id, row.env)
}

// requireRefused fails the test unless err is a *publish.Refused for reason.
func requireRefused(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var refused *publish.Refused
	require.ErrorAs(t, err, &refused, "the publish's error is no refusal")
	require.Equal(t, reason, refused.Reason, "the refusal's reason, of %v", err)
}

// requireOutage fails the test unless err is a *publish.Outage for reason.
func requireOutage(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var outage *publish.Outage
	require.ErrorAs(t, err, &outage, "the publish's error is no outage")
	require.Equal(t, reason, outage.Reason, "the outage's reason, of %v", err)
}

// lane is one lane of the daemon's messages, on which each case of the Refused and Outage answers
// runs, as a subtest of its test named for the lane (onEachLane) or as a test of its own: its name,
// and its subjects of a project token, each made by a builder Stored takes.
type lane struct {
	name     string
	subjects func(t *testing.T, token string) []string
}

// stateLane is the state lane, one subject for each project (contracts.LegionStateSubject).
var stateLane = lane{name: "state", subjects: func(_ *testing.T, token string) []string {
	return []string{contracts.LegionStateSubject(token)}
}}

// agentInputLane is the agent-input family, whose instruction and control to the session
// (native.AgentInputSubject) a case publishes alike.
var agentInputLane = lane{name: "agent-input", subjects: func(t *testing.T, token string) []string {
	var subjects []string
	for _, kind := range []string{native.AgentInputInstruction, native.AgentInputControl} {
		subject, err := native.AgentInputSubject(token, session, kind)
		require.NoError(t, err)
		subjects = append(subjects, subject)
	}
	return subjects
}}

// lanes are the lanes onEachLane runs a case on.
var lanes = []lane{stateLane, agentInputLane}

// onEachLane runs run on each lane, as a parallel subtest of t named for the lane.
func onEachLane(t *testing.T, run func(t *testing.T, l lane)) {
	t.Helper()
	for _, l := range lanes {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			run(t, l)
		})
	}
}

// keyOf is the dedupe key of a case's row to subject: the case's key and the subject's last token,
// so each row of a lane has a key of its own.
func keyOf(key, subject string) string {
	return key + ":" + subject[strings.LastIndexByte(subject, '.')+1:]
}

// A state row's first publish is stored at a sequence of its own, as the envelope's JSON under the
// row's publication id as its Nats-Msg-Id, and the outbox's retry of the row under the same id
// answers duplicate with that first sequence while the stream keeps one copy. It catches a
// Publisher that publishes under no id or another one, whose retry the stream stores again as a
// second copy, one that answers a duplicate as a failure or with a sequence of its own, and one that
// stores a body readers cannot decode as the envelope.
func TestAStateRowIsStoredOnceAndItsRetryAnswersDuplicateWithTheFirstSequence(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	r.createStream(t, nil, subject)
	p, _ := publisher(t, r.daemon(t, 0))
	state := newRow(t, subject, "state:INFRA:1")

	first, err := state.stored(r.ctx, p)
	require.NoError(t, err)
	require.Equal(t, publish.ResultStored, first.Result)
	require.NotZero(t, first.Sequence)

	again, err := state.stored(r.ctx, p)
	require.NoError(t, err)
	require.Equal(t, publish.Stored{Result: publish.ResultDuplicate, Sequence: first.Sequence}, again)
	require.Equal(t, uint64(1), r.messages(t))

	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	held, err := stream.GetMsg(r.ctx, first.Sequence)
	require.NoError(t, err)
	require.Equal(t, subject, held.Subject)
	require.Equal(t, string(state.id), held.Header.Get(jetstream.MsgIDHeader))
	var body listenerwire.Envelope
	require.NoError(t, json.Unmarshal(held.Data, &body))
	require.Equal(t, state.env, body)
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

// libs-v-send-dial, "Stored reserves no sender budget": the daemon's agent-input instruction and
// its state row, each stored under the daemon's grant through a proxy that records the subject of
// every publish the daemon's connection sends, go out as those two publishes and nothing else, and
// the stream holds each once. No request goes on a catch-up reservation subject
// (envoy.catchup.v1.reserve.>), where a session reserves its counted send before it stores it: the
// daemon's own messages are uncounted, and its grant holds no such subject. It catches a Stored
// that reserves sender budget before it publishes, whose reservation the proxy reads on its way to
// the server whether the server then takes it or refuses it.
func TestAStoredMessageReservesNoSenderBudget(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	instruction, err := native.AgentInputSubject(token, session, native.AgentInputInstruction)
	require.NoError(t, err)
	state := contracts.LegionStateSubject(token)
	r.createStream(t, nil, instruction, state)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	p, _ := publisher(t, r.daemonAt(t, proxy.URL()))
	// The connect and New publish nothing; anything they did is no publish of Stored's.
	proxy.TakeSubjects(t)

	for _, row := range []row{newRow(t, instruction, "input:INFRA:unreserved"), newRow(t, state, "state:INFRA:unreserved")} {
		stored, err := row.stored(r.ctx, p)
		require.NoError(t, err, row.subject)
		require.Equal(t, publish.ResultStored, stored.Result, row.subject)
	}
	// Stored returns once the server has acknowledged its publish, which the proxy read before it
	// passed it on, and everything the connection sent before it.
	sent := proxy.TakeSubjects(t)
	reserve := native.CatchupPrefix + string(listenerwire.CatchupVerbReserve) + "."
	for _, subject := range sent {
		require.False(t, strings.HasPrefix(subject, reserve), "Stored sent a reservation request on %s", subject)
	}
	require.Equal(t, []string{instruction, state}, sent, "the subjects the daemon's connection published")
	require.Equal(t, uint64(2), r.messages(t))
}

// libs-v-ids-go's publish.Stored case: a session that can name a row's dedupe key and destination
// publishes first, into the stream, under the bus's forward id of the two (bus.ForwardMsgID),
// which carries no nonce. The row's own publish is still stored, at a new sequence, as a message
// whose Nats-Msg-Id is the row's PublicationID with its nonce, and the outbox's retry of the row
// answers duplicate with that first sequence while the stream keeps the two messages. It catches a
// publication id built without the row's nonce: the stream would answer the row's publish as a
// duplicate of the session's message, and the outbox would finish the row with nothing of the
// daemon's stored.
func TestAMessageUnderTheRowsKeyAndSubjectWithoutTheNonceDoesNotTakeTheRowsID(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	r.createStream(t, nil, subject)
	p, _ := publisher(t, r.daemon(t, 0))
	const dedupeKey = "state:INFRA:taken"
	state := newRow(t, subject, dedupeKey)
	nonceless := bus.ForwardMsgID(dedupeKey, subject)
	require.NotEqual(t, nonceless, string(state.id), "the row's id carries its nonce")

	body, err := json.Marshal(envelope(subject, dedupeKey))
	require.NoError(t, err)
	taken, err := r.admin.PublishMsg(r.ctx, &natsgo.Msg{Subject: subject, Data: body}, jetstream.WithMsgID(nonceless))
	require.NoError(t, err)
	require.False(t, taken.Duplicate)

	own, err := state.stored(r.ctx, p)
	require.NoError(t, err)
	require.Equal(t, publish.ResultStored, own.Result)
	require.Greater(t, own.Sequence, taken.Sequence)
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	held, err := stream.GetMsg(r.ctx, own.Sequence)
	require.NoError(t, err)
	require.Equal(t, string(state.id), held.Header.Get(jetstream.MsgIDHeader), "the id the row's message is stored under")

	again, err := state.stored(r.ctx, p)
	require.NoError(t, err)
	require.Equal(t, publish.Stored{Result: publish.ResultDuplicate, Sequence: own.Sequence}, again)
	require.Equal(t, uint64(2), r.messages(t))
}

// A message past the server's max payload is refused by nats.go before it is sent, and one below
// it that is past the stream's largest message is refused by the stream; each is a refusal for its
// size, on the state lane and on the agent-input family's instruction and control alike, each lane
// a subtest (libs-v-send-dial), and the stream holds none of them. It catches a Publisher that
// reads either as an outage, which the outbox would send again for as long as the row lives.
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
// subtest, the family's instruction and control alike (libs-v-send-dial). The handler the
// connection had before the Publisher still hears each violation. It catches a Publisher that
// waits out the acknowledgement wait and answers an outage, which the outbox would send again for
// as long as the row lives, one that installs no handler and so never hears the violation, and one
// that replaces the caller's handler rather than calling it.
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

func TestRow14ADelayedPermissionDenialDoesNotRefuseALaterPublishAfterAGrantChange(t *testing.T) {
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
	require.NoError(t, conn.FlushWithContext(r.ctx))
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
// and control alike (libs-v-send-dial); the stream's configuration leaves out every pattern that
// captures a subject of the lane. It catches a Publisher that reads every "no responders" answer as
// an outage, which the outbox would send again for as long as the row lives.
func TestASubjectTheStreamsConfigurationConfirmsItDoesNotCaptureIsRefused(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRig(t)
		subjects := l.subjects(t, token)
		r.createStream(t, func(config *natsgo.StreamConfig) {
			config.Subjects = slices.DeleteFunc(config.Subjects, func(pattern string) bool {
				return slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(pattern, subject) })
			})
		}, contracts.AgentSubject("INFRA", session))
		p, _ := publisher(t, r.daemon(t, 0))

		for _, subject := range subjects {
			_, err := newRow(t, subject, keyOf("INFRA:uncaptured", subject)).stored(r.ctx, p)
			requireRefused(t, err, publish.ReasonUncaptured)
			require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
		}
		require.Zero(t, r.messages(t))
	})
}

// go-v-send-dial, the case of the daemon's narrowed grant: the daemon's user holds Daemon() with its
// two lanes' publishes and neither STREAM.INFO nor STREAM.MSG.GET of the notification stream
// (narrowedDaemonGrant). A publish to the state lane or the agent-input family of a stream
// configured without them draws "no responders", and the server refuses the read of the stream's
// configuration that would confirm the subject uncaptured: an outage the read could not confirm,
// never a refusal, with nothing stored. The read ends at the server's refusal of it, with the
// publish's acknowledgement wait on a fake that nothing moves. Each lane is a subtest, the family's
// instruction and control alike. Catches: a Stored that takes a "no responders" answer as a refusal
// with no read that confirms it, which would drop a row the stream takes once it captures the
// subject, and one whose refused read waits out the acknowledgement wait.
func TestUnderTheNarrowedDaemonGrantANoRespondersAnswerIsAnUnconfirmedOutage(t *testing.T) {
	t.Parallel()
	onEachLane(t, func(t *testing.T, l lane) {
		r := startRigWith(t, narrowedDaemonGrant(t))
		subjects := l.subjects(t, token)
		r.createStream(t, func(config *natsgo.StreamConfig) {
			config.Subjects = slices.DeleteFunc(config.Subjects, func(pattern string) bool {
				return slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(pattern, subject) })
			})
		}, contracts.AgentSubject("INFRA", session))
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

// A publish while the cluster holds no notification stream draws "no responders", and the read of
// the stream's configuration that would confirm the subject uncaptured finds no stream: an outage,
// since a stream created again takes the same publish. It catches a Publisher that reads a "no
// responders" answer as a refusal without the confirmation, which would drop every row sent while
// the stream is away.
func TestANoRespondersAnswerNoReadOfTheStreamConfirmsIsAnOutage(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p, _ := publisher(t, r.daemon(t, 0))

	_, err := newRow(t, contracts.LegionStateSubject(token), "state:INFRA:no-stream").stored(r.ctx, p)
	requireOutage(t, err, publish.ReasonUnconfirmed)
	require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	require.ErrorIs(t, err, jetstream.ErrStreamNotFound)
}

// A stream at its one-message limit under its discard-new rule refuses the next row's publish: an
// outage, since the same publish is taken once age has made room, and the stream keeps the one
// message it held. Each lane is a subtest, the agent-input family's instruction and control alike
// past the limit its instruction filled (libs-v-send-dial). It catches a Publisher that reads the
// stream's store failure as a refusal, which would drop the row.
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

// outlivesNoLeader runs the leaderless stream's case on l: with the stream's leader and one peer
// stopped, the copy left running leads nothing, so a publish of each of l's rows through its
// member draws "no responders", and the read of the stream's configuration that copy answers
// captures the subject: an outage, no leader. Once the stopped members are back and the stream has
// a leader, the test sends each row again as publish.Stored's caller does, under the row's one
// publication id, until it is stored: every failed attempt is an outage, every attempt the member
// receives carries that id, and the stream holds one copy of each row.
func outlivesNoLeader(t *testing.T, l lane) {
	t.Helper()
	r := startRig(t)
	subjects := l.subjects(t, token)
	r.createStream(t, nil, subjects...)
	// The lane's subjects are captured by one pattern of the stream, so a member with no
	// interest in the first has none in the others.
	kept, stopped := r.holdWithoutLeader(t, subjects[0])
	p, fake := publisher(t, r.daemon(t, kept))
	var rows []row
	for _, subject := range subjects {
		rows = append(rows, newRow(t, subject, keyOf("INFRA:leaderless", subject)))
	}

	for _, row := range rows {
		_, err := row.stored(r.ctx, p)
		requireOutage(t, err, publish.ReasonNoLeader)
		require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	}

	for _, member := range stopped {
		r.cluster.Servers[member].Start(t)
	}
	r.cluster.AwaitReady(t)
	for _, subject := range subjects {
		r.cluster.AwaitStream(t, bus.Stream, subject)
	}
	// The admin's connection closes when its member is one of those stopped, so the reads after the
	// restart go over a connection made once every member is back.
	js := r.cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, bus.Stream)
	// A settled stream can still leave a publish through the kept member unacknowledged, so each
	// row may take more than one attempt.
	tapped := r.tapPublishes(t, kept, subjects)
	for _, row := range rows {
		attempts, unacknowledged := 0, false
		var sent error
		again := testwait.Until(t, fmt.Sprintf("the row to %s stored once the stream has a leader again", row.subject), func() (publish.Stored, bool) {
			attempts++
			answered := make(chan attemptAnswer, 1)
			go func() {
				stored, err := row.stored(r.ctx, p)
				answered <- attemptAnswer{stored, err}
			}()
			got, ok := testwait.Within(answered, unansweredSpan)
			if !ok {
				fake.Advance(publish.DefaultAcknowledgementWait)
				got = testwait.Receive(t, fmt.Sprintf("attempt %d of the row to %s to end at its acknowledgement wait", attempts, row.subject), answered)
			}
			stored, err := got.stored, got.err
			sent = err
			var outage *publish.Outage
			if !errors.As(err, &outage) || (outage.Reason != publish.ReasonNoLeader && outage.Reason != publish.ReasonNoAcknowledgement) {
				return stored, true
			}
			unacknowledged = unacknowledged || outage.Reason == publish.ReasonNoAcknowledgement
			return stored, false
		})
		require.NoError(t, sent, "attempt %d of the row to %s", attempts, row.subject)
		t.Logf("the row to %s was stored at attempt %d", row.subject, attempts)
		// An unacknowledged attempt may have stored the row, so a later one answers duplicate.
		want := []publish.Result{publish.ResultStored}
		if unacknowledged {
			want = append(want, publish.ResultDuplicate)
		}
		require.Contains(t, want, again.Result, row.subject)
		for n := 1; n <= attempts; n++ {
			msg := testwait.Receive(t, fmt.Sprintf("attempt %d of the row to %s at the kept member", n, row.subject), tapped)
			require.Equal(t, row.subject, msg.Subject, "attempt %d", n)
			require.Equal(t, string(row.id), msg.Header.Get(jetstream.MsgIDHeader), "attempt %d of the row to %s", n, row.subject)
		}
		held, err := js.GetMsg(bus.Stream, again.Sequence, natsgo.Context(r.ctx))
		require.NoError(t, err)
		require.Equal(t, row.subject, held.Subject)
		require.Equal(t, string(row.id), held.Header.Get(jetstream.MsgIDHeader), row.subject)
	}
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(r.ctx))
	require.NoError(t, err)
	require.Equal(t, uint64(len(rows)), info.State.Msgs, "the stream's copies of the lane's rows")
}

// unansweredSpan is how long outlivesNoLeader lets an attempt go unanswered before it ends the
// attempt at the Publisher's acknowledgement wait, on the rig's fake clock. It is a span of the
// test's own, since no event marks an acknowledgement that will never come, and an attempt it ends
// early may have stored the row, which the next attempt then answers duplicate.
const unansweredSpan = 2 * time.Second

// attemptAnswer is one publish's answer: what Stored returned.
type attemptAnswer struct {
	stored publish.Stored
	err    error
}

// tapPublishes subscribes a connection of the admin to member to each of subjects, and returns the
// channel that receives every publish to them sent through that member once the subscriptions are
// in force. Its interest means a publish to them through member draws no "no responders" answer.
func (r *rig) tapPublishes(t *testing.T, member int, subjects []string) <-chan *natsgo.Msg {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, r.cluster.Servers[member].URL(), "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	tapped := make(chan *natsgo.Msg, 64)
	for _, subject := range subjects {
		_, err := conn.ChanSubscribe(subject, tapped)
		require.NoError(t, err)
	}
	require.NoError(t, conn.FlushWithContext(r.ctx))
	return tapped
}

// holdWithoutLeader stops the stream's leader and one of its peers, and returns the member left
// running and the two it stopped once the copy left running answers a read naming no leader and
// its member holds no interest in subject, so a publish to subject through it draws "no responders".
// A copy answers such a read only once it has gone without a leader long enough to say so
// (nats-server's isGroupLeaderless), and a copy that took the lead as the others stopped holds the
// subject's interest until it steps down for want of a quorum, so the wait lasts until both hold.
// testnats.HoldStreamWithoutLeader would read that copy through testnats.Connect, which waits for
// an account info that only the meta group's leader answers, and with two of the three members
// stopped that leader is gone unless it is the member left running; so the reads here go over a
// connection that waits for no JetStream answer, each bounded by leaderlessReadWait.
func (r *rig) holdWithoutLeader(t *testing.T, subject string) (kept int, stopped []int) {
	t.Helper()
	info := testnats.AwaitSettledStream(t, r.cluster.JetStream(t), bus.Stream)
	members := []int{r.cluster.Member(info.Cluster.Leader)}
	for _, peer := range info.Cluster.Replicas {
		members = append(members, r.cluster.Member(peer.Name))
	}
	require.Len(t, members, 3, "the stream's copies")
	require.NotContains(t, members, -1, "the stream's copies %v", members)
	stopped, kept = members[:2], members[2]
	for _, member := range stopped {
		r.cluster.Servers[member].Stop(t)
	}
	conn, err := testnats.ConnectSeed(t, r.cluster.Servers[kept].URL(), "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	name := r.cluster.Name(kept)
	testwait.Until(t, "the copy of the stream on member "+name+" to answer a read naming no leader, with no interest in "+subject, func() (string, bool) {
		read, cancel := context.WithTimeout(r.ctx, leaderlessReadWait)
		defer cancel()
		stream, err := js.Stream(read, bus.Stream)
		if err != nil {
			return err.Error(), false
		}
		cluster := stream.CachedInfo().Cluster
		if cluster == nil {
			return "a read naming no cluster", false
		}
		routed := !slices.Contains(r.cluster.WithoutInterest(subject), name)
		return fmt.Sprintf("leader %q, interest in the subject %t", cluster.Leader, routed), cluster.Leader == "" && !routed
	})
	return kept, stopped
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
// connection's close ends the wait, and so does a reconnect its holder forces, and the stream holds
// each message. A connection closed before the publish is an outage of unavailable, and the stream
// holds nothing more. It catches a connection lost after the publish named unavailable, which
// package nativeclient settles as a refusal before the server, giving back the charge of a message
// the stream holds.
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
		ack.Drop()
		require.Equal(t, uint64(i+1), r.messages(t))
	}
	conn := r.daemonAt(t, proxy.URL())
	p, _ := publisher(t, conn)
	conn.Close()
	_, err := newRow(t, subject, "INFRA:closed-before").stored(r.ctx, p)
	requireOutage(t, err, publish.ReasonUnavailable)
	require.Equal(t, uint64(2), r.messages(t))
}

// A subject neither builder made, an id NewPublicationID did not make for the subject and an
// envelope that does not validate or names another topic are each refused before anything is
// published, and the stream holds nothing. It catches a Publisher that publishes any subject the
// stream captures under notifications.legion., one that takes an id without its nonce or for
// another destination, which a session could take first, and one that stores an envelope its
// readers would refuse.
func TestASubjectNoBuilderMadeOrAMalformedIDIsRefusedWithNothingPublished(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	state := contracts.LegionStateSubject(token)
	r.createStream(t, nil, state)
	p, _ := publisher(t, r.daemon(t, 0))
	const dedupeKey = "state:INFRA:refused"
	good := newRow(t, state, dedupeKey)
	// A nonce of letters and digits both, so its upper case is not a nonce.
	nonce, err := publish.ParseNonce("00112233445566778899aabbccddeeff")
	require.NoError(t, err)

	for _, subject := range []string{
		contracts.LegionWakeSubject(token),
		"notifications.legion.INFRA.state",
		"notifications.legion." + token + ".state.more",
		"notifications.legion." + token + ".input.v2." + session + "." + native.AgentInputInstruction,
		"notifications.legion." + token + ".input.v1." + session + ".note",
		"notifications.legion._.input.v1." + session + "." + native.AgentInputControl,
		contracts.AgentSubject("INFRA", session),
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
	for _, env := range []listenerwire.Envelope{retopic, unnamed} {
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
	dedupe, split, err := good.id.Split(state)
	require.NoError(t, err)
	require.Equal(t, dedupeKey, dedupe)
	require.Equal(t, good.nonce, split)
	_, err = publish.ParseNonce(strings.ToUpper(string(nonce)))
	require.Error(t, err)

	require.Zero(t, r.messages(t))
}
