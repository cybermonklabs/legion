//go:build natslive

package fenceproof_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const (
	followed    = "notifications.team.fenceproof"
	quiet       = "notifications.team.nobody"
	stateStream = "KV_" + topology.FanoutStateBucket
)

// world is the fence proof's cluster, with the account layout of fan-out's rig: fanout is a
// connection as fan-out's storage user, ops the operator's connections to each store account, and
// writer the test writer's JetStream.
type world struct {
	t                                 *testing.T
	arm                               string
	hub                               *fanouttest.Hub
	fanout                            *natsgo.Conn
	ops                               fanouttest.Operators
	writer                            jetstream.JetStream
	heads                             *fanouttest.Heads
	notifications, mailboxes, durable string
	authority                         store.AuthorityConfig
	moves                             int
}

type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

type privateProjects struct{}

func (privateProjects) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

func newWorld(t *testing.T, arm string, expires bool) *world {
	t.Helper()
	cfg := scan.ConsumerConfig(0)
	if arm == "router" {
		cfg = router.ConsumerConfig()
	}
	hub := fanouttest.Cluster(t, fanouttest.RigConfig{Durables: []string{cfg.Durable}, Partitions: 1})
	// The proof's record names the server release it ran on, read from each member's own INFO.
	for i, url := range hub.URLs() {
		version, gitCommit := testnats.ReadServerInfo(t, url)
		if major, minor, patch, prerelease, ok := natsversion.Parse(version); ok {
			t.Logf("member %s: INFO version %q, git_commit %q; natsversion reads release %d.%d.%d, prerelease %t", hub.Name(i), version, gitCommit, major, minor, patch, prerelease)
		} else {
			t.Logf("member %s: INFO version %q, git_commit %q; natsversion reads no release", hub.Name(i), version, gitCommit)
		}
	}
	ops := hub.ConnectOperators(t)
	options := fanouttest.Options{Partitions: 1}
	if expires {
		options.NotificationsAge = time.Second
	}
	fanouttest.Stores(t, ops, options)
	w := &world{t: t, arm: arm, hub: hub, fanout: hub.Connect(t, hub.Fanout), ops: ops, writer: jetStream(t, hub.Connect(t, hub.Writer))}
	w.heads = fanouttest.ContextHeads(t, ops)
	w.durable = cfg.Durable
	if _, err := ops.JetStream(bus.Stream).CreateConsumer(w.ctx(), bus.Stream, cfg); err != nil {
		t.Fatal(err)
	}
	w.notifications = w.identity(bus.Stream)
	w.mailboxes = w.identity(native.MailboxStream)
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(wire.ProjectRepositoriesResponse{Project: r.URL.Query().Get("project"), Repositories: []string{"proof/owned"}})
	}))
	t.Cleanup(server.Close)
	w.authority = store.AuthorityConfig{Projects: []string{"INFRA"}, CipherURL: server.URL, CipherAccount: bearer("test"), Visibility: privateProjects{}, PassEvery: time.Hour}
	return w
}

