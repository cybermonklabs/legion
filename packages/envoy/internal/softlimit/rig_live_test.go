//go:build natslive

// The helpers the adapter tests of fan-out's admission share: a rig whose streams take a hard limit,
// partition owners as an arm runs them, each with a running writer of each stream, filler that
// carries a stream past a soft limit and leaves it again, the reads of what a stream holds at its
// leader, and the least of an arm the rows need to keep sources unsettled (driver).

package softlimit_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// project is the project of every test source and context.
const project = "INFRA"

// hardLimit is the byte limit of both streams, the hard limit a settling write stops at, far above
// every soft limit the tests set, so the reserve between them holds every settling write a test
// makes.
const hardLimit = 1 << 20

// softLimit is the soft limit S of each writer of the adapter tests.
const softLimit = 64 << 10

// adapterSettings are the bounds of each writer of the adapter tests: softLimit, a reading age
// ten times the second between the reads Run makes, so a slow read of a loaded machine refuses
// nothing, and writer bytes of 64 KiB.
var adapterSettings = softlimit.Settings{SoftLimit: softLimit, ReadingAge: 10 * time.Second, WriterBytes: 64 << 10}

// contextCap is the context cap the copy writers keep.
const contextCap = 8

// world is a rig with fan-out's stores, each stream holding at most hardLimit bytes, as its
// operator, its test writer and the role-service stand-in reach it.
type world struct {
	rig *fanouttest.Rig
	// ops are the operator's connections, one to each store account, which may ask anything of its
	// JetStream: the reads at each stream's leader and the purge of filler.
	ops fanouttest.Operators
	// writer stores the test sources, context records and filler.
	writer jetstream.JetStream
	// role is the role-service stand-in, which publishes sender notices and the role service's own
	// settling writes.
	role jetstream.JetStream
	// notifications and mailboxes are the two streams' identities.
	notifications, mailboxes string
}

func startWorld(t *testing.T) *world {
	t.Helper()
	// The reader durables of envoy_presence and envoy_session_positions of the two partitions a
	// routed owner's test runs on.
	const readerPartitions = 2
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: readerPartitions})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{NotificationsMaxBytes: hardLimit, MailboxesMaxBytes: hardLimit, Partitions: readerPartitions})
	w := &world{
		rig:    rig,
		ops:    ops,
		writer: jetStream(t, rig.Connect(t, 2, rig.Writer)),
		role:   jetStream(t, rig.Connect(t, 1, rig.RoleService)),
	}
	w.notifications, w.mailboxes = w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	return w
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

// streamBytes is stream's stored bytes, as its leader answers.
func (w *world) streamBytes(t *testing.T, stream string) uint64 {
	t.Helper()
	return leaderBytes(t, w.ops.JetStream(stream), stream)
}

// statusBytes is the softlimit.Reader of stream's stored bytes through client: the Bytes of the
// stream's status, which its leader answers.
func statusBytes(client *bus.Client, stream string) softlimit.Reader {
	return func(ctx context.Context) (uint64, error) {
		status, err := client.StreamStatus(ctx, stream, "")
		return status.Bytes, err
	}
}

// owner is a partition owner as an arm runs it: the store's owner of partition, its copy writer,
// and the replica it runs on, with its running writer of each stream.
type owner struct {
	*store.Owner
	*replica
	partition uint32
	cw        *store.CopyWriter
}

// replica is a replica's storage connection through member, with a running writer of each stream
// under settings read through it, ready to contend: each writer has read its stream once.
type replica struct {
	conn                     *natsgo.Conn
	proxy                    *testnats.Proxy
	mailboxes, notifications *softlimit.Writer
}

func (w *world) replica(t *testing.T, member int, settings softlimit.Settings) *replica {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	client := &bus.Client{Conn: conn}
	r := &replica{conn: conn, proxy: proxy}
	for _, admission := range []struct {
		writer **softlimit.Writer
		stream string
	}{{&r.mailboxes, native.MailboxStream}, {&r.notifications, bus.Stream}} {
		writer, err := softlimit.New(admission.stream, settings, statusBytes(client, admission.stream))
		if err != nil {
			t.Fatalf("a writer of %s: %v", admission.stream, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() { _ = writer.Run(ctx) }()
		testwait.Until(t, "the first reading of "+admission.stream, func() (softlimit.Fill, bool) {
			f := writer.Fill()
			return f, f.Read
		})
		*admission.writer = writer
	}
	return r
}

// acquire is the replica's owner of partition as holder, acquired in all its steps, with its copy
// writer.
func (r *replica) acquire(t *testing.T, partition uint32, holder string) *owner {
	t.Helper()
	o, err := store.Acquire(testnats.Context(t), r.conn, store.Config{
		Partition: partition, Holder: holder, Mailboxes: r.mailboxes, Notifications: r.notifications,
	})
	if err != nil {
		t.Fatalf("acquire partition %d as %s: %v", partition, holder, err)
	}
	cw, err := o.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: contextCap})
	if err != nil {
		t.Fatalf("partition %d's copy writer: %v", partition, err)
	}
	return &owner{Owner: o, replica: r, partition: partition, cw: cw}
}

