//go:build natslive

// The helpers every test of fan-out's ownership starts from: a rig whose stores fanouttest.Stores
// made, contenders and owners as fan-out's storage user on connections of their own, and the
// operator's reads, each answered by a stream's leader, since a copy behind the leader can answer
// an older version than the newest.

package store_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// project is the project of every test source and context.
const project = "INFRA"

// The replicas that contend for partitions, by the pod names their records hold.
const (
	holderA = "replica-a"
	holderB = "replica-b"
	holderC = "replica-c"
)

// stateStream is envoy_fanout's stream, whose owner-key sequence is the owner revision.
const stateStream = "KV_" + topology.FanoutStateBucket

// world is a rig with fan-out's stores, as its operator and test writer reach it.
type world struct {
	rig    *fanouttest.Rig
	stores []topology.Store
	// ops are the operator's connections, one to each store account, which may ask anything of its
	// JetStream: the tests' reads at each stream's leader, their fault injection, and the durables
	// fan-out never creates.
	ops fanouttest.Operators
	// writer stores the test sources beside the fences, into both streams.
	writer jetstream.JetStream
}

// readerPartitions is the partition count whose reader durables of envoy_presence and
// envoy_session_positions the world makes and fan-out's user reads through: the two partitions an
// owner of these tests reads or runs on.
const readerPartitions = 2

// startWorld starts a rig whose fan-out user reads through durables and the reader durables of
// readerPartitions partitions, makes fan-out's stores and those reader durables, and connects the
// operator and the writer.
func startWorld(t *testing.T, durables ...string) *world {
	t.Helper()
	return startWorldOf(t, fanouttest.Options{}, durables...)
}

// snapshotWorld is the options of a world whose case's claim rests on a snapshot and restore,
// which keeps its stores on disk (fanouttest.FileStoreSnapshot); every other world runs on memory.
var snapshotWorld = fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot}

// startWorldOf is startWorld with fan-out's streams shortened or opened as options ask; their
// reader durables are readerPartitions'. The lead checker watches both pass subjects from the start
// (fanouttest.WatchLead).
func startWorldOf(t *testing.T, options fanouttest.Options, durables ...string) *world {
	t.Helper()
	options.Partitions = readerPartitions
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: readerPartitions, StoreRoom: options.RigStoreRoom()})
	ops := rig.ConnectOperators(t, 0)
	stores := fanouttest.Stores(t, ops, options)
	fanouttest.WatchLead(t, ops)
	return &world{
		rig:    rig,
		stores: stores,
		ops:    ops,
		writer: jetStream(t, rig.Connect(t, 2, rig.Writer)),
	}
}

func jetStream(t *testing.T, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// config is holder's configuration for partition, with the production intervals.
func config(partition uint32, holder string) store.Config {
	return store.Config{Partition: partition, Holder: holder}
}

// fanout is a connection as fan-out's storage user through member, its JetStream, and the proxy
// between it and the cluster.
func (w *world) fanout(t *testing.T, member int) (*natsgo.Conn, jetstream.JetStream, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	return conn, jetStream(t, conn), proxy
}

// contender is cfg's contender on a connection of its own through member, with that connection's
// JetStream and proxy.
func (w *world) contender(t *testing.T, member int, cfg store.Config) (*store.Contender, jetstream.JetStream, *testnats.Proxy) {
	t.Helper()
	conn, js, proxy := w.fanout(t, member)
	c, err := store.NewContender(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("a contender for partition %d as %s: %v", cfg.Partition, cfg.Holder, err)
	}
	return c, js, proxy
}

// acquire is cfg's owner, acquired in all its steps on a connection of its own through member.
func (w *world) acquire(t *testing.T, member int, cfg store.Config) (*store.Owner, jetstream.JetStream, *testnats.Proxy) {
	t.Helper()
	conn, js, proxy := w.fanout(t, member)
	owner, err := store.Acquire(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition %d as %s: %v", cfg.Partition, cfg.Holder, err)
	}
	return owner, js, proxy
}

// takeKey is step 1 of c, which must succeed.
func takeKey(t *testing.T, c *store.Contender) {
	t.Helper()
	if err := c.TakeOwnerKey(testnats.Context(t)); err != nil {
		t.Fatalf("take the owner key: %v", err)
	}
}

// installBoth is step 2 of c, its copy and mailbox fences and, for partition 0, its control fence,
// which must succeed.
func installBoth(t *testing.T, c *store.Contender) {
	t.Helper()
	if err := c.InstallCopyFence(testnats.Context(t)); err != nil {
		t.Fatalf("install the copy fence: %v", err)
	}
	if err := c.InstallMailboxFence(testnats.Context(t)); err != nil {
		t.Fatalf("install the mailbox fence: %v", err)
	}
	if err := c.InstallControlFence(testnats.Context(t)); err != nil {
		t.Fatalf("install the control fence: %v", err)
	}
}

// ownerKey is partition's owner key read at envoy_fanout's leader, and whether it holds one.
func (w *world) ownerKey(t *testing.T, partition uint32) (listenerwire.FanoutOwner, bool) {
	t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, stateSubject(store.OwnerKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutOwner{}, false
	}
	if err != nil {
		t.Fatalf("read partition %d's owner key at the leader: %v", partition, err)
	}
	record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's owner key: %v", partition, err)
	}
	return record, true
}

