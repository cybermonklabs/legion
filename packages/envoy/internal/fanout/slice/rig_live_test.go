//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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
	states           *placeTimes
	slice            int
	logID, mailboxID string
	stores           Stores
	writes           map[string]int
	keeping          sync.Mutex
	stored           []StoredList
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ctx: testwait.Context(t), cluster: testnats.StartCluster(t, 3), slice: 3, writes: map[string]int{}}
	if err := fanouttest.MakeStores(r.ctx, r.cluster.URLs(), 4<<20); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitBucket(t, native.FanoutBucket)
	r.conn = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.conn.Close)
	r.js, r.raw = streams(t, r.conn)
	kv, err := bus.OpenKeyValue(r.ctx, r.conn, r.raw, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.states = &placeTimes{State: state.New(kv), own: r.slice}
	r.stores = Stores{Log: r.drawn(native.FanoutLossStoreLog, bus.Stream), Mailboxes: r.drawn(native.FanoutLossStoreMailboxes, native.MailboxStream)}
	r.logID, r.mailboxID = r.stores.Log.ID(), r.stores.Mailboxes.ID()
	r.reader(bus.Stream, topology.FanoutLogReaderName(r.slice))
	r.rowsReader(r.slice)
	return r
}

func (r *rig) rowsReader(slice int) {
	r.t.Helper()
	bucket := "$KV." + native.FanoutBucket + "."
	r.reader("KV_"+native.FanoutBucket, topology.FanoutRowsReaderName(slice), fmt.Sprintf("%snewest.%d.>", bucket, slice), fmt.Sprintf("%sbehind.%d.>", bucket, slice))
}

func (r *rig) carryNotices() {
	r.t.Helper()
	info, err := r.raw.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	info.Config.Subjects = append(info.Config.Subjects, native.NoticePrefix+">")
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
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

func (r *rig) drawn(store, stream string) Store {
	r.t.Helper()
	loss := native.FanoutLoss{Value: id.New(), At: uint64(time.Now().Add(-look.NoPlaceTells).UnixMilli()), StreamID: r.identity(stream)}
	if answer, err := r.states.WriteLoss(r.ctx, store, loss, 0); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the loss value of the %s: %+v %v", store, answer, err)
	}
	return Store{Ancestry: look.Ancestry{Now: look.Identity{Stream: loss.StreamID, Loss: loss.Value}}, At: time.UnixMilli(int64(loss.At))}
}

// placeTimes gives the places of the other slices, which no test runs, as written just now, unless a test sets
// when a slice's place was last written.
type placeTimes struct {
	*state.State
	own int
	set sync.Map
	// ahead is how far the clock of the other slices' last writes has gone ahead.
	ahead atomic.Int64
	// ownAsked counts how often the slice asked when its own place was last written.
	ownAsked atomic.Int64
}

func (p *placeTimes) PlaceWritten(ctx context.Context, slice int) (time.Time, error) {
	if at, ok := p.set.Load(slice); ok {
		return at.(time.Time), nil
	}
	if slice != p.own {
		return time.Now().Add(time.Duration(p.ahead.Load())), nil
	}
	p.ownAsked.Add(1)
	return p.State.PlaceWritten(ctx, slice)
}

const settled = 2 * look.LeadSettles

// settledLeader gives the lead of the log as older than it is, since a test's servers have only just chosen it.
type settledLeader struct{ *look.StreamLeader }

func (l settledLeader) Leader(ctx context.Context) (look.Leadership, error) {
	lead, err := l.StreamLeader.Leader(ctx)
	lead.Since -= int64(settled)
	return lead, err
}

func (r *rig) look(stores Stores) Look {
	leader := settledLeader{look.NewStreamLeader(r.js, bus.Stream)}
	return look.NewLog(leader, leader, look.Config{Loss: stores.Log.Now.Loss, SignPause: 50 * time.Millisecond})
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
	fromHeader       = "Test-From"
	successorHeader  = "Test-Successor"
)

type rigLists struct{ fanouttest.FixtureLists }

func numberIn(header map[string][]string, name string) uint64 {
	n, _ := strconv.ParseUint(nats.Header(header).Get(name), 10, 64)
	return n
}

func (l rigLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	entry, err := l.FixtureLists.DecodeList(subject, header, body)
	entry.FirstSeq, entry.Successor = numberIn(header, firstSeqHeader), nats.Header(header).Get(successorHeader)
	return entry, err
}

