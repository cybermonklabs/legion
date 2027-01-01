package roleservice_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var orderSeed = flag.Uint64("order-seed", 0, "run this seed of TestTwoEnginesInEveryOrder alone, and print its order")

const (
	orderSeeds  = 10_000
	orderParts  = 4
	orderShards = 16
	noticeID    = "notice.role."
	deadLetters = "notifications.envoy.notice."
)

// Two engines share one world, which lets one store call go at a time, in the order of the seed. Each
// seed ends with a holder that reads to the end. The four statements of the design are read from the
// calls and the answers. How each copy ended is read from its outcome when the end is written, and it is
// checked against what the holder and the sender saw of that copy: an outcome says that the copy was
// confirmed only after the holder sent a receipt for it, and that it expired or was refused only where
// the sender heard a notice of it. An end counts as long as its outcome is there: once that is lost, or gone by
// its age, the next end of the copy counts in its place. Each copy that a send stored has an end of its own,
// unless it was stored after the end of its message, and the sender sends a settled message again now and then.
func TestTwoEnginesInEveryOrder(t *testing.T) {
	if seed := *orderSeed; seed != 0 {
		problem, order := playSeed(t, seed, nil)
		again, second := playSeed(t, seed, nil)
		t.Logf("seed %d:\n%s", seed, strings.Join(order, "\n"))
		if problem != again || !slices.Equal(order, second) {
			t.Error("the seed gives another order the second time")
		}
		if problem != "" {
			t.Error(problem)
		}
		return
	}
	for part := uint64(1); part <= orderParts; part++ {
		t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
			if seed, problem, order := firstProblem(t, nil, part, orderParts); seed != 0 {
				t.Fatalf("seed %d: %s\n%s\nrun it again with -order-seed=%d", seed, problem, strings.Join(order[max(0, len(order)-60):], "\n"), seed)
			}
		})
	}
}

func firstProblem(t *testing.T, plant planted, part, parts uint64) (seed uint64, problem string, order []string) {
	var found sync.Once
	var over atomic.Bool
	t.Run("seeds", func(t *testing.T) {
		for shard := range uint64(orderShards) {
			t.Run(fmt.Sprintf("shard %d", shard), func(t *testing.T) {
				t.Parallel()
				for next := part + shard*parts; next <= orderSeeds && !over.Load(); next += orderShards * parts {
					if p, o := playSeed(t, next, plant); p != "" {
						found.Do(func() { seed, problem, order = next, p, o })
						over.Store(true)
					}
				}
			})
		}
	})
	return seed, problem, order
}

func TestASeedGivesTheSameOrderAgain(t *testing.T) {
	for seed := range uint64(100) {
		_, first := playSeed(t, seed+1, nil)
		if _, second := playSeed(t, seed+1, nil); !slices.Equal(first, second) {
			at := 0
			for at < min(len(first), len(second)) && first[at] == second[at] {
				at++
			}
			t.Errorf("seed %d gives two orders:\n%s\n%s", seed+1, strings.Join(first[max(0, at-3):min(len(first), at+2)], "\n"), strings.Join(second[max(0, at-3):min(len(second), at+2)], "\n"))
		}
	}
}

// Each fault is planted between an engine and its stores. A set of seeds that did not find it would
// prove nothing about the engine without it.
func TestPlantedOrdersAreFound(t *testing.T) {
	for what, plant := range map[string]planted{
		"a receipt that checks no lease": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Leases = forgedForReceipts{stores.Leases}
			return stores
		},
		"a lease write without its revision": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Leases = writesOver{stores.Leases}
			return stores
		},
		"a decision on an old read": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Leases = &readsOld{Bucket: stores.Leases}
			return stores
		},
		"a pass that ends a message on a fast clock": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			r.fast = 73 * time.Hour
			stores.Groups = agreesWith{stores.Groups, func(at time.Time) time.Time { return at.Add(r.fast) }}
			return stores
		},
		"an epoch that does not start at the clock": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			r.stopped = r.world.Now()
			stores.Groups = agreesWith{stores.Groups, func(time.Time) time.Time { return r.stopped }}
			return stores
		},
		"a mark that nobody sees": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Marks = blindTo{stores.Marks}
			return stores
		},
		"a pass that never pushes and never wakes": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Notices = silent{stores.Notices}
			return stores
		},
		"an end that tells its sender nothing": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Notices = untold{stores.Notices}
			return stores
		},
		"an end that is decided again and tells its sender nothing": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Notices = untoldAnew{stores.Notices, r}
			return stores
		},
		"an end that is decided over the one that stands": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Outcomes = seesNoEnd{stores.Outcomes}
			return stores
		},
		"an end of age that is recorded as a receipt": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Outcomes = confirmsAll{stores.Outcomes}
			return stores
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			seed, problem, _ := firstProblem(t, plant, 1, 1)
			if seed == 0 {
				t.Errorf("%d seeds do not find it", orderSeeds)
			}
			t.Logf("seed %d finds it: %s", seed, problem)
		})
	}
}

type planted func(r *orders, stores roleservice.Stores) roleservice.Stores

type forgedForReceipts struct{ roleservice.Bucket }

