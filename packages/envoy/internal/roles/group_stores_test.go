package roles

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var errSilent = errors.New("no leader")

type groupShelf struct {
	gone    bool
	silent  bool
	slow    time.Duration
	newest  uint64
	texts   []string
	dies    bool
	written int
}

const spoiled = "OK"

func (s *groupShelf) Read(ctx context.Context, _ string) ([]byte, uint64, error) {
	if s.slow > 0 {
		select {
		case <-time.After(s.slow):
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	switch {
	case s.gone:
		return nil, 0, fmt.Errorf("read: %w", ErrNoGroupStore)
	case s.silent:
		return nil, 0, errSilent
	case len(s.texts) == 0:
		return nil, 0, nil
	}
	for _, text := range slices.Backward(s.texts) {
		if text != spoiled {
			return []byte(text), s.newest, nil
		}
	}
	return nil, s.newest, fmt.Errorf("read: %w", bus.ErrNoGoodValue)
}

func (s *groupShelf) Write(_ context.Context, _ string, text []byte, read uint64) (bool, error) {
	switch {
	case s.gone:
		return false, ErrNoGroupStore
	case s.silent, s.dies:
		return false, errSilent
	case len(s.texts) == 0 && read != 0 || len(s.texts) > 0 && read != s.newest:
		return false, nil
	}
	s.puts(string(text))
	s.written++
	return true, nil
}

func (s *groupShelf) puts(text string) {
	s.newest++
	s.texts = append(s.texts, text)
	s.texts = s.texts[max(0, len(s.texts)-3):]
}

type shelves struct {
	*testing.T
	first, copied groupShelf
}

func (s *shelves) stores(seen *GroupMemory) GroupStores {
	return GroupStores{First: &s.first, Copy: &s.copied, Seen: seen, Now: time.Now}
}

func (s *shelves) text(g Group) string {
	s.Helper()
	text, err := EncodeGroup(bus.RoleGroupSmall, g)
	if err != nil {
		s.Fatal(err)
	}
	return string(text)
}

var (
	earlyNote = time.UnixMilli(1798387100000).UTC()
	lateNote  = time.UnixMilli(1798387200000).UTC()
)

func atListener(number uint64) Group {
	return Group{Side: GroupListener, Number: number, Roles: []string{"ACME.reviewer"}}
}

func atService(number uint64) Group {
	return Group{Side: GroupService, Number: number, Roles: []string{"ACME.reviewer"}}
}

func inMove(number uint64) Group {
	return Group{Side: GroupMoving, From: GroupListener, StartedAt: earlyNote, Number: number, Roles: []string{"ACME.reviewer"}}
}

func (g Group) with(change func(g *Group)) Group {
	change(&g)
	return g
}

func shown(g Group) string { return fmt.Sprintf("%+v", g) }

// Each row is what the two stores hold of a key, what a reader makes of it, and what both hold after one heal.
// A heal that leaves them different has the error of the row.
func TestWhichOfTheTwoRecordsCounts(t *testing.T) {
	const newer = `{"v":2,"side":"service"}`
	lost := func(at time.Time) func(g *Group) { return func(g *Group) { g.LeasesLostAt = at } }
	restored := func(at time.Time) func(g *Group) { return func(g *Group) { g.RestoredAt = at } }
	tester := roles("ACME.tester")
	type held struct {
		texts        []string
		gone, silent bool
	}
	s := &shelves{T: t}
	of := func(groups ...Group) held {
		var h held
		for _, g := range groups {
			h.texts = append(h.texts, s.text(g))
		}
		return h
	}
	none, gone, silent := held{}, held{gone: true}, held{silent: true}
	allSpoiled := held{texts: []string{spoiled, spoiled, spoiled}}
	for _, row := range []struct {
		what          string
		first, copied held
		want          Group
		err           error
		healed        Group
		stays         error
		lost          bool
	}{
		{what: "both hold one record", first: of(atService(3)), copied: of(atService(3)), want: atService(3), healed: atService(3)},
		{what: "the copy is new", first: of(atListener(0)), want: atListener(0), healed: atListener(0)},
		{what: "a writer died between the two", first: of(atService(4)), copied: of(atListener(3)), want: atService(4), healed: atService(4), lost: true},
		{what: "the first is older", first: of(atListener(3)), copied: of(atService(4)), want: atService(4), healed: atService(4), lost: true},
		{what: "the first is deleted", copied: of(atService(4)), want: atService(4), healed: atService(4), lost: true},
		{what: "the copy is deleted", first: of(atService(4)), want: atService(4), healed: atService(4), lost: true},
		{what: "the first is spoiled", first: allSpoiled, copied: of(atService(4)), want: atService(4), healed: atService(4), lost: true},
		{what: "the copy is spoiled", first: of(atService(4)), copied: allSpoiled, want: atService(4), healed: atService(4), lost: true},
		{what: "the first store is not there", first: gone, copied: of(atService(4)), want: atService(4), stays: ErrNoGroupStore},
		{what: "the second store is not there", first: of(atService(4)), copied: gone, want: atService(4), stays: ErrNoGroupStore},
		{what: "the first store is silent", first: silent, copied: of(atService(4)), want: atService(4), stays: errSilent},
		{what: "the second store is silent", first: of(atService(4)), copied: silent, want: atService(4), stays: errSilent},
		{what: "the first is of a later release", first: held{texts: []string{newer}}, copied: of(atListener(4)), err: ErrNewerGroup, stays: ErrNewerGroup},
		{what: "the copy is of a later release", first: of(atListener(4)), copied: held{texts: []string{newer}}, err: ErrNewerGroup, stays: ErrNewerGroup},
		{what: "a later loss with the lower number", first: of(atService(3).with(lost(lateNote))), copied: of(atService(4).with(lost(earlyNote))),
			want: atService(4).with(lost(lateNote)), healed: atService(5).with(lost(lateNote)), lost: true},
		{what: "a later restore with the lower number", first: of(atService(4)), copied: of(atService(3).with(restored(lateNote))),
			want: atService(4).with(restored(lateNote)), healed: atService(5).with(restored(lateNote)), lost: true},
		{what: "a loss that was noted twice under one number", first: of(atService(4).with(lost(earlyNote))), copied: of(atService(4).with(lost(lateNote))),
			want: atService(4).with(lost(lateNote)), healed: atService(5).with(lost(lateNote)), lost: true},
		{what: "two lists with one number", first: of(atListener(4).with(tester)), copied: of(atListener(4)),
			want: atListener(4).with(tester), healed: atListener(5).with(tester), lost: true},
		{what: "two sides with one number", first: of(atService(4)), copied: of(atListener(4)), err: ErrGroupsDiffer, stays: ErrGroupsDiffer},
		{what: "two moves with one number", first: of(inMove(4)), copied: of(inMove(4).with(func(g *Group) { g.StartedAt = lateNote })), err: ErrGroupsDiffer, stays: ErrGroupsDiffer},
		{what: "the release before moved the group", first: of(atService(0)), copied: of(atListener(4)), err: ErrGroupsDiffer, stays: ErrGroupsDiffer},
		{what: "the release before began a move", first: of(inMove(0)), copied: of(atListener(4)), err: ErrGroupsDiffer, stays: ErrGroupsDiffer},
		{what: "the release before noted a loss", first: of(atListener(0).with(lost(lateNote))), copied: of(atListener(4)),
			want: atListener(4).with(lost(lateNote)), healed: atListener(5).with(lost(lateNote)), lost: true},
		{what: "the first record of the installation is back", first: of(atListener(0)), copied: of(atService(4)), want: atService(4), healed: atService(4), lost: true},
		{what: "a record without a number has another list", first: of(atListener(0).with(tester)), copied: of(atListener(4)),
			want: atListener(4), healed: atListener(4), lost: true},
		{what: "a later list has the higher number", first: of(atListener(3)), copied: of(atListener(4).with(tester)),
			want: atListener(4).with(tester), healed: atListener(4).with(tester), lost: true},
		{what: "neither has a record", err: ErrNoGroup},
		{what: "both stores are not there", first: gone, copied: gone, err: ErrNoGroup},
		{what: "both are spoiled", first: allSpoiled, copied: allSpoiled, err: ErrNoGroup},
		{what: "the first is silent and the copy deleted", first: silent, copied: none, err: errSilent, stays: errSilent},
		{what: "the first is deleted and the copy silent", copied: silent, err: errSilent, stays: errSilent},
	} {
		t.Run(row.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &shelves{T: t}
				for shelf, h := range map[*groupShelf]held{&s.first: row.first, &s.copied: row.copied} {
					shelf.gone, shelf.silent = h.gone, h.silent
					for _, text := range h.texts {
						shelf.puts(text)
					}
				}
				want := row.want
				if row.err != nil {
					want = Group{Side: GroupMoving}
				}
				got, err := s.stores(nil).ReadGroup(t.Context(), bus.RoleGroupSmall)
				if !errors.Is(err, row.err) || (err == nil) != (row.err == nil) || shown(got.Group) != shown(want) || !got.AskedAt.Equal(time.Now()) {
					t.Errorf("it is read as %+v, %v, want %+v, %v", got, err, want, row.err)
				}
				before := fmt.Sprint(s.first.texts, s.copied.texts)
				lost, err := s.stores(nil).HealGroup(t.Context(), bus.RoleGroupSmall)
				if row.healed.Side == "" {
					if err == nil || !errors.Is(err, row.stays) && row.stays != nil {
						t.Errorf("the heal is over with %v, want %v", err, row.stays)
					}
					if after := fmt.Sprint(s.first.texts, s.copied.texts); after != before {
						t.Errorf("the heal wrote %s in place of %s", after, before)
					}
					return
				}
				if err != nil || lost != row.lost {
					t.Errorf("the heal says lost %t, %v, want %t", lost, err, row.lost)
				}
				for name, shelf := range map[string]*groupShelf{"first": &s.first, "second": &s.copied} {
					if text := shelf.texts[len(shelf.texts)-1]; text != s.text(row.healed) {
						t.Errorf("the %s store holds %s after the heal, want %s", name, text, s.text(row.healed))
					}
				}
				written := s.first.written + s.copied.written
				if _, err := s.stores(nil).HealGroup(t.Context(), bus.RoleGroupSmall); err != nil || s.first.written+s.copied.written != written {
					t.Errorf("a second heal wrote again (%v)", err)
				}
			})
		})
	}
}

