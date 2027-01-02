package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrGroupExists is the error of CreateGroup where one of the two stores has something under the key.
var ErrGroupExists = errors.New("the group has a record already")

// GroupCopy is what became of the write into the second store of the groups' records.
type GroupCopy uint8

const (
	CopyWritten GroupCopy = iota
	CopyMissing
	// CopyBehind is a second store that exists and did not take the write.
	CopyBehind
)

// GroupWrite is a record that counts from now on, since the first store took it. The next minute pass of a role
// service brings a second store that does not hold it up to the first. CopyError says why CopyBehind did not take
// the write.
//
// LeftOut are the void copies for which the place of the record has no room (roles.GroupVoidMax). On the side of the
// listeners each of these messages counts as unread again, so its holder can get it a second time.
//
// ListUncompared says that no record of the small group counted, so ChangeGroup could not compare the list with the
// one from before. A role that changes groups by it can lose mail that nobody read. OtherListFrom is the time from
// which another list does no harm by the places that are left, and zero where none of them is that young.
type GroupWrite struct {
	Record         roles.Group
	Copy           GroupCopy
	CopyError      error
	LeftOut        []string
	ListUncompared bool
	OtherListFrom  time.Time
}

// GroupChange is what ChangeGroup changes. Each field without a value stays as it is, so a list of roles that is
// empty and not nil takes every role out of the small group. Of each time the latest counts, so an earlier one than a
// store has changes nothing.
//
// Number is a higher number than the record gets by itself. It is for a process that has read a record with a number
// that no store has any more and that the time has not reached.
type GroupChange struct {
	Side         roles.GroupSide
	Roles        []string
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Number       uint64
}

// CreateGroup writes the first record of a group, under bus.RoleGroupSmall or bus.RoleGroupRest. It writes nothing
// and answers ErrGroupExists if either store has something under the key, also if that is no record: where the
// first store alone was lost, the record of the second one counts.
//
// CreateGroup, ChangeGroup and ReplaceGroup are the only ways to write a group's record outside a move. They set
// the number themselves: the time in seconds since 1970, or one more than the highest number that either store
// has, if that is higher. They write nothing if the clock of the caller and that of the store differ by more than ten seconds, if the
// first store gives no answer, if a store could lose a record by its settings, if a server lists a record that it
// does not return, or if a later release wrote one. They need the rights to ask STREAM.INFO and STREAM.MSG.GET of
// both streams and to publish the key in both. They also answer an error where the first store took the record and
// another writer was first in the second one with a record that is not the same: theirs does not count then. After
// that error and any other one the record may be written, and the same call can be made again. That the first store still waits for its first records
// (topology.RoleGroupKeysMetadataKey) stops none of them.
func CreateGroup(ctx context.Context, conn *nats.Conn, key string, record roles.Group) (GroupWrite, error) {
	return groupWriter{conn, time.Now}.create(ctx, key, record)
}

// ChangeGroup changes the record of a group on a stack that runs. It moves no role, since it carries no unread mail
// and holds back no late write: it refuses another side than the record has, and another list of roles unless the
// records of both groups name one side and no move is unfinished. It also refuses another list while the places of
// the two groups differ and the later one is younger than rolelease.CopyAge, since a role that changes groups gets the
// place of its new group, which could cover a message that nobody read.
//
// It refuses a GroupChange.Number below the one that the record gets without it.
//
// Where no record counts (roles.JoinGroup), it writes a whole one if change names the side, and for the small group the
// roles too. That one keeps the place (rolelease.Place) of the highest record that it read, and of two such records
// what rolelease.Place.Lower gives, as far as a record has room (GroupWrite.LeftOut): without it a holder would get
// each message again that a move has carried over. It refuses to write one where the second store gives no answer, and
// where one of two records comes from a move: the next start of the program that moves the group repairs that one.
func ChangeGroup(ctx context.Context, conn *nats.Conn, key string, change GroupChange) (GroupWrite, error) {
	return groupWriter{conn, time.Now}.change(ctx, key, change)
}

// ReplaceGroup writes a whole record over whatever the stores have: a spoiled one, two that disagree, or one of a
// move that was cut off. It keeps nothing of them. It is for a time when no role service, no listener and no mover
// writes, since it holds back no late write of the other side.
func ReplaceGroup(ctx context.Context, conn *nats.Conn, key string, record roles.Group) (GroupWrite, error) {
	return groupWriter{conn, time.Now}.replace(ctx, key, record)
}

type groupWriter struct {
	conn *nats.Conn
	now  func() time.Time
}

type groupState struct {
	key    string
	stores [len(groupBuckets)]*groupStore
	read   [len(groupBuckets)]storedGroup
	counts roles.JoinedGroup
	other  roles.Group
}

var errOtherWriter = errors.New("another writer was first")

