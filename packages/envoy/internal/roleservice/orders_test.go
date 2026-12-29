package roleservice_test

import (
	"cmp"
	"context"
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

var (
	orderSeed  = flag.Uint64("order-seed", 0, "run this seed of TestTwoEnginesInEveryOrder alone, and print its order")
	orderSeeds = flag.Uint64("order-seeds", 10_000, "how many seeds TestTwoEnginesInEveryOrder plays beside those of rareOrders, and TestTheLeasesAreLostUnderWay a tenth of them")
)

const (
	orderParts   = 4
	orderWorkers = 16
	noticeID     = "notice.role."
)

// Two engines share one world, which lets one store call go at a time, in the order of the seed. Each
// seed ends with a holder that reads to the end, and with an owner that suspends its agent once more. The five
// statements of the design are read from the calls and the answers alone.
//
// Every project stays public, and the two stores of the groups' records stay whole. So no order of the calls about
// either changes an answer, and they are no steps: as steps they would move all seeds whenever a call asks once more.
//
// A seed that rareOrders names is played too: a planted fault that is found there shows nothing of an engine that never
// plays it.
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
	pinned := slices.DeleteFunc(slices.Sorted(maps.Values(rareOrders)), func(seed uint64) bool { return seed <= *orderSeeds })
	for part := uint64(1); part <= orderParts; part++ {
		t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
			if seed, problem, order := firstProblem(t, nil, 1, part, orderParts, pinned...); seed != 0 {
				t.Fatalf("seed %d: %s\n%s\nrun it again with -order-seed=%d", seed, problem, strings.Join(order[max(0, len(order)-60):], "\n"), seed)
			}
		})
	}
}