func jetStream(t *testing.T, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func (w *world) ctx() context.Context { return testnats.Context(w.t) }
func stateSubject(key string) string  { return "$KV." + topology.FanoutStateBucket + "." + key }

func fenceRefused(err error) bool {
	var refusal *jetstream.APIError
	return errors.Is(err, bus.ErrWrongLastSequence) || errors.As(err, &refusal) &&
		(refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
			refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

func (w *world) identity(stream string) string {
	w.t.Helper()
	s, err := w.ops.JetStream(stream).Stream(w.ctx(), stream)
	if err != nil {
		w.t.Fatal(err)
	}
	return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
}

func (w *world) config(partition uint32, holder string) store.Config {
	return store.Config{Partition: partition, Holder: holder}
}

func (w *world) acquire(conn *natsgo.Conn, partition uint32, holder string) *store.Owner {
	w.t.Helper()
	o, err := store.Acquire(w.ctx(), conn, w.config(partition, holder))
	if err != nil {
		w.t.Fatalf("acquire %s: %v", holder, err)
	}
	return o
}

func (w *world) checkpoint(seq uint64) listenerwire.FanoutCheckpoint {
	return listenerwire.FanoutCheckpoint{SourceStreamID: w.notifications, SourceSeq: seq, MailboxStreamID: w.mailboxes}
}

func (w *world) publish(subject string) protocol.Source {
	w.t.Helper()
	ack, err := w.writer.Publish(w.ctx(), subject, []byte(`{"test":"fence proof"}`))
	if err != nil {
		w.t.Fatal(err)
	}
	msg, err := w.ops.Leader(bus.Stream).NextBySubject(w.ctx(), bus.Stream, subject, ack.Sequence)
	if err != nil || msg.Sequence != ack.Sequence {
		w.t.Fatalf("read source %d: %+v, %v", ack.Sequence, msg, err)
	}
	return protocol.Source{StreamID: w.notifications, Seq: msg.Sequence, Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: msg.Time}
}

func (w *world) messages(stream, subject string) []bus.SubjectMessage {
	w.t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(w.ctx(), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

func (w *world) lastState(key string) (bus.SubjectMessage, bool) {
	w.t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(w.ctx(), stateStream, stateSubject(key))
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return msg, true
}

// staleRecords is what of msgs a deposed holder may not have stored: every data-bearing record, and
// each content-free record, a term marker or a validation record, past the first on its subject.
// A content-free record holds no data and decides nothing, so it carries its subject's own condition
// in place of a fence's, and a deposed holder may store one before the fence refuses its next write.
func staleRecords(msgs []bus.SubjectMessage) []bus.SubjectMessage {
	var out []bus.SubjectMessage
	contentFree := map[string]bool{}
	for _, msg := range msgs {
		marker := msg.Header[native.HeaderMarker]
		free := len(msg.Data) == 0 &&
			(len(marker) == 1 && marker[0] == native.MarkerTerm || len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) == 1)
		if !free || contentFree[msg.Subject] {
			out = append(out, msg)
		}
		contentFree[msg.Subject] = contentFree[msg.Subject] || free
	}
	return out
}

func (w *world) move(enabled bool) {
	if !enabled {
		return
	}
	// Rotate the three guarded streams between acquisition and stale-write boundaries.
	streams := []string{bus.Stream, native.MailboxStream, stateStream}
	w.moveLeader(streams[w.moves%len(streams)])
}

// moveLeader moves stream's leader to another member: each call moves a real leader, rather than
// asking its current leader to stay put.
func (w *world) moveLeader(stream string) {
	w.t.Helper()
	info, err := w.ops.JetStream(stream).Stream(w.ctx(), stream)
	if err != nil {
		w.t.Fatal(err)
	}
	member := w.moves % 3
	if info.CachedInfo().Cluster.Leader == w.hub.Name(member) {
		member = (member + 1) % 3
	}
	w.hub.MoveStreamLeader(w.t, stream, member)
	w.moves++
}

// checkFences fails the test unless the mailbox fence holds at most two versions, and, where
// cleaned, one: once the cleanup of the owner whose takeover stored its newest version has ended
// (store.Owner.CleanUpFence). The copy fence keeps each version until ENVOY_NOTIFICATIONS' age
// removes it, so it has no such bound.
func (w *world) checkFences(cleaned bool) {
	w.t.Helper()
	subject := native.MailboxFenceSubject(0)
	if versions := w.messages(native.MailboxStream, subject); len(versions) > 2 || cleaned && len(versions) != 1 {
		w.t.Fatalf("%s holds %d versions, want at most two, and one once its owner's cleanup has ended (ended: %t)", subject, len(versions), cleaned)
	}
}

// Each contender is a real store contender on its own connection. Closing that connection
// after each boundary leaves exactly the writes that a process crash at that boundary leaves.
func (w *world) crashAcquisitions(partition uint32, afterTerm uint64, before func()) uint64 {
	w.t.Helper()
	steps := 4
	if partition == listenerwire.RouterSlot {
		steps = 3
	}
	for boundary := 1; boundary <= steps; boundary++ {
		before()
		conn := w.hub.Connect(w.t, w.hub.Fanout)
		c, err := store.NewContender(w.ctx(), conn, w.config(partition, fmt.Sprintf("crash-%d-%d", partition, boundary)))
		if err != nil {
			w.t.Fatal(err)
		}
		if err := c.TakeOwnerKey(w.ctx()); err != nil {
			w.t.Fatal(err)
		}
		if c.Term() <= afterTerm {
			w.t.Fatalf("contender term %d did not pass %d", c.Term(), afterTerm)
		}
		afterTerm = c.Term()
		if boundary >= 2 {
			if err := c.InstallCopyFence(w.ctx()); err != nil {
				w.t.Fatal(err)
			}
		}
		if partition != listenerwire.RouterSlot && boundary >= 3 {
			if err := c.InstallMailboxFence(w.ctx()); err != nil {
				w.t.Fatal(err)
			}
			if err := c.InstallControlFence(w.ctx()); err != nil {
				w.t.Fatal(err)
			}
		}
		if boundary == steps {
			if _, err := c.Activate(w.ctx()); err != nil {
				w.t.Fatal(err)
			}
		}
		conn.Close()
		if partition == 0 {
			w.checkFences(false)
		}
	}
	return afterTerm
}

func (w *world) copyWrite(c *fanouttest.HeadContext, src protocol.Source) protocol.Write {
	mailbox, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	return protocol.Write{Kind: protocol.WriteCopy, Session: c.SID, Context: c.Ctx, Mailbox: mailbox,
		Source: protocol.Position{StreamID: src.StreamID, Seq: src.Seq}, OriginSubject: src.Subject,
		SessionContexts: []string{c.Ctx}}
}

func (w *world) provePausedHolder(moving bool) {
	t := w.t
	oldConn := w.hub.Connect(t, w.hub.Fanout)
	old := w.acquire(oldConn, 0, "paused-old-holder")
	ackOwner := old
	if w.arm == "router" {
		ackOwner = w.acquire(oldConn, listenerwire.RouterSlot, "paused-old-router")
	}
	cw, err := old.CopyWriter(w.ctx(), store.WriterConfig{ContextCap: 8})
	if err != nil {
		t.Fatal(err)
	}
	// Stop the holder's interval goroutines without closing its connection or draining its
	// deliveries. It can still resume with its old term and revision after the takeover.
	running, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- old.Run(running) }()
	cancel()
	if err := testwait.Receive(t, "the paused holder's intervals to stop", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause: %v", err)
	}

	c := w.heads.Context("ses_fenceproof", native.ProjectScopePerson, false, "INFRA")
	c.Register()
	noRecipient := w.publish(followed)
	// The new follow is before eligible in the source stream. The paused holder's earlier
	// no-recipient decision does not authorize acknowledging either source above its checkpoint.
	c.Follow(followed)
	eligible := w.publish(followed)
	consumer, err := jetStream(t, oldConn).Consumer(w.ctx(), bus.Stream, w.durable)
	if err != nil {
		t.Fatal(err)
	}
	var held []jetstream.Msg
	for {
		msg, err := consumer.Next(jetstream.FetchMaxWait(testwait.Remaining(t, 0)))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, msg)
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if meta.Sequence.Stream == eligible.Seq {
			break
		}
	}
	lastTerm := w.crashAcquisitions(0, old.Term(), func() { w.move(moving) })
	newOwner := w.acquire(w.fanout, 0, "completed-takeover")
	if newOwner.Term() <= lastTerm {
		t.Fatalf("takeover term %d did not pass %d", newOwner.Term(), lastTerm)
	}
	if w.arm == "router" {
		last := w.crashAcquisitions(listenerwire.RouterSlot, ackOwner.Term(), func() { w.move(moving) })
		if next := w.acquire(w.fanout, listenerwire.RouterSlot, "completed-router-takeover"); next.Term() <= last {
			t.Fatalf("router term %d did not pass %d", next.Term(), last)
		}
	}
	w.move(moving)
	if _, err := cw.Store(w.ctx(), w.copyWrite(c, eligible), eligible); !fenceRefused(err) {
		t.Fatalf("the paused holder's copy landed or was not refused by the mailbox fence: %v", err)
	}
	mailbox, _ := native.SessionMailboxSubject(c.SID, c.Ctx)
	if got := staleRecords(w.messages(native.MailboxStream, mailbox)); len(got) != 0 {
		t.Fatalf("the stale copy is stored: %+v", got)
	}
	var acknowledged atomic.Bool
	for _, msg := range held {
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if err := ackOwner.Hold(meta.Sequence.Stream, store.Delivery{Ack: func() error {
			acknowledged.Store(true)
			return msg.DoubleAck(w.ctx())
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if acknowledged.Load() {
		t.Fatalf("the paused holder acknowledged above its accepted checkpoint, including no-recipient source %d and newly eligible source %d", noRecipient.Seq, eligible.Seq)
	}
	w.move(moving)
	probe := "authority.0.PROOF"
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: "PROOF", Keys: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Advance(w.ctx(), w.checkpoint(eligible.Seq), map[string][]byte{probe: value}); err != nil {
		t.Fatal(err)
	}
	if err := old.Checkpoint(w.ctx()); !errors.Is(err, store.ErrStateWriteRefused) {
		t.Fatalf("the paused holder's state batch landed: %v", err)
	}
	if _, exists := w.lastState(probe); exists {
		t.Fatal("the paused holder's state batch changed its authority key")
	}
	if err := old.Hold(eligible.Seq, store.Delivery{Ack: func() error { t.Error("a stopped holder acknowledged a source"); return nil }}); !errors.Is(err, store.ErrStateWriteRefused) {
		t.Fatalf("a stopped holder accepted an acknowledgement: %v", err)
	}
	if err := newOwner.CleanUpFence(w.ctx()); err != nil {
		t.Fatalf("the completed takeover's cleanup: %v", err)
	}
	w.checkFences(true)
	w.startArm(nil)
	w.awaitCheckpoint(eligible.Seq)
	w.requireCopies(c, eligible.Seq)
	// Fence cleanup must leave data sources beside the copy fence intact.
	for _, source := range []protocol.Source{noRecipient, eligible} {
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(w.ctx(), bus.Stream, source.Subject, source.Seq)
		if err != nil || msg.Sequence != source.Seq {
			t.Fatalf("fence cleanup removed source %d: %+v, %v", source.Seq, msg, err)
		}
	}
}

func (w *world) headRevision(c *fanouttest.HeadContext) uint64 {
	w.t.Helper()
	bucket, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(w.ctx(), native.ContextRecordsBucket)
	if err != nil {
		w.t.Fatal(err)
	}
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	entry, err := bucket.Get(w.ctx(), key)
	if err != nil {
		w.t.Fatal(err)
	}
	return entry.Revision()
}

func (w *world) proveStaleRetirement(moving bool) {
	t := w.t
	old := w.acquire(w.fanout, 0, "paused-retirement-holder")
	c := w.heads.Context("ses_retirement", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	revision := w.headRevision(c)
	last := w.crashAcquisitions(0, old.Term(), func() { w.move(moving) })
	next := w.acquire(w.fanout, 0, "retirement-takeover")
	if next.Term() <= last {
		t.Fatalf("retirement takeover term %d did not pass %d", next.Term(), last)
	}
	w.move(moving)
	_, err := old.RequestRetirement(w.ctx(), c.SID, c.Ctx, revision)
	if !fenceRefused(err) || !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the paused holder's real retirement request landed or bypassed the copy fence: %v", err)
	}
	if got := w.messages(bus.Stream, native.RetirementRequestSubject(0)); len(got) != 0 {
		t.Fatalf("the stale retirement request is stored: %+v", got)
	}
	if !errors.Is(old.Err(), store.ErrFenceRefused) {
		t.Fatalf("the stale retirement writer did not stop: %v", old.Err())
	}
	w.startArm(nil)
	src := w.publish(followed)
	w.awaitCheckpoint(src.Seq)
	w.requireCopies(c, src.Seq)
}

// proveStaleAuthority has a former owner of partition 0, its partition taken over, make an
// authority pass: the copy fence refuses its first record, which stops the owner
// (store.ErrFenceRefused), so no authority record of its lands and its next pass writes nothing;
// then the real arm resumes delivery.
func (w *world) proveStaleAuthority(moving bool) {
	t := w.t
	old := w.acquire(w.fanout, 0, "paused-authority-holder")
	authority, err := old.AuthorityWriter(w.authority)
	if err != nil {
		t.Fatal(err)
	}
	c := w.heads.Context("ses_authority", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	last := w.crashAcquisitions(0, old.Term(), func() { w.move(moving) })
	next := w.acquire(w.fanout, 0, "authority-takeover")
	if next.Term() <= last {
		t.Fatalf("authority takeover term %d did not pass %d", next.Term(), last)
	}
	w.move(moving)
	err = authority.Pass(w.ctx())
	if !fenceRefused(err) || !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the paused holder's authority record landed or bypassed the copy fence: %v", err)
	}
	if !errors.Is(old.Err(), store.ErrFenceRefused) {
		t.Fatalf("the stale authority writer did not stop: %v", old.Err())
	}
	if err := authority.Pass(w.ctx()); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the stopped holder's next authority pass: %v; want its stop", err)
	}
	if got := staleRecords(w.messages(bus.Stream, "notifications.envoy.authority.>")); len(got) != 0 {
		t.Fatalf("the stale authority record is stored: %+v", got)
	}
	w.startArm(nil)
	src := w.publish(followed)
	w.awaitCheckpoint(src.Seq)
	w.requireCopies(c, src.Seq)
}

// proveStalePass has partition 0's holder store pass k and then hold its pass k+1, which owes no
// key or index record, at its copy's publish (testnats.Proxy.Withhold), so its stale leading copy
// is the write it attempts once contenders have crashed after each acquisition step and a takeover
// has completed with a higher term. The control fence refuses that copy in ENVOY_CONTROL, which
// stops the holder (store.ErrFenceRefused): no record of pass k+1 lands in either stream, and the
// holder sends nothing more. After every step, read at each stream's leader, ENVOY_CONTROL leads
// by at most one pass (fanouttest.CheckLead); where moveControl is set, ENVOY_CONTROL's leader
// moves after each read. Then the real arm resumes delivery and stores a pass of its own.
func (w *world) proveStalePass(moveControl bool) {
	t := w.t
	stepped := func() {
		t.Helper()
		fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if moveControl {
			w.moveLeader(topology.ControlStream)
		}
	}
	proxy := testnats.StartProxy(t, w.hub.URLs()[0], testnats.ProxyRecordSubjects())
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", w.hub.Fanout.Options(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	old := w.acquire(conn, 0, "paused-pass-holder")
	authority, err := old.AuthorityWriter(w.authority)
	if err != nil {
		t.Fatal(err)
	}
	c := w.heads.Context("ses_pass", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	if err := authority.Pass(w.ctx()); err != nil {
		t.Fatalf("the holder's pass k: %v", err)
	}
	stepped()
	// A pass record's body holds "projects"; a validation record's, empty, does not.
	held := proxy.Withhold(store.ControlPassSubject, `"projects"`)
	ran := make(chan error, 1)
	go func() { ran <- authority.Pass(w.ctx()) }()
	testwait.UntilBeforeAnswer(t, "pass k+1's copy held at its publish", "pass k+1", ran, func() (bool, bool) {
		select {
		case <-held.Held():
			return true, true
		default:
			return false, false
		}
	})
	last := w.crashAcquisitions(0, old.Term(), stepped)
	stepped()
	next := w.acquire(w.fanout, 0, "pass-takeover")
	if next.Term() <= last {
		t.Fatalf("pass takeover term %d did not pass %d", next.Term(), last)
	}
	stepped()
	proxy.TakeSubjects(t)
	held.Release()
	if err := testwait.Receive(t, "the stale pass k+1 to answer", ran); !fenceRefused(err) || !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the paused holder's pass copy landed or bypassed the control fence: %v", err)
	}
	if !errors.Is(old.Err(), store.ErrFenceRefused) {
		t.Fatalf("the stale pass writer did not stop: %v", old.Err())
	}
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if copies, passes := lead.Control.Passes(), lead.Notifications.Passes(); len(copies) != 1 || len(passes) != 1 {
		t.Fatalf("the stale pass k+1 is stored: ENVOY_CONTROL holds copies %+v and ENVOY_NOTIFICATIONS passes %+v, want pass k's alone in each", copies, passes)
	}
	// The read of the control fence that decides the refusal is a JetStream API request; a
	// publish on any other subject is a write.
	if wrote := slices.DeleteFunc(proxy.TakeSubjects(t), func(subject string) bool { return strings.HasPrefix(subject, jetstream.DefaultAPIPrefix) }); len(wrote) != 0 {
		t.Fatalf("the refused holder wrote on %v after its copy", wrote)
	}
	if err := authority.Pass(w.ctx()); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the stopped holder's next pass: %v; want its stop", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if sent := proxy.TakeSubjects(t); len(sent) != 0 {
		t.Fatalf("the stopped holder sent %v", sent)
	}
	stepped()
	w.startArm(nil)
	src := w.publish(followed)
	w.awaitCheckpoint(src.Seq)
	w.requireCopies(c, src.Seq)
	testwait.Until(t, "the real arm's pass in ENVOY_NOTIFICATIONS", func() (int, bool) {
		n := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes())
		return n, n >= 2
	})
}

func (w *world) proveExpiredFence() {
	t := w.t
	old := w.acquire(w.fanout, 0, "expired-fence-holder")
	authority, err := old.AuthorityWriter(w.authority)
	if err != nil {
		t.Fatal(err)
	}
	oldSeq := old.CopyFence().Seq
	testwait.Until(t, "the copy fence to expire by the stream's age", func() (bool, bool) {
		_, err := w.ops.Leader(bus.Stream).LastBySubject(w.ctx(), bus.Stream, old.CopyFence().Subject)
		if err != nil && !errors.Is(err, bus.ErrNoMessage) {
			t.Fatal(err)
		}
		return errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrNoMessage)
	})
	if err := authority.Pass(w.ctx()); !fenceRefused(err) || !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("an expired copy fence accepted a guarded authority write, or its refusal did not stop the owner: %v", err)
	}
	c := w.heads.Context("ses_expired_request", native.ProjectScopePerson, false, "INFRA")
	c.Register()
	revision := w.headRevision(c)
	if _, err := old.RequestRetirement(w.ctx(), c.SID, c.Ctx, revision); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the owner the expired copy fence stopped made a retirement request: %v", err)
	}
	if got := w.messages(bus.Stream, native.RetirementRequestSubject(0)); len(got) != 0 {
		t.Fatalf("the stopped owner's retirement request is stored: %+v", got)
	}
	// The rest runs under an hour's age: on a slow machine the real arm's first guarded write can
	// come more than a second after it installs its fence, which a 1-second age has removed by then.
	w.setNotificationsAge(time.Hour)
	next := w.acquire(w.fanout, 0, "new-fence-holder")
	if next.CopyFence().Seq <= oldSeq {
		t.Fatalf("new fence sequence %d did not pass expired %d", next.CopyFence().Seq, oldSeq)
	}
	if _, err := next.RequestRetirement(w.ctx(), c.SID, c.Ctx, revision); err != nil {
		t.Fatalf("a new copy fence did not restore guarded writes: %v", err)
	}
	w.startArm(nil)
	c = w.heads.Context("ses_expired", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	src := w.publish(followed)
	w.awaitCheckpoint(src.Seq)
	w.requireCopies(c, src.Seq)
}

// setNotificationsAge sets ENVOY_NOTIFICATIONS' age and duplicate window to age, as the operator.
func (w *world) setNotificationsAge(age time.Duration) {
	w.t.Helper()
	s, err := w.ops.JetStream(bus.Stream).Stream(w.ctx(), bus.Stream)
	if err != nil {
		w.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = age, age
	if _, err := w.ops.JetStream(bus.Stream).UpdateStream(w.ctx(), cfg); err != nil {
		w.t.Fatalf("set %s's age to %s: %v", bus.Stream, age, err)
	}
}

func (w *world) proveAbandonedBatch() {
	t := w.t
	proxy := testnats.StartProxy(t, w.hub.URLs()[0])
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", w.hub.Fanout.Options(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	owner := w.acquire(conn, 0, "abandoned-batch-holder")
	const key = "authority.0.PROOF"
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: "PROOF", Keys: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	before, existed := w.lastState(listenerwire.CheckpointKey(0))
	if err := owner.Advance(w.ctx(), w.checkpoint(0), map[string][]byte{key: value}); err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(0)), "Nats-Batch-Commit")
	done := make(chan error, 1)
	go func() { done <- owner.Checkpoint(w.ctx()) }()
	testwait.Receive(t, "the batch commit withheld after its first message was staged", held.Held())
	if _, exists := w.lastState(key); exists {
		t.Fatal("an open state batch exposed its first state write")
	}
	conn.Close()
	proxy.Cut()
	if err := testwait.Receive(t, "the abandoned batch's writer to answer", done); !errors.Is(err, store.ErrWriteUnavailable) || owner.Err() != nil {
		t.Fatalf("the abandoned state batch answered %v with its writer's stop %v, want store.ErrWriteUnavailable and its term kept", err, owner.Err())
	}
	w.startArm(nil)
	if _, exists := w.lastState(key); exists {
		t.Fatal("an abandoned state batch committed its authority key")
	}
	after, exists := w.lastState(listenerwire.CheckpointKey(0))
	if existed && exists && bytes.Equal(before.Data, after.Data) && after.Sequence == before.Sequence {
		t.Fatal("the new arm did not commit its activation checkpoint")
	}
	c := w.heads.Context("ses_abandoned", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	src := w.publish(followed)
	w.awaitCheckpoint(src.Seq)
	w.requireCopies(c, src.Seq)
	if _, exists := w.lastState(key); exists {
		t.Fatal("the abandoned state key appeared after the new arm committed")
	}
}

type armRun struct{ stop func() }

func (w *world) startArm(fake *clocktest.Fake) *armRun {
	w.t.Helper()
	cfg := scan.Config{Partitions: 1, Holder: "real-" + w.arm,
		ContextCap: 8, ScopePermits: native.ScopePermits, Authority: w.authority,
		Pinned: w.hub.KeepPinned(w.t, w.hub.URLs()...)}
	if fake != nil {
		cfg.Clock = fake
	}
	ctx, cancel := context.WithCancel(context.Background())
	var loops []func(context.Context) error
	var closes []func()
	if w.arm == "scan" {
		conn := w.hub.Connect(w.t, w.hub.Fanout)
		p, err := fanouttest.Activate(w.ctx(), func(ctx context.Context) (*scan.Partition, error) {
			return scan.Activate(ctx, conn, cfg, 0)
		})
		if err != nil {
			w.t.Fatal(err)
		}
		loops, closes = append(loops, p.Run), append(closes, p.Close)
	} else {
		rcfg := router.Config{Config: cfg}
		ownerConn := w.hub.Connect(w.t, w.hub.Fanout)
		o, err := fanouttest.Activate(w.ctx(), func(ctx context.Context) (*router.Owner, error) {
			return router.ActivateOwner(ctx, ownerConn, rcfg, 0)
		})
		if err != nil {
			w.t.Fatal(err)
		}
		routerConn := w.hub.Connect(w.t, w.hub.Fanout)
		r, err := fanouttest.Activate(w.ctx(), func(ctx context.Context) (*router.Router, error) {
			return router.ActivateRouter(ctx, routerConn, rcfg)
		})
		if err != nil {
			o.Close()
			w.t.Fatal(err)
		}
		loops, closes = append(loops, o.Run, r.Run), append(closes, o.Close, r.Close)
	}
	done := make(chan error, len(loops))
	for _, loop := range loops {
		go func() { done <- loop(ctx) }()
	}
	var once sync.Once
	run := &armRun{stop: func() {
		once.Do(func() {
			cancel()
			for _, close := range closes {
				close()
			}
			for range loops {
				if err := testwait.Receive(w.t, "the real arm to stop", done); err != nil && !errors.Is(err, context.Canceled) {
					w.t.Errorf("arm stopped: %v", err)
				}
			}
		})
	}}
	w.t.Cleanup(run.stop)
	return run
}

func (w *world) awaitCheckpoint(seq uint64) {
	w.t.Helper()
	slot := uint32(0)
	if w.arm == "router" {
		slot = listenerwire.RouterSlot
	}
	testwait.Until(w.t, fmt.Sprintf("%s's checkpoint to pass %d", w.arm, seq), func() (uint64, bool) {
		msg, ok := w.lastState(listenerwire.CheckpointKey(slot))
		if !ok {
			return 0, false
		}
		cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			w.t.Fatal(err)
		}
		return cp.SourceSeq, cp.SourceSeq >= seq
	})
}