func roles(names ...string) func(g *Group) { return func(g *Group) { g.Roles = names } }

func TestASlowStoreGetsASecondOnceTheOtherHasTheRecord(t *testing.T) {
	for _, row := range []struct {
		what          string
		first, copied groupShelf
		takes         time.Duration
	}{
		{"the first is slow", groupShelf{slow: time.Minute}, groupShelf{slow: 200 * time.Millisecond, texts: []string{"record"}}, 1200 * time.Millisecond},
		{"the second is slow", groupShelf{texts: []string{"record"}}, groupShelf{slow: time.Minute}, time.Second},
		{"the other one has no record", groupShelf{}, groupShelf{slow: 4 * time.Second, texts: []string{"record"}}, 4 * time.Second},
	} {
		t.Run(row.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &shelves{T: t, first: row.first, copied: row.copied}
				for _, shelf := range []*groupShelf{&s.first, &s.copied} {
					if shelf.texts != nil {
						shelf.texts = nil
						shelf.puts(s.text(atService(1)))
					}
				}
				began := time.Now()
				got, err := s.stores(nil).ReadGroup(t.Context(), bus.RoleGroupSmall)
				if took := time.Since(began); err != nil || took != row.takes || !got.AskedAt.Equal(began) {
					t.Errorf("the read of %s took %s: %+v, %v, want %s", began, took, got, err, row.takes)
				}
			})
		})
	}
}

