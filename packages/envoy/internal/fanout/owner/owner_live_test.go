//go:build natslive

package owner

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const longAge = 30 * time.Second

func TestLiveAJoiningProcessTakesOnlyItsShare(t *testing.T) {
	r := newRig(t, longAge)
	quick := hooks{cfg: Config{Look: 100 * time.Millisecond}}
	a := r.start(t, quick)
	r.awaitShares(t, []int{8}, a)
	b := r.start(t, quick)
	r.awaitShares(t, []int{4, 4}, a, b)
	c := r.start(t, quick)
	r.awaitShares(t, []int{3, 3, 2}, a, b, c)
	testwait.Span(t, 5*quick.cfg.Look, "settled shares move no slice at a later look")
	r.awaitShares(t, []int{3, 3, 2}, a, b, c)

	var owners, released [native.FanoutSlices]string
	var placed [native.FanoutSlices]bool
	releases := 0
	for _, change := range r.history(t) {
		switch change.kind {
		case "owner":
			if owners[change.slice] != "" {
				t.Fatalf("%s took slice %d from its live owner %s", change.process, change.slice, owners[change.slice])
			}
			owners[change.slice], released[change.slice], placed[change.slice] = change.process, "", false
		case "place":
			placed[change.slice] = true
		case "end":
			process := owners[change.slice]
			if waiting := slices.Index(released[:], process); waiting >= 0 {
				t.Fatalf("a process released slice %d while slice %d, which it released before, had no owner", change.slice, waiting)
			}
			if !placed[change.slice] {
				t.Fatalf("the owner key of slice %d was deleted before the slice's place was stored", change.slice)
			}
			owners[change.slice], released[change.slice] = "", process
			releases++
		}
	}
	if releases != 4+2 {
		t.Fatalf("two joining processes moved %d slices, want 4 and 2", releases)
	}
	for _, p := range []*process{a, b, c} {
		if lost := p.seen("lost", -1); len(lost) != 0 {
			t.Fatalf("a released slice was reported as lost: %+v", lost)
		}
	}
}

func TestLiveACleanReleaseIsTakenWithinTwoLooks(t *testing.T) {
	r := newRig(t, 7*time.Second)
	errPlace := errors.New("no place")
	var unplaced atomic.Int64
	unplaced.Store(-1)
	look := 300 * time.Millisecond
	a := r.start(t, hooks{cfg: Config{Look: look}, place: func(_ context.Context, slice int) error {
		if int64(slice) == unplaced.Load() {
			return errPlace
		}
		return nil
	}})
	b := r.start(t, hooks{})
	r.awaitShares(t, []int{4, 4}, a, b)
	mine := a.held()
	first := mine[len(mine)-1]
	unplaced.Store(int64(first))

	if looks, err := stop(t, a, look, 12); !errors.Is(err, errPlace) || looks < 3 || looks > 5 {
		t.Fatalf("a release answered %v after %.1f looks, want %v once the place of its first slice was not stored for three", err, looks, errPlace)
	}
	if held := a.held(); held != nil {
		t.Fatalf("slices %v are still claimed after the release", held)
	}
	gone, marker := r.livenessWrite(t, a.ID())
	if !marker {
		t.Fatal("the release left the liveness key")
	}
	r.awaitShares(t, []int{8}, b)
	for _, change := range r.history(t) {
		if !slices.Contains(mine, change.slice) {
			continue
		}
		if change.kind == "end" && (change.slice == first || change.at.After(gone)) {
			t.Fatalf("the owner key of slice %d was deleted at %s; slice %d had no stored place and the liveness key ended at %s", change.slice, change.at, first, gone)
		}
		if after := change.at.Sub(gone); change.kind == "owner" && change.process == b.ID() && after > 2*DefaultLook {
			t.Fatalf("a cleanly released slice waited %s for its next owner, want at most two looks (%s)", after, 2*DefaultLook)
		}
	}
	if lost := a.seen("lost", -1); len(lost) != 0 {
		t.Fatalf("a released slice was reported as lost: %+v", lost)
	}
	a.kill()
}

