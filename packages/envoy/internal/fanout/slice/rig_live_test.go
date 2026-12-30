//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

var messageID = strings.Repeat("7c", 32)

func writeID(n int) string { return fmt.Sprintf("%032x", n) }

type rig struct {
	t                testing.TB
	ctx              context.Context
	cluster          *testnats.Cluster
	conn             *nats.Conn
	js               jetstream.JetStream
	raw              nats.JetStreamContext
	states           *state.State
	slice            int
	logID, mailboxID string
	writes           map[string]int
	stored           []StoredList
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ctx: testwait.Context(t), cluster: testnats.StartCluster(t, 3), slice: 3, writes: map[string]int{}}
	if err := fanouttest.MakeStores(r.ctx, r.cluster.URLs(), 4<<20); err != nil {
		t.Fatal(err)
	}
	r.conn = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.conn.Close)
	r.js, r.raw = streams(t, r.conn)
	kv, err := bus.OpenKeyValue(r.ctx, r.conn, r.raw, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.states = state.New(kv)
	r.logID, r.mailboxID = r.identity(bus.Stream), r.identity(native.MailboxStream)
	bucket := "$KV." + native.FanoutBucket + "."
	r.reader(bus.Stream, topology.FanoutLogReaderName(r.slice))
	r.reader("KV_"+native.FanoutBucket, topology.FanoutRowsReaderName(r.slice), fmt.Sprintf("%snewest.%d.>", bucket, r.slice), fmt.Sprintf("%sbehind.%d.>", bucket, r.slice))
	return r
}

func (r *rig) reader(stream, durable string, filters ...string) {
	r.t.Helper()
	if _, err := r.raw.AddConsumer(stream, &nats.ConsumerConfig{
		Durable: durable, Replicas: 3, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy, FilterSubjects: filters,
	}, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func streams(t testing.TB, conn *nats.Conn) (jetstream.JetStream, nats.JetStreamContext) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := bus.JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	return js, raw
}

func (r *rig) identity(stream string) string {
	r.t.Helper()
	info, err := storeOf(r.ctx, r.js, stream)
	if err != nil || info.id == "" {
		r.t.Fatalf("identity of %s: %q %v", stream, info.id, err)
	}
	return info.id
}

func (r *rig) named(n int, own bool) string {
	for i := 0; ; i++ {
		name := "session-" + strconv.Itoa(i)
		if (topology.FanoutSliceOf(name) == r.slice) != own {
			continue
		}
		if n == 0 {
			return name
		}
		n--
	}
}

func (r *rig) name(n int) string { return r.named(n, true) }

func (r *rig) foreign() string { return r.named(0, false) }

func (r *rig) send(msg *nats.Msg) uint64 {
	r.t.Helper()
	ack, err := r.js.PublishMsg(r.ctx, msg)
	if err != nil {
		r.t.Fatalf("publish on %s: %v", msg.Subject, err)
	}
	return ack.Sequence
}

const (
	firstSeqHeader   = "Test-First-Seq"
	firstWriteHeader = "Test-First-Write"
	beforeHeader     = "Test-Before"
	restsOnHeader    = "Test-Rests-On"
)

type rigLists struct{ fanouttest.FixtureLists }

func numberIn(header map[string][]string, name string) uint64 {
	n, _ := strconv.ParseUint(nats.Header(header).Get(name), 10, 64)
	return n
}

func (l rigLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	entry, err := l.FixtureLists.DecodeList(subject, header, body)
	entry.FirstSeq = numberIn(header, firstSeqHeader)
	return entry, err
}

func (rigLists) ListOrigin(_ string, header map[string][]string, _ []byte) (ListOrigin, error) {
	return ListOrigin{
		Before: numberIn(header, beforeHeader), FirstWrite: nats.Header(header).Get(firstWriteHeader), RestsOn: numberIn(header, restsOnHeader),
	}, nil
}

func (r *rig) list(session string, topics ...string) uint64 {
	r.t.Helper()
	return r.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: topics, Change: 1}, nil)
}