func (b forgedForReceipts) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.Bucket.Read(ctx, key)
	if a := ctx.Value(actKey{}).(*act); err == nil && a.receipt != nil {
		lease := rolelease.Lease{Role: orderRole, Epoch: a.receipt.HolderEpoch, Holder: &rolelease.Holder{
			Session: a.client.by.Session, Process: a.client.process, Principal: a.client.by.Principal, ClaimedAt: time.Now(),
		}}
		record.Found = true
		record.Value, err = rolelease.EncodeLease(lease)
	}
	return record, err
}

type writesOver struct{ roleservice.Bucket }

func (b writesOver) Write(ctx context.Context, key string, value []byte, _ uint64) (bool, error) {
	record, err := b.Bucket.Read(ctx, key)
	if err != nil {
		return false, err
	}
	return b.Bucket.Write(ctx, key, value, record.Revision)
}

type readsOld struct {
	roleservice.Bucket
	mu   sync.Mutex
	last map[string]roleservice.Record
	uses int
}

func (b *readsOld) Read(ctx context.Context, key string) (roleservice.Record, error) {
	b.mu.Lock()
	old, known := b.last[key]
	b.uses++
	stale := known && b.uses%8 != 0
	b.mu.Unlock()
	if stale {
		return old, nil
	}
	record, err := b.Bucket.Read(ctx, key)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last == nil {
		b.last = map[string]roleservice.Record{}
	}
	if err == nil {
		b.last[key] = record
	}
	return record, err
}

type blindTo struct{ roleservice.Marks }

func (blindTo) Read(context.Context, string) (rolelease.Mark, error) {
	return rolelease.Mark{Stands: rolelease.No}, nil
}

type agreesWith struct {
	roleservice.GroupRecords
	clock func(time.Time) time.Time
}

func (g agreesWith) Read(ctx context.Context) (roleservice.Groups, error) {
	groups, err := g.GroupRecords.Read(ctx)
	groups.StoreTime = g.clock(groups.StoreTime)
	return groups, err
}

type silent struct{ roleservice.Notices }

func (n silent) Push(ctx context.Context, subject string, body []byte) error {
	if ofPass(ctx) {
		return nil
	}
	return n.Notices.Push(ctx, subject, body)
}

func (n silent) Store(ctx context.Context, subject, id string, body []byte) error {
	if ofPass(ctx) && strings.Contains(id, "wake") {
		return nil
	}
	return n.Notices.Store(ctx, subject, id, body)
}

type untold struct{ roleservice.Notices }

func (n untold) Store(ctx context.Context, subject, id string, body []byte) error {
	if strings.HasPrefix(subject, deadLetters) {
		return nil
	}
	return n.Notices.Store(ctx, subject, id, body)
}

type untoldAnew struct {
	roleservice.Notices
	r *orders
}

func (n untoldAnew) Store(ctx context.Context, subject, id string, body []byte) error {
	if at, known := n.r.noticeOf[id]; known && n.r.ends[at].anew {
		return nil
	}
	return n.Notices.Store(ctx, subject, id, body)
}

type seesNoEnd struct{ roleservice.Bucket }

func (b seesNoEnd) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.Bucket.Read(ctx, key)
	if o, notDecoded := rolelease.DecodeOutcome(record.Value); err == nil && record.Found && notDecoded == nil && o.Ended != "" {
		o.Ended, o.Sequence, o.EndedAt = "", 0, time.Time{}
		record.Value, err = rolelease.EncodeOutcome(o)
	}
	return record, err
}

type confirmsAll struct{ roleservice.Bucket }

func (b confirmsAll) Write(ctx context.Context, key string, value []byte, revision uint64) (bool, error) {
	if o, err := rolelease.DecodeOutcome(value); err == nil && o.Ended == rolelease.EndExpired {
		o.Ended = rolelease.EndConfirmed
		if value, err = rolelease.EncodeOutcome(o); err != nil {
			return false, err
		}
	}
	return b.Bucket.Write(ctx, key, value, revision)
}

func ofPass(ctx context.Context) bool { return ctx.Value(actKey{}).(*act).what == "pass" }

var orderRole = rolelease.Role{Project: "ACME", Name: "reviewer"}

type actKey struct{}

type act struct {
	id      int
	what    string
	client  *client
	started int
	receipt *native.RoleReceiptRequest
	ended   func()
	over    atomic.Bool
}

type held struct {
	act  *act
	call storetest.Call
	goes chan struct{}
}

type client struct {
	by      rolelease.Caller
	process string
	runs    bool
	epoch   uint64
	after   uint64
	unread  []native.RoleMailCopy
	busy    bool
}

type orders struct {
	sleep   func(time.Duration)
	rng     *rand.Rand
	world   *storetest.World
	engines [2]*roleservice.Engine
	plant   planted
	fast    time.Duration
	stopped time.Time
	end     context.CancelFunc
	ctx     context.Context

	mu      sync.Mutex
	waiting []*held
	acts    []*act

	step, ids int
	order     []string
	problem   string

	agents   []*client
	sender   *client
	passes   [2]*client
	mark     rolelease.Mark
	kept     int
	pushes   int
	notices  int
	pushed   map[string]bool
	epochs   []answeredEpoch
	messages []*message
	lost     string

	receipts, refusals, told map[copyAt]bool
	ends                     map[copyAt]endSeen
	heard                    map[copyAt][]noticeHeard
	copies                   map[copyAt]storedCopy
	noticeOf                 map[string]copyAt
}