func (rigLists) ListOrigin(_ string, header map[string][]string, _ []byte) (ListOrigin, error) {
	origin := ListOrigin{
		Before: numberIn(header, beforeHeader), FirstWrite: nats.Header(header).Get(firstWriteHeader), RestsOn: numberIn(header, restsOnHeader),
	}
	if logID, seq, ok := strings.Cut(nats.Header(header).Get(fromHeader), "/"); ok {
		n, err := strconv.ParseUint(seq, 10, 64)
		origin.From = look.Known{LogID: logID, Seq: n}
		return origin, err
	}
	return origin, nil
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
	for _, before := range slices.Backward(r.entriesNow()) {
		if before.Entry.Session == entry.Session {
			if before.Entry.WriteID == entry.WriteBefore {
				msg.Header.Set(beforeHeader, strconv.FormatUint(before.Entry.Seq, 10))
			}
			break
		}
	}
	for name, values := range header {
		msg.Header[name] = values
	}
	seq := r.send(msg)
	raw, err := r.raw.GetMsg(bus.Stream, seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	list, err := storedList(raw)
	if err != nil {
		r.t.Fatal(err)
	}
	r.keep(list)
	return seq
}

func (r *rig) keep(list StoredList) {
	r.keeping.Lock()
	defer r.keeping.Unlock()
	r.stored = append(r.stored, list)
}

func (r *rig) entriesNow() []StoredList {
	r.keeping.Lock()
	defer r.keeping.Unlock()
	return slices.Clone(r.stored)
}

func storedList(raw *nats.RawStreamMsg) (StoredList, error) {
	entry, err := rigLists{}.DecodeList(raw.Subject, raw.Header, raw.Data)
	if err != nil {
		return StoredList{}, err
	}
	entry.Seq, entry.StoredAt = raw.Sequence, raw.Time.UnixNano()
	origin, err := rigLists{}.ListOrigin(raw.Subject, raw.Header, raw.Data)
	return StoredList{Entry: entry, Raw: raw.Data, Origin: origin}, err
}

func (r *rig) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(r.entriesNow(), place), nil
}

