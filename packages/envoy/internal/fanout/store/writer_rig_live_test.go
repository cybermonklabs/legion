//go:build natslive

// The helpers the copy writer's tests share beside the rig's: the sources an owner's arm hands
// the protocol core and the writer, read from ENVOY_NOTIFICATIONS at its leader; the core that
// decides them; the role-service stand-in's role copies; the reads of what a mailbox holds, each at
// ENVOY_MAILBOXES' leader; and the read of a partition's nonce keys at envoy_fanout's leader.

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// contextCap is the context cap the tests' copy writers keep.
const contextCap = 8

// nonceKeys is every nonce key partition holds a value under, by the copy or marker id it names,
// read at envoy_fanout's leader: a key whose last message deletes it holds none.
func (w *world) nonceKeys(t *testing.T, partition uint32) map[string]listenerwire.FanoutNonce {
	t.Helper()
	prefix := stateSubject(store.NonceKey(partition, ""))
	out := map[string]listenerwire.FanoutNonce{}
	for next := uint64(0); ; {
		msg, err := bus.NextBySubject(testnats.Context(t), w.operator, stateStream, prefix+">", next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out
		}
		if err != nil {
			t.Fatalf("read partition %d's nonce keys at envoy_fanout's leader: %v", partition, err)
		}
		next = msg.Sequence + 1
		if msg.Header.Get("KV-Operation") != "" {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutNonce](msg.Data)
		if err != nil {
			t.Fatalf("the nonce key %s at %d: %v", msg.Subject, msg.Sequence, err)
		}
		out[strings.TrimPrefix(msg.Subject, prefix)] = value
	}
}

// writerOf is owner's copy writer with the tests' context cap and ttl, 0 for the production
// one.
func writerOf(t *testing.T, owner *store.Owner, ttl time.Duration) *store.CopyWriter {
	t.Helper()
	cw, err := owner.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: contextCap, TTL: ttl})
	if err != nil {
		t.Fatalf("the owner's copy writer: %v", err)
	}
	return cw
}

// ctxN is the n-th context id: 64 lowercase hexadecimal characters, the form native.ContextID
// writes.
func ctxN(n int) string {
	return fmt.Sprintf("%064x", n)
}

// mailboxOf is session sid's mailbox in context ctx.
func mailboxOf(t *testing.T, sid, ctx string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the mailbox subject of %s/%s: %v", sid, ctx, err)
	}
	return subject
}

// publishMsg stores msg in ENVOY_NOTIFICATIONS as the writer and returns its sequence.
func (w *world) publishMsg(t *testing.T, msg *natsgo.Msg) uint64 {
	t.Helper()
	ack, err := w.writer.PublishMsg(testnats.Context(t), msg)
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a test source on %s: %+v, %v; want it in %s", msg.Subject, ack, err, bus.Stream)
	}
	return ack.Sequence
}

// envelope is an envelope body whose sender is sender, the stated sender a digest reads.
func envelope(sender string) []byte {
	return fmt.Appendf(nil, `{"event_id":"evt-1","source":"test","topic":"test","sender":{"session_id":%q}}`, sender)
}

// storedSource is the source at seq of ENVOY_NOTIFICATIONS as an owner's arm hands it to the core
// and to the copy writer: its stream's identity, sequence, subject, stored time, header and body,
// read at the stream's leader.
func (w *world) storedSource(t *testing.T, seq uint64) protocol.Source {
	t.Helper()
	msg := w.messageAt(t, bus.Stream, seq)
	if msg == nil {
		t.Fatalf("ENVOY_NOTIFICATIONS holds no source at %d", seq)
	}
	return protocol.Source{
		StreamID: w.streamID(t, bus.Stream),
		Seq:      msg.Sequence,
		Subject:  msg.Subject,
		StoredAt: msg.Time,
		Header:   msg.Header,
		Data:     msg.Data,
	}
}

