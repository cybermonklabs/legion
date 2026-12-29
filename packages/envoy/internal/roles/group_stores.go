package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var (
	// ErrNoGroupStore says that one of the two stores of the groups' records is not there.
	ErrNoGroupStore = errors.New("a store of the groups' records is not there")
	// ErrNewerGroup says that a store holds a record that this release cannot decode. It can be a later one
	// than the other store's, so nobody follows either.
	ErrNewerGroup = errors.New("a store holds a record of a group that this release cannot decode")
	// ErrGroupsDiffer says that the two stores name different sides or moves of a group, and nobody knows
	// which one is later: both have one number, or a release before the second store took the group from the
	// listener in the first one, without a number.
	ErrGroupsDiffer = errors.New("the two stores name different sides or moves of a group, and no number says which is later")
	// ErrNoGroup says that no store has a record of the group.
	ErrNoGroup = errors.New("no store has a record of the group")
	// ErrGroupChanged says that another writer was faster.
	ErrGroupChanged = errors.New("another write of the group's record came first")

	errSlowStore = errors.New("this store has not answered while the other one has")
)

const (
	slowStore  = time.Second
	raiseTries = 3
)

// GroupStore is one of the two stores that hold the record of each group.
//
// Read asks its leader for the last good text under key, nil for none, and for the revision of the newest value
// there, which the next write names. The error is ErrNoGroupStore if there is no such store, and
// bus.ErrNoGoodValue if every value there is spoiled: the revision counts then too. A text without a version is
// spoiled. Write lands only if the key is still at the revision that a read gave.
type GroupStore interface {
	Read(ctx context.Context, key string) (text []byte, revision uint64, err error)
	Write(ctx context.Context, key string, text []byte, read uint64) (landed bool, err error)
}

// GroupStores are bus.RoleGroupsBucket and bus.RoleGroupsCopyBucket. Each group's record lies in both, so that
// the loss of one stops no role. Seen is what this process has read, nil for a program that starts, does one
// thing and ends. Now is the clock of AskedAt.
type GroupStores struct {
	First, Copy GroupStore
	Seen        *GroupMemory
	Now         func() time.Time
}

// GroupRead is what both stores say of one group. AskedAt is taken before the first request goes out, and a
// caller may go by the answer for ten seconds after it.
type GroupRead struct {
	Group
	AskedAt time.Time
}

type groupValue struct {
	group    Group
	found    bool
	revision uint64
	err      error
}

func (v groupValue) unread() error {
	if errors.Is(v.err, ErrNoGroupStore) || errors.Is(v.err, bus.ErrNoGoodValue) {
		return nil
	}
	return v.err
}

func readGroup(ctx context.Context, store GroupStore, key string) groupValue {
	text, revision, err := store.Read(ctx, key)
	v := groupValue{revision: revision, err: err}
	if err == nil && text != nil {
		if v.group, v.err = DecodeGroup(key, text); v.err != nil {
			v.err = fmt.Errorf("%w: %w", ErrNewerGroup, v.err)
		}
		v.found = v.err == nil
	}
	return v
}

func (s GroupStores) both(ctx context.Context, key string, patience time.Duration) (first, second groupValue) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	firsts, seconds := make(chan groupValue, 1), make(chan groupValue, 1)
	go func() { firsts <- readGroup(ctx, s.First, key) }()
	go func() { seconds <- readGroup(ctx, s.Copy, key) }()
	other := func(found bool, answer <-chan groupValue) groupValue {
		if !found || patience == 0 {
			return <-answer
		}
		slow := time.NewTimer(patience)
		defer slow.Stop()
		select {
		case v := <-answer:
			return v
		case <-slow.C:
			return groupValue{err: errSlowStore}
		}
	}
	select {
	case first = <-firsts:
		second = other(first.found, seconds)
	case second = <-seconds:
		first = other(second.found, firsts)
	}
	return first, second
}

func join(first, second groupValue) (group Group, found bool, err error) {
	for _, v := range []groupValue{first, second} {
		if errors.Is(v.err, ErrNewerGroup) {
			return Group{}, false, v.err
		}
	}
	switch {
	case first.found && second.found:
		later, earlier := first.group, second.group
		if earlier.Number > later.Number {
			later, earlier = earlier, later
		}
		if undecided := later.Number == earlier.Number || first.group.leftAlone(second.group); undecided && !later.serves(earlier) {
			return Group{}, false, fmt.Errorf("%w: %s and %s", ErrGroupsDiffer, first.group.Side, second.group.Side)
		}
		later.LeasesLostAt = latest(later.LeasesLostAt, earlier.LeasesLostAt)
		later.RestoredAt = latest(later.RestoredAt, earlier.RestoredAt)
		return later, true, nil
	case first.found:
		return first.group, true, nil
	case second.found:
		return second.group, true, nil
	}
	return Group{}, false, errors.Join(first.unread(), second.unread())
}

func (g Group) leftAlone(copied Group) bool {
	return g.Number == 0 && copied.Side == GroupListener && copied.StartedAt.IsZero()
}

func (g Group) serves(other Group) bool {
	return g.Side == other.Side && g.From == other.From && g.StartedAt.Equal(other.StartedAt)
}

