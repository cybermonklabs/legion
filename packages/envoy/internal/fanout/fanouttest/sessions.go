//go:build natslive

package fanouttest

import (
	"context"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// publish stores data on subject through js under a fresh publication id, its Nats-Msg-Id, and
// returns its sequence in ENVOY_NOTIFICATIONS.
func publish(ctx context.Context, js jetstream.JetStream, subject string, data []byte) (uint64, error) {
	id, err := publicationID()
	if err != nil {
		return 0, err
	}
	return publishAs(ctx, js, subject, id, data)
}

// publishAs stores data on subject through js under the Nats-Msg-Id id, and returns its sequence in
// ENVOY_NOTIFICATIONS.
func publishAs(ctx context.Context, js jetstream.JetStream, subject, id string, data []byte) (uint64, error) {
	ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: data})
	if err != nil {
		return 0, fmt.Errorf("store on %s under %s: %w", subject, id, err)
	}
	if ack.Stream != bus.Stream || ack.Duplicate {
		return 0, fmt.Errorf("the message on %s under %s was stored in %s, duplicate %t", subject, id, ack.Stream, ack.Duplicate)
	}
	return ack.Sequence, nil
}

// sessionJetStream is the JetStream of a connection to member as session sid's user, which the rig
// holds where RigConfig.Sessions names sid.
func (r *Rig) sessionJetStream(t testing.TB, member int, sid string) (*natsgo.Conn, jetstream.JetStream) {
	t.Helper()
	user, ok := r.Sessions[sid]
	if !ok {
		t.Fatalf("the rig holds no user of session %s: name it in RigConfig.Sessions", sid)
	}
	conn := r.Connect(t, member, user)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open session %s's JetStream: %v", sid, err)
	}
	return conn, js
}

// HostSession stands in for a host session's client (marks-v-owner (11)): it publishes a message
// on its own direct subject in ENVOY_NOTIFICATIONS, as session sid's user of RigConfig.Sessions,
// under a Nats-Msg-Id it chooses.
type HostSession struct {
	sid string
	js  jetstream.JetStream
}

// HostSession is session sid's client on member, connected until the test ends.
func (r *Rig) HostSession(t testing.TB, member int, sid string) *HostSession {
	t.Helper()
	_, js := r.sessionJetStream(t, member, sid)
	return &HostSession{sid: sid, js: js}
}

// Publish stores data on the session's direct subject of project, contracts.AgentSubject, under the
// Nats-Msg-Id id, and returns its sequence.
func (h *HostSession) Publish(ctx context.Context, project, id string, data []byte) (uint64, error) {
	return publishAs(ctx, h.js, contracts.AgentSubject(project, h.sid), id, data)
}

// Senders stand in for the senders of a project's mail, each publishing under a fresh publication id
// as its grant allows: Dispatch, the project's daemon and a topic source as the rig's writer, whose
// grant takes each subject of ENVOY_NOTIFICATIONS but the mark's, and a sender session as its own
// user, on its own direct subject alone.
type Senders struct {
	project string
	writer  jetstream.JetStream
	session *HostSession
}

// Senders are project's senders on member, the sender session sender among them, which
// RigConfig.Sessions names.
func (r *Rig) Senders(t testing.TB, member int, project, sender string) *Senders {
	t.Helper()
	js, err := jetstream.New(r.Connect(t, member, r.Writer))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	return &Senders{project: project, writer: js, session: r.HostSession(t, member, sender)}
}

// Dispatch stores a comment of Dispatch on the project's issue issueKey.
func (s *Senders) Dispatch(ctx context.Context, issueKey string, data []byte) (uint64, error) {
	return publish(ctx, s.writer, contracts.DispatchIssueSubject(s.project, issueKey, "comment"), data)
}

// Daemon stores the project's daemon's message to session sid on sid's direct subject.
func (s *Senders) Daemon(ctx context.Context, sid string, data []byte) (uint64, error) {
	return publish(ctx, s.writer, contracts.AgentSubject(s.project, sid), data)
}