func TestAWriteLandsInBothStores(t *testing.T) {
	flip := func(before Group, _ bool) (Group, error) {
		before.Side = GroupService
		return before, nil
	}
	for _, row := range []struct {
		what   string
		change func(s *shelves)
		err    error
		first  uint64
		copied uint64
	}{
		{"both are there", func(*shelves) {}, nil, 4, 4},
		{"the second store is not there", func(s *shelves) { s.copied.gone = true }, nil, 4, 3},
		{"the first store is not there", func(s *shelves) { s.first.gone = true }, nil, 3, 4},
		{"neither store is there", func(s *shelves) { s.first.gone, s.copied.gone = true, true }, ErrNoGroupStore, 3, 3},
		{"the first store is silent", func(s *shelves) { s.first.silent = true }, errSilent, 3, 3},
		{"the second store is silent", func(s *shelves) { s.copied.silent = true }, errSilent, 3, 3},
		{"the program dies between the two", func(s *shelves) { s.copied.dies = true }, errSilent, 4, 3},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := &shelves{T: t}
			s.first.puts(s.text(atListener(3)))
			s.copied.puts(s.text(atListener(3)))
			row.change(s)
			_, err := s.stores(nil).WriteGroup(t.Context(), bus.RoleGroupSmall, flip)
			if !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
				t.Errorf("Write = %v, want %v", err, row.err)
			}
			for shelf, want := range map[*groupShelf]uint64{&s.first: row.first, &s.copied: row.copied} {
				if got, _ := DecodeGroup(bus.RoleGroupSmall, []byte(shelf.texts[len(shelf.texts)-1])); got.Number != want || (got.Side == GroupService) != (want == 4) {
					t.Errorf("a store holds %+v, want number %d", got, want)
				}
			}
		})
	}
}