// awaitReading waits until writer's reading holds at least bytes, so it reflects every message
// stored before the wait began whose bytes reach it, and returns it.
func awaitReading(t *testing.T, writer *softlimit.Writer, bytes uint64) softlimit.Fill {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s's reading to hold %d bytes", writer.Stream(), bytes), func() (softlimit.Fill, bool) {
		f := writer.Fill()
		return f, f.Read && f.Bytes >= bytes
	})
}

// awaitAlert waits until writer's reading has reached its soft limit, and returns it.
func awaitAlert(t *testing.T, writer *softlimit.Writer) softlimit.Fill {
	t.Helper()
	return testwait.Until(t, writer.Stream()+"'s reading to reach its soft limit", func() (softlimit.Fill, bool) {
		f := writer.Fill()
		return f, f.AtAlert()
	})
}

// awaitRoom waits until writer's reading is at most half its soft limit, room for every write a
// test leaves waiting, and returns it.
func awaitRoom(t *testing.T, writer *softlimit.Writer) softlimit.Fill {
	t.Helper()
	return testwait.Until(t, writer.Stream()+"'s reading to fall to half its soft limit", func() (softlimit.Fill, bool) {
		f := writer.Fill()
		return f, f.Read && f.Bytes <= f.SoftLimit/2
	})
}

// fillerSubject is the subject the filler of stream takes: a mailbox of a session no partition's
// driver reads, or that session's direct subject.
func fillerSubject(t *testing.T, stream string) string {
	t.Helper()
	if stream == bus.Stream {
		return contracts.AgentSubject(project, "ses_filler")
	}
	return mailboxOf(t, "ses_filler", ctxN(1))
}

// fill stores filler in stream as the test writer, messages of 1 KiB to bytes in all, carrying
// it past every soft limit the tests set, as other writers' messages carry a stream there.
func (w *world) fill(t *testing.T, stream string, bytes int) {
	t.Helper()
	subject, body := fillerSubject(t, stream), make([]byte, 1<<10)
	for range bytes / len(body) {
		ack, err := w.writer.Publish(testnats.Context(t), subject, body)
		if err != nil || ack.Stream != stream {
			t.Fatalf("store filler on %s: %+v, %v; want it in %s", subject, ack, err, stream)
		}
	}
}

// purgeFiller takes stream's filler away, as the operator, one message at a time by its sequence,
// since ENVOY_MAILBOXES refuses a purge: capacity returns.
func (w *world) purgeFiller(t *testing.T, stream string) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	for _, msg := range w.messagesOn(t, stream, fillerSubject(t, stream)) {
		if err := s.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", stream, msg.Sequence, err)
		}
	}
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

// sessionIn is a session id of the given prefix that native.FanoutPartition puts in partition of
// partitions.
func sessionIn(t *testing.T, prefix string, partition, partitions uint32) string {
	t.Helper()
	for n := range 10000 {
		sid := prefix + "_" + strconv.Itoa(n)
		if native.FanoutPartition(sid, partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session id of prefix %s falls in partition %d of %d", prefix, partition, partitions)
	return ""
}

// publish stores msg in ENVOY_NOTIFICATIONS as js and returns it as an owner's arm hands it to
// the core and the copy writer, read at the stream's leader.
func (w *world) publish(t *testing.T, js jetstream.JetStream, msg *natsgo.Msg) protocol.Source {
	t.Helper()
	ack, err := js.PublishMsg(testnats.Context(t), msg)
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a source on %s: %+v, %v; want it in %s", msg.Subject, ack, err, bus.Stream)
	}
	stored := w.messageAt(t, bus.Stream, ack.Sequence)
	if stored == nil {
		t.Fatalf("ENVOY_NOTIFICATIONS holds no source at %d", ack.Sequence)
	}
	return protocol.Source{
		StreamID: w.notifications,
		Seq:      stored.Sequence,
		Subject:  stored.Subject,
		StoredAt: stored.Time,
		Header:   stored.Header,
		Data:     stored.Data,
	}
}

// directMail stores, as the test writer, a source of size bytes on sid's direct subject, which the
// core copies to each of sid's contexts whose scope permits the project.
func (w *world) directMail(t *testing.T, sid string, size int) protocol.Source {
	t.Helper()
	return w.publish(t, w.writer, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Data: body(size)})
}