func firstProblem(t *testing.T, plant planted, from, part, parts uint64, pinned ...uint64) (seed uint64, problem string, order []string) {
	var found sync.Once
	var over atomic.Bool
	var taken atomic.Uint64
	t.Run("seeds", func(t *testing.T) {
		for worker := range orderWorkers {
			t.Run(fmt.Sprintf("worker %d", worker), func(t *testing.T) {
				t.Parallel()
				for !over.Load() {
					at := part - 1 + (taken.Add(1)-1)*parts
					next := from + at
					if at >= *orderSeeds {
						if at -= *orderSeeds; at >= uint64(len(pinned)) {
							return
						}
						next = pinned[at]
					}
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

// The bucket of the leases is lost while acts are under way, and it is there again at once. One wrong order is
// accepted: a claim, or a pass that notes a gap, read the lease before the loss and writes after it, so the epoch can
// be below one that was answered before. An operator who waits 30 seconds before he makes the bucket again excludes
// that too, since no act lasts longer.
func TestTheLeasesAreLostUnderWay(t *testing.T) {
	var seen lossUnderWay
	seed, problem, order := firstProblem(t, func(r *orders, stores roleservice.Stores) roleservice.Stores {
		r.underWay = &seen
		return stores
	}, 1, 1, 10)
	if seed != 0 {
		t.Fatalf("seed %d: %s\n%s", seed, problem, strings.Join(order[max(0, len(order)-60):], "\n"))
	}
	t.Logf("%d of %d seeds lose the leases, and %d roles get a lower epoch by an act from before the loss", seen.losses.Load(), *orderSeeds/10, seen.lower.Load())
	if seen.lower.Load() == 0 {
		t.Error("no seed has the order that is accepted, so none shows what comes after it")
	}
}

type lossUnderWay struct{ losses, lower atomic.Int64 }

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

var rareOrders = map[string]uint64{
	"a pass that reads the leases before the marks":        56331,
	"a send that judges by the mark from before its store": 8037,
	"an answer without its revision":                       45770,
}

// Each fault is planted between an engine and its stores. A set of seeds that did not find it would
// prove nothing about the engine without it. The search for a fault that few seeds find starts at the one that
// rareOrders names, since from seed 1 it takes most of a test target's minute.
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
		"nothing waits, and the links were restored alone": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Groups = seesGroups{stores.Groups, func(g *roleservice.Group) { g.RestoredAt = time.Time{} }}
			return stores
		},
		"a role is claimed after nothing waits, and gets no key": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Links = dropsKeys{stores.Links, func(a *act, _ rolelease.SuspendedRole) bool { return strings.HasSuffix(a.what, " claim") }}
			return stores
		},
		"an answer to a mark that is given up counts for the next one": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Links = answersAnyMark{stores.Links, r}
			return stores
		},
		"nobody notes that a mark is gone": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Links = dropsKeys{stores.Links, func(_ *act, key rolelease.SuspendedRole) bool { return !key.EndedAt.IsZero() }}
			return stores
		},
		"a way back that no mark hears of": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Groups = seesGroups{stores.Groups, func(g *roleservice.Group) { g.StartedAt = time.Time{} }}
			return stores
		},
		"a pass that reads the leases before the marks": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Marks, stores.Held = leasesFirst{stores.Marks, stores.Held}, readBefore{stores.Held}
			return stores
		},
		"a send that judges by the mark from before its store": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Marks = firstMark{stores.Marks}
			return stores
		},
		"an answer without its revision": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Links = writesAnswersOver{stores.Links}
			return stores
		},
		"a pass that never pushes and never wakes": func(r *orders, stores roleservice.Stores) roleservice.Stores {
			stores.Notices = silent{stores.Notices}
			return stores
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			seed, problem, _ := firstProblem(t, plant, max(rareOrders[what], 1), 1, 1)
			if seed == 0 {
				t.Fatalf("%d seeds do not find it", *orderSeeds)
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

func (blindTo) Read(context.Context, rolelease.MarkName) (rolelease.Mark, error) {
	return rolelease.Mark{Stands: rolelease.No}, nil
}

type seesGroups struct {
	roleservice.GroupRecords
	change func(*roleservice.Group)
}

func (g seesGroups) Read(ctx context.Context) (roleservice.Groups, error) {
	groups, err := g.GroupRecords.Read(ctx)
	g.change(&groups.Small)
	g.change(&groups.Rest)
	return groups, err
}

type dropsKeys struct {
	roleservice.LinkStore
	drops func(a *act, key rolelease.SuspendedRole) bool
}

func (b dropsKeys) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	if role, isKey := roleOfKey(key); isKey {
		if s, err := rolelease.DecodeSuspendedRole(role, value); err != nil || b.drops(ctx.Value(actKey{}).(*act), s) {
			return err == nil, err
		}
	}
	return b.LinkStore.Write(ctx, key, value, read)
}

type answersAnyMark struct {
	roleservice.LinkStore
	r *orders
}

func (b answersAnyMark) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.LinkStore.Read(ctx, key)
	if key == answerOfA && record.Found && b.r.mark.ID != "" {
		answer, _ := native.DecodeAnswer(record.Value)
		answer.ID = b.r.mark.ID
		record.Value, err = native.EncodeAnswer(answer)
	}
	return record, err
}

type writesAnswersOver struct{ roleservice.LinkStore }

func (b writesAnswersOver) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	if key == answerOfA {
		return writesOver{b.LinkStore}.Write(ctx, key, value, read)
	}
	return b.LinkStore.Write(ctx, key, value, read)
}

type leasesFirst struct {
	roleservice.Marks
	held roleservice.HeldLeases
}

func (m leasesFirst) All(ctx context.Context) (roleservice.AllMarks, error) {
	a := ctx.Value(actKey{}).(*act)
	if a.held, a.heldErr = m.held.All(ctx); a.heldErr != nil {
		return roleservice.AllMarks{}, a.heldErr
	}
	return m.Marks.All(ctx)
}

type readBefore struct{ roleservice.HeldLeases }

func (readBefore) All(ctx context.Context) (map[string][]byte, error) {
	a := ctx.Value(actKey{}).(*act)
	return a.held, a.heldErr
}

type firstMark struct{ roleservice.Marks }

