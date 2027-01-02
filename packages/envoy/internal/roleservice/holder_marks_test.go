package roleservice_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const holderKey = "ACME.reviewer"

type storeCalls struct {
	mu    sync.Mutex
	names []string
	then  func(call storetest.Call, do func() error) error
}

func (c *storeCalls) hook(_ context.Context, call storetest.Call, do func() error) error {
	c.mu.Lock()
	c.names = append(c.names, call.Name)
	then := c.then
	c.mu.Unlock()
	if then != nil {
		return then(call, do)
	}
	return do()
}

func (c *storeCalls) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.names)
}

func (c *storeCalls) count(name string) int {
	n := 0
	for _, called := range c.list() {
		if called == name {
			n++
		}
	}
	return n
}

func claimOn(s *passScene, e *roleservice.Engine, session, mode string) native.RoleClaimAnswer {
	s.world.Seen(session, "p")
	by := agent(session)
	by.Context = strings.Repeat("c", 64)
	return e.Claim(s.Context(), by, native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: mode})
}

func sessionHolding(t *testing.T, world *storetest.World) string {
	t.Helper()
	held := record(t, &world.Leases, holderKey)
	if !held.Found {
		return ""
	}
	lease, err := rolelease.DecodeLease(acme("reviewer"), held.Value)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Holder == nil {
		return ""
	}
	return lease.Holder.Session
}

func marksSince(world *storetest.World, n int) []storetest.StoredHolderMark {
	return world.HolderMarks()[n:]
}

func moves(marks []storetest.StoredHolderMark) string {
	var all []string
	for _, mark := range marks {
		all = append(all, fmt.Sprintf("%s>%s", mark.Previous, mark.Next))
	}
	return strings.Join(all, " ")
}

type holderChange struct {
	what    string
	prepare func(s *passScene) uint64
	act     func(s *passScene, e *roleservice.Engine, epoch uint64) string
	want    string
	write   string
	move    string
}

func holderChanges() []holderChange {
	claimed := func(s *passScene) uint64 { return s.claims("reviewer", sessionA, native.RoleClaimModeSoft) }
	return []holderChange{
		{"a claim of a free role", func(*passScene) uint64 { return 0 }, func(s *passScene, e *roleservice.Engine, _ uint64) string {
			return claimOn(s, e, sessionA, native.RoleClaimModeSoft).Result
		}, native.RoleClaimResultHeld, "Leases.Write", ">" + sessionA},
		{"a takeover", claimed, func(s *passScene, e *roleservice.Engine, _ uint64) string {
			return claimOn(s, e, sessionB, native.RoleClaimModeHard).Result
		}, native.RoleClaimResultHeld, "Leases.Write", sessionA + ">" + sessionB},
		{"a release", claimed, func(s *passScene, e *roleservice.Engine, epoch uint64) string {
			ask := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease, HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: epoch}}
			return e.Release(s.Context(), agent(sessionA), ask).Result
		}, native.RoleEndResultDone, "Leases.Write", sessionA + ">"},
		{"the end of a lease whose holder went 30 days ago", func(s *passScene) uint64 {
			epoch := claimed(s)
			s.world.Gone(sessionA, "p")
			s.world.Pass(2 * time.Minute)
			s.pass()
			s.world.Pass(30 * day)
			return epoch
		}, func(s *passScene, e *roleservice.Engine, _ uint64) string {
			return fmt.Sprint(e.Pass(s.Context()))
		}, "<nil>", "Leases.Delete", sessionA + ">"},
	}
}

// The mark of the change comes before the write of the lease, so a listener that reads the last mark
// before it asks who holds the role never sends to a holder that the write then replaces unmarked.
func TestEachChangeOfTheHolderIsMarkedBeforeTheLease(t *testing.T) {
	for _, row := range holderChanges() {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			epoch := row.prepare(s)
			before := len(s.world.HolderMarks())
			calls := &storeCalls{}
			got := row.act(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), epoch)
			marks, names := marksSince(s.world, before), calls.list()
			mark, write := slices.Index(names, "Holders.Write"), slices.Index(names, row.write)
			if got != row.want || moves(marks) != row.move || calls.count("Holders.Write") != 1 || mark < 0 || write < mark {
				t.Fatalf("the act = %s with the marks %q, and the calls %v; want %s, %q, and one mark before %s", got, moves(marks), names, row.want, row.move, row.write)
			}
			if bound := marks[0].GiveUpAt.Sub(marks[0].At); !marks[0].At.Equal(s.world.Now()) || bound != 15*time.Second {
				t.Errorf("the mark is at %v and gives up %v later, want now and 15 seconds", marks[0].At, bound)
			}
			if last, holder := s.world.LastHolderMark(holderKey), sessionHolding(t, s.world); last.Next != holder {
				t.Errorf("the last mark names %q, and %q holds the role", last.Next, holder)
			}
		})
	}
}

