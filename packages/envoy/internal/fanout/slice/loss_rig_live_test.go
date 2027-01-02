//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) in(t *testing.T) {
	parent := r.t
	r.t = t
	t.Cleanup(func() { r.t = parent })
}

func (r *running) looksOn() {
	r.r.t.Helper()
	since := r.Counts().Looks
	testwait.Until(r.r.t, "further looks", func() (int64, bool) {
		looks := r.Counts().Looks
		return looks, looks >= since+5
	})
}

func (r *running) inCore(event func()) {
	r.r.t.Helper()
	done := make(chan struct{})
	r.queue.put(func() {
		event()
		close(done)
	})
	testwait.Receive(r.r.t, "the slice to take an event", done)
}

func (r *running) reads(seq uint64) {
	r.r.t.Helper()
	testwait.Until(r.r.t, fmt.Sprintf("the slice to read message %d", seq), func() (int64, bool) {
		read := r.Counts().Read
		return read, look.StartOf(r.from.Place).Seq+uint64(read) >= seq
	})
}

func (r *rig) lastOf(stream string) uint64 {
	r.t.Helper()
	info, err := storeOf(r.ctx, r.js, stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return info.last
}

func (r *rig) stretchOf(from, through uint64, other map[uint64]time.Time) string {
	r.t.Helper()
	var above []look.Known
	for seq := from + 1; seq <= through; seq++ {
		at, told := other[seq]
		if !told {
			at = r.storedAt(bus.Stream, seq)
		}
		above = append(above, look.Known{Seq: seq, StoredAt: at.UnixNano()})
	}
	return sumOf(above, through)
}

func (r *rig) placeAt(seq uint64) native.FanoutPlace {
	r.t.Helper()
	return native.FanoutPlace{
		LogID: r.logID, LogSeq: seq, LogAt: r.storedAt(bus.Stream, seq).UnixNano(), MailboxID: r.mailboxID, MailboxSeq: r.lastOf(native.MailboxStream),
		Began: &native.FanoutBegan{LogID: r.logID},
	}
}

func (r *rig) noted() (native.FanoutSign, uint64, bool) {
	r.t.Helper()
	note, revision, err := r.states.ReadSign(r.ctx, r.slice)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		r.t.Fatal(err)
	}
	return note, revision, err == nil
}

func (r *rig) notedBefore(past func() bool) (native.FanoutSign, uint64) {
	r.t.Helper()
	type noted struct {
		sign     native.FanoutSign
		revision uint64
	}
	found := testwait.Until(r.t, "a note, or the slice to go on without one", func() (noted, bool) {
		sign, revision, stands := r.noted()
		return noted{sign, revision}, stands || past()
	})
	return found.sign, found.revision
}

func (r *rig) namedAs(session string, seq uint64, at time.Time) uint64 {
	r.t.Helper()
	return r.storedAs(session, native.CopyHeader{
		MailboxID: r.mailboxID, MailboxBefore: r.lastOf(native.MailboxStream), LogSeq: seq, LogID: r.logID, ListSeq: 1, MessageID: messageID,
		Kind: native.SessionMailCopyKindMessage, LogTime: at.UnixNano(), Change: 1,
	})
}

func (r *rig) servedOnce(sessions int) {
	r.t.Helper()
	first := r.runner(r.take("first"), nil)
	first.begin()
	for n := range sessions {
		r.list(r.name(n))
		r.passed(r.mail(r.name(n), "served"))
	}
	first.stop()
}

func (r *rig) owns(process string, last uint64) *running {
	r.t.Helper()
	run := r.runner(r.take(process), nil)
	run.begin()
	r.passed(last)
	return run
}

func (r *rig) untilStart(at uint64) native.FanoutPlace {
	r.t.Helper()
	return testwait.Until(r.t, "the start of the look to come to its message", func() (native.FanoutPlace, bool) {
		place := r.place()
		return place, place.LookSum != "" && place.LookSeq >= at
	})
}

func (r *rig) otherSlice() int { return (r.slice + 1) % native.FanoutSlices }

func (r *rig) otherWritten(at time.Time) { r.states.set.Store(r.otherSlice(), at) }

func stoodSince(at time.Time, last uint64) native.FanoutGap {
	return native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: last, Since: uint64(at.UnixMilli())}
}