func TestTheFirstStoreDecidesBetweenTwoWriters(t *testing.T) {
	s := &shelves{T: t}
	s.first.puts(s.text(atListener(3)))
	s.copied.puts(s.text(atListener(3)))
	stores := s.stores(nil)
	_, err := stores.WriteGroup(t.Context(), bus.RoleGroupSmall, func(before Group, _ bool) (Group, error) {
		if _, err := stores.WriteGroup(t.Context(), bus.RoleGroupSmall, func(before Group, _ bool) (Group, error) { return before, nil }); err != nil {
			t.Fatal(err)
		}
		return before.with(func(g *Group) { g.Side = GroupService }), nil
	})
	if !errors.Is(err, ErrGroupChanged) {
		t.Errorf("the write that came second = %v, want %v", err, ErrGroupChanged)
	}
	if want := s.text(atListener(4)); s.first.texts[1] != want || s.copied.texts[1] != want {
		t.Errorf("the stores hold %s and %s, want %s", s.first.texts, s.copied.texts, want)
	}
}

func TestAnEarlierRecordOfAGroupIsFollowedOnlyWithALaterNote(t *testing.T) {
	noted := atService(9).with(func(g *Group) { g.LeasesLostAt, g.RestoredAt = earlyNote, earlyNote })
	earlier := func(change func(g *Group)) *Group {
		return new(noted.with(func(g *Group) { g.Number, g.Side = 8, GroupListener; change(g) }))
	}
	for _, row := range []struct {
		what  string
		group *Group
		want  error
	}{
		{"the same one", &noted, nil},
		{"a later one", new(atListener(10)), nil},
		{"an earlier one", earlier(func(*Group) {}), ErrOlderGroup},
		{"an earlier one with an earlier loss", earlier(func(g *Group) { g.LeasesLostAt = earlyNote.Add(-time.Minute) }), ErrOlderGroup},
		{"an earlier one with a later loss", earlier(func(g *Group) { g.LeasesLostAt = lateNote }), nil},
		{"an earlier one with a later restore", earlier(func(g *Group) { g.RestoredAt = lateNote }), nil},
		{"none", nil, ErrOlderGroup},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, memory := &shelves{T: t}, &GroupMemory{}
			hold := func(group *Group) {
				for _, shelf := range []*groupShelf{&s.first, &s.copied} {
					if shelf.texts = nil; group != nil {
						shelf.puts(s.text(*group))
					}
				}
			}
			hold(&noted)
			before := memory.of(bus.RoleGroupSmall)
			if _, err := s.stores(memory).ReadGroup(t.Context(), bus.RoleGroupSmall); err != nil {
				t.Fatal(err)
			}
			hold(row.group)
			got, err := s.stores(memory).ReadGroup(t.Context(), bus.RoleGroupSmall)
			if !errors.Is(err, row.want) || (err == nil) != (row.want == nil) || (got.Side == GroupMoving) != (err != nil) {
				t.Errorf("it is read as %+v, %v, want %v", got, err, row.want)
			}
			if row.want != nil && !strings.Contains(err.Error(), s.text(noted)) {
				t.Errorf("%q does not say what was read before", err)
			}
			if _, err := s.stores(memory).HealGroup(t.Context(), bus.RoleGroupSmall); !errors.Is(err, row.want) {
				t.Errorf("the heal says %v, want %v", err, row.want)
			}
			if row.group != nil {
				if err := memory.follow(bus.RoleGroupSmall, before, *row.group, true); err != nil {
					t.Errorf("a record that was asked for before the later one was read is judged as %v", err)
				}
			}
			if _, err := s.stores(new(GroupMemory)).ReadGroup(t.Context(), bus.RoleGroupSmall); (err == nil) != (row.group != nil) {
				t.Errorf("a new process reads it as %v", err)
			}
		})
	}
}