// A change that is not marked is not made, and the act answers as for a store that fails.
func TestAChangeWhoseMarkFailsLeavesTheLease(t *testing.T) {
	for _, row := range holderChanges()[:3] {
		for _, refused := range []string{"Holders.Last", "Holders.Write"} {
			t.Run(row.what+", "+refused, func(t *testing.T) {
				s := newPassScene(t)
				epoch := row.prepare(s)
				before, lease := len(s.world.HolderMarks()), record(t, &s.world.Leases, holderKey)
				calls := &storeCalls{then: func(call storetest.Call, do func() error) error {
					if call.Name == refused {
						return errors.New("the store refuses")
					}
					return do()
				}}
				got := row.act(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), epoch)
				after := record(t, &s.world.Leases, holderKey)
				if got != "unavailable" || after.Revision != lease.Revision || calls.count(row.write) != 0 || len(marksSince(s.world, before)) != 0 {
					t.Errorf("the act = %s, the lease moved from %d to %d, and the calls are %v; want unavailable and no write", got, lease.Revision, after.Revision, calls.list())
				}
			})
		}
	}
}

// A renewal and every other write that keeps the holder's session reads and writes no mark.
func TestAWriteThatKeepsTheHolderIsNotMarked(t *testing.T) {
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
		act     func(s *passScene, e *roleservice.Engine) string
		want    string
	}{
		{"the holder's claim with another context", func(*passScene) {}, func(s *passScene, e *roleservice.Engine) string {
			by := agent(sessionA)
			by.Context = strings.Repeat("d", 64)
			return e.Claim(s.Context(), by, native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}).Result
		}, native.RoleClaimResultHeld},
		{"the gap of a message that ended", func(s *passScene) {
			s.stores("reviewer", "m1")
			s.world.Pass(72 * time.Hour)
		}, func(s *passScene, e *roleservice.Engine) string { return fmt.Sprint(e.Pass(s.Context())) }, "<nil>"},
		{"the time at which the holder went", func(s *passScene) {
			s.world.Gone(sessionA, "p")
			s.world.Pass(2 * time.Minute)
		}, func(s *passScene, e *roleservice.Engine) string { return fmt.Sprint(e.Pass(s.Context())) }, "<nil>"},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
			row.prepare(s)
			before, lease := len(s.world.HolderMarks()), record(t, &s.world.Leases, holderKey)
			calls := &storeCalls{}
			got := row.act(s, s.on(storetest.Around(s.world.Stores(), calls.hook)))
			after := record(t, &s.world.Leases, holderKey)
			if got != row.want || after.Revision == lease.Revision || sessionHolding(t, s.world) != sessionA {
				t.Fatalf("the act = %s and moves the lease from %d to %d, want %s and a write that keeps %s", got, lease.Revision, after.Revision, row.want, sessionA)
			}
			if marks := marksSince(s.world, before); calls.count("Holders.Write") != 0 || len(marks) != 0 {
				t.Errorf("the write of the same holder writes the marks %q with the calls %v, want none", moves(marks), calls.list())
			}
		})
	}
}

// Another change was marked after the fence that the writer read, so it reads the lease and the fence
// again and sends no write on what it read before.
func TestAMarkThatComesAfterAnotherIsTriedAgain(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
	before := len(s.world.HolderMarks())
	other := sync.OnceFunc(func() { s.claims("reviewer", "ses_c", native.RoleClaimModeHard) })
	calls := &storeCalls{then: func(call storetest.Call, do func() error) error {
		if call.Name == "Holders.Write" {
			other()
		}
		return do()
	}}
	got := claimOn(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), sessionB, native.RoleClaimModeHard)
	names := calls.list()
	first := slices.Index(names, "Holders.Write")
	second := first + 1 + slices.Index(names[first+1:], "Holders.Write")
	if got.Result != native.RoleClaimResultHeld || second <= first || slices.Contains(names[:second], "Leases.Write") || calls.count("Leases.Write") != 1 {
		t.Errorf("the claim = %+v with the calls %v, want held, and no write of the lease before its second mark", got, names)
	}
	if marks := moves(marksSince(s.world, before)); marks != sessionA+">ses_c ses_c>"+sessionB || sessionHolding(t, s.world) != sessionB {
		t.Errorf("the marks are %q and %s holds the role, want %q and %s", marks, sessionHolding(t, s.world), sessionA+">ses_c ses_c>"+sessionB, sessionB)
	}
}

// The write of the lease lost to one that kept the holder, so the writer marks the holder that stays.
func TestAWriteThatLostMarksTheHolderThatStays(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
	before := len(s.world.HolderMarks())
	var lost bool
	calls := &storeCalls{}
	calls.then = func(call storetest.Call, do func() error) error {
		switch {
		case call.Name == "Leases.Write" && !lost:
			lost = true
			put(t, &s.world.Leases, holderKey, string(record(t, &s.world.Leases, holderKey).Value))
		case call.Name == "Holders.Last" && lost:
			return errors.New("the store refuses")
		}
		return do()
	}
	got := claimOn(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), sessionB, native.RoleClaimModeHard)
	last := s.world.LastHolderMark(holderKey)
	if marks := moves(marksSince(s.world, before)); got.Result != native.RoleClaimResultUnavailable || marks != sessionA+">"+sessionB+" "+sessionB+">"+sessionA {
		t.Errorf("the claim = %+v with the marks %q, want unavailable and %q", got, marks, sessionA+">"+sessionB+" "+sessionB+">"+sessionA)
	}
	if holder := sessionHolding(t, s.world); last.Next != holder || holder != sessionA {
		t.Errorf("the last mark names %q, and %q holds the role; want %s for both", last.Next, holder, sessionA)
	}
}