func (r *rig) entry(entry fanouttest.FixtureListEntry, header nats.Header) uint64 {
	r.t.Helper()
	entry.Context = fanouttest.FixtureContext(entry.Session)
	if before := r.writes[entry.Session]; before != 0 {
		entry.WriteBefore = writeID(before)
	}
	r.writes[entry.Session]++
	body, err := json.Marshal(entry)
	if err != nil {
		r.t.Fatal(err)
	}
	msg := &nats.Msg{Subject: native.SessionListPrefix + entry.Session, Header: nats.Header{fanouttest.FixtureListWriteHeader: {writeID(r.writes[entry.Session])}}, Data: body}
	for name, values := range header {
		msg.Header[name] = values
	}
	seq := r.send(msg)
	at, err := r.raw.GetMsg(bus.Stream, seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	list := StoredList{Raw: body}
	if list.Entry, err = (rigLists{}).DecodeList(msg.Subject, msg.Header, body); err != nil {
		r.t.Fatal(err)
	}
	list.Entry.Seq, list.Entry.StoredAt = seq, at.Time.UnixNano()
	list.Origin, _ = rigLists{}.ListOrigin(msg.Subject, msg.Header, body)
	r.stored = append(r.stored, list)
	return seq
}

func (r *rig) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	var lists []StoredList
	for _, list := range newestPassed(r.stored, place) {
		lists = append(lists, list)
	}
	for _, list := range r.stored {
		if list.Entry.Seq > place {
			lists = append(lists, list)
		}
	}
	return lists, nil
}

func (r *rig) publish(subject, text string) uint64 {
	r.t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{EventID: text, Source: "agent", SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: text})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: subject, Data: body})
}

func (r *rig) mail(session, text string) uint64 {
	r.t.Helper()
	return r.publish(contracts.AgentTopicPrefix+session, text)
}

func (r *rig) start(process string) Start {
	r.t.Helper()
	owner, answer, err := r.states.TakeOwner(r.ctx, r.slice, process, 0)
	if err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("claim: %+v %v", answer, err)
	}
	return Start{Owner: owner, Place: native.FanoutPlace{LogID: r.logID, MailboxID: r.mailboxID, Began: &native.FanoutBegan{LogID: r.logID}}}
}

func (r *rig) owner() state.Owner {
	r.t.Helper()
	owner, err := r.states.ReadOwner(r.ctx, r.slice)
	if err != nil {
		r.t.Fatal(err)
	}
	return owner
}

func (r *rig) place() native.FanoutPlace {
	r.t.Helper()
	place, _, err := r.states.ReadPlace(r.ctx, r.slice)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		r.t.Fatal(err)
	}
	return place
}

func (r *rig) passed(seq uint64) native.FanoutPlace {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("the place to pass message %d", seq), func() (native.FanoutPlace, bool) {
		place := r.place()
		return place, place.LogSeq >= seq
	})
}

func (r *rig) row(session string) (native.FanoutRow, uint64) {
	r.t.Helper()
	row, revision, err := r.states.ReadRow(r.ctx, r.slice, session)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		r.t.Fatal(err)
	}
	return row, revision
}

func (r *rig) rowKey(session string) string {
	r.t.Helper()
	key, err := native.FanoutRowKey(r.slice, session)
	if err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *rig) put(key string, row native.FanoutRow) uint64 {
	r.t.Helper()
	body, err := row.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: body})
}

func (r *rig) putPlace(place native.FanoutPlace) {
	r.t.Helper()
	key, err := native.FanoutPlaceKey(r.slice)
	if err != nil {
		r.t.Fatal(err)
	}
	body, err := place.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	r.send(&nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: body})
}

func (r *rig) claim(process string) func(context.Context, int) (state.Owner, error) {
	return func(ctx context.Context, slice int) (state.Owner, error) {
		standing, err := r.states.ReadOwner(ctx, slice)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return state.Owner{}, err
		}
		owner, answer, err := r.states.TakeOwner(ctx, slice, process, standing.Revision)
		if err == nil && answer.Outcome != state.Stored {
			err = fmt.Errorf("claim %+v", answer)
		}
		return owner, err
	}
}

func (r *rig) takeover(process string) Takeover {
	r.t.Helper()
	reader, err := logread.Open(r.ctx, r.js, bus.Stream, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = reader.Close() })
	leader := look.NewStreamLeader(r.js, bus.Stream)
	return Takeover{
		Claim: r.claim(process), Kept: r.states, Look: look.NewLog(reader, leader, look.Config{SignPause: 50 * time.Millisecond}),
		AnyEntry: leader, Entries: r, Log: r.js, Mailboxes: r.js,
	}
}

func (r *rig) take(process string) Start {
	r.t.Helper()
	start, err := Take(r.ctx, Config{Slice: r.slice, RetryEvery: 20 * time.Millisecond}, r.takeover(process))
	if err != nil {
		r.t.Fatalf("%s takes the slice: %v", process, err)
	}
	return start
}

func (r *running) stop() {
	r.r.t.Helper()
	r.kill()
	testwait.Receive(r.r.t, "the slice to end", r.ended)
}

func (r *rig) store(session string, row native.FanoutRow) Row {
	r.t.Helper()
	return Row{Row: row, Revision: r.put(r.rowKey(session), row)}
}

type storedCopy struct {
	seq    uint64
	header native.CopyHeader
}