func (m firstMark) Read(ctx context.Context, name rolelease.MarkName) (rolelease.Mark, error) {
	a := ctx.Value(actKey{}).(*act)
	if !strings.HasPrefix(a.what, "send ") {
		return m.Marks.Read(ctx, name)
	}
	if a.mark == nil {
		mark, err := m.Marks.Read(ctx, name)
		if err != nil {
			return rolelease.Mark{}, err
		}
		a.mark = &mark
	}
	return *a.mark, nil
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

var orderRole, otherRole = rolelease.Role{Project: "ACME", Name: "reviewer"}, rolelease.Role{Project: "ACME", Name: "tester"}

func roleOfKey(key string) (rolelease.Role, bool) {
	name, isKey := strings.CutPrefix(key, "suspended.")
	role, err := rolelease.ParseRole(name)
	return role, isKey && err == nil
}

func ofPass(ctx context.Context) bool { return ctx.Value(actKey{}).(*act).what == "pass" }

type actKey struct{}

type act struct {
	id      int
	what    string
	client  *client
	started int
	pace    int
	receipt *native.RoleReceiptRequest
	held    map[string][]byte
	heldErr error
	mark    *rolelease.Mark
	readAt  int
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
	at      rolelease.Role
	other   *client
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
	endedAt  time.Time
	kept     map[rolelease.Role]int
	unsure   map[rolelease.Role]bool
	cuts     atomic.Int64
	healed   int64
	unsaid   bool
	groups   roleservice.Groups
	movedAt  time.Time
	pushes   int
	notices  int
	pushed   map[string]bool
	epochs   []answeredEpoch
	messages []*message
	lost     string
	lostAt   int
	underWay *lossUnderWay
	wrote    map[epochOf]int
	late     map[epochOf]int
}

type epochOf struct {
	role  rolelease.Role
	epoch uint64
}

type answeredEpoch struct {
	role    rolelease.Role
	session string
	epoch   uint64
	at      int
}

type message struct {
	id                         string
	stored                     time.Time
	accepted, refused, settled bool
	handled, told, excused     bool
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
	r := &orders{sleep: sleep, rng: rand.New(rand.NewPCG(seed, 7348)), world: storetest.NewWorldOn(time.Now), pushed: map[string]bool{}, kept: map[rolelease.Role]int{}, unsure: map[rolelease.Role]bool{}, wrote: map[epochOf]int{}, late: map[epochOf]int{}}
	r.groups.Small.Side, r.groups.Rest.Side = roleservice.SideService, roleservice.SideService
	r.ctx, r.end = context.WithCancel(context.Background())
	for i := range r.engines {
		stores := storetest.Around(r.world.Stores(), r.hold)
		if plant != nil {
			stores = plant(r, stores)
		}
		now := func() time.Time {
			if !r.stopped.IsZero() {
				return r.stopped
			}
			return r.world.Now().Add(r.fast)
		}
		r.engines[i] = roleservice.New(stores, roleservice.Options{Now: now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New())})
		r.passes[i] = &client{}
	}
	for i, principal := range []string{"person-1", "person-1", "person-2"} {
		r.agents = append(r.agents, &client{process: "p1", at: orderRole, runs: true, by: rolelease.Caller{
			Kind: rolelease.CallerSession, Principal: principal, Session: "ses_" + string(rune('a'+i)), Context: strings.Repeat(string(rune('a'+i)), 64), Owner: "owner-1", Projects: []string{"ACME"},
		}})
	}
	for _, a := range r.agents[:2] {
		a.other = &client{process: a.process, at: otherRole, by: a.by}
	}
	r.sender = &client{by: rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-3", Session: "ses_sender", Context: strings.Repeat("d", 64), Projects: []string{"ACME"}}}
	r.fixWakeKey()
	r.beat()
	return r
}

func (r *orders) fixWakeKey() {
	if _, err := r.world.Links.Write(context.Background(), "wake-key", []byte(strings.Repeat("k", 32)), 0); err != nil {
		panic(err)
	}
}

func (r *orders) hold(ctx context.Context, call storetest.Call, do func() error) error {
	if call.Name == "Projects.Public" || call.Name == "Groups.Heal" || call.Name == "Links.Identity" || call.Key == rolelease.AnsweredKey {
		return do()
	}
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
		case "Leases.Read":
			h.act.readAt = r.step
		case "Leases.Write":
			role, _ := rolelease.ParseRole(call.Key)
			before, revision := r.holder(role), r.revision(role)
			err := do()
			if after := r.holder(role); after != before {
				r.taken(h.act, role, after)
			}
			if r.revision(role) != revision {
				r.written(h.act, role)
			}
			return err
		case "Mail.Put":
			err := do()
			if _, id, _ := rolemailbox.Parse(call.Key); err == nil {
				r.messageOf(string(id)).stored = r.world.Now()
			}
			return err
		case "Links.Delete":
			role, isKey := roleOfKey(call.Key)
			before := isKey && r.keyStands(role)
			err := do()
			if before && !r.keyStands(role) && h.act.what != native.RoleReleaseModeRelease {
				r.fail("the key of a suspended session's role is gone, and its owner has seen it")
			}
			return err
		}
		return do()
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		r.waiting = slices.DeleteFunc(r.waiting, func(other *held) bool { return other == h })
		if h.act.tellsOwner() {
			r.cuts.Add(1)
		}
		if strings.HasPrefix(call.Name, "Mail.") {
			return fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, ctx.Err())
		}
		return ctx.Err()
	}
}