// requireOwner fails the test unless partition's owner key holds term, holder and phase, and,
// for an active owner, the fence sequences of owner.
func (w *world) requireOwner(t *testing.T, partition uint32, term uint64, holder string, phase listenerwire.FanoutPhase, owner *store.Owner) {
	t.Helper()
	got, ok := w.ownerKey(t, partition)
	want := listenerwire.FanoutOwner{Term: term, Holder: holder, Phase: phase}
	if owner != nil {
		want.CopyFenceSeq, want.MailboxFenceSeq = owner.CopyFence().Seq, owner.MailboxFence().Seq
	}
	if !ok || got.Term != want.Term || got.Holder != want.Holder || got.Phase != want.Phase ||
		got.CopyFenceSeq != want.CopyFenceSeq || got.MailboxFenceSeq != want.MailboxFenceSeq {
		t.Fatalf("partition %d's owner key holds %+v (present %t), want %+v", partition, got, ok, want)
	}
}

// checkpoint is partition's checkpoint read at envoy_fanout's leader, and whether it holds one.
func (w *world) checkpoint(t *testing.T, partition uint32) (listenerwire.FanoutCheckpoint, bool) {
	t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, stateSubject(listenerwire.CheckpointKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutCheckpoint{}, false
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint, true
}

// stateSubject is the subject of key in envoy_fanout.
func stateSubject(key string) string {
	return "$KV." + topology.FanoutStateBucket + "." + key
}

// version is one stored version of a fence subject: its sequence, body and headers.
type version struct {
	seq    uint64
	fence  listenerwire.FanoutFence
	header natsgo.Header
}

// versions is every version of subject that stream stores, oldest first, each read at the
// stream's leader.
func (w *world) versions(t *testing.T, stream, subject string) []version {
	t.Helper()
	var out []version
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read the versions of %s in %s at the leader: %v", subject, stream, err)
		}
		fence, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](msg.Data)
		if err != nil {
			t.Fatalf("the message at %d on %s is no fence version: %v", msg.Sequence, subject, err)
		}
		out = append(out, version{seq: msg.Sequence, fence: fence, header: msg.Header})
		next = msg.Sequence + 1
	}
}

// requireVersions fails the test unless subject in stream holds exactly one version of each term
// in terms, in that order, and returns them.
func (w *world) requireVersions(t *testing.T, stream, subject string, terms ...uint64) []version {
	t.Helper()
	got := w.versions(t, stream, subject)
	var gotTerms []uint64
	for _, v := range got {
		gotTerms = append(gotTerms, v.fence.Term)
	}
	if !slices.Equal(gotTerms, terms) {
		t.Fatalf("%s in %s holds versions of terms %v (%+v), want %v", subject, stream, gotTerms, got, terms)
	}
	return got
}

// stored reports whether stream holds a message at seq, read at the stream's leader.
func (w *world) stored(t *testing.T, stream string, seq uint64) bool {
	t.Helper()
	msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, ">", seq)
	if errors.Is(err, bus.ErrNoMessage) {
		return false
	}
	if err != nil {
		t.Fatalf("read %s at %d at the leader: %v", stream, seq, err)
	}
	return msg.Sequence == seq
}

// requireStored fails the test unless stream holds a message at each of seqs.
func (w *world) requireStored(t *testing.T, stream string, what string, seqs ...uint64) {
	t.Helper()
	for _, seq := range seqs {
		if !w.stored(t, stream, seq) {
			t.Fatalf("%s at %d in %s is gone", what, seq, stream)
		}
	}
}