func (w groupWriter) create(ctx context.Context, key string, record roles.Group) (GroupWrite, error) {
	if err := outsideAMove(key, record); err != nil {
		return GroupWrite{}, err
	}
	state, err := w.look(ctx, key)
	if err != nil {
		return GroupWrite{}, err
	}
	if err := state.secondIsSilent(); err != nil {
		return GroupWrite{}, err
	}
	for i, stored := range state.read {
		if stored.Said != roles.GroupAbsent && !stored.silent {
			return GroupWrite{}, fmt.Errorf("%w: %s in bucket %s", ErrGroupExists, key, groupBuckets[i])
		}
	}
	written, err := w.write(ctx, state, record, 0)
	if errors.Is(err, errOtherWriter) {
		return GroupWrite{}, fmt.Errorf("%w: %w", ErrGroupExists, err)
	}
	return written, err
}

func (w groupWriter) change(ctx context.Context, key string, change GroupChange) (GroupWrite, error) {
	state, err := w.look(ctx, key)
	if err != nil {
		return GroupWrite{}, err
	}
	record, err := state.changed(change, w.now())
	if err != nil {
		return GroupWrite{}, err
	}
	record.LeasesLostAt, record.RestoredAt = change.LeasesLostAt, change.RestoredAt
	for _, stored := range state.read {
		for _, had := range [...]roles.Group{stored.Group, stored.Read} {
			record.LeasesLostAt = rolelease.Latest(record.LeasesLostAt, had.LeasesLostAt)
			record.RestoredAt = rolelease.Latest(record.RestoredAt, had.RestoredAt)
		}
	}
	var leftOut []string
	if void := record.Place.Void; len(void) > roles.GroupVoidMax {
		record.Place.Void, leftOut = void[:roles.GroupVoidMax], void[roles.GroupVoidMax:]
	}
	written, err := w.write(ctx, state, record, change.Number)
	if err == nil {
		written.LeftOut = leftOut
		written.ListUncompared = key == bus.RoleGroupSmall && state.counts.Group.Side == ""
		if from := state.otherListFrom(record.Place); written.ListUncompared && w.now().Before(from) {
			written.OtherListFrom = from
		}
	}
	return written, err
}

func (s groupState) changed(change GroupChange, now time.Time) (roles.Group, error) {
	record := s.counts.Group
	if record.Side == "" {
		return s.anew(change)
	}
	if change.Side != "" && change.Side != record.Side {
		return roles.Group{}, fmt.Errorf("%s is on side %s, and only the program that moves a group gives it another one", s.key, record.Side)
	}
	if change.Roles != nil && !slices.Equal(change.Roles, record.Roles) {
		if s.other.Side != record.Side || !record.StartedAt.IsZero() || !s.other.StartedAt.IsZero() {
			return roles.Group{}, fmt.Errorf("another list for %s would move a role: that needs both groups on one side, and no move that is not finished", s.key)
		}
		taken := s.otherListFrom(record.Place)
		if !record.Place.Equal(s.other.Place) && now.Before(taken) {
			return roles.Group{}, fmt.Errorf("another list for %s would give a role the place that the other group has in the listeners' log, and a message that nobody read could be passed over: it is taken from %s on",
				s.key, taken.Add(time.Second-time.Nanosecond).UTC().Truncate(time.Second).Format(time.RFC3339))
		}
		record.Roles = change.Roles
	}
	return record, nil
}

func (s groupState) otherListFrom(place rolelease.Place) time.Time {
	return rolelease.Latest(place.At, s.other.Place.At).Add(rolelease.CopyAge)
}

func (s groupState) anew(change GroupChange) (roles.Group, error) {
	if err := s.secondIsSilent(); err != nil {
		return roles.Group{}, err
	}
	for _, stored := range s.read {
		if !stored.Group.StartedAt.IsZero() || !stored.Read.StartedAt.IsZero() {
			return roles.Group{}, fmt.Errorf("one of the two records of %s comes from a move, and the next start of the program that moves the group repairs it", s.key)
		}
	}
	missing := ""
	switch {
	case change.Side == "":
		missing = "its side"
	case s.key == bus.RoleGroupSmall && change.Roles == nil:
		missing = "its roles, also if it has none"
	default:
		return roles.Group{Side: change.Side, Roles: change.Roles, Place: s.place()}, nil
	}
	return roles.Group{}, fmt.Errorf("no record of %s counts: in bucket %s, %s; in bucket %s, %s. To write it again, name %s",
		s.key, groupBuckets[0], s.read[0].differs(s.counts), groupBuckets[1], s.read[1].differs(s.counts), missing)
}

func (s groupState) place() rolelease.Place {
	var newest roles.Group
	for _, stored := range s.read {
		for _, had := range [...]roles.Group{stored.Group, stored.Read} {
			switch {
			case had.Side == "" || had.Number < newest.Number:
			case newest.Side == "" || had.Number > newest.Number:
				newest = had
			default:
				newest.Place = newest.Place.Lower(had.Place)
			}
		}
	}
	return newest.Place
}

