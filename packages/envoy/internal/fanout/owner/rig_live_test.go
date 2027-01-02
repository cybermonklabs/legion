//go:build natslive

package owner

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type rig struct {
	cluster *testnats.Cluster
	js      nats.JetStreamContext
	keys    bus.KeyValue
	live    bus.KeyValue
	age     time.Duration
}

func newRig(t *testing.T, age time.Duration) rig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	cluster.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: native.FanoutBucket, Replicas: 3, History: 64})
	cluster.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: topology.FanoutLivenessBucket, Replicas: 3, TTL: age})
	r := rig{cluster: cluster, js: js, age: age}
	r.keys, r.live = openBuckets(t, conn)
	return r
}

func openBuckets(t *testing.T, conn *nats.Conn) (keys, live bus.KeyValue) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if keys, err = bus.OpenKeyValue(testwait.Context(t), conn, js, native.FanoutBucket); err != nil {
		t.Fatal(err)
	}
	if live, err = bus.OpenKeyValue(testwait.Context(t), conn, js, topology.FanoutLivenessBucket); err != nil {
		t.Fatal(err)
	}
	return keys, live
}

type event struct {
	kind   string
	slice  int
	claim  state.Owner
	reason Reason
	cause  error
}

type process struct {
	*Process
	keys  *state.State
	kill  func()
	idle  chan int
	taken func(slice int)
	place func(ctx context.Context, slice int) error

	mu     sync.Mutex
	events []event
}

func (p *process) record(e event) {
	p.Claim(e.slice)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e)
}

func (p *process) Taken(_ context.Context, slice int, claim state.Owner) {
	p.record(event{kind: "taken", slice: slice, claim: claim})
	if p.taken != nil {
		p.taken(slice)
	}
}

func (p *process) Lost(slice int, reason Reason) {
	p.record(event{kind: "lost", slice: slice, reason: reason})
}

func (p *process) Untaken(slice int, cause error) {
	p.record(event{kind: "untaken", slice: slice, cause: cause})
}

func (p *process) Idle(slice int) {
	p.record(event{kind: "idle", slice: slice})
	p.idle <- slice
}

func (p *process) StorePlace(ctx context.Context, slice int) error {
	p.record(event{kind: "place", slice: slice})
	if p.place != nil {
		if err := p.place(ctx, slice); err != nil {
			return err
		}
	}
	claim, held := p.Claim(slice)
	if !held {
		return ErrNotHeld
	}
	place := native.FanoutPlace{LogID: "log", LogSeq: 1, LogAt: 1798000000000000000, Began: &native.FanoutBegan{LogID: "log", LogSeq: 1}, MailboxID: "mailbox"}
	answer, err := p.keys.WritePlace(ctx, slice, place, claim)
	if err == nil && answer.Outcome != state.Stored {
		return errors.New("the place was refused")
	}
	return err
}

func (p *process) seen(kind string, slice int) []event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(p.events), func(e event) bool {
		return e.kind != kind || slice >= 0 && e.slice != slice
	})
}

func (p *process) held() []int {
	var held []int
	for slice := range native.FanoutSlices {
		if _, ok := p.Claim(slice); ok {
			held = append(held, slice)
		}
	}
	return held
}

type hooks struct {
	cfg    Config
	keys   func(keys bus.KeyValue) bus.KeyValue
	owners func(p *process, keys Owners) Owners
	live   func(live bus.KeyValue) bus.KeyValue
	taken  func(slice int)
	place  func(ctx context.Context, slice int) error
}

func (r rig) start(t *testing.T, h hooks) *process {
	t.Helper()
	conn := testnats.Connect(t, r.cluster.URL())
	t.Cleanup(conn.Close)
	keys, live := openBuckets(t, conn)
	if h.keys != nil {
		keys = h.keys(keys)
	}
	p := &process{keys: state.New(keys), taken: h.taken, place: h.place, idle: make(chan int, 1)}
	var owners Owners = p.keys
	if h.owners != nil {
		owners = h.owners(p, owners)
	}
	if h.live != nil {
		live = h.live(live)
	}
	opened, err := Open(testwait.Context(t), live, owners, p, h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.Process = opened
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		p.Run(ctx)
	}()
	p.kill = func() {
		cancel()
		testwait.Receive(t, "Run to return after its context ended", ran)
	}
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "Run to return after its context ended", ran)
	})
	return p
}

type livenessReads struct {
	nats.KeyValue
	real     bus.KeyValue
	list     func(listed []string) []string
	newest   func(key string) error
	wordless bool
}