func (g Group) equal(other Group) bool {
	return g.Number == other.Number && g.serves(other) && slices.Equal(g.Roles, other.Roles) && g.LeasesLostAt.Equal(other.LeasesLostAt) && g.RestoredAt.Equal(other.RestoredAt)
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ReadGroup is the record under key that counts. It asks the leaders of both stores and writes nothing. Of two
// it is the one with the higher number, with the later one of each time that they note: a loss or a restore
// counts also if only the other store has it. If one store is not there, has no record, holds only spoiled values
// or gives no answer, the other one alone counts. The slower one gets a second once the other has given a record.
//
// A record without a number is earlier than one with a number. A release before the second store writes none, so
// where the second store says that a listener serves the group and such a record says otherwise, neither counts.
//
// An error says that nobody may follow what is there: ErrGroupsDiffer, ErrNewerGroup, ErrOlderGroup if this
// process has read a later record, ErrNoGroup, or that no store answers. The group counts as GroupMoving then, and
// the answer says so too.
func (s GroupStores) ReadGroup(ctx context.Context, key string) (GroupRead, error) {
	asked, seen := s.Now(), s.Seen.of(key)
	group, found, err := join(s.both(ctx, key, slowStore))
	if err = s.judge(key, seen, group, found, err); err != nil {
		return GroupRead{Group: Group{Side: GroupMoving}, AskedAt: asked}, err
	}
	return GroupRead{Group: group, AskedAt: asked}, nil
}

func (s GroupStores) judge(key string, seen *Group, group Group, found bool, err error) error {
	if err == nil {
		err = s.Seen.follow(key, seen, group, found)
	}
	if err == nil && !found {
		err = fmt.Errorf("%s: %w", key, ErrNoGroup)
	}
	return err
}

// WriteGroup puts what change makes of the record that counts into both stores, and returns it. Its number is one
// above the present record's and the one that change gives.
// The write into the first store decides between two writers, and the one that loses gets ErrGroupChanged. What
// the record says holds from the return on: until then a reader can go by the one before. If one of the two
// stores is not there, the other alone decides and is enough. If one gives no answer, nothing is written.
func (s GroupStores) WriteGroup(ctx context.Context, key string, change func(before Group, found bool) (Group, error)) (Group, error) {
	first, second := s.both(ctx, key, 0)
	if err := errors.Join(first.unread(), second.unread()); err != nil {
		return Group{}, err
	}
	before, found, err := join(first, second)
	if err != nil {
		return Group{}, err
	}
	next, err := change(before, found)
	if err != nil {
		return Group{}, err
	}
	next.Number = max(before.Number, next.Number) + 1
	text, err := EncodeGroup(key, next)
	if err != nil {
		return Group{}, err
	}
	if next, err = DecodeGroup(key, text); err != nil {
		return Group{}, err
	}
	return next, s.put(ctx, key, next, text, first, second)
}

func (s GroupStores) put(ctx context.Context, key string, next Group, text []byte, first, second groupValue) error {
	decides, read, rest := s.First, first, s.Copy
	if errors.Is(first.err, ErrNoGroupStore) {
		decides, read, rest = s.Copy, second, nil
	} else if errors.Is(second.err, ErrNoGroupStore) {
		rest = nil
	}
	landed, err := decides.Write(ctx, key, text, read.revision)
	if err == nil && !landed {
		err = ErrGroupChanged
	}
	if err != nil || rest == nil {
		return err
	}
	return raise(ctx, rest, key, second, next, text)
}

func raise(ctx context.Context, store GroupStore, key string, there groupValue, next Group, text []byte) error {
	for range raiseTries {
		switch {
		case there.err != nil && !errors.Is(there.err, bus.ErrNoGoodValue):
			return there.err
		case there.found && there.group.Number == next.Number && !there.group.equal(next):
			return ErrGroupsDiffer
		case there.found && there.group.Number >= next.Number:
			return nil
		}
		if landed, err := store.Write(ctx, key, text, there.revision); err != nil || landed {
			return err
		}
		there = readGroup(ctx, store, key)
	}
	return ErrGroupChanged
}

// HealGroup writes the record that counts into each store that has an earlier one or none, and says whether one had
// lost it. Where the other store notes a later time, the record gets the next number. It is an error if the two
// stores do not hold one record after it.
func (s GroupStores) HealGroup(ctx context.Context, key string) (lost bool, err error) {
	seen := s.Seen.of(key)
	first, second := s.both(ctx, key, 0)
	if err := errors.Join(first.unread(), second.unread()); err != nil {
		return false, err
	}
	group, found, err := join(first, second)
	if err := s.judge(key, seen, group, found, err); err != nil {
		return false, err
	}
	if first.found && second.found && first.group.Number == second.group.Number && !first.group.equal(second.group) ||
		!first.is(group) && !second.is(group) {
		group.Number++
	}
	text, err := EncodeGroup(key, group)
	if err != nil {
		return false, err
	}
	var failed []error
	for _, at := range []struct {
		store GroupStore
		there groupValue
	}{{s.First, first}, {s.Copy, second}} {
		if at.there.is(group) {
			continue
		}
		lost = lost || at.there.found || at.there.err != nil || group.Number > 0
		failed = append(failed, raise(ctx, at.store, key, at.there, group, text))
	}
	return lost, errors.Join(failed...)
}

func (v groupValue) is(group Group) bool { return v.found && v.group.equal(group) }