func (a *act) tellsOwner() bool {
	return strings.HasPrefix(a.what, "send ") || strings.HasSuffix(a.what, " claim")
}

func (r *orders) holder(role rolelease.Role) string {
	if lease := r.lease(role); !lease.None() {
		if lease.Holder == nil {
			return ""
		}
		return lease.Holder.Session
	}
	if key, found := r.key(role); found {
		return key.Session
	}
	return ""
}

func (r *orders) lease(role rolelease.Role) rolelease.Lease {
	record, err := r.world.Leases.Read(context.Background(), role.Key())
	if err != nil || !record.Found {
		return rolelease.Lease{}
	}
	lease, err := rolelease.DecodeLease(role, record.Value)
	if err != nil {
		r.fail("the lease cannot be read: %v", err)
	}
	return lease
}

func (r *orders) revision(role rolelease.Role) uint64 {
	record, _ := r.world.Leases.Read(context.Background(), role.Key())
	return record.Revision
}

func (r *orders) key(role rolelease.Role) (key rolelease.SuspendedRole, found bool) {
	record, err := r.world.Links.Read(context.Background(), rolelease.SuspendedKey(role))
	if err != nil || !record.Found {
		return rolelease.SuspendedRole{}, false
	}
	key, err = rolelease.DecodeSuspendedRole(role, record.Value)
	return key, err == nil
}

func (r *orders) keyStands(role rolelease.Role) bool {
	key, found := r.key(role)
	if !found || r.mark.Stands != rolelease.Yes || key.Mark != r.mark.ID || r.holder(role) != key.Session {
		return false
	}
	lease := r.lease(role)
	return lease.None() || lease.Epoch == key.Epoch
}

func (r *orders) taken(by *act, role rolelease.Role, holder string) {
	if kept := r.kept[role]; kept != 0 && kept < by.started && by.what == native.RoleClaimModeSoft+" claim" && holder == by.client.by.Session && r.isKept() {
		r.fail("%s took %s of a suspended session with a soft claim", holder, role.Key())
	}
	r.kept[role] = 0
}

func (r *orders) written(by *act, role rolelease.Role) {
	of := epochOf{role, r.lease(role).Epoch}
	r.wrote[of] = r.step
	if by.readAt >= r.lostAt || r.lostAt >= r.step {
		return
	}
	r.late[of] = r.step
	for other := range r.wrote {
		if other.role == role && other.epoch > of.epoch {
			r.underWay.lower.Add(1)
			return
		}
	}
}

func (r *orders) passed(of epochOf, newer answeredEpoch) bool {
	return newer.role == of.role && newer.epoch > of.epoch && r.wrote[epochOf{newer.role, newer.epoch}] > r.late[of]
}

func (r *orders) isKept() bool {
	return r.mark.Stands == rolelease.Yes || r.world.Now().Sub(r.endedAt) < 300*time.Second
}