// notice stores, as the role-service stand-in, a sender notice of session sid on
// notifications.envoy.kept.session.<project>.<sid>.
func (w *world) notice(t *testing.T, sid string) protocol.Source {
	t.Helper()
	return w.publish(t, w.role, &natsgo.Msg{Subject: bus.KeptTopicPrefix + "session." + project + "." + sid, Data: []byte(`{"kind":"expiry_notice"}`)})
}

// registration stores, as the test writer, a message on sid's context ctx's head subject and
// returns it as the head-record adapter hands it to the core: the commit of a registration under
// the scope person of the project, following nothing. These tests drive the core in the arm's
// place, so they give it the core's own value of the head, and the stored body is a stand-in,
// which no adapter reads.
func (w *world) registration(t *testing.T, sid, ctx string) protocol.Source {
	t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the context subject of %s/%s: %v", sid, ctx, err)
	}
	src := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"context record"}`)})
	id := fmt.Sprintf("%032x", src.Seq)
	// No bucket holds this head, so its identity names a stand-in generation of envoy_context_records.
	identity := listenerwire.CatchupHeadIdentity{Origin: "context-records-1"}
	src.Context = &protocol.ContextRecord{
		Epoch: 1, Revision: src.Seq,
		Head: &listenerwire.CatchupContextHead{
			Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
			Registration: listenerwire.CatchupHeadRegistration{ID: id, Identity: identity, Accepted: []string{},
				Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: w.mailboxes, At: time.Now().UTC()}},
			Follows: []string{},
			Change:  listenerwire.CatchupHeadChange{ID: id, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}},
			Parts:   1,
		},
		Scope: &protocol.Scope{Scope: native.ProjectScopePerson, Projects: []string{project}},
		Texts: map[string]string{},
	}
	return src
}

// messageAt is the message stream holds at seq, read at the stream's leader, or nil where it holds
// none there.
func (w *world) messageAt(t *testing.T, stream string, seq uint64) *bus.SubjectMessage {
	t.Helper()
	msg, err := w.ops.Leader(stream).MessageAt(testnats.Context(t), stream, seq)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s at %d at the leader: %v", stream, seq, err)
	}
	return &msg
}

// messagesOn is every message stream holds on subject, oldest first, read at the stream's leader.
func (w *world) messagesOn(t *testing.T, stream, subject string) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// copiedSources is the source sequence each copy in sid's mailbox in ctx names
// (Envoy-Source-Seq), in the mailbox's order; a message that is no copy names none and is left
// out.
func (w *world) copiedSources(t *testing.T, sid, ctx string) []uint64 {
	t.Helper()
	var out []uint64
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctx)) {
		header := natsgo.Header(msg.Header)
		seq := header.Get(native.HeaderSourceSeq)
		if seq == "" || header.Get(native.HeaderMarker) != "" {
			continue
		}
		n, err := strconv.ParseUint(seq, 10, 64)
		if err != nil {
			t.Fatalf("a copy in %s/%s names the source %q: %v", sid, ctx, seq, err)
		}
		out = append(out, n)
	}
	return out
}

// requireCopies fails the test unless sid's mailbox in ctx holds a copy of each source of want
// alone, once each and in that order.
func (w *world) requireCopies(t *testing.T, what, sid, ctx string, want ...uint64) {
	t.Helper()
	if got := w.copiedSources(t, sid, ctx); !slices.Equal(got, want) {
		t.Fatalf("%s: the mailbox of %s in %s holds copies of the sources %v, want %v", what, sid, ctx, got, want)
	}
}

// checkpoint is partition's committed checkpoint, read at envoy_fanout's leader: its source
// sequence, 0 before the first.
func (w *world) checkpoint(t *testing.T, partition uint32) uint64 {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint.SourceSeq
}

// fenceVersions are the sequences of every version of subject that stream stores, oldest first,
// with each version's term, read at the stream's leader.
func (w *world) fenceVersions(t *testing.T, stream, subject string) (seqs, terms []uint64) {
	t.Helper()
	for _, msg := range w.messagesOn(t, stream, subject) {
		fence, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](msg.Data)
		if err != nil {
			t.Fatalf("the message at %d on %s is no fence version: %v", msg.Sequence, subject, err)
		}
		seqs, terms = append(seqs, msg.Sequence), append(terms, fence.Term)
	}
	return seqs, terms
}

// privateProjects is the project visibility reader the cores take: every project private.
type privateProjects struct{}

func (privateProjects) Visibility(string) native.ProjectVisibility {
	return native.ProjectVisibilityPrivate
}

// driver is the least of an arm the rows need. It steps the protocol core over a partition's
// sources in their order and stores each copy and marker the core owes through the owner's copy
// writer. A write the writer refuses (softlimit.ErrRefused) leaves its source unsettled, to be
// stored again under the same id; while a source is unsettled the driver stores nothing of a later
// source but a sender notice's copies, and those only while no unsettled source before the notice
// owes an unstored write to the notice's session (the look-ahead). Its committed checkpoint is the
// last source before the first unsettled one. The arms' own reading, holding and acknowledgement
// are not here.
type driver struct {
	w     *world
	owner *owner
	core  *protocol.Partition
	queue []*owed
}

// owed is a decided source and the copies and markers it owes, with whether each is stored, the
// sequence that holds it, and the refusal of the last store of it that was refused.
type owed struct {
	src     protocol.Source
	notice  bool
	writes  []protocol.Write
	done    []bool
	seqs    []uint64
	refusal error
}

func (o *owed) settled() bool { return !slices.Contains(o.done, false) }

// owes reports whether o owes an unstored write to a session of sessions.
func (o *owed) owes(sessions map[string]bool) bool {
	for i, write := range o.writes {
		if !o.done[i] && sessions[write.Session] {
			return true
		}
	}
	return false
}

// newDriver is a driver of o's partition of partitions, whose core starts from state, as an owner
// that recovered it does.
func (w *world) newDriver(t *testing.T, o *owner, partitions uint32, state protocol.State, agentInputAfter *protocol.Position) *driver {
	t.Helper()
	core, err := protocol.New(protocol.Config{
		Partition: o.partition, Partitions: partitions, AgentInputAfter: agentInputAfter,
		ScopePermits: native.ScopePermits, Visibility: privateProjects{},
	}, state)
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return &driver{w: w, owner: o, core: core}
}

// take decides src with the core, then stores what the queue owes (drain), and returns what src
// owes.
func (d *driver) take(t *testing.T, src protocol.Source) *owed {
	t.Helper()
	result, err := d.core.Step(src)
	if err != nil {
		t.Fatalf("Step(%d %s): %v", src.Seq, src.Subject, err)
	}
	if result.Pending != nil {
		t.Fatalf("the core holds the source at %d for a %s read", src.Seq, result.Pending.Kind)
	}
	o := &owed{src: src, notice: result.Class == protocol.ClassSenderNotice}
	for _, write := range result.Writes {
		if write.Kind == protocol.WriteCopy || write.Kind == protocol.WriteMarker {
			o.writes = append(o.writes, write)
		}
	}
	o.done, o.seqs = make([]bool, len(o.writes)), make([]uint64, len(o.writes))
	d.queue = append(d.queue, o)
	d.drain(t)
	return o
}

// drain stores what each unsettled source owes, in source order, as driver says, then advances
// the owner's checkpoint to the last source before the first unsettled one and commits it.
func (d *driver) drain(t *testing.T) {
	t.Helper()
	held := false
	waiting := map[string]bool{}
	for _, o := range d.queue {
		if held && (!o.notice || o.owes(waiting)) {
			for i, write := range o.writes {
				if !o.done[i] {
					waiting[write.Session] = true
				}
			}
			continue
		}
		for i, write := range o.writes {
			if o.done[i] {
				continue
			}
			seq, err := d.owner.cw.Store(testnats.Context(t), write, o.src)
			if errors.Is(err, softlimit.ErrRefused) {
				o.refusal = err
				break
			}
			if err != nil {
				t.Fatalf("store the %s %s of the source at %d into %s: %v", write.Kind, write.Marker, o.src.Seq, write.Mailbox, err)
			}
			o.done[i], o.seqs[i] = true, seq
		}
		if !o.settled() {
			held = true
			for i, write := range o.writes {
				if !o.done[i] {
					waiting[write.Session] = true
				}
			}
		}
	}
	settled := 0
	for settled < len(d.queue) && d.queue[settled].settled() {
		settled++
	}
	if settled == 0 {
		return
	}
	through := d.queue[settled-1].src.Seq
	d.queue = d.queue[settled:]
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: d.w.notifications, SourceSeq: through, MailboxStreamID: d.w.mailboxes}
	if err := d.owner.Advance(testnats.Context(t), checkpoint, nil); err != nil {
		t.Fatalf("advance partition %d's checkpoint to %d: %v", d.owner.partition, through, err)
	}
	if err := d.owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit partition %d's checkpoint at %d: %v", d.owner.partition, through, err)
	}
}