// One fault at a time, before the next heal, loses no write that was confirmed. A write that died between the
// stores may count or not.
func TestOneFaultAtATimeLosesNoRecord(t *testing.T) {
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 7))
		s, memory := &shelves{T: t}, &GroupMemory{}
		s.first.puts(s.text(atListener(0)))
		stores, confirmed := s.stores(memory), uint64(0)
		var log []string
		for range 12 {
			if _, err := stores.HealGroup(t.Context(), bus.RoleGroupSmall); err != nil {
				t.Fatalf("seed %d: %v, then the heal = %v", seed, log, err)
			}
			shelf := []*groupShelf{&s.first, &s.copied}[rng.IntN(2)]
			which := map[*groupShelf]string{&s.first: "first", &s.copied: "second"}[shelf]
			var fault string
			switch rng.IntN(6) {
			case 0:
				fault, shelf.texts = "deleted", nil
			case 1:
				fault = "spoiled"
				shelf.puts(spoiled)
			case 2:
				fault, shelf.gone = "gone", true
			case 3:
				fault, shelf.silent = "silent", true
			case 4:
				if len(shelf.texts) > 1 {
					fault, shelf.texts = "older", shelf.texts[:len(shelf.texts)-1]
				}
			case 5:
				fault, s.copied.dies = "dies between", true
			}
			log = append(log, which+" "+fault)
			next, err := stores.WriteGroup(t.Context(), bus.RoleGroupSmall, func(before Group, _ bool) (Group, error) { return before, nil })
			if err == nil {
				confirmed = next.Number
			}
			got, err := stores.ReadGroup(t.Context(), bus.RoleGroupSmall)
			if err != nil || got.Number < confirmed || got.Number > confirmed+1 {
				t.Fatalf("seed %d: %v, then the record is %+v, %v, and %d was confirmed", seed, log, got, err, confirmed)
			}
			confirmed = got.Number
			if shelf.gone && rng.IntN(2) == 0 {
				shelf.texts = nil
			}
			shelf.gone, shelf.silent, s.copied.dies = false, false, false
		}
	}
}