func (l *livenessReads) StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error) {
	listed, err := l.real.StoredKeys(ctx, keys, through)
	if err == nil && l.list != nil {
		listed = l.list(listed)
	}
	return listed, err
}

func (l *livenessReads) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if l.newest != nil {
		if err := l.newest(key); err != nil {
			return nil, err
		}
	}
	entry, err := l.real.NewestFromLeader(ctx, key)
	if err == nil && l.wordless {
		entry = wordless{entry}
	}
	return entry, err
}

type wordless struct{ nats.KeyValueEntry }

func (wordless) Value() []byte { return nil }

func (l *livenessReads) over(live bus.KeyValue) bus.KeyValue {
	l.KeyValue, l.real = live.Legacy(), live
	return bus.NewKeyValue(l, live.WatchHandle(), live.Streams())
}

type livenessPuts struct {
	jetstream.KeyValue
	cut atomic.Bool
}

func (l *livenessPuts) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if l.cut.Load() {
		return 0, nats.ErrTimeout
	}
	return l.KeyValue.Put(ctx, key, value)
}

func (l *livenessPuts) over(live bus.KeyValue) bus.KeyValue {
	l.KeyValue = live.WatchHandle()
	return bus.NewKeyValue(live.Legacy(), l, live.Streams())
}

type lostAnswers struct {
	jetstream.JetStream
	next atomic.Pointer[string]
}

func (l *lostAnswers) loseNext(key string) {
	subject := "$KV." + native.FanoutBucket + "." + key
	l.next.Store(&subject)
}

func (l *lostAnswers) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	ack, err := l.JetStream.PublishMsg(ctx, msg, opts...)
	if next := l.next.Load(); err == nil && next != nil && *next == msg.Subject && l.next.CompareAndSwap(next, nil) {
		return nil, nats.ErrTimeout
	}
	return ack, err
}

func (l *lostAnswers) over(keys bus.KeyValue) bus.KeyValue {
	l.JetStream = keys.Streams()
	return bus.NewKeyValue(keys.Legacy(), keys.WatchHandle(), l)
}

type change struct {
	seq     uint64
	at      time.Time
	kind    string
	slice   int
	process string
}

func (r rig) history(t *testing.T) []change {
	t.Helper()
	info, err := r.js.StreamInfo("KV_" + native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	var history []change
	for seq := uint64(1); seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg("KV_"+native.FanoutBucket, seq)
		if err != nil {
			t.Fatal(err)
		}
		kind, slice, _ := strings.Cut(strings.TrimPrefix(msg.Subject, "$KV."+native.FanoutBucket+"."), ".")
		number, err := strconv.Atoi(slice)
		if err != nil {
			t.Fatal(err)
		}
		c := change{seq: seq, at: msg.Time, kind: kind, slice: number}
		switch {
		case msg.Header.Get("KV-Operation") != "":
			c.kind = "end"
		case kind == "owner":
			owner, err := native.DecodeFanoutOwner(msg.Data)
			if err != nil {
				t.Fatal(err)
			}
			c.process = owner.Process
		}
		history = append(history, c)
	}
	return history
}

func (r rig) awaitShares(t *testing.T, want []int, processes ...*process) {
	t.Helper()
	testwait.Until(t, "the processes to hold their shares of the slices", func() ([][]int, bool) {
		var held [][]int
		var shares []int
		for _, p := range processes {
			held = append(held, p.held())
			shares = append(shares, len(held[len(held)-1]))
		}
		slices.SortFunc(shares, func(a, b int) int { return b - a })
		return held, slices.Equal(shares, want)
	})
	keys := state.New(r.keys)
	for slice := range native.FanoutSlices {
		owner, err := keys.ReadOwner(testwait.Context(t), slice)
		if err != nil {
			t.Fatal(err)
		}
		holders := 0
		for _, p := range processes {
			if claim, held := p.Claim(slice); held {
				holders++
				if claim != owner {
					t.Fatalf("slice %d: a process claims %+v and its owner key holds %+v", slice, claim, owner)
				}
			}
		}
		if holders != 1 {
			t.Fatalf("slice %d has %d claims, want 1", slice, holders)
		}
	}
}

func (r rig) livenessWrite(t *testing.T, id string) (at time.Time, marker bool) {
	t.Helper()
	entry, err := r.live.NewestFromLeader(testwait.Context(t), id)
	if err != nil {
		t.Fatal(err)
	}
	return entry.Created(), entry.Operation() != nats.KeyValuePut
}