type copyAt struct {
	mailbox string
	id      string
	seq     uint64
}

type endSeen struct {
	how     string
	at      time.Time
	endedAt time.Time
	anew    bool
}

type noticeHeard struct {
	how  string
	at   time.Time
	lost bool
}

type storedCopy struct {
	first time.Time
	again bool
}

type answeredEpoch struct {
	session string
	epoch   uint64
	at      int
}

type message struct {
	id                         string
	began                      time.Time
	accepted, refused, settled bool
	told, noticed, excused     bool
}

func playSeed(t *testing.T, seed uint64, plant planted) (problem string, order []string) {
	synctest.Test(t, func(t *testing.T) {
		r := newOrders(seed, plant, time.Sleep)
		r.play()
		r.end()
		synctest.Wait()
		problem, order = r.problem, r.order
	})
	return problem, order
}

func newOrders(seed uint64, plant planted, sleep func(time.Duration)) *orders {
	r := &orders{
		sleep: sleep, rng: rand.New(rand.NewPCG(seed, 7348)), world: storetest.NewWorldOn(time.Now), pushed: map[string]bool{}, plant: plant,
		receipts: map[copyAt]bool{}, refusals: map[copyAt]bool{}, told: map[copyAt]bool{}, ends: map[copyAt]endSeen{},
		heard: map[copyAt][]noticeHeard{}, copies: map[copyAt]storedCopy{}, noticeOf: map[string]copyAt{},
	}
	r.ctx, r.end = context.WithCancel(context.Background())
	for i := range r.engines {
		r.start(i)
		r.passes[i] = &client{}
	}
	for i, principal := range []string{"person-1", "person-1", "person-2"} {
		r.agents = append(r.agents, &client{process: "p1", runs: true, by: rolelease.Caller{
			Kind: rolelease.CallerSession, Principal: principal, Session: "ses_" + string(rune('a'+i)), Context: strings.Repeat(string(rune('a'+i)), 64), Projects: []string{"ACME"},
		}})
	}
	r.sender = &client{by: rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-3", Session: "ses_sender", Context: strings.Repeat("d", 64), Projects: []string{"ACME"}}}
	r.fixWakeKey()
	r.beat()
	return r
}

func (r *orders) start(i int) {
	stores := storetest.Around(r.world.Stores(), r.hold)
	if r.plant != nil {
		stores = r.plant(r, stores)
	}
	now := func() time.Time {
		if !r.stopped.IsZero() {
			return r.stopped
		}
		return r.world.Now().Add(r.fast)
	}
	r.engines[i] = roleservice.New(stores, roleservice.Options{Now: now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New())})
}

func (r *orders) fixWakeKey() {
	if _, err := r.world.Links.Write(context.Background(), "wake-key", []byte(strings.Repeat("k", 32)), 0); err != nil {
		panic(err)
	}
}

func (r *orders) hold(ctx context.Context, call storetest.Call, do func() error) error {
	if notice, isNotice := strings.CutPrefix(call.Key, noticeID); isNotice && notice != "" {
		call.Key = noticeID
	}
	h := &held{act: ctx.Value(actKey{}).(*act), call: call, goes: make(chan struct{})}
	r.mu.Lock()
	r.waiting = append(r.waiting, h)
	r.mu.Unlock()
	select {
	case <-h.goes:
		switch call.Name {
		case "Leases.Write":
			before := r.holder()
			err := do()
			if after := r.holder(); after != before {
				r.taken(h.act, after)
			}
			return err
		case "Links.Delete":
			before := r.keyStands()
			err := do()
			if before && !r.keyStands() && h.act.what != native.RoleReleaseModeRelease {
				r.fail("the key of a suspended session's role is gone, and its owner has seen it")
			}
			return err
		case "Outcomes.Write":
			err := do()
			r.ended(call.Key)
			return err
		case "Mail.Put":
			err := do()
			if err == nil {
				r.stored(call.Key)
			}
			return err
		}
		return do()
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		r.waiting = slices.DeleteFunc(r.waiting, func(other *held) bool { return other == h })
		if strings.HasPrefix(call.Name, "Mail.") {
			return fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, ctx.Err())
		}
		return ctx.Err()
	}
}

