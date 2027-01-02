//go:build natslive

package records_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type rig struct {
	t      *testing.T
	ctx    context.Context
	conn   *nats.Conn
	js     nats.JetStreamContext
	conns  stores.Conns
	store  *stores.Store
	rows   *state.State
	logID  string
	cfg    records.Config
	reader *records.Reader
	of     map[string][]*stores.FinishedList
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ctx: testwait.Context(t), of: map[string][]*stores.FinishedList{}}
	cluster := testnats.StartCluster(t, 3)
	if err := fanouttest.MakeStores(r.ctx, cluster.URLs(), 4<<20); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitBucket(t, native.FanoutBucket)
	conn := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	r.conn = conn
	config := topology.SessionRecords().Config()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, conn, config)
	var err error
	if r.js, err = bus.JetStreamOn(conn); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	places := stores.NewPlaces()
	r.conns = stores.Conns{Log: conn, Native: conn}
	open := func() (*stores.Store, error) {
		return stores.New(r.conns, places, stores.SignIn, new(bus.LeaderAsks))
	}
	if r.store, err = open(); err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(r.ctx, conn, r.js, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	kept, log := state.New(kv), look.NewStreamLeader(js, bus.Stream)
	r.rows = kept
	info, err := log.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	loss := native.FanoutLoss{Value: id.New(), At: uint64(time.Now().UnixMilli()), StreamID: info.LogID}
	if answer, err := kept.WriteLoss(r.ctx, native.FanoutLossStoreLog, loss, 0); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the log's loss value: %+v %v", answer, err)
	}
	r.logID = look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String()
	r.cfg = records.Config{Records: open, LogLists: open, Log: log, State: kept}
	r.reader = records.New(r.cfg)
	return r
}

func (r *rig) list(session string) uint64 {
	r.t.Helper()
	return r.entry(session, func(*listentry.List) {})
}

func (r *rig) handover(session, to string) uint64 {
	r.t.Helper()
	r.leads(session, to)
	return r.entry(session, func(l *listentry.List) {
		l.Topics, l.Handover = nil, &listentry.HandoverTo{To: to, Since: 1, OfList: 1}
	})
}