func TestLiveAKilledProcessLosesItsSlicesOnlyAfterTheAge(t *testing.T) {
	t.Parallel()
	r := newRig(t, 3*time.Second)
	quick := Config{Beat: 500 * time.Millisecond, Look: 200 * time.Millisecond}
	a := r.start(t, hooks{cfg: quick})
	var fail atomic.Bool
	var failed, looks atomic.Int64
	reads := &livenessReads{
		list: func(listed []string) []string {
			looks.Add(1)
			return listed
		},
		newest: func(key string) error {
			if key == a.ID() && fail.CompareAndSwap(true, false) {
				failed.Store(looks.Load())
				return nats.ErrTimeout
			}
			return nil
		},
	}
	b := r.start(t, hooks{cfg: quick, live: reads.over})
	r.awaitShares(t, []int{4, 4}, a, b)
	mine, before := a.held(), len(r.history(t))

	fail.Store(true)
	testwait.Eventually(t, "two whole looks after one failed read of a live process's key", func() bool {
		return failed.Load() > 0 && looks.Load() > failed.Load()+2
	})
	if moved := r.history(t)[before:]; len(moved) != 0 {
		t.Fatalf("one failed read of a live process's key moved its slices: %+v", moved)
	}

	a.kill()
	last, _ := r.livenessWrite(t, a.ID())
	r.awaitShares(t, []int{8}, b)
	for _, change := range r.history(t)[before:] {
		if !slices.Contains(mine, change.slice) || change.kind != "owner" || change.process != b.ID() {
			t.Fatalf("a killed process's slices moved by %+v", change)
		}
		after := change.at.Sub(last)
		if after < r.age {
			t.Fatalf("slice %d was taken %s after the last write of its owner's liveness key, before the age of %s", change.slice, after, r.age)
		}
		t.Logf("slice %d was taken %s after its killed owner's last liveness write, at an age of %s", change.slice, after, r.age)
	}
}

func TestLiveTwoProcessesRacingForOneSliceEndWithOneClaim(t *testing.T) {
	r := newRig(t, longAge)
	ctx := testwait.Context(t)
	seed := state.New(r.keys)
	for slice := 1; slice < native.FanoutSlices; slice++ {
		if _, answer, err := seed.TakeOwner(ctx, slice, "third", 0); err != nil || answer.Outcome != state.Stored {
			t.Fatalf("seed the owner of slice %d: %+v, %v", slice, answer, err)
		}
	}
	if _, err := r.live.PutWithin(ctx, "third", nil); err != nil {
		t.Fatal(err)
	}
	race := &race{met: make(chan struct{}), answered: make(chan bool, 2)}
	h := func() hooks {
		var self *process
		reads := &livenessReads{list: func(listed []string) []string {
			if race.over.Load() {
				return listed
			}
			return slices.DeleteFunc(listed, func(id string) bool { return id != "third" && id != self.ID() })
		}}
		return hooks{
			cfg:  Config{Look: 100 * time.Millisecond},
			live: reads.over,
			owners: func(p *process, keys Owners) Owners {
				self = p
				return racer{Owners: keys, race: race, p: p}
			},
		}
	}
	a, b := r.start(t, h()), r.start(t, h())
	for range 2 {
		if early := testwait.Receive(t, "the answer to both racing writes", race.answered); early {
			t.Fatal("slice 0 was reported as taken before the write of its owner key was answered")
		}
	}
	owner := testwait.Until(t, "one of the two processes to claim slice 0", func() (state.Owner, bool) {
		claim, held := a.Claim(0)
		if !held {
			claim, held = b.Claim(0)
		}
		return claim, held
	})
	testwait.Span(t, 500*time.Millisecond, "a lost race moves no slice at a later look")
	taken := append(a.seen("taken", -1), b.seen("taken", -1)...)
	if len(taken) != 1 || taken[0].claim != owner || len(a.held())+len(b.held()) != 1 {
		t.Fatalf("a race for slice 0 ended with the claims %v and %v after %+v, want one", a.held(), b.held(), taken)
	}
	if read, err := seed.ReadOwner(ctx, 0); err != nil || read != owner {
		t.Fatalf("the owner key of slice 0 holds %+v (%v), and the claim is %+v", read, err, owner)
	}
}