func (r *orders) ended(key string) {
	record, err := r.world.Outcomes.Read(context.Background(), key)
	if err != nil || !record.Found {
		return
	}
	o, err := rolelease.DecodeOutcome(record.Value)
	if err != nil || o.Ended == "" {
		return
	}
	at := copyAt{o.Mailbox, key, o.Sequence}
	was, known := r.ends[at]
	late := r.world.Now().Sub(was.at) >= rolelease.CopyAge
	switch {
	case !known:
		r.ends[at] = endSeen{how: o.Ended, at: r.world.Now(), endedAt: o.EndedAt}
		r.note("  copy %s at %d ends %s", key[:6], o.Sequence, o.Ended)
	case was.how != o.Ended && r.lost != "the outcomes" && !late:
		r.fail("copy %s at %d ended %s, and then %s", key[:6], o.Sequence, was.how, o.Ended)
	case !o.EndedAt.Equal(was.endedAt) && (was.how != o.Ended || late):
		r.ends[at] = endSeen{how: o.Ended, at: r.world.Now(), endedAt: o.EndedAt, anew: true}
		delete(r.told, at)
		delete(r.heard, at)
		r.note("  copy %s at %d ends %s, and its end as %s is gone", key[:6], o.Sequence, o.Ended, was.how)
	}
}

func (r *orders) stored(subject string) {
	c, err := r.world.Mail.Read(context.Background(), subject)
	if err != nil {
		return
	}
	mailbox, err := r.world.Mail.Identity(context.Background())
	at, kept := copyAt{mailbox, string(c.ID), c.Sequence}, storedCopy{first: c.First}
	if record, read := r.world.Outcomes.Read(context.Background(), at.id); err == nil && read == nil && record.Found {
		o, err := rolelease.DecodeOutcome(record.Value)
		kept.again = err == nil && o.EndFor(mailbox, c.Sequence) == rolelease.CopyAgain
	}
	r.copies[at] = kept
	r.note("  copy %s at %d is stored (again %t)", at.id[:6], at.seq, kept.again)
	header, err := base64.StdEncoding.DecodeString(c.Meta["Envoy-Role-Copy"])
	if err != nil {
		r.fail("copy %s at %d has no record: %v", at.id[:6], at.seq, err)
		return
	}
	record, err := rolelease.DecodeCopy(header)
	if err != nil {
		r.fail("copy %s at %d has no record: %v", at.id[:6], at.seq, err)
		return
	}
	r.noticeOf[string(native.LaneMessageIDNoticeRole)+"."+record.NoticeID] = at
}

func (r *orders) mailbox() string {
	mailbox, _ := r.world.Mail.Identity(context.Background())
	return mailbox
}

func (r *orders) holder() string {
	if lease := r.lease(); !lease.None() {
		if lease.Holder == nil {
			return ""
		}
		return lease.Holder.Session
	}
	if key, found := r.key(); found {
		return key.Session
	}
	return ""
}

func (r *orders) lease() rolelease.Lease {
	record, err := r.world.Leases.Read(context.Background(), orderRole.Key())
	if err != nil || !record.Found {
		return rolelease.Lease{}
	}
	lease, err := rolelease.DecodeLease(orderRole, record.Value)
	if err != nil {
		r.fail("the lease cannot be read: %v", err)
	}
	return lease
}

func (r *orders) key() (key rolelease.SuspendedRole, found bool) {
	record, err := r.world.Links.Read(context.Background(), rolelease.SuspendedKey(orderRole))
	if err != nil || !record.Found {
		return rolelease.SuspendedRole{}, false
	}
	key, err = rolelease.DecodeSuspendedRole(orderRole, record.Value)
	return key, err == nil
}

func (r *orders) keyStands() bool {
	key, found := r.key()
	if !found || r.mark.Stands != rolelease.Yes || key.Mark != r.mark.ID || r.holder() != key.Session {
		return false
	}
	lease := r.lease()
	return lease.None() || lease.Epoch == key.Epoch
}

func (r *orders) taken(by *act, holder string) {
	if r.kept != 0 && r.kept < by.started && by.what == native.RoleClaimModeSoft+" claim" && holder == by.client.by.Session {
		r.fail("%s took the role of a suspended session with a soft claim", holder)
	}
	r.kept = 0
}

func (r *orders) note(format string, args ...any) {
	r.order = append(r.order, fmt.Sprintf("%4d ", r.step)+fmt.Sprintf(format, args...))
}

func (r *orders) fail(format string, args ...any) {
	if r.problem == "" {
		r.problem = fmt.Sprintf(format, args...)
		r.note("PROBLEM %s", r.problem)
	}
}

func (r *orders) begin(c *client, what string, receipt *native.RoleReceiptRequest, call func(ctx context.Context, e *roleservice.Engine) (ended func())) {
	r.ids++
	a := &act{id: r.ids, what: what, client: c, started: r.step, receipt: receipt}
	c.busy = true
	engine := r.engines[r.rng.IntN(2)]
	for i, pass := range r.passes {
		if c == pass {
			engine = r.engines[i]
		}
	}
	r.acts = append(r.acts, a)
	r.note("%s #%d %s", c.by.Session, a.id, what)
	go func() {
		a.ended = call(context.WithValue(r.ctx, actKey{}, a), engine)
		a.over.Store(true)
	}()
}

func (r *orders) settle() {
	synctest.Wait()
	r.acts = slices.DeleteFunc(r.acts, func(a *act) bool {
		if !a.over.Load() {
			return false
		}
		a.client.busy = false
		a.ended()
		return true
	})
	r.hear()
	if r.kept == 0 && r.mark.Stands == rolelease.Yes && r.holder() == r.agents[0].by.Session {
		r.kept = r.step
	}
}