func (r *rig) entry(session string, set func(*listentry.List)) uint64 {
	r.t.Helper()
	entry := listentry.Entry{Write: id.New(), Count: uint64(len(r.of[session]) + 1), List: listentry.List{
		ContextID: rights, Scope: scope(r.t, native.TokenMemberFull), Topics: []string{}, ListID: "list-" + session, TakenOff: map[string][]string{}, CameBy: at(1),
	}}
	if n := len(r.of[session]); n > 0 {
		entry.WriteBefore, entry.Before = r.of[session][n-1].Write, r.of[session][n-1].Seq
	}
	set(&entry.List)
	header, body, err := listentry.Encode(entry)
	if err != nil {
		r.t.Fatal(err)
	}
	ack, err := r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	raw, err := r.js.GetMsg(bus.Stream, ack.Sequence, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	r.of[session] = append(r.of[session], &stores.FinishedList{
		Seq: ack.Sequence, FirstSeq: ack.Sequence, Write: entry.Write, FirstWrite: entry.Write, Count: entry.Count, LoggedAt: raw.Time.UnixMilli(), List: body,
	})
	return ack.Sequence
}

func (r *rig) record(session string) {
	r.t.Helper()
	at, _, err := r.store.ReadListCopy(r.ctx, session)
	if err != nil {
		r.t.Fatal(err)
	}
	of := r.of[session]
	held := stores.ListCopy{RecordsID: at.StoreID, LogID: r.logID, Newest: of[len(of)-1]}
	if len(of) > 1 {
		held.Before = of[len(of)-2]
	}
	if written, err := r.store.WriteListCopy(r.ctx, 5*time.Second, at, held, false); err != nil || written.WriteError != nil {
		r.t.Fatalf("the record of %s: %v %v", session, err, written.WriteError)
	}
}

func (r *rig) leads(from, to string) {
	r.t.Helper()
	at, _, err := r.store.ReadReplaced(r.ctx, to)
	if err != nil {
		r.t.Fatal(err)
	}
	held := stores.Replaced{Sessions: []stores.ReplacedName{{Session: from, Since: 1}}}
	if written, err := r.store.WriteReplaced(r.ctx, 5*time.Second, at, held, false); err != nil || written.WriteError != nil {
		r.t.Fatalf("the names that %s replaced: %v %v", to, err, written.WriteError)
	}
}

func named(of int, own bool) func() string {
	n := 0
	return func() string {
		for ; ; n++ {
			if name := "ses_" + strconv.Itoa(n); (topology.FanoutSliceOf(name) == of) == own {
				n++
				return name
			}
		}
	}
}

func TestLiveASliceStartsFromTheEntriesDownToItsPlace(t *testing.T) {
	const of = 3
	r, own, others := newRig(t), named(of, true), named(of, false)
	long, left, bare, stranger := own(), others(), own(), others()
	r.list(left)
	r.list(stranger)
	var seqs []uint64
	for range 4 {
		seqs = append(seqs, r.list(long))
	}
	r.record(long)
	r.record(left)
	r.record(stranger)
	r.leads(left, long)
	entries := func(place uint64) ([]string, error) {
		lists, err := r.reader.Entries(r.ctx, of, r.logID, place)
		var got []string
		for _, list := range lists {
			got = append(got, fmt.Sprintf("%s %d after %d", list.Entry.Session, list.Entry.Seq, list.Origin.Before))
			if i := slices.Index(seqs, list.Entry.Seq); i >= 0 && list.Entry.StoredAt/1e6 != r.of[long][i].LoggedAt {
				t.Errorf("entry %d was stored at %d, want the log's %d", list.Entry.Seq, list.Entry.StoredAt/1e6, r.of[long][i].LoggedAt)
			}
		}
		slices.Sort(got)
		return got, err
	}
	first := fmt.Sprintf("%s %d after 0", left, r.of[left][0].Seq)
	line := func(i int) string { return fmt.Sprintf("%s %d after %d", long, seqs[i], seqs[i-1]) }
	for place, want := range map[uint64][]string{
		seqs[3]: {first, line(3)},
		seqs[2]: {first, line(3), line(2)},
		seqs[1]: {first, line(3), line(2), line(1)},
	} {
		slices.Sort(want)
		if got, err := entries(place); err != nil || !slices.Equal(got, want) {
			t.Errorf("from place %d the slice starts from %v %v, want %v", place, got, err, want)
		}
	}
	want := []string{first, line(3), fmt.Sprintf("%s %d after 0", bare, r.list(bare))}
	slices.Sort(want)
	if got, err := entries(seqs[3]); err != nil || !slices.Equal(got, want) {
		t.Errorf("with a list in the log alone the slice starts from %v %v, want %v", got, err, want)
	}
}

func TestLiveManySessionsNeedNoMoreQuestionsThanOne(t *testing.T) {
	const of, many = 3, 40
	r, own := newRig(t), named(of, true)
	asked := make(chan *nats.Msg, 64*many)
	if _, err := r.conn.ChanSubscribe("$JS.API.STREAM.INFO.KV_"+topology.SessionRecordsBucket, asked); err != nil {
		t.Fatal(err)
	}
	questions := func(sessions int) int {
		for range len(asked) {
			<-asked
		}
		lists, err := records.New(r.cfg).Entries(r.ctx, of, r.logID, 1<<40)
		if err != nil || len(lists) != sessions {
			t.Fatalf("a slice of %d sessions starts from %d lists (%v), want one of each", sessions, len(lists), err)
		}
		if err := r.conn.FlushWithContext(r.ctx); err != nil {
			t.Fatal(err)
		}
		return len(asked)
	}
	lists := func(sessions int) {
		for range sessions {
			name := own()
			r.list(name)
			r.record(name)
		}
	}
	lists(1)
	one := questions(1)
	lists(many - 1)
	if got := questions(many); got > one {
		t.Errorf("a takeover of %d sessions asks %d times for the state of the session records, want %d as for one: such questions wait in one line", many, got, one)
	}
}