// streamID is stream's identity, from its metadata.
func (w *world) streamID(t *testing.T, stream string) string {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s's information: %v", stream, err)
	}
	return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
}

// sid is the session of partition's tests: one of its own, so no row reads another's sources.
func sid(partition uint32) string {
	return "ses_store_" + strconv.FormatUint(uint64(partition), 10)
}

// sourceSubjectOf is partition's session subject in ENVOY_NOTIFICATIONS, which its tests' sources
// take.
func sourceSubjectOf(partition uint32) string {
	return contracts.AgentSubject(project, sid(partition))
}

// source stores a test source on partition's session subject in ENVOY_NOTIFICATIONS, as the
// writer, and returns its sequence.
func (w *world) source(t *testing.T, partition uint32) uint64 {
	t.Helper()
	return w.publish(t, sourceSubjectOf(partition), bus.Stream)
}

// publish stores a test message on subject as the writer and returns its sequence, failing the
// test unless stream stored it.
func (w *world) publish(t *testing.T, subject, stream string) uint64 {
	t.Helper()
	ack, err := w.writer.Publish(testnats.Context(t), subject, []byte(`{"test":"source"}`))
	if err != nil || ack.Stream != stream {
		t.Fatalf("store a test message on %s: %+v, %v; want it in %s", subject, ack, err, stream)
	}
	return ack.Sequence
}

// mailbox is partition's session's mailbox in one context, and that context's id.
func mailbox(t *testing.T, partition uint32) (subject, ctx string) {
	t.Helper()
	ctx, err := native.ContextID(sid(partition), "person", false, []string{project})
	if err != nil {
		t.Fatalf("the context id: %v", err)
	}
	subject, err = native.SessionMailboxSubject(sid(partition), ctx)
	if err != nil {
		t.Fatalf("the mailbox subject: %v", err)
	}
	return subject, ctx
}

// copyUnder stores, as js, the session copy of the source at seq into partition's mailbox under
// partition's mailbox fence at fenceSeq, with the header fan-out's copy writer builds
// (native.BuildFanoutCopyHeader): its id derives from the source's position and the mailbox.
func (w *world) copyUnder(t *testing.T, js jetstream.JetStream, partition uint32, seq, fenceSeq uint64) (*jetstream.PubAck, error) {
	t.Helper()
	subject, ctx := mailbox(t, partition)
	sourceStream := w.streamID(t, bus.Stream)
	headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   sourceSubjectOf(partition),
		SourceStreamID:  sourceStream,
		SourceSeq:       seq,
		PublicationID:   native.PositionPublicationID(sourceStream, seq),
		MailboxSubject:  subject,
		MailboxStreamID: w.streamID(t, native.MailboxStream),
		SessionContexts: []string{ctx},
		ContextCap:      1,
		FencePartition:  uint64(partition),
		FenceSeq:        fenceSeq,
	})
	if err != nil {
		t.Fatalf("build the copy header: %v", err)
	}
	return js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: headers.Map(), Data: []byte(`{"test":"copy"}`)})
}

// requireRefusedByFence fails the test unless err is the stream's refusal of a write whose
// expected last sequence a fence no longer holds.
func requireRefusedByFence(t *testing.T, what string, err error) {
	t.Helper()
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || (refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence &&
		refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		if !errors.Is(err, bus.ErrWrongLastSequence) {
			t.Fatalf("%s: %v, want the stream's wrong-last-sequence refusal", what, err)
		}
	}
}