func (r *orders) goOn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.waiting) == 0 {
		return false
	}
	slices.SortFunc(r.waiting, func(a, b *held) int {
		return cmp.Or(cmp.Compare(a.act.id, b.act.id), cmp.Compare(a.call.Name, b.call.Name), cmp.Compare(a.call.Key, b.call.Key))
	})
	i := r.rng.IntN(len(r.waiting))
	h := r.waiting[i]
	r.waiting = slices.Delete(r.waiting, i, i+1)
	r.sleep(time.Millisecond)
	r.note("  #%d %s %s", h.act.id, h.call.Name, h.call.Key)
	close(h.goes)
	return true
}

func (r *orders) pass(d time.Duration) {
	r.note("%v pass", d)
	r.sleep(d)
	r.beat()
}

func (r *orders) beat() {
	for _, a := range r.agents {
		if a.runs {
			r.world.Seen(a.by.Session, a.process)
		}
	}
}

func (r *orders) play() {
	for range 40 + r.rng.IntN(160) {
		r.step++
		if n := r.rng.IntN(100); n < 70 && r.goOn() {
		} else if n < 92 {
			r.startOne()
		} else if n < 98 {
			r.pass([]time.Duration{time.Second, 11 * time.Second, 31 * time.Second, time.Minute, 5*time.Minute + time.Second, time.Hour, 73 * time.Hour}[r.rng.IntN(7)])
		} else {
			r.lose()
		}
		r.settle()
		if r.problem != "" {
			return
		}
	}
	r.close()
}

func (r *orders) startOne() {
	switch n := r.rng.IntN(10); {
	case n < 6:
		if a := r.agents[r.rng.IntN(len(r.agents))]; !a.busy {
			r.agentActs(a)
		}
	case n < 8:
		if !r.sender.busy {
			r.send(r.rng.IntN(4) == 0)
		}
	case n < 9:
		if p := r.passes[r.rng.IntN(2)]; !p.busy {
			r.passOnce(p)
		}
	default:
		r.ownerActs()
	}
}

func (r *orders) passOnce(p *client) {
	r.begin(p, "pass", nil, func(ctx context.Context, e *roleservice.Engine) func() {
		err := e.Pass(ctx)
		return func() { r.note("a pass ends (%v)", err != nil) }
	})
}

func (r *orders) agentActs(a *client) {
	n := r.rng.IntN(20)
	switch {
	case !a.runs:
		if n < 5 && (r.mark.Stands != rolelease.Yes || a != r.agents[0]) {
			a.runs, a.epoch, a.unread = true, 0, nil
			r.note("%s starts again", a.by.Session)
			r.beat()
		}
	case a.epoch == 0:
		mode := native.RoleClaimModeSoft
		if n == 0 {
			mode = native.RoleClaimModeHard
		}
		r.claim(a, mode)
	case n < 10 && len(a.unread) > 0:
		r.receipt(a, n == 0)
	case n < 16:
		if n < 12 || r.pushed[a.by.Session] {
			a.after = 0
		}
		r.read(a)
	case n < 17:
		r.claim(a, native.RoleClaimModeSoft)
	case n < 19:
		r.release(a, []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack}[n-17])
	default:
		a.runs = false
		r.note("%s stops", a.by.Session)
		r.world.Gone(a.by.Session, a.process)
	}
}

func (r *orders) claim(a *client, mode string) {
	started := r.step
	ask := native.RoleClaimRequest{Role: orderRole.Name, Project: orderRole.Project, ClientInstanceID: a.process, Mode: mode}
	r.begin(a, mode+" claim", nil, func(ctx context.Context, e *roleservice.Engine) func() {
		got := e.Claim(ctx, a.by, ask)
		return func() {
			r.note("%s hears %s %d %s", a.by.Session, got.Result, got.HolderEpoch, got.Reason)
			if got.Result != native.RoleClaimResultHeld {
				a.epoch = 0
				return
			}
			for _, earlier := range r.epochs {
				if earlier.at < started && (got.HolderEpoch < earlier.epoch || got.HolderEpoch == earlier.epoch && earlier.session != a.by.Session) {
					r.fail("%s got epoch %d after %s had %d", a.by.Session, got.HolderEpoch, earlier.session, earlier.epoch)
				}
			}
			if slices.ContainsFunc(r.epochs, func(other answeredEpoch) bool { return other.epoch == got.HolderEpoch && other.session != a.by.Session }) {
				r.fail("two sessions hold the role with epoch %d", got.HolderEpoch)
			}
			if a.epoch != got.HolderEpoch {
				a.after = 0
			}
			a.epoch = got.HolderEpoch
			r.epochs = append(r.epochs, answeredEpoch{a.by.Session, got.HolderEpoch, r.step})
			if a == r.agents[0] && r.mark.Stands != rolelease.Yes && r.rng.IntN(2) == 0 {
				r.ownerActs()
			}
		}
	})
}