type race struct {
	met      chan struct{}
	over     atomic.Bool
	answered chan bool
}

type racer struct {
	Owners
	race *race
	p    *process
}

func (r racer) TakeOwner(ctx context.Context, slice int, id string, revision uint64) (state.Owner, state.Answer, error) {
	if r.race.over.Load() {
		return r.Owners.TakeOwner(ctx, slice, id, revision)
	}
	select {
	case r.race.met <- struct{}{}:
	case <-r.race.met:
		r.race.over.Store(true)
	case <-ctx.Done():
		return state.Owner{}, state.Answer{}, ctx.Err()
	}
	owner, answer, err := r.Owners.TakeOwner(ctx, slice, id, revision)
	_, early := r.p.Claim(slice)
	r.race.answered <- early
	return owner, answer, err
}

func TestLiveAProcessStopsBeforeItsLivenessKeyIsGone(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4*time.Second)
	quick := Config{Beat: time.Second, Look: 200 * time.Millisecond}
	puts := new(livenessPuts)
	a := r.start(t, hooks{cfg: quick, live: puts.over})
	r.awaitShares(t, []int{8}, a)

	puts.cut.Store(true)
	testwait.Eventually(t, "each claim to end once the liveness key went unproven", func() bool {
		return len(a.seen("lost", -1)) == native.FanoutSlices
	})
	last, _ := r.livenessWrite(t, a.ID())
	a.Process.mu.Lock()
	until := a.provenUntil
	a.Process.mu.Unlock()
	if until.After(last.Add(r.age - quick.Beat)) {
		t.Fatalf("claims stood until %s, less than one beat before the key written at %s ages", until, last)
	}
	var both sync.Map
	b := r.start(t, hooks{cfg: quick, taken: func(slice int) {
		if _, held := a.Claim(slice); held {
			both.Store(slice, true)
		}
	}})
	r.awaitShares(t, []int{8}, b)
	both.Range(func(slice, _ any) bool {
		t.Fatalf("slice %v was taken while its former owner still claimed it", slice)
		return false
	})
	for slice := range native.FanoutSlices {
		if lost := a.seen("lost", slice); len(lost) != 1 || lost[0].reason != LivenessUnproven {
			t.Fatalf("slice %d was reported lost as %+v, want once for %q", slice, lost, LivenessUnproven)
		}
	}

	puts.cut.Store(false)
	r.awaitShares(t, []int{4, 4}, a, b)
	if err := b.Release(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.awaitShares(t, []int{8}, a)
	puts.cut.Store(true)
	if err := r.live.DeleteWithin(testwait.Context(t), a.ID()); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "each claim to end once the leader answered the liveness key as gone", func() bool {
		return len(a.seen("lost", -1)) == 2*native.FanoutSlices
	})
	for slice := range native.FanoutSlices {
		if lost := a.seen("lost", slice); len(lost) != 2 || lost[1].reason != LivenessGone {
			t.Fatalf("slice %d was reported lost as %+v, want the second time for %q", slice, lost, LivenessGone)
		}
	}
}