// The writer sends no write of the lease once the time of its mark is 5 seconds old, and marks the holder
// that stays.
func TestNoLeaseWriteIsSentAfterItsBound(t *testing.T) {
	for _, row := range []struct {
		wait   time.Duration
		want   string
		holder string
		moves  string
	}{
		{5*time.Second - 1, native.RoleClaimResultHeld, sessionB, sessionA + ">" + sessionB},
		{5 * time.Second, native.RoleClaimResultUnavailable, sessionA, sessionA + ">" + sessionB + " " + sessionB + ">" + sessionA},
	} {
		t.Run(row.wait.String(), func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
			before := len(s.world.HolderMarks())
			calls := &storeCalls{then: func(call storetest.Call, do func() error) error {
				err := do()
				if call.Name == "Holders.Write" {
					s.world.Pass(row.wait)
				}
				return err
			}}
			got := claimOn(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), sessionB, native.RoleClaimModeHard)
			sent := calls.count("Leases.Write") > 0
			if marks := moves(marksSince(s.world, before)); got.Result != row.want || sent != (row.holder == sessionB) || sessionHolding(t, s.world) != row.holder || marks != row.moves {
				t.Errorf("the claim = %s, the lease write is sent: %t, %s holds the role, and the marks are %q; want %s, %t, %s, and %q",
					got.Result, sent, sessionHolding(t, s.world), marks, row.want, row.holder == sessionB, row.holder, row.moves)
			}
		})
	}
}

// The writer of a mark died before its write of the lease. The minute pass marks the holder that stays
// once the writer has given up, and not before.
func TestThePassMarksTheHolderOnceTheWriterHasGivenUp(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
	calls := &storeCalls{then: func(call storetest.Call, do func() error) error {
		if call.Name == "Leases.Write" {
			return errors.New("the service dies")
		}
		return do()
	}}
	if got := claimOn(s, s.on(storetest.Around(s.world.Stores(), calls.hook)), sessionB, native.RoleClaimModeHard); got.Result != native.RoleClaimResultUnavailable {
		t.Fatalf("the claim of the service that dies = %+v, want unavailable", got)
	}
	marked := s.world.LastHolderMark(holderKey)
	s.world.Pass(15 * time.Second)
	s.pass()
	within := s.world.LastHolderMark(holderKey)
	s.world.Pass(1)
	s.pass()
	after := s.world.LastHolderMark(holderKey)
	if marked.Next != sessionB || within != marked {
		t.Errorf("until the writer gives up the last mark is %+v, then %+v; want the writer's, naming %s", marked, within, sessionB)
	}
	if after.Sequence <= marked.Sequence || after.Next != sessionA || !after.GiveUpAt.Equal(s.world.Now()) || sessionHolding(t, s.world) != sessionA {
		t.Errorf("after the writer gave up the last mark is %+v, want a newer one naming %s", after, sessionA)
	}
}

type aftersOf struct {
	roleservice.HolderMarks
	mu     sync.Mutex
	afters []uint64
	before func()
}

func (a *aftersOf) Write(ctx context.Context, move roleservice.HolderMove, after uint64) (uint64, error) {
	a.mu.Lock()
	a.afters = append(a.afters, after)
	before := a.before
	a.mu.Unlock()
	if before != nil {
		before()
	}
	return a.HolderMarks.Write(ctx, move, after)
}

// The first change of a role expects no mark. Where another first mark lands before it, it is refused and
// the writer tries again after that one.
func TestTheFirstMarkExpectsNone(t *testing.T) {
	for _, row := range []struct {
		what   string
		other  bool
		afters []uint64
		moves  string
	}{
		{"alone", false, []uint64{0}, ">" + sessionA},
		{"after another first mark", true, []uint64{0, 1}, ">ses_c >" + sessionA},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			stores := s.world.Stores()
			marks := &aftersOf{HolderMarks: stores.Holders}
			if row.other {
				marks.before = sync.OnceFunc(func() {
					if _, err := s.world.Stores().Holders.Write(s.Context(), roleservice.HolderMove{Role: holderKey, Next: "ses_c"}, 0); err != nil {
						t.Fatal(err)
					}
				})
			}
			stores.Holders = marks
			got := claimOn(s, s.on(stores), sessionA, native.RoleClaimModeSoft)
			if got.Result != native.RoleClaimResultHeld || !slices.Equal(marks.afters, row.afters) || moves(s.world.HolderMarks()) != row.moves {
				t.Errorf("the claim = %s after the marks %v, and the marks are %q; want held, %v and %q", got.Result, marks.afters, moves(s.world.HolderMarks()), row.afters, row.moves)
			}
		})
	}
}