func (r *orders) answer() native.Answer {
	record, err := r.world.Links.Read(context.Background(), answerOfA)
	if err != nil || !record.Found {
		return native.Answer{}
	}
	answer, err := native.DecodeAnswer(record.Value)
	if err != nil {
		r.fail("the answer cannot be read: %v", err)
	}
	return answer
}

// leftover is the id of an answer whose mark does not stand, empty for none.
func (r *orders) leftover() string {
	answer := r.answer()
	if answer.ID == rolelease.NoMark || r.mark.Stands == rolelease.Yes && answer.ID == r.mark.ID {
		return ""
	}
	return answer.ID
}

func (r *orders) hears(state string) bool {
	answer := r.answer()
	return r.mark.Stands == rolelease.Yes && answer.ID == r.mark.ID && answer.State == state
}

func (r *orders) noteAnswer() {
	if !r.isKept() {
		clear(r.kept)
	}
	if !r.hears(native.AnswerStateNone) {
		return
	}
	still := r.cuts.Load() == r.healed && !slices.ContainsFunc(r.acts, (*act).tellsOwner)
	for _, role := range []rolelease.Role{orderRole, otherRole} {
		if r.holder(role) != r.agents[0].by.Session || r.unsure[role] {
			continue
		}
		if r.kept[role] == 0 {
			r.kept[role] = r.step
		}
		if still && !r.unsaid && !r.keyStands(role) {
			r.fail("the owner hears that nothing waits, and a loss of the leases would take %s", role.Key())
		}
		waiting, err := r.world.Mail.Subjects(context.Background(), rolemailbox.Name(role.Mailbox()))
		if still && (err != nil || len(waiting) > 0) {
			r.fail("the owner hears that nothing waits, and %d messages wait for %s (%v)", len(waiting), role.Key(), err)
		}
	}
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
	a := &act{id: r.ids, what: what, client: c, started: r.step, receipt: receipt, pace: []int{1, 8, 64}[r.rng.IntN(3)]}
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
	var over []*act
	r.acts = slices.DeleteFunc(r.acts, func(a *act) bool {
		if a.over.Load() {
			over = append(over, a)
			return true
		}
		return false
	})
	for _, a := range over {
		a.client.busy = false
		a.ended()
	}
	synctest.Wait()
	r.hear()
	r.noteAnswer()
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
	all := 0
	for _, h := range r.waiting {
		all += h.act.pace
	}
	at := r.rng.IntN(all)
	i := slices.IndexFunc(r.waiting, func(h *held) bool { at -= h.act.pace; return at < 0 })
	h := r.waiting[i]
	r.waiting = slices.Delete(r.waiting, i, i+1)
	r.sleep(time.Millisecond)
	r.note("  #%d %s %s", h.act.id, h.call.Name, h.call.Key)
	close(h.goes)
	return true
}

func (r *orders) waitsFor(call string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.waiting, func(h *held) bool { return h.call.Name == call })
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
		if n := r.rng.IntN(100); r.underWay != nil && n%4 == 0 && r.waitsFor("Leases.Write") {
			r.lose()
		} else if n < 70 && r.goOn() {
		} else if n < 92 {
			r.startOne()
		} else if n < 93 {
			r.moveBack()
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
			r.send()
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
	mark, groups, unsaid, knows := r.mark, r.groups.Rest, r.unsaid, r.world.Now().Sub(r.movedAt) > 10*time.Second
	cuts := r.cuts.Load()
	r.begin(p, "pass", nil, func(ctx context.Context, e *roleservice.Engine) func() {
		err := e.Pass(ctx)
		return func() {
			r.note("a pass ends (%v)", err != nil)
			if err != nil {
				return
			}
			r.healed = max(r.healed, cuts)
			starts := !groups.StartedAt.IsZero() || !mark.SetAt.After(groups.RestoredAt)
			if starts && knows && !unsaid && !r.unsaid && mark.Stands == rolelease.Yes && mark == r.mark && groups == r.groups.Rest && r.leftover() == "" && !r.hears(native.AnswerStateWaits) {
				r.fail("a pass leaves the agent asleep, and its group %+v", groups)
			}
		}
	})
}