func TestLiveAClaimStandsOnlyAtItsOwnRevision(t *testing.T) {
	r := newRig(t, longAge)
	ctx := testwait.Context(t)
	if _, err := Open(ctx, r.keys, nil, nil, Config{}); err == nil {
		t.Fatal("a liveness bucket that ages no key was accepted")
	}
	look := 100 * time.Millisecond
	answers := new(lostAnswers)
	answers.loseNext("owner.4")
	a := r.start(t, hooks{cfg: Config{Look: look}, keys: answers.over})
	if _, err := a.Renew(ctx, 0); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("a renewal without a claim answered %v", err)
	}
	r.awaitShares(t, []int{8}, a)
	var written []uint64
	for _, change := range r.history(t) {
		if change.slice == 4 {
			written = append(written, change.seq)
		}
	}
	if claim, _ := a.Claim(4); len(written) != 2 || claim.Revision != written[1] {
		t.Fatalf("slice 4 is claimed at %d after the owner writes %v, the first of them without an answer; want a second write and its revision", claim.Revision, written)
	}
	first, _ := a.Claim(0)
	renewed, err := a.Renew(ctx, 0)
	if claim, held := a.Claim(0); err != nil || renewed.Revision <= first.Revision || !held || claim != renewed {
		t.Fatalf("renewal of %+v answered %+v, %v and the claim is %+v", first, renewed, err, claim)
	}
	answers.loseNext("owner.0")
	if _, err := a.Renew(ctx, 0); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("an unanswered renewal answered %v", err)
	}
	if stands, err := a.Verify(ctx, 0); stands || err != nil {
		t.Fatalf("a claim stands (%v, %v) at a revision that an unanswered renewal replaced", stands, err)
	}
	testwait.Span(t, 5*look, "a renewal without an answer loses no claim at a later look")
	settled, err := a.Renew(ctx, 0)
	if err != nil || settled.Revision <= renewed.Revision {
		t.Fatalf("a renewal made again answered %+v, %v", settled, err)
	}
	if stands, err := a.Verify(ctx, 0); !stands || err != nil {
		t.Fatalf("the renewed claim does not stand: %v", err)
	}
	if lost := a.seen("lost", -1); len(lost) != 0 {
		t.Fatalf("a renewed claim was reported as lost: %+v", lost)
	}

	body, err := native.FanoutOwner{Process: "stranger"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.keys.PutWithin(ctx, "owner.1", body); err != nil {
		t.Fatal(err)
	}
	if stands, err := a.Verify(ctx, 1); stands || err != nil {
		t.Fatalf("a claim stands (%v, %v) over a key that names another process", stands, err)
	}
	if err := r.keys.DeleteWithin(ctx, "owner.2"); err != nil {
		t.Fatal(err)
	}
	a.Drop(3, NumberLowered)
	for slice, reason := range map[int]Reason{1: AnotherProcess, 2: NoOwner, 3: NumberLowered} {
		testwait.Eventually(t, "a lost slice of a dead owner to be claimed again", func() bool { return len(a.seen("taken", slice)) == 2 })
		if lost := a.seen("lost", slice); len(lost) != 1 || lost[0].reason != reason {
			t.Fatalf("slice %d was reported lost as %+v, want once for %q", slice, lost, reason)
		}
		if taken := a.seen("taken", slice); taken[1].claim.Revision <= taken[0].claim.Revision {
			t.Fatalf("slice %d was claimed again without a new write: %+v", slice, taken)
		}
	}
	r.awaitShares(t, []int{8}, a)
}

func TestLiveAClaimFromBeforeTheLivenessEndedDoesNotBegin(t *testing.T) {
	r := newRig(t, longAge)
	ctx := testwait.Context(t)
	if _, err := r.live.PutWithin(ctx, "third", nil); err != nil {
		t.Fatal(err)
	}
	look := 100 * time.Millisecond
	taker := &takes{}
	returned := make(chan struct{})
	a := r.start(t, hooks{cfg: Config{Look: look}, owners: func(p *process, keys Owners) Owners {
		taker.Owners = keys
		taker.take = func(ctx context.Context, slice int, id string, revision uint64) (state.Owner, state.Answer, error) {
			owner, answer, err := keys.TakeOwner(ctx, slice, id, revision)
			if slice != 0 || err != nil || answer.Outcome != state.Stored {
				return owner, answer, err
			}
			defer close(returned)
			p.gone()
			testwait.Eventually(t, "the next liveness write to be answered", func() bool {
				p.Process.mu.Lock()
				defer p.Process.mu.Unlock()
				return time.Now().Before(p.provenUntil)
			})
			if _, next, err := state.New(r.keys).TakeOwner(ctx, slice, "third", owner.Revision); err != nil || next.Outcome != state.Stored {
				t.Errorf("another process takes slice 0 after the liveness key was gone: %+v, %v", next, err)
			}
			return owner, answer, err
		}
		return taker
	}})
	testwait.Receive(t, "the late answer to the take of slice 0", returned)
	testwait.Span(t, 5*look, "a claim of a slice that another process took meanwhile does not begin at a later look")
	if taken := a.seen("taken", 0); len(taken) != 0 {
		t.Fatalf("slice 0 began under a claim from before the liveness key was gone: %+v", taken)
	}
}