func (r *orders) judge(a *client, what, result, good string, epoch uint64, started int) {
	r.note("%s hears %s for its %s", a.by.Session, result, what)
	if result == good && slices.ContainsFunc(r.epochs, func(newer answeredEpoch) bool { return newer.epoch > epoch && newer.at < started }) {
		r.fail("%s has a %s under epoch %d after a newer one was answered", a.by.Session, what, epoch)
	}
	switch result {
	case native.RoleEndResultClaimAgain:
		a.epoch = 0
	case native.RoleEndResultSuperseded, native.RoleCatchupResultNotAllowed:
		a.epoch, a.unread = 0, nil
	}
}

func (r *orders) read(a *client) {
	started, ask := r.step, native.RoleCatchupRequest{HeldRole: a.role(), After: a.after}
	r.begin(a, fmt.Sprintf("read after %d", a.after), nil, func(ctx context.Context, e *roleservice.Engine) func() {
		got := e.Page(ctx, a.by, ask)
		return func() {
			r.judge(a, "page", got.Result, native.RoleCatchupResultPage, ask.HolderEpoch, started)
			if got.Result != native.RoleCatchupResultPage {
				return
			}
			r.pushed[a.by.Session] = false
			last := ask.After
			for _, c := range got.Copies {
				if c.Seq <= last {
					r.fail("a page after %d has copy %d after %d", ask.After, c.Seq, last)
				}
				last = c.Seq
				if !slices.ContainsFunc(a.unread, func(known native.RoleMailCopy) bool { return known.Copy == c.Copy }) {
					a.unread = append(a.unread, c)
				}
				if m := r.messageOf(c.Copy); m == nil || m.refused {
					r.fail("a page has copy %s, which nobody sent or which was refused", c.Copy)
				}
			}
			if last > got.Next || got.More && got.Next <= ask.After {
				r.fail("a page after %d ends at %d (more %t)", ask.After, got.Next, got.More)
			}
			a.after = got.Next
		}
	})
}

func (a *client) role() native.HeldRole {
	return native.HeldRole{Role: orderRole.Name, Project: orderRole.Project, HolderEpoch: a.epoch}
}

func (r *orders) receipt(a *client, refuse bool) {
	c := a.unread[r.rng.IntN(len(a.unread))]
	started, ask := r.step, native.RoleReceiptRequest{HeldRole: a.role(), Copy: c.Copy, Seq: c.Seq}
	what := "receipt"
	if refuse {
		what = "refusal"
	}
	if at := (copyAt{r.mailbox(), c.Copy, c.Seq}); refuse {
		r.refusals[at] = true
	} else {
		r.receipts[at] = true
	}
	r.begin(a, what+" of "+c.Copy[:6], &ask, func(ctx context.Context, e *roleservice.Engine) func() {
		var got native.RoleEndAnswer
		if refuse {
			got = e.Refuse(ctx, a.by, native.RoleRefuseRequest{RoleReceiptRequest: ask, Reason: native.DeadLetterReason{Kind: "agent_input_refused", Case: "unreadable"}})
		} else {
			got = e.Receipt(ctx, a.by, ask)
		}
		return func() {
			r.judge(a, what, got.Result, native.RoleEndResultDone, ask.HolderEpoch, started)
			if got.Result == native.RoleEndResultDone {
				a.unread = slices.DeleteFunc(a.unread, func(known native.RoleMailCopy) bool { return known.Copy == c.Copy })
			}
		}
	})
}

func (r *orders) release(a *client, mode string) {
	started, ask := r.step, native.RoleReleaseRequest{HeldRole: a.role(), Mode: mode}
	r.begin(a, mode, nil, func(ctx context.Context, e *roleservice.Engine) func() {
		got := e.Release(ctx, a.by, ask)
		return func() {
			r.judge(a, mode, got.Result, native.RoleEndResultDone, ask.HolderEpoch, started)
			if got.Result == native.RoleEndResultDone {
				a.epoch, a.unread = 0, nil
			}
		}
	})
}

func (r *orders) messageOf(copyID string) *message {
	from := rolelease.Sender{Kind: rolelease.CallerSession, Session: r.sender.by.Session}
	for _, m := range r.messages {
		if rolelease.CopyID(from, m.id, orderRole) == copyID {
			return m
		}
	}
	return nil
}

func (r *orders) send(again bool) {
	i := slices.IndexFunc(r.messages, func(m *message) bool { return !m.settled })
	if settled := slices.DeleteFunc(slices.Clone(r.messages), func(m *message) bool { return !m.accepted || m.refused }); again && len(settled) > 0 {
		i = slices.Index(r.messages, settled[r.rng.IntN(len(settled))])
	} else if i < 0 {
		i = len(r.messages)
		r.messages = append(r.messages, &message{id: fmt.Sprintf("message-%03d", i), began: r.world.Now()})
	}
	m := r.messages[i]
	envelope := fmt.Sprintf(`{"event_id":"e","source":"agent","source_event_id":"e","topic":"notifications.role.%s","dedupe_key":%q,"issued_at":1,"payload_summary":"s","payload":"p","trace_id":"t"}`, orderRole.Name, m.id)
	ask := roleservice.SendRequest{Role: orderRole.Name, Project: orderRole.Project, ID: m.id, Origin: "envoy.roles.v1.send.session.ses_sender." + r.sender.by.Context, Mode: rolelease.ModeOrdinary, Envelope: []byte(envelope)}
	r.begin(r.sender, "send "+m.id, nil, func(ctx context.Context, e *roleservice.Engine) func() {
		got, err := e.Send(ctx, r.sender.by, ask)
		return func() {
			r.note("the sender hears %s %s (%v)", got.Result, got.Reason, err)
			switch got.Result {
			case rolelease.SendDelivered, rolelease.SendStored:
				m.accepted, m.settled = true, true
			case rolelease.SendEnded:
				m.accepted, m.settled, m.told = true, true, true
			case rolelease.SendRefused:
				m.refused, m.settled = true, true
			}
		}
	})
}