// Topic stores a topic source's message on subject.
func (s *Senders) Topic(ctx context.Context, subject string, data []byte) (uint64, error) {
	return publish(ctx, s.writer, subject, data)
}

// Session stores the sender session's message on its own direct subject.
func (s *Senders) Session(ctx context.Context, data []byte) (uint64, error) {
	id, err := publicationID()
	if err != nil {
		return 0, err
	}
	return s.session.Publish(ctx, s.project, id, data)
}

// SessionClient stands in for a native session's client on the rig, as session sid's user of
// RigConfig.Sessions: it registers each context through the rig's stand-in for catch-up's writes
// (Heads) under the authority of its token answer, the text native.EncodeTokenAnswer gives it read
// back as the client reads it, owner and binding_generation among it; keeps its presence; reads its
// mailbox on its live subjects; and writes n.<pkey> as it handles each message.
type SessionClient struct {
	t                        testing.TB
	ops                      Operators
	heads                    *Heads
	sid                      string
	answer                   native.TokenAnswer
	mailboxes, notifications string
	live                     chan *natsgo.Msg
	positions                map[string]*PositionWriter
}

// NewSessionClient is session sid's client on member under its token answer, reading its live
// subjects until the test ends.
func NewSessionClient(t testing.TB, rig *Rig, member int, ops Operators, heads *Heads, sid string, answer native.TokenAnswer) *SessionClient {
	t.Helper()
	text, err := native.EncodeTokenAnswer(answer)
	if err != nil {
		t.Fatalf("encode session %s's token answer: %v", sid, err)
	}
	if answer, err = native.DecodeTokenAnswer(text); err != nil {
		t.Fatalf("read session %s's token answer %s: %v", sid, text, err)
	}
	conn, _ := rig.sessionJetStream(t, member, sid)
	c := &SessionClient{t: t, ops: ops, heads: heads, sid: sid, answer: answer, live: make(chan *natsgo.Msg, 1024), positions: map[string]*PositionWriter{}}
	sub, err := conn.ChanSubscribe(native.SessionLivePrefix+sid+".>", c.live)
	if err != nil {
		t.Fatalf("subscribe to session %s's live subjects: %v", sid, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush session %s's live subscription: %v", sid, err)
	}
	for stream, id := range map[string]*string{native.MailboxStream: &c.mailboxes, bus.Stream: &c.notifications} {
		s, err := ops.JetStream(stream).Stream(testnats.Context(t), stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		*id = s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	}
	return c
}

// Register registers a context of the session's authority accepting topics, and returns its id
// and the registration's cut.
func (c *SessionClient) Register(topics ...string) (string, uint64) {
	c.t.Helper()
	context := c.heads.ContextOf(c.sid, c.answer.Authority())
	return context.Ctx, context.Register(topics...)
}

// KeepPresence stores the session's presence of its client instance, and returns its revision.
func (c *SessionClient) KeepPresence(instance string) uint64 {
	c.t.Helper()
	return PutPresence(c.t, c.ops, c.sid, instance)
}

// Next is the next message delivered on the session's live subjects, or an error where ctx ends
// first.
func (c *SessionClient) Next(ctx context.Context) (*natsgo.Msg, error) {
	select {
	case msg := <-c.live:
		return msg, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("session %s's live subjects delivered nothing: %w", c.sid, ctx.Err())
	}
}

// Handle writes n.<pkey> of the session's context ctx as handled through the copy at mailboxSeq in
// its mailbox of the source at sourceSeq, and returns the position's revision.
func (c *SessionClient) Handle(ctx string, mailboxSeq, sourceSeq uint64) uint64 {
	c.t.Helper()
	writer, ok := c.positions[ctx]
	if !ok {
		mailbox, err := native.SessionMailboxSubject(c.sid, ctx)
		if err != nil {
			c.t.Fatalf("the mailbox of %s/%s: %v", c.sid, ctx, err)
		}
		writer = NewPositionWriter(c.t, c.ops, c.sid, ctx, mailbox, c.mailboxes, c.notifications)
		c.positions[ctx] = writer
	}
	return writer.Write(c.t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, mailboxSeq, mailboxSeq, c.notifications, sourceSeq
	})
}