func TestLiveALookThatReleasesAKeyWithoutAClaimGivesUpNoClaimedSlice(t *testing.T) {
	r := newRig(t, longAge)
	ctx := testwait.Context(t)
	if _, err := r.live.PutWithin(ctx, "third", nil); err != nil {
		t.Fatal(err)
	}
	look := 100 * time.Millisecond
	var a *process
	var drop, join atomic.Bool
	reads := &livenessReads{list: func(listed []string) []string {
		if join.Load() {
			return listed
		}
		if drop.Load() {
			a.Drop(3, NumberLowered)
			testwait.Eventually(t, "the claim on slice 3 to end", func() bool {
				a.Process.mu.Lock()
				defer a.Process.mu.Unlock()
				return a.claims[3] == nil
			})
			join.Store(true)
		}
		return slices.DeleteFunc(listed, func(id string) bool { return id == "third" })
	}}
	a = r.start(t, hooks{cfg: Config{Look: look}, live: reads.over})
	r.awaitShares(t, []int{8}, a)
	before := len(r.history(t))
	drop.Store(true)
	ends := func() []int {
		var ended []int
		for _, change := range r.history(t)[before:] {
			if change.kind == "end" {
				ended = append(ended, change.slice)
			}
		}
		return ended
	}
	testwait.Eventually(t, "the key of slice 3 to be given up", func() bool { return len(ends()) > 0 })
	testwait.Span(t, 5*look, "no further slice is given up while one has no owner")
	if ended := ends(); !slices.Equal(ended, []int{3}) {
		t.Fatalf("the owner keys of slices %v ended while slice 3 had no owner, want that of slice 3 alone", ended)
	}
}

func TestLiveAProcessThatCannotTakeASliceForAnotherCauseStaysAndSaysSo(t *testing.T) {
	quick := Config{Look: 100 * time.Millisecond, Idle: time.Second}
	errDamaged := errors.New("the key cannot be read")
	for name, damage := range map[string]func(keys Owners) Owners{
		"an owner key that cannot be read": func(keys Owners) Owners {
			return &takes{Owners: keys, read: func(ctx context.Context, slice int) (state.Owner, error) {
				if slice == 3 {
					return state.Owner{}, errDamaged
				}
				return keys.ReadOwner(ctx, slice)
			}}
		},
		"a take that the bucket refuses": func(keys Owners) Owners {
			return &takes{Owners: keys, take: func(ctx context.Context, slice int, id string, revision uint64) (state.Owner, state.Answer, error) {
				if slice == 3 {
					return state.Owner{}, state.Answer{Outcome: state.Refused}, nil
				}
				return keys.TakeOwner(ctx, slice, id, revision)
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, longAge)
			h := hooks{cfg: quick, owners: func(_ *process, keys Owners) Owners { return damage(keys) }}
			both := []*process{r.start(t, h), r.start(t, h)}
			alarm := func(p *process) []event { return p.seen("untaken", 3) }
			testwait.Eventually(t, "a process to tell of slice 3 or to end", func() bool {
				return slices.ContainsFunc(both, func(p *process) bool { return len(alarm(p))+len(p.seen("idle", -1)) > 0 })
			})
			testwait.Span(t, 2*quick.Idle, "a cause outside the process ends no process")
			held := 0
			for _, p := range both {
				held += len(p.held())
				if idle := p.seen("idle", -1); len(idle) != 0 {
					t.Fatalf("a process ended itself over %s: %+v", name, idle)
				}
				if told := alarm(p); len(told) > 1 || len(told) == 1 && told[0].cause == nil {
					t.Fatalf("%s was told as %+v, want once with its cause", name, told)
				}
			}
			if held != native.FanoutSlices-1 {
				t.Fatalf("the other slices have %d owners, want %d", held, native.FanoutSlices-1)
			}
		})
	}
}