func (s groupState) secondIsSilent() error {
	if second := s.read[1]; second.silent && !bus.BucketMissing(second.why) {
		return fmt.Errorf("nobody can say whether bucket %s has a record of %s: %w", groupBuckets[1], s.key, second.why)
	}
	return nil
}

func (w groupWriter) replace(ctx context.Context, key string, record roles.Group) (GroupWrite, error) {
	if err := outsideAMove(key, record); err != nil {
		return GroupWrite{}, err
	}
	state, err := w.look(ctx, key)
	if err != nil {
		return GroupWrite{}, err
	}
	return w.write(ctx, state, record, 0)
}

func outsideAMove(key string, record roles.Group) error {
	if record.Side == roles.GroupMoving || !record.StartedAt.IsZero() {
		return fmt.Errorf("the record for %s is one of a move, which only the mover writes", key)
	}
	return nil
}

func (w groupWriter) look(ctx context.Context, key string) (groupState, error) {
	g := looksAt(w.conn, &Seen{}, losesRecords, nil, slog.New(slog.DiscardHandler))
	before := w.now()
	read, joined := g.both(ctx, groupKeys)
	after := w.now()
	state := groupState{key: key, stores: g.stores, read: [len(groupBuckets)]storedGroup{read[0].records[key], read[1].records[key]}, counts: joined[key]}
	for _, other := range groupKeys {
		if other != key {
			state.other = joined[other].Group
		}
	}
	for i, stored := range state.read {
		away := stored.silent && (i == 0 || errors.Is(stored.why, errUnfit) || errors.Is(stored.why, bus.ErrUnreadableSubject))
		if away || stored.Said == roles.GroupNewer {
			return groupState{}, fmt.Errorf("read %s in bucket %s: %w", key, groupBuckets[i], stored.why)
		}
	}
	if !roleservice.ClockAgrees(read[0].at, before, after) {
		return groupState{}, fmt.Errorf("the clock here says %s and that of the store %s, more than ten seconds apart", after, read[0].at)
	}
	return state, nil
}

func (w groupWriter) write(ctx context.Context, state groupState, record roles.Group, number uint64) (GroupWrite, error) {
	record.Number = uint64(w.now().Unix())
	for _, stored := range state.read {
		record.Number = max(record.Number, stored.Group.Number+1, stored.Read.Number+1)
	}
	if number != 0 && number < record.Number {
		return GroupWrite{}, fmt.Errorf("number %d is too low for the record of %s, which gets %d without it", number, state.key, record.Number)
	}
	record.Number = max(record.Number, number)
	text, err := roles.EncodeGroup(state.key, record)
	if err != nil {
		return GroupWrite{}, err
	}
	written := GroupWrite{}
	if written.Record, err = roles.DecodeGroup(state.key, text); err != nil {
		return GroupWrite{}, err
	}
	if err := state.put(ctx, 0, text); err != nil {
		return GroupWrite{}, err
	}
	second := state.read[1]
	switch {
	case bus.BucketMissing(second.why):
		written.Copy = CopyMissing
	case second.silent:
		written.Copy, written.CopyError = CopyBehind, second.why
	default:
		err := state.put(ctx, 1, text)
		if errors.Is(err, errOtherWriter) {
			return w.overtaken(ctx, state.key, written, err)
		}
		if err != nil {
			written.Copy, written.CopyError = CopyBehind, err
		}
	}
	return written, nil
}

// overtaken reads again what counts, after the first store took a record and another writer was first in the second
// one. A minute pass of a role service brings the same record there. A move brings another one, and then the record
// that the first store took does not count.
func (w groupWriter) overtaken(ctx context.Context, key string, written GroupWrite, cause error) (GroupWrite, error) {
	state, err := w.look(ctx, key)
	if err != nil {
		return GroupWrite{}, fmt.Errorf("bucket %s took number %d, %v, and nobody can say which of the two records counts: %w", groupBuckets[0], written.Record.Number, cause, err)
	}
	if counts := state.counts.Group; !counts.Equal(written.Record) {
		now := "no record counts now"
		if counts.Side != "" {
			now = fmt.Sprintf("number %d counts now", counts.Number)
		}
		return GroupWrite{}, fmt.Errorf("bucket %s took number %d, but %v, and %s", groupBuckets[0], written.Record.Number, cause, now)
	}
	if !state.counts.Whole {
		written.Copy, written.CopyError = CopyBehind, cause
	}
	return written, nil
}

func (s groupState) put(ctx context.Context, store int, text []byte) error {
	landed, err := s.stores[store].bucket.Load().Write(ctx, s.key, text, s.read[store].newest)
	if err == nil && !landed {
		err = errOtherWriter
	}
	if err != nil {
		return fmt.Errorf("write %s in bucket %s: %w", s.key, groupBuckets[store], err)
	}
	return nil
}
