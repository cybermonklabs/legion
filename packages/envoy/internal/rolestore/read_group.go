package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
)

// The errors of GroupReader.ReadGroup that say why no store has an answer. After any other one the next read can
// have it.
var (
	// ErrNoRoleService says that neither store exists, or that whoever installs the first one has not written the
	// records yet (topology.RoleGroupKeysMetadataKey) and the second one is missing or has none. It never comes once
	// this process has read a record of either group, since the stores are lost then. A process that starts after
	// that loss cannot know it.
	ErrNoRoleService = errors.New("the hub has no records of the groups of roles, as without a role service")
	// ErrGroupsDenied says that the hub refuses the right to read a store, and that the other one is refused too, is
	// missing or is not written yet. The text names the subject that was refused.
	ErrGroupsDenied = errors.New("the hub refuses the right to read the records of the groups of roles")
)

// GroupRead is what both stores say of a group. AskedAt is a moment before the first of them was asked. The Side is
// roles.GroupMoving where no record counts (roles.JoinGroup), also beside an error, so that nobody serves the group.
//
// Stores is what bus.RoleGroupsBucket said of the group, and then what bus.RoleGroupsCopyBucket said. Whole says that
// both hold the same record, or neither has one. Both are there beside an error too. Contradict says that each has a
// good record, and that nobody can know which is the later one.
type GroupRead struct {
	roles.Group
	AskedAt    time.Time
	Stores     [2]GroupStoreRead
	Whole      bool
	Contradict bool
}

// GroupStoreRead is what one store said of a group. Number is that of a good record. Why says why there is none, and
// is nil for roles.GroupAbsent. Beside a good record it is nil or ErrGroupCovered. An empty store is
// roles.GroupOlder once this process has read a record. A store that says roles.GroupUnread does not exist where
// bus.BucketMissing(Why) holds, is refused by the hub where Why wraps bus.ErrPublishDenied, and waits for whoever
// installs it where Why wraps ErrGroupsUnwritten. Else it gave no answer that can count.
type GroupStoreRead struct {
	Said   roles.GroupSaid
	Number uint64
	Why    error
}

// GroupReader reads which side serves a group, for a program that writes no record, such as a listener. It gives
// the answer that the role service follows, and leaves a spoiled record where it lies. A process makes one and keeps
// it over every change of its connection, since the reader remembers the newest records that it has read.
type GroupReader struct {
	conn func() *nats.Conn
	seen *Seen

	mu     sync.Mutex
	on     *nats.Conn
	groups groups
	read   bool
}

// NewGroupReader reads on the connection that conn gives at each read. The login needs the rights to ask STREAM.INFO
// and STREAM.MSG.GET of the streams of bus.RoleGroupsBucket and bus.RoleGroupsCopyBucket. Only on the connection of
// a bus.Client does a read learn that the hub refuses one of them. On any other it waits its whole time for an answer.
func NewGroupReader(conn func() *nats.Conn) *GroupReader {
	return &GroupReader{conn: conn, seen: NewSeen(time.Now)}
}

// ReadGroup asks the leaders of both stores for the record under bus.RoleGroupSmall or bus.RoleGroupRest. It waits
// for both until ctx ends, and one is enough for an answer. The error says why neither store gave a record that
// counts, where one can hold it. It wraps ErrNoRoleService or ErrGroupsDenied where that is why.
func (r *GroupReader) ReadGroup(ctx context.Context, key string) (GroupRead, error) {
	answer := GroupRead{Group: roles.Group{Side: roles.GroupMoving}, AskedAt: time.Now()}
	conn := r.conn()
	if conn == nil {
		unread := GroupStoreRead{Said: roles.GroupUnread, Why: nats.ErrInvalidConnection}
		answer.Stores = [2]GroupStoreRead{unread, unread}
		return answer, fmt.Errorf("read %s: %w", key, unread.Why)
	}
	read, joined := r.groupsOn(conn).both(ctx, []string{key})
	first, second := read[0].records[key], read[1].records[key]
	answer.Stores, answer.Whole = [2]GroupStoreRead{first.told(), second.told()}, joined[key].Whole && first.why == nil && second.why == nil
	hasRead := r.hasRead(first, second)
	if joined[key].Unread {
		err := fmt.Errorf("read %s: %w", key, errors.Join(first.why, second.why))
		switch {
		case !hasRead && noRoleService(first, second):
			err = fmt.Errorf("%w: %w", ErrNoRoleService, err)
		case (denied(first) || denied(second)) && lasts(first) && lasts(second):
			err = fmt.Errorf("%w: %w", ErrGroupsDenied, err)
		}
		return answer, err
	}
	if joined[key].Group.Side != "" {
		answer.Group = joined[key].Group
	} else {
		answer.Contradict = first.Said == roles.GroupGood && second.Said == roles.GroupGood && roles.JoinGroup(first.GroupAnswer, second.GroupAnswer).Group.Side == ""
	}
	return answer, nil
}

func (r *GroupReader) hasRead(stores ...storedGroup) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stored := range stores {
		if stored.Revision > 0 {
			r.read = true
		}
	}
	return r.read
}

func (s storedGroup) told() GroupStoreRead {
	told := GroupStoreRead{Said: s.Said, Why: s.why}
	if s.Said == roles.GroupGood {
		told.Number = s.Group.Number
	}
	return told
}

func noRoleService(first, second storedGroup) bool {
	switch missing := bus.BucketMissing(second.why); {
	case errors.Is(first.why, ErrGroupsUnwritten):
		return missing || second.Said == roles.GroupAbsent
	default:
		return missing && bus.BucketMissing(first.why)
	}
}

func denied(stored storedGroup) bool { return errors.Is(stored.why, bus.ErrPublishDenied) }

func lasts(stored storedGroup) bool {
	return denied(stored) || bus.BucketMissing(stored.why) || errors.Is(stored.why, ErrGroupsUnwritten)
}

func (r *GroupReader) groupsOn(conn *nats.Conn) groups {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on != conn {
		r.on, r.groups = conn, looksAt(conn, r.seen, unfit)
	}
	return r.groups
}

func looksAt(conn *nats.Conn, seen *Seen, unfit func(bucket string, config jetstream.StreamConfig) error) groups {
	g := groups{seen: seen}
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{name: name, unfit: unfit, open: func(ctx context.Context) (*Bucket, error) {
			bucket, err := openBucket(ctx, conn, name, nil, slog.New(slog.DiscardHandler))
			if err == nil {
				bucket.looks, bucket.ask = true, seen.judges(i)
			}
			return bucket, err
		}}
	}
	return g
}