func entriesFrom(stored []StoredList, place uint64) []StoredList {
	var lists []StoredList
	for _, list := range newestPassed(stored, place) {
		lists = append(lists, list)
	}
	for _, list := range stored {
		if list.Entry.Seq > place {
			lists = append(lists, list)
		}
	}
	return lists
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
	written := agesRead{began: clockNow(), written: slices.Repeat([]time.Time{time.Now()}, native.FanoutSlices)}
	return Start{Owner: owner, Stores: r.stores, ages: written, bucket: r.identity("KV_" + native.FanoutBucket), Place: native.FanoutPlace{LogID: r.logID, MailboxID: r.mailboxID, Began: &native.FanoutBegan{LogID: r.logID}}}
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

func (r *rig) passedCopies(session string) {
	r.t.Helper()
	copies := r.copies(session)
	testwait.Until(r.t, "the mailbox place to pass the newest copy of "+session, func() (uint64, bool) {
		at := r.place().MailboxSeq
		return at, at >= copies[len(copies)-1].seq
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

func (r *rig) forgetRow(session string) {
	r.t.Helper()
	r.forget(r.rowKey(session))
}

func (r *rig) forget(key string) {
	r.t.Helper()
	if err := r.raw.PurgeStream("KV_"+native.FanoutBucket, &nats.StreamPurgeRequest{Subject: "$KV." + native.FanoutBucket + "." + key}, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) placeKey() string {
	r.t.Helper()
	key, err := native.FanoutPlaceKey(r.slice)
	if err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *rig) putPlace(place native.FanoutPlace) {
	r.t.Helper()
	r.putPlaceOf(r.slice, place)
}

func (r *rig) begun() {
	r.t.Helper()
	r.putPlace(native.FanoutPlace{LogID: r.logID, MailboxID: r.mailboxID, EmptyAt: time.Now().UnixNano(), Began: &native.FanoutBegan{LogID: r.logID}})
}

func (r *rig) putPlaceOf(slice int, place native.FanoutPlace) {
	r.t.Helper()
	key, err := native.FanoutPlaceKey(slice)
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
	return Takeover{
		Claim: r.claim(process), Kept: r.states, Look: r.look,
		AnyEntry: look.NewStreamLeader(r.js, bus.Stream), Entries: r, Lists: rigLists{}, Log: r.js, Mailboxes: r.js,
	}
}

func (r *rig) take(process string) Start {
	r.t.Helper()
	start, err := Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, r.takeover(process))
	if err != nil {
		r.t.Fatalf("%s takes the slice: %v", process, err)
	}
	return start
}

func (r *rig) taken(process string) Start {
	r.t.Helper()
	start, err := Take(r.ctx, Config{Slice: r.slice, RetryEvery: 20 * time.Millisecond, LossMargin: time.Nanosecond}, r.takeover(process))
	if err != nil {
		r.t.Fatalf("%s takes the slice: %v", process, err)
	}
	r.goOnUnder(start)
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

func (r *rig) madeOf(session string, message uint64) int {
	r.t.Helper()
	made := 0
	for _, source := range sourcesOf(r.copies(session)) {
		if source == message {
			made++
		}
	}
	return made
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
	header := native.CopyHeader{MailboxID: r.mailboxID, LogSeq: 1, LogID: r.logID, ListSeq: 1, MessageID: messageID, Kind: native.SessionMailCopyKindMessage, LogTime: r.logTime(1), Change: 1}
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
		OwnCopies: r.ownCopies(look.NewJudge()), Look: r.look(r.stores), Lists: rigLists{}, Visible: fanouttest.FixtureVisibility{},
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
	leader := look.NewStreamLeader(r.js, native.MailboxStream)
	return look.NewMailboxes(leader, leader, look.Config{
		Judge: judge, Loss: r.stores.Mailboxes.Now.Loss, SignPause: 20 * time.Millisecond, Retry: 20 * time.Millisecond, WrongRetry: 100 * time.Millisecond,
	})
}

func (r *rig) copiesEndAtOnce(_ *Config, d *Dependencies) {
	d.OwnCopies = r.ownCopies(look.Judge{Ended: time.Nanosecond, Kept: 72 * time.Hour})
}

func (r *rig) endLog() {
	r.t.Helper()
	info, err := r.raw.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	age, duplicates := info.Config.MaxAge, info.Config.Duplicates
	info.Config.MaxAge, info.Config.Duplicates = 100*time.Millisecond, 100*time.Millisecond
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
	testwait.Until(r.t, "the log to be empty", func() (uint64, bool) {
		info, err := r.raw.StreamInfo(bus.Stream, nats.MaxWait(time.Second))
		if err != nil {
			return 0, false
		}
		return info.State.Msgs, info.State.Msgs == 0
	})
	info.Config.MaxAge, info.Config.Duplicates = age, duplicates
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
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
	return r.storedKind(native.SessionMailCopyKindMessage, session, before, logSeq, id)
}

func (r *rig) storedKind(kind, session string, before, logSeq uint64, id string) uint64 {
	r.t.Helper()
	return r.storedAs(session, native.CopyHeader{
		MailboxID: r.mailboxID, MailboxBefore: before, LogSeq: logSeq, LogID: r.logID, ListSeq: 1, MessageID: id,
		Kind: kind, LogTime: r.logTime(logSeq), Change: 1,
	})
}

func (r *rig) logTime(seq uint64) int64 {
	r.t.Helper()
	raw, err := r.raw.GetMsg(bus.Stream, seq, nats.Context(r.ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return time.Now().Add(-73 * time.Hour).UnixNano()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return raw.Time.UnixNano()
}

func (r *rig) storedGap(session string, before uint64, gap native.FanoutGap) uint64 {
	r.t.Helper()
	lines, headerErr := native.CopyHeader{
		MailboxID: r.mailboxID, MailboxBefore: before, LogID: r.logID, MessageID: fmt.Sprintf("%064x", before), Kind: native.SessionLiveGap, Change: 1,
	}.Encode()
	body, err := gap.Encode()
	if err = errors.Join(headerErr, err); err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: r.mailbox(session), Header: nats.Header(lines), Data: body})
}

func (r *rig) storedAs(session string, header native.CopyHeader) uint64 {
	r.t.Helper()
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
		if c.header.Kind != native.SessionLiveGap {
			continue
		}
		gaps = append(gaps, r.gapAt(c.seq))
	}
	return gaps
}

func (r *rig) newestGap(session string) uint64 {
	r.t.Helper()
	copies := r.copies(session)
	for _, c := range slices.Backward(copies) {
		if c.header.Kind == native.SessionLiveGap {
			return c.seq
		}
	}
	r.t.Fatalf("%s has no gap", session)
	return 0
}

func (r *rig) gapAt(seq uint64) native.FanoutGap {
	r.t.Helper()
	raw, err := r.raw.GetMsg(native.MailboxStream, seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	gap, err := native.DecodeFanoutGap(raw.Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return gap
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

func (r *rig) standsBehind(session string, mark native.FanoutBehind) {
	r.t.Helper()
	if answer, err := r.states.WriteBehind(r.ctx, r.slice, session, mark, r.owner()); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the mark of %s: %+v %v", session, answer, err)
	}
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
			if len(verdict.Copies) > 0 || slices.ContainsFunc(verdict.Dropped, func(drop route.Drop) bool { return drop.Reason == route.DropUnreadable }) {
				run.Owed(m.session, m.turn, message, verdict.Copies, func(error) {})
			}
		}
	}
}

func (r *rig) taking(process string) <-chan Start {
	r.t.Helper()
	return r.takingWith(r.takeover(process))
}

func (r *rig) takingWith(take Takeover) <-chan Start {
	r.t.Helper()
	return r.takingBy(Config{Slice: r.slice, RetryEvery: 20 * time.Millisecond}, take)
}

func (r *rig) takingBy(cfg Config, take Takeover) <-chan Start {
	r.t.Helper()
	taken, done := make(chan Start, 1), make(chan struct{})
	ctx, cancel := context.WithCancel(r.ctx)
	go func() {
		defer close(done)
		start, err := Take(ctx, cfg, take)
		if err == nil {
			taken <- start
		} else if ctx.Err() == nil {
			r.t.Errorf("the slice is taken: %v", err)
		}
	}()
	r.t.Cleanup(func() {
		cancel()
		<-done
	})
	return taken
}

func (r *rig) stoppedFor(cause string) native.FanoutPlace {
	r.t.Helper()
	return testwait.Until(r.t, "the place to say "+cause, func() (native.FanoutPlace, bool) {
		place := r.place()
		return place, place.Stopped != nil && place.Stopped.Cause == cause
	})
}

func (r *rig) endSign(slice int, revision uint64) {
	r.t.Helper()
	if answer, err := r.states.DeleteSign(r.ctx, slice, revision); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the end of the note: %+v %v", answer, err)
	}
}

func (r *rig) otherSign(slice int, sign native.FanoutSign) uint64 {
	r.t.Helper()
	owner, answer, err := r.states.TakeOwner(r.ctx, slice, "another", 0)
	if err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("claim of slice %d: %+v %v", slice, answer, err)
	}
	sign.Bucket = r.identity("KV_" + native.FanoutBucket)
	answer, err = r.states.WriteSign(r.ctx, slice, sign, owner)
	if err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the note of slice %d: %+v %v", slice, answer, err)
	}
	return answer.Seq
}

func (r *rig) lastAt(stream string, through uint64) time.Time {
	r.t.Helper()
	for seq := through; seq > 0; seq-- {
		raw, err := r.raw.GetMsg(stream, seq, nats.Context(r.ctx))
		if err == nil {
			return raw.Time
		}
		if !errors.Is(err, nats.ErrMsgNotFound) {
			r.t.Fatal(err)
		}
	}
	return time.Time{}
}

func (r *rig) recovered(stream string, through uint64) {
	r.t.Helper()
	info, err := r.raw.StreamInfo(stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	info.Config.Metadata[recoveryBefore] = info.Config.Metadata[bus.StreamIDMetadataKey]
	info.Config.Metadata[recoveryThrough] = strconv.FormatUint(through, 10)
	info.Config.Metadata[recoveryAt] = r.lastAt(stream, through).Format(time.RFC3339Nano)
	info.Config.Metadata[bus.StreamIDMetadataKey] = id.New()
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) goOnUnder(start Start) {
	r.stores, r.logID, r.mailboxID = start.Stores, start.Stores.Log.ID(), start.Stores.Mailboxes.ID()
}

func (r *rig) loss(store string) (native.FanoutLoss, uint64) {
	r.t.Helper()
	loss, revision, err := r.states.ReadLoss(r.ctx, store)
	if err != nil {
		r.t.Fatal(err)
	}
	return loss, revision
}

func (r *rig) storedAt(stream string, seq uint64) time.Time {
	r.t.Helper()
	raw, err := r.raw.GetMsg(stream, seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	return raw.Time
}

func (r *rig) drop(stream string, seq uint64) {
	r.t.Helper()
	if err := r.raw.DeleteMsg(stream, seq, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) owedMark(session string, seq uint64) native.FanoutBehind {
	r.t.Helper()
	list := newestPassed(r.stored, seq)[session]
	return native.FanoutBehind{
		LogID: r.logID, LogSeq: seq, List: list.Raw, ListLogSeq: list.Entry.Seq, ListLogID: r.logID, ListWriteID: list.Entry.WriteID,
		ListCountFrom: list.firstSeq(), Change: list.Entry.Change, Reason: native.FanoutBehindCopiesInLine,
	}
}