func (r *orders) serve(change func(g *roleservice.Group)) {
	change(&r.groups.Small)
	change(&r.groups.Rest)
	r.movedAt = r.world.Now()
	r.world.Serve(r.groups)
}

func (r *orders) moveBack() {
	if r.groups.Rest.StartedAt.IsZero() {
		r.note("a way back begins")
		r.serve(func(g *roleservice.Group) { g.StartedAt = r.world.Now() })
		return
	}
	r.note("the way back is given up")
	r.serve(func(g *roleservice.Group) { g.StartedAt = time.Time{} })
}

func (r *orders) agentActs(a *client) {
	n := r.rng.IntN(20)
	if other := a.other; other != nil && a.runs && !other.busy && r.rng.IntN(8) == 0 {
		if other.epoch != 0 && n < 5 {
			r.release(other, native.RoleReleaseModeRelease)
		} else {
			r.claim(other, native.RoleClaimModeSoft)
		}
		return
	}
	switch {
	case !a.runs:
		if n < 5 && (r.mark.Stands != rolelease.Yes || a != r.agents[0]) {
			a.starts()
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

func (a *client) starts() {
	a.runs, a.epoch, a.unread = true, 0, nil
	if a.other != nil {
		a.other.epoch = 0
	}
}

func (r *orders) doubts(a *client) {
	if a.by.Session == r.agents[0].by.Session {
		r.unsure[a.at] = true
	}
}

func (r *orders) claim(a *client, mode string) {
	started := r.step
	r.doubts(a)
	ask := native.RoleClaimRequest{Role: a.at.Name, Project: a.at.Project, ClientInstanceID: a.process, Mode: mode}
	r.begin(a, mode+" claim", nil, func(ctx context.Context, e *roleservice.Engine) func() {
		got := e.Claim(ctx, a.by, ask)
		return func() {
			r.note("%s hears %s %d %s", a.by.Session, got.Result, got.HolderEpoch, got.Reason)
			if got.Result != native.RoleClaimResultHeld {
				a.epoch = 0
				return
			}
			if a.by.Session == r.agents[0].by.Session {
				r.unsure[a.at] = false
			}
			for _, earlier := range r.epochs {
				lower := r.passed(epochOf{a.at, got.HolderEpoch}, earlier)
				if earlier.role == a.at && earlier.at < started && (lower || got.HolderEpoch == earlier.epoch && earlier.session != a.by.Session) {
					r.fail("%s got epoch %d after %s had %d", a.by.Session, got.HolderEpoch, earlier.session, earlier.epoch)
				}
			}
			if slices.ContainsFunc(r.epochs, func(other answeredEpoch) bool {
				return other.role == a.at && other.epoch == got.HolderEpoch && other.session != a.by.Session
			}) {
				r.fail("two sessions hold the role with epoch %d", got.HolderEpoch)
			}
			if a.epoch != got.HolderEpoch {
				a.after = 0
			}
			a.epoch = got.HolderEpoch
			r.epochs = append(r.epochs, answeredEpoch{a.at, a.by.Session, got.HolderEpoch, r.step})
			if a == r.agents[0] && r.mark.Stands != rolelease.Yes && r.rng.IntN(2) == 0 {
				r.ownerActs()
			}
		}
	})
}

func (r *orders) judge(a *client, what, result, good string, epoch uint64, started int) {
	r.note("%s hears %s for its %s", a.by.Session, result, what)
	if result == good && slices.ContainsFunc(r.epochs, func(newer answeredEpoch) bool { return newer.at < started && r.passed(epochOf{a.at, epoch}, newer) }) {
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
	return native.HeldRole{Role: a.at.Name, Project: a.at.Project, HolderEpoch: a.epoch}
}

func (r *orders) receipt(a *client, refuse bool) {
	c := a.unread[r.rng.IntN(len(a.unread))]
	started, ask := r.step, native.RoleReceiptRequest{HeldRole: a.role(), Copy: c.Copy, Seq: c.Seq}
	what := "receipt"
	if refuse {
		what = "refusal"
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
				if !refuse {
					r.messageOf(c.Copy).handled = true
				}
				a.unread = slices.DeleteFunc(a.unread, func(known native.RoleMailCopy) bool { return known.Copy == c.Copy })
			}
		}
	})
}

func (r *orders) release(a *client, mode string) {
	r.doubts(a)
	if a.by.Session == r.agents[0].by.Session {
		r.kept[a.at] = 0
	}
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

func (r *orders) send() {
	i := slices.IndexFunc(r.messages, func(m *message) bool { return !m.settled })
	if i < 0 {
		i = len(r.messages)
		r.messages = append(r.messages, &message{id: fmt.Sprintf("message-%03d", i)})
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
	case r.unsaid && r.mark.Stands == rolelease.Yes && r.rng.IntN(2) == 0:
		r.note("the owner writes its marks again")
		r.world.LoseMarks()
		r.unsaid = false
		r.suspend()
	case r.unsaid:
		r.forget()
	case r.mark.Stands != rolelease.Yes && r.leftover() != "":
		r.clear()
	case r.mark.Stands != rolelease.Yes:
		if a.runs {
			r.suspend()
			if p := r.passes[r.rng.IntN(2)]; !p.busy && r.rng.IntN(2) == 0 {
				r.passOnce(p)
			}
		}
	case r.hears(native.AnswerStateNone) && a.runs && !a.busy && !a.other.busy:
		a.runs = false
		r.world.Gone(a.by.Session, a.process)
		r.note("the owner freezes %s", a.by.Session)
	case r.hears(native.AnswerStateWaits), r.rng.IntN(3) == 0:
		r.resume()
	}
}

func (r *orders) suspend() {
	r.ids++
	r.mark = rolelease.Mark{Stands: rolelease.Yes, ID: randomID(fmt.Sprint(r.ids)), SetAt: r.world.Now()}
	r.world.Mark(markOf(r.agents[0].by), r.mark)
	r.note("the owner suspends %s", r.agents[0].by.Session)
}

func (r *orders) resume() {
	a := r.agents[0]
	r.note("the owner resumes %s", a.by.Session)
	if !a.runs {
		a.starts()
	}
	r.endMark(r.mark.ID)
}

func (r *orders) endMark(id string) {
	r.endedAt = r.world.Now()
	r.mark = rolelease.Mark{Stands: rolelease.No, ID: id, EndedAt: r.endedAt}
	r.world.Mark(markOf(r.agents[0].by), r.mark)
}

// clear ends a mark that is not there any more, since its answer still is. An owner suspends an agent only without one.
func (r *orders) clear() {
	if id := r.leftover(); id != r.mark.ID {
		r.note("the owner ends the mark of the answer that is left")
		r.endMark(id)
	}
}

func (r *orders) forget() {
	r.note("the owner says that it has no mark")
	r.world.LoseMarks()
	if r.mark.Stands == rolelease.Yes {
		r.endedAt = r.world.Now()
	}
	r.mark = rolelease.Mark{Stands: rolelease.No}
	r.unsaid = false
}

func (r *orders) lose() {
	if r.lost != "" {
		return
	}
	stores := []string{"the leases", "the links", "the outcomes", "the mail", "the presences", "the marks"}
	r.lost = stores[r.rng.IntN(len(stores))]
	if r.underWay != nil {
		r.lost, r.lostAt = stores[0], r.step
		r.underWay.losses.Add(1)
	}
	r.note("%s are lost", r.lost)
	switch r.lost {
	case "the leases":
		if r.underWay == nil {
			r.pass(31 * time.Second)
			r.settle()
		}
		r.world.Leases.Lose()
		for _, role := range []rolelease.Role{orderRole, otherRole} {
			if r.holder(role) != "" {
				continue
			}
			if r.kept[role] != 0 && r.mark.Stands == rolelease.Yes && !r.unsure[role] {
				r.fail("%s went with the leases, and its owner had heard that nothing waits", role.Key())
			}
			r.kept[role] = 0
		}
		r.serve(func(g *roleservice.Group) { g.LeasesLostAt = r.world.Now() })
	case "the links":
		r.world.Links.Lose()
		r.fixWakeKey()
		r.serve(func(g *roleservice.Group) { g.RestoredAt = r.world.Now() })
	case "the outcomes":
		r.world.Outcomes.Lose()
	case "the mail":
		for _, subject := range r.world.Mail.Stored() {
			_, id, _ := rolemailbox.Parse(subject)
			r.messageOf(string(id)).excused = true
		}
		r.world.Mail.Lose()
		r.serve(func(g *roleservice.Group) { g.RestoredAt = r.world.Now() })
	case "the presences":
		r.world.LosePresence()
	case "the marks":
		r.world.LoseMarks(r.agents[0].by.Owner)
		r.unsaid = true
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
		if !strings.HasPrefix(notice.Subject, "notifications.envoy.notice.") {
			continue
		}
		for _, m := range r.messages {
			if !strings.Contains(body, "The key of the message is "+m.id+".") {
				continue
			}
			m.told = true
			if age := r.world.Now().Sub(m.stored); !strings.Contains(body, "refused") && age < 72*time.Hour {
				r.fail("%s ended by its age %v after it was stored", m.id, age)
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
	if !r.groups.Rest.StartedAt.IsZero() {
		r.moveBack()
	}
	if r.unsaid {
		r.forget()
	} else if r.mark.Stands == rolelease.Yes {
		r.resume()
	}
	a := r.agents[1]
	a.starts()
	r.beat()
	r.until(func() bool { return a.epoch != 0 }, func() { r.claim(a, native.RoleClaimModeHard) })
	r.until(func() bool { return !slices.ContainsFunc(r.messages, func(m *message) bool { return !m.settled }) }, r.send)
	r.handleAll(a)
	for range 3 {
		sent := len(r.messages)
		r.until(func() bool { return len(r.messages) > sent && r.messages[sent].settled }, r.send)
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
	r.checkMessages()
	r.sleepsAgain()
}

func (r *orders) sleepsAgain() {
	a := r.agents[0]
	a.starts()
	r.pass(5*time.Minute + time.Second)
	r.until(func() bool { return a.epoch != 0 }, func() { r.claim(a, native.RoleClaimModeHard) })
	passes := func() {
		r.passOnce(r.passes[r.rng.IntN(2)])
		r.finish()
	}
	ends := func() {
		if r.leftover() == "" {
			return
		}
		r.clear()
		passes()
		if answer := r.answer(); r.problem == "" && answer.ID != "" {
			r.fail("the answer to a mark that has ended stands: %+v", answer)
		}
	}
	if r.mark.Stands == rolelease.Yes {
		r.resume()
	}
	ends()
	r.suspend()
	passes()
	if r.problem == "" && !r.hears(native.AnswerStateNone) {
		r.fail("nothing waits, and the owner hears %+v", r.answer())
	}
	if r.rng.IntN(2) == 0 {
		r.resume()
	} else {
		lost := r.answer()
		r.forget()
		passes()
		restored := !rolelease.Latest(r.groups.Small.RestoredAt, r.groups.Rest.RestoredAt).IsZero()
		wakes := func(a native.Answer) bool { return a.ID == lost.ID && a.State == native.AnswerStateWaits }
		if answer := r.answer(); r.problem == "" && (restored && !wakes(answer) || !restored && answer != lost) {
			r.fail("the mark is lost (a restore before: %t), and in place of %+v its owner reads %+v", restored, lost, answer)
		}
	}
	r.pass(5*time.Minute + time.Second)
	passes()
	ends()
	for _, role := range []rolelease.Role{orderRole, otherRole} {
		if key, found := r.key(role); found {
			r.fail("one live window after the mark the key of %s still names %s", role.Key(), key.Session)
		}
	}
	if answer := r.answer(); answer.ID != "" {
		r.fail("an answer without a mark: %+v", answer)
	}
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
	return len(a.unread) >= len(r.world.Mail.Stored())
}

func (r *orders) checkMessages() {
	if r.problem != "" {
		return
	}
	if left := len(r.world.Mail.Stored()); left > 0 {
		r.fail("mail stands still: %d copies are left", left)
	}
	for _, m := range r.messages {
		if m.accepted && !m.handled && !m.told && !m.excused {
			r.fail("%s was accepted, and it has no receipt and no notice", m.id)
		}
	}
}