// controlUnder stores, as js, a control record on subject in ENVOY_NOTIFICATIONS under partition's
// copy fence at fenceSeq, as fan-out writes its retirement requests, authority and pass records: no
// Nats-Msg-Id, and the copy fence's last sequence its one condition, through a client on js's
// connection. Its body is no record's: the fence decides the write by its headers alone.
func controlUnder(t *testing.T, js jetstream.JetStream, partition uint32, subject string, fenceSeq uint64) (uint64, error) {
	t.Helper()
	return (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(testnats.Context(t), bus.Stream,
		bus.SubjectWrite{Subject: subject, Data: []byte(`{"test":"control"}`)}, native.CopyFenceSubject(uint64(partition)), fenceSeq)
}

// durable is the name of partition's durable on ENVOY_NOTIFICATIONS, in the scan arm's canonical
// form, envoy-fanout-p<partition>.
func durable(partition uint32) string {
	return "envoy-fanout-p" + strconv.FormatUint(uint64(partition), 10)
}

// createDurable makes partition's durable as the operator, as provisioning makes it and fan-out
// never does: cumulative acknowledgements with an hour's wait, longer than any test, so no source
// comes again during one, filtered on partition's session subject so it delivers only that
// partition's test sources.
func (w *world) createDurable(t *testing.T, partition uint32) {
	t.Helper()
	_, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, jetstream.ConsumerConfig{
		Durable:       durable(partition),
		AckPolicy:     jetstream.AckAllPolicy,
		AckWait:       time.Hour,
		FilterSubject: sourceSubjectOf(partition),
	})

	if err != nil {
		t.Fatalf("create partition %d's durable: %v", partition, err)
	}
}

// consumer is partition's durable as js reaches it.
func consumer(t *testing.T, js jetstream.JetStream, partition uint32) jetstream.Consumer {
	t.Helper()
	c, err := js.Consumer(testnats.Context(t), bus.Stream, durable(partition))
	if err != nil {
		t.Fatalf("open partition %d's durable: %v", partition, err)
	}
	return c
}

// pull is the next source c delivers, waited for with the test's own deadline.
func pull(t *testing.T, c jetstream.Consumer) jetstream.Msg {
	t.Helper()
	msg, err := c.Next(jetstream.FetchContext(testnats.Context(t)))
	if err != nil {
		t.Fatalf("pull the next source: %v", err)
	}
	return msg
}

// sequence is msg's sequence in ENVOY_NOTIFICATIONS.
func sequence(t *testing.T, msg jetstream.Msg) uint64 {
	t.Helper()
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatalf("read a source's metadata: %v", err)
	}
	return meta.Sequence.Stream
}

// acked is partition's durable's acknowledgement floor and the count of its deliveries that wait
// for one, as the operator reads them.
func (w *world) acked(t *testing.T, partition uint32) (floor uint64, pending int) {
	t.Helper()
	info, err := consumer(t, w.ops.JetStream(bus.Stream), partition).Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read partition %d's durable: %v", partition, err)
	}
	return info.AckFloor.Stream, info.NumAckPending
}

// ackOf is msg's delivery as an owner holds it, with no negative acknowledgement: its
// acknowledgement returns once the server confirms it, so a floor the test reads after it counts
// it.
func ackOf(t *testing.T, msg jetstream.Msg) store.Delivery {
	return store.Delivery{Ack: func() error { return msg.DoubleAck(testnats.Context(t)) }}
}

// checkpointAt is owner's checkpoint of the partition's last source seq, every copy of it stored,
// under the identities both streams hold now, covering what owner's commit covers in production
// there (productionCoverage).
func (w *world) checkpointAt(t *testing.T, owner *store.Owner, cw *store.CopyWriter, seq uint64, written ...uint64) listenerwire.FanoutCheckpoint {
	t.Helper()
	mailboxes := w.streamID(t, native.MailboxStream)
	return listenerwire.FanoutCheckpoint{
		SourceStreamID:  w.streamID(t, bus.Stream),
		SourceSeq:       seq,
		MailboxStreamID: mailboxes,
		CoveredCopySeq:  productionCoverage(owner, cw, mailboxes, written...),
	}
}

// productionCoverage is the covered copy sequence owner's commit records in production under the
// mailbox identity mailboxes, for an owner whose fence and writes since its activation are the
// whole of what it covers there: production also raises the coverage to a recovered or last
// committed checkpoint's under the same identity, which no caller has. A recovery point then
// qualifies only for a restore that holds the writes before it. written holds the sequences of the
// copies the test stored for owner without a writer (copyUnder); cw is nil where owner has no
// writer. It is nil where all are 0, as for the router slot, which holds no mailbox fence and whose
// checkpoint covers none.
func productionCoverage(owner *store.Owner, cw *store.CopyWriter, mailboxes string, written ...uint64) *uint64 {
	covered := owner.MailboxFence().Seq
	if cw != nil {
		if identity, newest := cw.NewestWrite(); identity == mailboxes {
			covered = max(covered, newest)
		}
	}
	for _, seq := range written {
		covered = max(covered, seq)
	}
	if covered == 0 {
		return nil
	}
	return &covered
}