func (r *rig) untilGaps(session string, want ...native.FanoutGap) {
	r.t.Helper()
	testwait.Until(r.t, "the gaps of "+session, func() ([]native.FanoutGap, bool) {
		gaps := gapsOf(r.t, r, session)
		if len(gaps) >= len(want) && !reflect.DeepEqual(gaps, want) {
			r.t.Fatalf("%s has the gaps %+v, want %+v", session, gaps, want)
		}
		return gaps, len(gaps) == len(want)
	})
}

func readsAgesOften(cfg *Config, _ *Dependencies) { cfg.AgesEvery = 40 * time.Millisecond }

func (r *rig) intercepted(name string, take func(target string, req *nats.Msg) bool) jetstream.JetStream {
	r.t.Helper()
	prefix := "standin." + name + ".API"
	sub, err := r.conn.Subscribe(prefix+".>", func(req *nats.Msg) {
		if target := "$JS.API" + strings.TrimPrefix(req.Subject, prefix); !take(target, req) {
			_ = r.conn.PublishRequest(target, req.Reply, req.Data)
		}
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = sub.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(r.conn, prefix)
	if err != nil {
		r.t.Fatal(err)
	}
	return js
}

type toldLog struct {
	*look.StreamLeader
	rig *rig
	run *running

	mu      sync.Mutex
	lead    look.Leadership
	age     time.Duration
	other   map[uint64]time.Time
	silent  bool
	held    chan struct{}
	asked   chan struct{}
	refused chan struct{}
}

func (r *rig) toldLog() *toldLog {
	return &toldLog{StreamLeader: look.NewStreamLeader(r.js, bus.Stream), rig: r}
}

func (l *toldLog) leads(server string, age time.Duration, other map[uint64]time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if server != l.lead.Server {
		l.lead = look.Leadership{Server: server, Since: time.Now().UnixNano()}
	}
	l.age, l.other, l.silent = age, other, false
	if l.held != nil {
		close(l.held)
		l.held = nil
	}
}

func (l *toldLog) hold() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held, l.asked = make(chan struct{}), make(chan struct{}, 1)
	return l.asked
}

func (l *toldLog) silence() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent, l.refused = true, make(chan struct{}, 1)
	return l.refused
}

func (l *toldLog) Leader(ctx context.Context) (look.Leadership, error) {
	l.mu.Lock()
	held, asked := l.held, l.asked
	l.mu.Unlock()
	if held != nil {
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-ctx.Done():
			return look.Leadership{}, ctx.Err()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.silent {
		select {
		case l.refused <- struct{}{}:
		default:
		}
		return look.Leadership{}, errors.New("the log's leader gives no answer")
	}
	return l.lead, nil
}

func (l *toldLog) Info(ctx context.Context) (logread.Info, error) {
	info, err := l.StreamLeader.Info(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	info.At = time.Unix(0, l.lead.Since).Add(l.age)
	for seq := range l.other {
		info.Last = max(info.Last, seq)
	}
	return info, err
}

func (l *toldLog) Get(ctx context.Context, seq uint64) (route.Message, error) {
	l.mu.Lock()
	at, told := l.other[seq]
	l.mu.Unlock()
	if told {
		return route.Message{Seq: seq, StoredAt: at.UnixNano()}, nil
	}
	return l.StreamLeader.Get(ctx, seq)
}

func (l *toldLog) look(stores Stores) Look {
	return look.NewLog(l, l, look.Config{Loss: stores.Log.Now.Loss, SignPause: 20 * time.Millisecond})
}

func (l *toldLog) take(process string) Start {
	l.rig.t.Helper()
	d := l.rig.takeover(process)
	d.Look = l.look
	start, err := Take(l.rig.ctx, Config{Slice: l.rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, d)
	if err != nil {
		l.rig.t.Fatalf("%s takes the slice: %v", process, err)
	}
	return start
}

func (l *toldLog) begin(start Start) *running {
	l.rig.t.Helper()
	l.run = l.rig.runner(start, func(_ *Config, d *Dependencies) { d.Look = l.look(l.rig.stores) })
	l.run.begin()
	return l.run
}

func (r *rig) loseSince(snap testnats.StreamSnapshot) {
	r.t.Helper()
	members := make([]*nats.Conn, len(r.cluster.Servers))
	for i, server := range r.cluster.Servers {
		members[i] = testnats.Connect(r.t, server.URL())
		defer members[i].Close()
	}
	if err := r.raw.DeleteStream(bus.Stream, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
	if err := testnats.RestoreStream(r.ctx, r.conn, bus.Stream, snap, members...); err != nil {
		r.t.Fatal(err)
	}
}