func TestLiveAProcessWhoseTakesGetNoAnswerEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, longAge)
	quick := Config{Look: 100 * time.Millisecond, Beat: 500 * time.Millisecond, Idle: 2 * time.Second}
	a := r.start(t, hooks{cfg: quick, owners: func(_ *process, keys Owners) Owners {
		return &takes{Owners: keys, take: func(ctx context.Context, _ int, _ string, _ uint64) (state.Owner, state.Answer, error) {
			<-ctx.Done()
			return state.Owner{}, state.Answer{}, ctx.Err()
		}}
	}})
	testwait.Eventually(t, "the first process's liveness key", func() bool {
		keys, err := r.live.StoredKeys(testwait.Context(t), "*", 0)
		return err == nil && slices.Contains(keys, a.ID())
	})
	b := r.start(t, hooks{cfg: quick})
	select {
	case <-a.idle:
	case <-time.After(10 * quick.Idle):
		t.Fatalf("a process whose takes get no answer runs on %s after it started", 10*quick.Idle)
	}
	if _, marker := r.livenessWrite(t, a.ID()); !marker {
		t.Fatal("the process said that it ends before its liveness key was gone")
	}
	r.awaitShares(t, []int{8}, b)
	if idle := b.seen("idle", -1); len(idle) != 0 {
		t.Fatalf("the process that takes its slices ended too: %+v", idle)
	}
	if err := a.Release(testwait.Context(t)); err != nil {
		t.Fatalf("a clean stop after that: %v", err)
	}
}

func stop(t *testing.T, p *process, look time.Duration, limit int) (looks float64, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Duration(limit)*look)
	defer cancel()
	began := time.Now()
	err = p.Release(ctx)
	return time.Since(began).Seconds() / look.Seconds(), err
}