func (r *rig) copies(session string) []storedCopy {
	r.t.Helper()
	info, err := storeOf(r.ctx, r.js, native.MailboxStream)
	if err != nil {
		r.t.Fatal(err)
	}
	var copies []storedCopy
	for seq := uint64(1); seq <= info.last; seq++ {
		raw, err := r.raw.GetMsg(native.MailboxStream, seq, nats.Context(r.ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			r.t.Fatal(err)
		}
		if !strings.HasPrefix(raw.Subject, native.SessionMailboxPrefix+session+".") {
			continue
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			r.t.Fatal(err)
		}
		copies = append(copies, storedCopy{seq: seq, header: header})
	}
	return copies
}

func sourcesOf(copies []storedCopy) []uint64 {
	var sources []uint64
	for _, c := range copies {
		sources = append(sources, c.header.LogSeq)
	}
	return sources
}

func (r *rig) mailbox(session string) string {
	r.t.Helper()
	subject, err := native.SessionMailboxSubject(session, fanouttest.FixtureContext(session))
	if err != nil {
		r.t.Fatal(err)
	}
	return subject
}

func (r *rig) fillMailboxes(session string, through uint64) {
	r.t.Helper()
	header := native.CopyHeader{MailboxID: r.mailboxID, LogSeq: 1, LogID: r.logID, ListSeq: 1, MessageID: messageID, Kind: native.CopyKindMessage, LogTime: 1, Change: 1}
	lines, err := header.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	for {
		info, err := storeOf(r.ctx, r.js, native.MailboxStream)
		if err != nil {
			r.t.Fatal(err)
		}
		if info.last+1 == through {
			r.send(&nats.Msg{Subject: r.mailbox(session), Header: nats.Header(lines)})
			return
		}
		r.send(&nats.Msg{Subject: r.mailbox("filler"), Header: nats.Header(lines)})
	}
}

type watched struct {
	r   *rig
	sub *nats.Subscription
}

func (r *rig) watchSubject(subject string) watched {
	r.t.Helper()
	sub, err := r.conn.SubscribeSync(subject)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := r.conn.FlushWithContext(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	return watched{r: r, sub: sub}
}

func (r *rig) watch(key string) watched {
	return r.watchSubject("$KV." + native.FanoutBucket + "." + key)
}

func (r *rig) watchMail(session string) watched { return r.watchSubject(r.mailbox(session)) }

func (w watched) message() *nats.Msg {
	w.r.t.Helper()
	msg, err := w.sub.NextMsgWithContext(w.r.ctx)
	if err != nil {
		w.r.t.Fatalf("no further write on %s: %v", w.sub.Subject, err)
	}
	return msg
}

func (w watched) next() uint64 {
	w.r.t.Helper()
	return conditionOf(w.message())
}

func conditionOf(msg *nats.Msg) uint64 {
	expected, _ := strconv.ParseUint(msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader), 10, 64)
	return expected
}

type running struct {
	*Runner
	r     *rig
	from  Start
	ended chan error
	kill  context.CancelFunc
}

func (r *rig) runner(start Start, set func(*Config, *Dependencies)) *running {
	r.t.Helper()
	cfg := Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, PlaceEvery: 20 * time.Millisecond, RetryEvery: 20 * time.Millisecond}
	d := Dependencies{
		Log: r.js, Mailboxes: r.js, State: r.states, Writer: r.writer(r.conn, copywrite.Config{}),
		OwnCopies: r.ownCopies(look.NewJudge()), Lists: rigLists{}, Visible: fanouttest.FixtureVisibility{},
		Renew: func(ctx context.Context, slice int) (state.Owner, error) {
			owner, answer, err := r.states.RenewOwner(ctx, slice, r.owner())
			if err == nil && answer.Outcome != state.Stored {
				err = fmt.Errorf("renewal %+v", answer)
			}
			return owner, err
		},
	}
	if set != nil {
		set(&cfg, &d)
	}
	return &running{Runner: New(cfg, d), r: r, from: start, ended: make(chan error, 1)}
}

func (r *rig) ownCopies(judge look.Judge) OwnCopies {
	r.t.Helper()
	reader, err := logread.Open(r.ctx, r.js, native.MailboxStream, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = reader.Close() })
	return look.NewMailboxes(reader, look.NewStreamLeader(r.js, native.MailboxStream), look.Config{
		Judge: judge, SignPause: 20 * time.Millisecond, Retry: 20 * time.Millisecond, WrongRetry: 100 * time.Millisecond,
	})
}

func (r *rig) copiesEndAtOnce(_ *Config, d *Dependencies) {
	d.OwnCopies = r.ownCopies(look.Judge{Ended: time.Nanosecond, Kept: 72 * time.Hour})
}