// contextRecord stores a context record of sid's context ctx in ENVOY_NOTIFICATIONS and returns it
// as the store's adapter hands it to the core, holding rec. Its stored body is no record's: the
// adapter that reads the stored record waits on the context record's redesign, so the test fills
// rec itself.
func (w *world) contextRecord(t *testing.T, sid, ctx string, rec protocol.ContextRecord) protocol.Source {
	t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the context subject of %s/%s: %v", sid, ctx, err)
	}
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"context record"}`)}))
	src.Context = &rec
	return src
}

// registrationOf is a registration record of a context under the scope person of the tests'
// project, following topics.
func registrationOf(topics ...string) protocol.ContextRecord {
	return protocol.ContextRecord{
		Kind:   protocol.RecordRegistration,
		Scope:  protocol.Scope{Scope: native.ProjectScopePerson, Projects: []string{project}},
		Topics: topics,
	}
}

// privateProjects is the project visibility reader the tests' cores take: every project private.
type privateProjects struct{}

func (privateProjects) Visibility(string) native.ProjectVisibility {
	return native.ProjectVisibilityPrivate
}

// coreOf is a protocol core of one partition, which every session belongs to, with the contracts'
// scope predicate, as production binds it.
func coreOf(t *testing.T) *protocol.Partition {
	t.Helper()
	p, err := protocol.New(protocol.Config{
		Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, Visibility: privateProjects{},
	}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return p
}

// mailboxWrites are the copies and markers the core owes for src, in the order owed.
func mailboxWrites(t *testing.T, p *protocol.Partition, src protocol.Source) []protocol.Write {
	t.Helper()
	result, err := p.Step(src)
	if err != nil {
		t.Fatalf("Step(%d %s): %v", src.Seq, src.Subject, err)
	}
	if result.Pending != nil {
		t.Fatalf("the core holds the source at %d for a %s read", src.Seq, result.Pending.Kind)
	}
	var out []protocol.Write
	for _, w := range result.Writes {
		if w.Kind == protocol.WriteCopy || w.Kind == protocol.WriteMarker {
			out = append(out, w)
		}
	}
	return out
}

// storeAll stores each of writes, owed for src, with cw, and returns the sequence of each.
func storeAll(t *testing.T, cw *store.CopyWriter, src protocol.Source, writes []protocol.Write) []uint64 {
	t.Helper()
	seqs := make([]uint64, 0, len(writes))
	for _, write := range writes {
		seqs = append(seqs, storeOne(t, cw, write, src))
	}
	return seqs
}

// storeOne stores write, owed for src, with cw, which must succeed, and returns its sequence.
func storeOne(t *testing.T, cw *store.CopyWriter, write protocol.Write, src protocol.Source) uint64 {
	t.Helper()
	seq, err := cw.Store(testnats.Context(t), write, src)
	if err != nil {
		t.Fatalf("store the %s %s for the source at %d into %s: %v", write.Kind, write.Marker, src.Seq, write.Mailbox, err)
	}
	return seq
}

// copyTo is the copy of src into sid's context ctx as the core owes it, with origin project
// project and contexts its session contexts, ctx alone where none is named.
func copyTo(src protocol.Source, sid, ctx string, contexts ...string) protocol.Write {
	if len(contexts) == 0 {
		contexts = []string{ctx}
	}
	mailbox, _ := native.SessionMailboxSubject(sid, ctx)
	return protocol.Write{
		Kind: protocol.WriteCopy, Session: sid, Context: ctx, Mailbox: mailbox,
		Source: src.Position(), OriginSubject: src.Subject, OriginProject: project,
		SessionContexts: contexts,
	}
}

// digestOf is the publication digest a copy of src must carry: over src's stated sender, its
// publication id of the kind publicationID names, and its subject, by the shared function.
func digestOf(t *testing.T, sender string, publicationID native.PublicationID, subject string) native.PublicationDigest {
	t.Helper()
	digest, err := native.ComputePublicationDigest(sender, publicationID, subject)
	if err != nil {
		t.Fatalf("the publication digest: %v", err)
	}
	return digest
}

// copyIDOf is the copy id of digest's copy in mailbox.
func copyIDOf(t *testing.T, digest native.PublicationDigest, mailbox string) string {
	t.Helper()
	id, err := native.CopyID(digest, mailbox)
	if err != nil {
		t.Fatalf("the copy id: %v", err)
	}
	return id
}

// markerIDOf is m's marker id.
func markerIDOf(t *testing.T, m native.FanoutMarker) string {
	t.Helper()
	id, err := native.FanoutMarkerID(m)
	if err != nil {
		t.Fatalf("the marker id: %v", err)
	}
	return id
}

// messageAt is the message stream holds at seq, read at the stream's leader, or nil where it holds
// none there.
func (w *world) messageAt(t *testing.T, stream string, seq uint64) *jetstream.RawStreamMsg {
	t.Helper()
	msg, err := bus.NextBySubject(testnats.Context(t), w.operator, stream, ">", seq)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s at %d at the leader: %v", stream, seq, err)
	}
	if msg.Sequence != seq {
		return nil
	}
	return msg
}

// messagesOn is every message stream holds on subject, oldest first, read at the stream's leader.
func (w *world) messagesOn(t *testing.T, stream, subject string) []*jetstream.RawStreamMsg {
	t.Helper()
	var out []*jetstream.RawStreamMsg
	for next := uint64(0); ; {
		msg, err := bus.NextBySubject(testnats.Context(t), w.operator, stream, subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// requireOneMessage fails the test unless mailbox holds exactly one message, at seq, and returns
// it.
func (w *world) requireOneMessage(t *testing.T, mailbox string, seq uint64) *jetstream.RawStreamMsg {
	t.Helper()
	got := w.messagesOn(t, native.MailboxStream, mailbox)
	var seqs []uint64
	for _, msg := range got {
		seqs = append(seqs, msg.Sequence)
	}
	if !slices.Equal(seqs, []uint64{seq}) {
		t.Fatalf("%s holds messages at %v, want one at %d", mailbox, seqs, seq)
	}
	return got[0]
}

// advanceTo has owner advance to a checkpoint of the partition's last source seq and commit it,
// as an arm's owner advances to its recovered checkpoint before its first source.
func (w *world) advanceTo(t *testing.T, owner *store.Owner, seq uint64) {
	t.Helper()
	if err := owner.Advance(testnats.Context(t), w.checkpointAt(t, seq), nil); err != nil {
		t.Fatalf("advance to the checkpoint at %d: %v", seq, err)
	}
	if err := owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit the checkpoint at %d: %v", seq, err)
	}
}

// roleService is a connection's JetStream as the role-service stand-in, through member.
func (w *world) roleService(t *testing.T, member int) jetstream.JetStream {
	t.Helper()
	return jetStream(t, w.rig.Connect(t, member, w.rig.RoleService))
}

// roleMailbox is the role mailbox the role-service stand-in stores its role copies on.
func roleMailbox(t *testing.T) string {
	t.Helper()
	subject, err := native.RoleMailboxSubject(project, "implementer")
	if err != nil {
		t.Fatalf("the role mailbox subject: %v", err)
	}
	return subject
}

// roleCopy stores, as the role-service stand-in, a role copy on the role mailbox under the raw
// publication id msgID a test session chooses, with the header the role service writes and the
// TTL never, and returns its sequence.
func (w *world) roleCopy(t *testing.T, role jetstream.JetStream, msgID string) uint64 {
	t.Helper()
	mailbox := roleMailbox(t)
	last := uint64(0)
	if msgs := w.messagesOn(t, native.MailboxStream, mailbox); len(msgs) > 0 {
		last = msgs[len(msgs)-1].Sequence
	}
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   "notifications.team.role-test",
		Sender:          "ses_role_sender",
		PublicationID:   native.MsgIDPublicationID(msgID),
		OriginProject:   project,
		MailboxSubject:  mailbox,
		MailboxStreamID: w.streamID(t, native.MailboxStream),
		Predecessor:     last,
	})
	if err != nil {
		t.Fatalf("build the role copy header: %v", err)
	}
	header := natsgo.Header(headers.Map())
	header.Set(jetstream.MsgIDHeader, msgID)
	ack, err := role.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: mailbox, Header: header, Data: []byte(`{"test":"role copy"}`)})
	if err != nil || ack.Duplicate {
		t.Fatalf("the role service's role copy under %s: %+v, %v", msgID, ack, err)
	}
	return ack.Sequence
}

// setMailboxIdentity sets ENVOY_MAILBOXES' identity in its metadata to identity, or takes it out
// where identity is "", as the operator: a stand-in for the new identity a restore writes.
func (w *world) setMailboxIdentity(t *testing.T, identity string) {
	t.Helper()
	s, err := w.operator.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	cfg := s.CachedInfo().Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		if key != bus.StreamIDMetadataKey {
			metadata[key] = value
		}
	}
	if identity != "" {
		metadata[bus.StreamIDMetadataKey] = identity
	}
	cfg.Metadata = metadata
	if _, err := w.operator.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("set %s's identity to %q: %v", native.MailboxStream, identity, err)
	}
	if got := w.streamID(t, native.MailboxStream); got != identity {
		t.Fatalf("%s's identity is %q after the change, want %q", native.MailboxStream, got, identity)
	}
}

// restoreWithIdentity deletes stream and makes it again from its row under identity, as the
// operator, through the applier fanouttest.Stores made it with: a stand-in for a restore from a
// snapshot that holds none of what the stream held, which names the restored stream's new
// identity.
func (w *world) restoreWithIdentity(t *testing.T, stream, identity string) {
	t.Helper()
	i := slices.IndexFunc(w.stores, func(s topology.Store) bool { return s.Name() == stream })
	if i < 0 {
		t.Fatalf("no store row names %s", stream)
	}
	row := w.stores[i]
	cfg := *row.Stream
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	row.Stream = &cfg
	if err := w.operator.DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
	if _, err := reconcile.Apply(testnats.Context(t), w.operatorConn, []topology.Store{row}, reconcile.FixedNames); err != nil {
		t.Fatalf("make %s again: %v", stream, err)
	}
	legacy, err := w.operatorConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, stream, row.Config().Replicas)
}

// acquireReconnecting is cfg's owner, acquired in all its steps through member on a connection of
// its own that reconnects after a drop, as a deployment's storage connection does, a tenth of a
// second apart, with the admission admitted gives it, and that connection and its proxy. A test
// connection reconnects by no default.
func (w *world) acquireReconnecting(t *testing.T, member int, cfg store.Config) (*store.Owner, *natsgo.Conn, *testnats.Proxy) {
	t.Helper()
	allowReconnect := func(o *natsgo.Options) error {
		o.AllowReconnect = true
		return nil
	}
	conn, proxy := w.rig.ConnectFanout(t, member, allowReconnect, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	owner, err := store.Acquire(testnats.Context(t), conn, admitted(t, jetStream(t, conn), cfg))
	if err != nil {
		t.Fatalf("acquire partition %d as %s: %v", cfg.Partition, cfg.Holder, err)
	}
	return owner, conn, proxy
}

// holdWriter cuts every connection through proxy and lets them back, as a writer hold does, and
// returns once conn, a connection that reconnects (acquireReconnecting), has reconnected.
func holdWriter(t *testing.T, conn *natsgo.Conn, proxy *testnats.Proxy) {
	t.Helper()
	before := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED
	})
	proxy.Restore()
	testwait.Until(t, "the storage connection to reconnect", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > before && conn.IsConnected()
	})
}