func TestLiveOneOfThreeThatStopsGivesItsSlicesBackOneAfterAnother(t *testing.T) {
	t.Parallel()
	r := newRig(t, longAge)
	a := r.start(t, hooks{cfg: Config{Look: 400 * time.Millisecond}})
	r.awaitShares(t, []int{8}, a)
	takers := hooks{cfg: Config{Look: time.Second}}
	b, c := r.start(t, takers), r.start(t, takers)
	r.awaitShares(t, []int{3, 3, 2}, a, b, c)
	mine, before := a.held(), len(r.history(t))
	if err := a.Release(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.awaitShares(t, []int{4, 4}, b, c)
	var given []int
	var waiting *change
	for _, change := range r.history(t)[before:] {
		switch {
		case change.kind == "end" && waiting != nil:
			t.Fatalf("slice %d was given back while slice %d, given back before it, had no owner", change.slice, waiting.slice)
		case change.kind == "end":
			given, waiting = append(given, change.slice), &change
		case change.kind == "owner" && waiting != nil && change.slice == waiting.slice:
			if waited := change.at.Sub(waiting.at); len(given) > 1 && waited > takers.cfg.Look/2 {
				t.Fatalf("slice %d waited %s for its next owner after the others had read who leaves, want about a quarter of a look (%s)", change.slice, waited, takers.cfg.Look/4)
			}
			waiting = nil
		}
	}
	slices.Sort(given)
	if !slices.Equal(given, mine) {
		t.Fatalf("the slices %v were given back, want %v of the process that stopped", given, mine)
	}
}

func TestLiveAStopGivesTheRestBackAtOnceWhereTurnsDoNotHelp(t *testing.T) {
	t.Parallel()
	r := newRig(t, longAge)
	look := 300 * time.Millisecond
	cfg := Config{Look: look}
	var stopping *process
	var dropped atomic.Bool
	mute := new(livenessPuts)
	for _, tc := range []struct {
		name        string
		stops, runs hooks
		limit       int
		from, to    float64
		err         error
	}{
		{"whose word gets no answer", hooks{cfg: Config{Beat: look, Look: look}, live: mute.over}, hooks{cfg: cfg}, 12, 1, 3, nil},
		{"beside one that does not read who leaves", hooks{cfg: cfg, owners: func(p *process, keys Owners) Owners {
			stopping = p
			return keys
		}, place: func(_ context.Context, slice int) error {
			if dropped.CompareAndSwap(false, true) {
				stopping.Drop(slice-1, NumberLowered)
			}
			return nil
		}}, hooks{cfg: cfg, live: (&livenessReads{wordless: true}).over}, 12, 3, 5, nil},
		{"with less time than its turns need", hooks{cfg: cfg}, hooks{cfg: cfg}, 3, 1, 3, nil},
		{"with places that stay open until its time ends", hooks{cfg: cfg, place: func(ctx context.Context, _ int) error {
			<-ctx.Done()
			return ctx.Err()
		}}, hooks{cfg: cfg}, 6, 5, 7, context.DeadlineExceeded},
	} {
		a, b := r.start(t, tc.stops), r.start(t, tc.runs)
		r.awaitShares(t, []int{4, 4}, a, b)
		taken := len(a.seen("taken", -1))
		mute.cut.Store(true)
		looks, err := stop(t, a, look, tc.limit)
		if !errors.Is(err, tc.err) || looks < tc.from || looks > tc.to {
			t.Fatalf("a stop %s ended with %v after %.1f looks, want %v after %v to %v", tc.name, err, looks, tc.err, tc.from, tc.to)
		}
		if again := a.seen("taken", -1)[taken:]; len(again) != 0 {
			t.Fatalf("a process that stops %s took a slice meanwhile: %+v", tc.name, again)
		}
		if _, marker := r.livenessWrite(t, a.ID()); !marker {
			t.Fatalf("a stop %s left its liveness key, so its slices wait for the key's age", tc.name)
		}
		r.awaitShares(t, []int{8}, b)
		if looks, err := stop(t, b, look, 12); err != nil || looks > 2 {
			t.Fatalf("a process that runs alone gave its slices back after %.1f looks with %v, want it at once", looks, err)
		}
	}

	both := []*process{r.start(t, hooks{cfg: cfg}), r.start(t, hooks{cfg: cfg})}
	r.awaitShares(t, []int{4, 4}, both...)
	before := len(r.history(t))
	ended := make(chan float64, len(both))
	for _, p := range both {
		go func() {
			looks, err := stop(t, p, look, 12)
			if err != nil {
				t.Errorf("one of two that stop together: %v", err)
			}
			ended <- looks
		}()
	}
	for range both {
		if looks := testwait.Receive(t, "two processes that stop together to end", ended); looks > 2 {
			t.Errorf("one of two that stop together ended after %.1f looks, want at most one look for the other's word", looks)
		}
	}
	given := slices.DeleteFunc(r.history(t)[before:], func(c change) bool { return c.kind != "end" })
	if len(given) != native.FanoutSlices {
		t.Errorf("two that stop together gave %d slices back, want %d", len(given), native.FanoutSlices)
	}
}

type takes struct {
	Owners
	read func(ctx context.Context, slice int) (state.Owner, error)
	take func(ctx context.Context, slice int, id string, revision uint64) (state.Owner, state.Answer, error)
}

func (k *takes) ReadOwner(ctx context.Context, slice int) (state.Owner, error) {
	if k.read == nil {
		return k.Owners.ReadOwner(ctx, slice)
	}
	return k.read(ctx, slice)
}

func (k *takes) TakeOwner(ctx context.Context, slice int, id string, revision uint64) (state.Owner, state.Answer, error) {
	if k.take == nil {
		return k.Owners.TakeOwner(ctx, slice, id, revision)
	}
	return k.take(ctx, slice, id, revision)
}