// requireStop fails the test unless err is an owner's stop for cause.
func requireStop(t *testing.T, what string, err, cause error) *store.StopError {
	t.Helper()
	var stop *store.StopError
	if !errors.As(err, &stop) || !errors.Is(err, cause) {
		t.Fatalf("%s: %v, want the owner's stop for %v", what, err, cause)
	}
	return stop
}

// limitMessageSize makes stream refuse every message above bytes, as the operator, and returns the
// change back.
func (w *world) limitMessageSize(t *testing.T, stream string, bytes int32) (restore func()) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	was := cfg.MaxMsgSize
	cfg.MaxMsgSize = bytes
	if _, err := w.ops.JetStream(cfg.Name).UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("limit %s's message size to %d: %v", stream, bytes, err)
	}
	return func() {
		t.Helper()
		cfg.MaxMsgSize = was
		if _, err := w.ops.JetStream(cfg.Name).UpdateStream(testnats.Context(t), cfg); err != nil {
			t.Fatalf("restore %s's message size to %d: %v", stream, was, err)
		}
	}
}

// deleteVersions deletes every stored version of subject in stream by its sequence, as the
// operator: the fault injection that leaves a fence missing, which touches nothing else.
func (w *world) deleteVersions(t *testing.T, stream, subject string) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	for _, v := range w.versions(t, stream, subject) {
		if err := s.DeleteMsg(testnats.Context(t), v.seq); err != nil {
			t.Fatalf("delete the version at %d of %s: %v", v.seq, subject, err)
		}
	}
}

// recreate deletes stream and makes it again from its row, as the operator, through the applier
// fanouttest.Stores made it with: a stand-in for a restore from a snapshot that holds none of what
// the stream held, so its sequences start again at 1.
func (w *world) recreate(t *testing.T, stream string) {
	t.Helper()
	i := w.storeOf(t, stream)
	if err := w.ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
	if _, err := reconcile.Apply(testnats.Context(t), w.ops.Conn(stream), w.stores[i:i+1]); err != nil {
		t.Fatalf("make %s again: %v", stream, err)
	}
	legacy, err := w.ops.Conn(stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, stream, w.stores[i].Config().Replicas)
}

// recreateAs is recreate with identity as the stream's identity in its metadata
// (bus.StreamIDMetadataKey), as a stream made again from nothing carries one of its own.
func (w *world) recreateAs(t *testing.T, stream, identity string) {
	t.Helper()
	i := w.storeOf(t, stream)
	config := *w.stores[i].Stream
	config.Metadata = maps.Clone(config.Metadata)
	config.Metadata[bus.StreamIDMetadataKey] = identity
	w.stores[i].Stream = &config
	w.recreate(t, stream)
}

// storeOf is the index of stream's row among the world's stores.
func (w *world) storeOf(t *testing.T, stream string) int {
	t.Helper()
	i := slices.IndexFunc(w.stores, func(s topology.Store) bool { return s.Name() == stream })
	if i < 0 {
		t.Fatalf("no store row names %s", stream)
	}
	return i
}

// stateValue is a context state as a state batch stores it, of a registration whose cut is cut.
func stateValue(t *testing.T, cut uint64) []byte {
	t.Helper()
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutContextState{
		Status:   listenerwire.FanoutContextStatusRegistered,
		Change:   fmt.Sprintf("%032x", cut),
		Cut:      &cut,
		Revision: new(uint64(1)),
		Epoch:    new(uint64(1)),
		Parts:    new(uint64(1)),
		Accepted: []string{},
		Follows:  []string{},
	})
	if err != nil {
		t.Fatalf("encode a context state: %v", err)
	}
	return value
}

// contextKey is the state key of partition's session's context.
func contextKey(t *testing.T, partition uint32) string {
	t.Helper()
	_, ctx := mailbox(t, partition)
	return store.ContextPrefix(partition) + sid(partition) + "." + ctx
}

// stateAt reads key of envoy_fanout at its leader, and whether it holds a value.
func (w *world) stateAt(t *testing.T, key string) ([]byte, uint64, bool) {
	t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, stateSubject(key))
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, 0, false
	}
	if err != nil {
		t.Fatalf("read %s at envoy_fanout's leader: %v", key, err)
	}
	return msg.Data, msg.Sequence, true
}