func (r *orders) ownerActs() {
	a := r.agents[0]
	switch {
	case r.mark.Stands != rolelease.Yes:
		r.mark = rolelease.Mark{Stands: rolelease.Yes, ID: fmt.Sprintf("mark-%d", r.step)}
		r.world.Mark(a.by.Session, r.mark)
		r.note("the owner suspends %s", a.by.Session)
	case r.keyStands() && a.runs && !a.busy:
		a.runs = false
		r.world.Gone(a.by.Session, a.process)
		r.note("the owner stops %s", a.by.Session)
	case r.rng.IntN(3) == 0:
		r.resume()
	}
}

func (r *orders) resume() {
	a := r.agents[0]
	r.note("the owner resumes %s", a.by.Session)
	if !a.runs {
		a.runs, a.epoch, a.unread = true, 0, nil
	}
	r.beat()
	r.mark, r.kept = rolelease.Mark{Stands: rolelease.No, EndedAt: r.world.Now()}, 0
	r.world.Mark(a.by.Session, r.mark)
}

func (r *orders) lose() {
	if r.lost != "" {
		return
	}
	stores := []string{"the leases", "the links", "the outcomes", "the mail", "the presences"}
	r.lost = stores[r.rng.IntN(len(stores))]
	r.note("%s are lost", r.lost)
	switch r.lost {
	case "the leases":
		r.pass(31 * time.Second)
		r.settle()
		r.world.Leases.Lose()
		if r.holder() == "" {
			r.kept = 0
		}
		service := roleservice.Group{Side: roleservice.SideService, LeasesLostAt: r.world.Now()}
		r.world.Serve(roleservice.Groups{Small: service, Rest: service})
	case "the links":
		r.world.Links.Lose()
		r.fixWakeKey()
	case "the outcomes":
		r.world.Outcomes.Lose()
	case "the mail":
		subjects, _ := r.world.Mail.Subjects(context.Background(), "")
		for _, subject := range subjects {
			_, id, _ := rolemailbox.Parse(subject)
			r.messageOf(string(id)).excused = true
		}
		r.world.Mail.Lose()
	case "the presences":
		r.world.LosePresence()
	}
}

func (r *orders) hear() {
	pushes := r.world.Pushes()
	for _, push := range pushes[r.pushes:] {
		lost := r.rng.IntN(2) == 0
		r.note("a push on %s (lost %t)", push.Subject, lost)
		for _, a := range r.agents {
			if !lost && strings.Contains(push.Subject, "."+a.by.Session+".") {
				r.pushed[a.by.Session] = true
			}
		}
	}
	r.pushes = len(pushes)
	notices := r.world.Notices()
	for _, notice := range notices[r.notices:] {
		r.note("a notice on %s", notice.Subject)
		body := string(notice.Body)
		if !strings.HasPrefix(notice.Subject, deadLetters) {
			continue
		}
		refused := strings.Contains(body, "refused")
		if at, known := r.noticeOf[notice.ID]; known {
			r.told[at] = true
			how := rolelease.EndExpired
			if refused {
				how = rolelease.EndRefused
			}
			r.heard[at] = append(r.heard[at], noticeHeard{how, r.world.Now(), r.lost == "the outcomes"})
			if age := r.world.Now().Sub(r.copies[at].first); !refused && age < 72*time.Hour-10*time.Second {
				r.fail("copy %s at %d ended by its age %v after it was stored", at.id[:6], at.seq, age)
			}
		} else {
			r.fail("a notice of no copy that was stored: %s", notice.ID)
		}
		for _, m := range r.messages {
			if strings.Contains(body, "The key of the message is "+m.id+".") {
				m.noticed = true
			}
		}
	}
	r.notices = len(notices)
}

func (r *orders) finish() {
	r.settle()
	for len(r.acts) > 0 && r.problem == "" {
		r.step++
		if !r.goOn() {
			r.pass(time.Second)
		}
		r.settle()
	}
}

func (r *orders) close() {
	r.finish()
	r.note("the end begins")
	if r.mark.Stands == rolelease.Yes {
		r.resume()
	}
	a := r.agents[1]
	a.runs, a.epoch, a.unread = true, 0, nil
	r.beat()
	r.until(func() bool { return a.epoch != 0 }, func() { r.claim(a, native.RoleClaimModeHard) })
	r.until(func() bool { return !slices.ContainsFunc(r.messages, func(m *message) bool { return !m.settled }) }, func() { r.send(false) })
	r.handleAll(a)
	for range 3 {
		sent := len(r.messages)
		r.until(func() bool { return len(r.messages) > sent && r.messages[sent].settled }, func() { r.send(false) })
	}
	for range 3 {
		r.pass(time.Minute)
		before := r.pushes
		r.passOnce(r.passes[r.rng.IntN(2)])
		r.finish()
		if r.heardPush(a, before) {
			r.handleAll(a)
		}
	}
	if r.endsStand() {
		r.note("the service starts again, and its first passes finish the ends that stand")
		for i := range r.engines {
			r.start(i)
			r.passOnce(r.passes[i])
			r.finish()
		}
	}
	r.checkMessages()
}