func (w *world) requireCopies(c *fanouttest.HeadContext, want ...uint64) {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	var got []uint64
	ids := map[string]bool{}
	for _, msg := range w.messages(native.MailboxStream, mailbox) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) != "" {
			continue
		}
		seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
		if err != nil {
			w.t.Fatal(err)
		}
		digest, err := native.ComputePublicationDigest("", native.PositionPublicationID(w.notifications, seq), followed)
		if err != nil {
			w.t.Fatal(err)
		}
		copyID, err := native.CopyID(digest, mailbox)
		if err != nil {
			w.t.Fatal(err)
		}
		id := header.Get(jetstream.MsgIDHeader)
		if id != native.FanoutMsgIDPrefix+copyID || ids[id] {
			w.t.Fatalf("source %d is not stored exactly once under copy id %s: %q", seq, copyID, id)
		}
		ids[id] = true
		got = append(got, seq)
	}
	if !slices.Equal(got, want) {
		w.t.Fatalf("%s's eligible copies are %v, want %v exactly once in source order", w.arm, got, want)
	}
}

func (w *world) proveCheckpointInterval() {
	t := w.t
	// A whole minute, so the activation's commits and both boundaries fall in one minute of the
	// arm's clock. At the first commit of a minute, the recovery point goes into the arm's batch or
	// alone ahead of it, by whichever of the arm's step and the owner's own checkpoint tick, both
	// due at that instant, commits first.
	start := time.Now().Truncate(time.Minute)
	fake := clocktest.New(start)
	w.startArm(fake)
	minute := strconv.FormatInt(start.Unix()/60, 10)
	if len(w.messages(stateStream, stateSubject("point."+listenerwire.PartitionToken(0)+".*.*.*."+minute))) == 0 {
		t.Fatalf("setup: the arm's activation stored no recovery point of minute %s, so a boundary in that minute could be due one", minute)
	}
	c := w.heads.Context("ses_checkpoint", native.ProjectScopePerson, false, "INFRA")
	c.Register(followed)
	mailbox, _ := native.SessionMailboxSubject(c.SID, c.Ctx)
	testwait.Until(t, "the registration copy step before the first checkpoint tick", func() (bool, bool) {
		for _, msg := range w.messages(native.MailboxStream, mailbox) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRegistration {
				return true, true
			}
		}
		return false, false
	})
	key := store.ContextPrefix(0) + c.SID + "." + c.Ctx
	if _, exists := w.lastState(key); exists {
		t.Fatal("the arm stored context state before the one-second checkpoint boundary")
	}
	fake.AwaitArmedAt(t, "the first one-second checkpoint boundary", start.Add(time.Second))
	fake.Set(start.Add(time.Second))
	w.awaitContextBatch(key, c.Head().Change.ID)
	c.Follow(quiet)
	// A copy is an observable barrier that the arm has decided the new follow. It moves no
	// checkpoint itself, so the follow's state must still await the second one-second boundary.
	src := w.publish(quiet)
	testwait.Until(t, "the copy step after the second follow", func() (bool, bool) {
		for _, msg := range w.messages(native.MailboxStream, mailbox) {
			if natsgo.Header(msg.Header).Get(native.HeaderSourceSeq) == strconv.FormatUint(src.Seq, 10) {
				return true, true
			}
		}
		return false, false
	})
	before, _ := w.lastState(key)
	st, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](before.Data)
	if err != nil {
		t.Fatal(err)
	}
	if st.Change == c.Head().Change.ID {
		t.Fatal("the second follow was stored before the next one-second checkpoint boundary")
	}
	fake.AwaitArmedAt(t, "the second one-second checkpoint boundary", start.Add(2*time.Second))
	fake.Set(start.Add(2 * time.Second))
	w.awaitContextBatch(key, c.Head().Change.ID)
	w.awaitCheckpoint(src.Seq)
}

func (w *world) awaitContextBatch(key, changeID string) {
	w.t.Helper()
	testwait.Until(w.t, "the changed context and checkpoint in one atomic batch", func() (string, bool) {
		msg, ok := w.lastState(key)
		if !ok {
			return "", false
		}
		st, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
		if err != nil {
			w.t.Fatal(err)
		}
		if st.Change != changeID {
			return st.Change, false
		}
		cp, ok := w.lastState(listenerwire.CheckpointKey(0))
		if !ok || cp.Sequence != msg.Sequence+1 || natsgo.Header(cp.Header).Get("Nats-Batch-Id") != natsgo.Header(msg.Header).Get("Nats-Batch-Id") {
			w.t.Fatalf("context state at %d and checkpoint at %d were not committed together", msg.Sequence, cp.Sequence)
		}
		return st.Change, true
	})
}