func (r *rig) endMailboxes() {
	r.t.Helper()
	if err := r.raw.PurgeStream(native.MailboxStream, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) writer(conn *nats.Conn, cfg copywrite.Config) *copywrite.Writer {
	r.t.Helper()
	js, _ := streams(r.t, conn)
	cfg.MailboxID, cfg.QuietOpen = r.mailboxID, 4
	writer := copywrite.New(js, cfg)
	r.t.Cleanup(func() {
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		_ = writer.Close(ended)
	})
	return writer
}

func (r *running) begin() {
	r.r.t.Helper()
	ctx, cancel := context.WithCancel(r.r.ctx)
	r.kill = cancel
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		r.ended <- r.Run(ctx, r.from)
	}()
	r.r.t.Cleanup(func() {
		cancel()
		<-stopped
	})
}

func (r *rig) capMailboxes(messages int64) {
	r.t.Helper()
	info, err := r.raw.StreamInfo(native.MailboxStream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	info.Config.Discard, info.Config.MaxMsgs = nats.DiscardNew, messages
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) storedCopy(session string, before, logSeq uint64, id string) uint64 {
	r.t.Helper()
	header := native.CopyHeader{
		MailboxID: r.mailboxID, MailboxBefore: before, LogSeq: logSeq, LogID: r.logID, ListSeq: 1, MessageID: id,
		Kind: native.CopyKindMessage, LogTime: time.Now().UnixNano(), Change: 1,
	}
	lines, err := header.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: r.mailbox(session), Header: nats.Header(lines)})
}

func (r *rig) endLogBelow(first uint64) {
	r.t.Helper()
	info, err := r.raw.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	discard := info.Config.Discard
	info.Config.Discard, info.Config.MaxMsgs = nats.DiscardOld, int64(info.State.LastSeq-first+1)
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
	info.Config.Discard, info.Config.MaxMsgs = discard, -1
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func gapsOf(t testing.TB, r *rig, session string) []native.FanoutGap {
	t.Helper()
	var gaps []native.FanoutGap
	for _, c := range r.copies(session) {
		if c.header.Kind != native.CopyKindGap {
			continue
		}
		raw, err := r.raw.GetMsg(native.MailboxStream, c.seq, nats.Context(r.ctx))
		if err != nil {
			t.Fatal(err)
		}
		gap, err := native.DecodeFanoutGap(raw.Data)
		if err != nil {
			t.Fatal(err)
		}
		gaps = append(gaps, gap)
	}
	return gaps
}

type marked struct {
	session string
	mark    native.FanoutBehind
	turn    uint64
}

func tellMarks(d *Dependencies) <-chan marked {
	marks := make(chan marked, 64)
	d.Marked = func(session string, mark native.FanoutBehind, turn uint64) {
		marks <- marked{session, mark, turn}
	}
	return marks
}

func (r *rig) hasMark(session string) bool {
	r.t.Helper()
	_, _, err := r.states.ReadBehind(r.ctx, r.slice, session)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		r.t.Fatal(err)
	}
	return err == nil
}

func (r *rig) giveOwed(run *running, m marked) {
	r.t.Helper()
	subject := native.SessionListPrefix + m.session
	entry, err := fanouttest.FixtureLists{}.DecodeList(subject, map[string][]string{fanouttest.FixtureListWriteHeader: {m.mark.ListWriteID}}, m.mark.List)
	if err != nil {
		r.t.Fatal(err)
	}
	entry.Seq = m.mark.ListLogSeq
	routed := route.New(fanouttest.FixtureLists{}, fanouttest.FixtureVisibility{})
	routed.Owns(func(session string) bool { return session == m.session })
	routed.Load([]route.ListEntry{entry})
	reader, err := logread.Open(r.ctx, r.js, bus.Stream, m.mark.LogSeq)
	if err != nil {
		r.t.Fatal(err)
	}
	defer reader.Close()
	for next := m.mark.LogSeq; ; {
		joined, read, err := run.CaughtUp(r.ctx, m.session, m.turn, next-1)
		if errors.Is(err, ErrOwedAgain) {
			return
		}
		if err != nil {
			r.t.Fatal(err)
		}
		if joined {
			return
		}
		for ; next <= read; next++ {
			message, err := reader.Next(r.ctx)
			if err != nil {
				r.t.Fatal(err)
			}
			verdict, err := routed.Apply(message)
			if err != nil {
				r.t.Fatal(err)
			}
			if len(verdict.Copies) > 0 {
				run.Owed(m.session, m.turn, message, verdict.Copies, func(error) {})
			}
		}
	}
}