func (r *orders) heardPush(a *client, before int) bool {
	return slices.ContainsFunc(r.world.Pushes()[before:], func(push storetest.Notice) bool {
		return strings.Contains(push.Subject, "."+a.by.Session+".")
	})
}

func (r *orders) until(done func() bool, call func()) {
	for range 30 {
		if done() || r.problem != "" {
			return
		}
		call()
		r.finish()
		if !done() {
			r.pass(5 * time.Second)
		}
	}
	r.fail("the end hears unavailable 30 times")
}

func (r *orders) handleAll(a *client) {
	a.after = 0
	r.until(func() bool { return r.lastPageWasEmpty(a) }, func() { r.read(a) })
	r.until(func() bool { return len(a.unread) == 0 }, func() { r.receipt(a, false) })
}

func (r *orders) lastPageWasEmpty(a *client) bool {
	subjects, _ := r.world.Mail.Subjects(context.Background(), "")
	late, shown := r.world.Now().Add(2*roleservice.ClockLimit), 0
	for _, subject := range subjects {
		if c, err := r.world.Mail.Read(context.Background(), subject); err != nil || late.Before(c.First.Add(rolelease.CopyAge)) && !r.endStands(c) {
			shown++
		}
	}
	return len(a.unread) >= shown
}

func (r *orders) endsStand() bool {
	subjects, _ := r.world.Mail.Subjects(context.Background(), "")
	return slices.ContainsFunc(subjects, func(subject string) bool {
		c, err := r.world.Mail.Read(context.Background(), subject)
		return err == nil && r.endStands(c)
	})
}

func (r *orders) endStands(c rolemailbox.Copy) bool {
	record, err := r.world.Outcomes.Read(context.Background(), string(c.ID))
	if err != nil || !record.Found {
		return false
	}
	o, err := rolelease.DecodeOutcome(record.Value)
	if err != nil {
		return false
	}
	how := o.EndFor(r.mailbox(), c.Sequence)
	return how == rolelease.CopyDecided || how == rolelease.CopyAgain
}

func (r *orders) checkMessages() {
	if r.problem != "" {
		return
	}
	subjects, err := r.world.Mail.Subjects(context.Background(), "")
	if err != nil || len(subjects) > 0 {
		r.fail("mail stands still: %d copies are left (%v)", len(subjects), err)
	}
	byCopy := func(a, b copyAt) int {
		return cmp.Or(cmp.Compare(a.mailbox, b.mailbox), cmp.Compare(a.id, b.id), cmp.Compare(a.seq, b.seq))
	}
	for _, at := range slices.SortedFunc(maps.Keys(r.ends), byCopy) {
		m, how := r.messageOf(at.id), r.ends[at].how
		switch {
		case m == nil:
			r.fail("copy %s at %d ended %s, and nobody sent it", at.id[:6], at.seq, how)
		case how == rolelease.EndConfirmed && !r.receipts[at]:
			r.fail("%s ended %s at copy %d, and its holder sent no receipt for that copy", m.id, how, at.seq)
		case how == rolelease.EndRefused && !r.refusals[at]:
			r.fail("%s ended %s at copy %d, and its holder did not refuse that copy", m.id, how, at.seq)
		case how != rolelease.EndConfirmed && !r.told[at] && !m.excused:
			r.fail("%s ended %s at copy %d, and its sender heard no notice of that copy", m.id, how, at.seq)
		}
		for _, n := range r.heard[at] {
			if m != nil && n.how != how && !n.lost && n.at.Sub(r.ends[at].at) < rolelease.CopyAge {
				r.fail("%s ended %s at copy %d, and its sender heard that it ended %s", m.id, how, at.seq, n.how)
			}
		}
	}
	for _, at := range slices.SortedFunc(maps.Keys(r.copies), byCopy) {
		m := r.messageOf(at.id)
		if _, ended := r.ends[at]; !ended && !r.copies[at].again && (m == nil || !m.excused) {
			r.fail("copy %s at %d was stored, and no end was decided for it", at.id[:6], at.seq)
		}
	}
	for _, m := range r.messages {
		if m.accepted && !r.received(m) && !m.noticed && !m.told && !m.excused {
			r.fail("%s was accepted, and it has no receipt and no notice", m.id)
		}
	}
}

func (r *orders) received(m *message) bool {
	from := rolelease.Sender{Kind: rolelease.CallerSession, Session: r.sender.by.Session}
	id := rolelease.CopyID(from, m.id, orderRole)
	for at := range r.receipts {
		if at.id == id {
			return true
		}
	}
	return false
}
