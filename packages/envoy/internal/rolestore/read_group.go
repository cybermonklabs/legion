package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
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

var errAnswered = errors.New("the hub has answered")

func afterAnAnswer(err error) error {
	return fmt.Errorf("%w for this store, and then: %w", errAnswered, err)
}

// Silent says whether err, the Why of one store or the error of HasOtherStores, holds no word of the hub at all
// (bus.ErrUnanswered), or only its word that JetStream has no meta leader (error 10008). Every other error is a sign,
// also one that this package does not know and that of a reader without any connection. So is a silence that came after
// an answer: no responders, a refusal, a server that is not the stream's leader, the answer to another question, or a
// store that exists and did not give its record.
func Silent(err error) bool {
	if errors.Is(err, errAnswered) {
		return false
	}
	if code, answered := bus.APIErrorCode(err); answered {
		return code == int(nats.JSErrCodeJetStreamNotAvailable)
	}
	return errors.Is(err, bus.ErrUnanswered)
}

// GroupRead is what both stores say of a group. AskedAt is a moment before the first of them was asked.
//
// Stop says why nobody serves the group, and the Side is empty then. Whoever asks about a role of it hears that he can
// try again. Remembered is the highest number that this process has read of the group, 0 for none: where Stop is
// roles.StopOlder or roles.StopContradicted, only a record with a higher one ends that.
//
// Stores is what bus.RoleGroupsBucket said of the group, and then what bus.RoleGroupsCopyBucket said. Whole says that
// both hold the record that counts, or neither has one. All of them are there beside an error too.
type GroupRead struct {
	roles.Group
	AskedAt    time.Time
	Stop       roles.GroupStop
	Remembered uint64
	Stores     [2]GroupStoreRead
	Whole      bool
}

// GroupStoreRead is what one store said of a group. Number is that of a good record. Why says why there is none,
// and is nil for roles.GroupAbsent. Beside a good record it is nil or wraps ErrGroupCovered. An empty store is
// roles.GroupOlder once this process has read a record. A store that says roles.GroupUnread does not exist where
// bus.BucketMissing(Why) holds, is refused by the hub where Why wraps bus.ErrPublishDenied, and waits for whoever
// installs it where Why wraps ErrGroupsUnwritten. Else it gave no answer that can count. Where another read of this
// process found a newer record meanwhile, a store that has an older one, or none, says that one here.
type GroupStoreRead struct {
	Said   roles.GroupSaid
	Number uint64
	Why    error
}

// GroupReader reads which side serves a group, for a program that writes no record, such as a listener. It gives
// the answer that the role service follows, and leaves a spoiled record where it lies. A process makes one and keeps
// it over every change of its connection, since the reader remembers the newest record that it has read.
type GroupReader struct {
	conn func() *nats.Conn
	seen *Seen

	mu     sync.Mutex
	on     *nats.Conn
	groups groups
}

// NewGroupReader reads on the connection that conn gives at each read. The login needs the rights to ask STREAM.INFO
// and STREAM.MSG.GET of the streams of bus.RoleGroupsBucket and bus.RoleGroupsCopyBucket. Only on the connection of
// a bus.Client does a read learn that the hub refuses one of them. On any other it waits its whole time for an answer.
func NewGroupReader(conn func() *nats.Conn) *GroupReader {
	return &GroupReader{conn: conn, seen: &Seen{}}
}

// ReadGroup asks the leaders of both stores for the record under bus.RoleGroupSmall or bus.RoleGroupRest. It waits
// for both until ctx ends, and one is enough for an answer. It gives an error where Stop is roles.StopUnread, which
// says why neither store gave a record that counts, and wraps ErrNoRoleService or ErrGroupsDenied where that is why.
func (r *GroupReader) ReadGroup(ctx context.Context, key string) (GroupRead, error) {
	askedAt := time.Now()
	read, joined := r.groupsOn(r.conn()).both(ctx, []string{key})
	first, second, counts := read[0].records[key], read[1].records[key], joined[key]
	answer := GroupRead{
		Group: counts.Group, AskedAt: askedAt, Stop: counts.Stop, Remembered: counts.Remembered,
		Stores: [2]GroupStoreRead{first.told(), second.told()}, Whole: counts.Whole,
	}
	if counts.Stop != roles.StopUnread {
		return answer, nil
	}
	err := unread(key, first, second)
	switch {
	case r.seen.noRoleService(first, second):
		err = fmt.Errorf("%w: %w", ErrNoRoleService, err)
	case (denied(first) || denied(second)) && lasts(first) && lasts(second):
		err = fmt.Errorf("%w: %w", ErrGroupsDenied, err)
	}
	return answer, err
}

func (s storedGroup) told() GroupStoreRead {
	told := GroupStoreRead{Said: s.Said, Why: s.why}
	if s.Said == roles.GroupGood {
		told.Number, told.Why = s.Group.Number, s.covered
	}
	return told
}

func (s *Seen) noRoleService(first, second storedGroup) bool {
	unjudged, missing := s.unjudged.Load() > 0, bus.BucketMissing(second.why)
	switch {
	case s.found.Load():
		return false
	case errors.Is(first.why, ErrGroupsUnwritten):
		return !unjudged && (missing || second.Said == roles.GroupAbsent)
	default:
		return !unjudged && missing && bus.BucketMissing(first.why)
	}
}

func denied(stored storedGroup) bool { return errors.Is(stored.why, bus.ErrPublishDenied) }

func lasts(stored storedGroup) bool {
	return denied(stored) || bus.BucketMissing(stored.why) || errors.Is(stored.why, ErrGroupsUnwritten)
}

func (r *GroupReader) groupsOn(conn *nats.Conn) groups {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on != conn || r.groups.seen == nil {
		r.on, r.groups = conn, asksFirst(conn, looksAt(conn, r.seen, nil, slog.New(slog.DiscardHandler)))
	}
	return r.groups
}

func asksFirst(conn *nats.Conn, g groups) groups {
	if conn == nil {
		return g
	}
	for _, store := range g.stores {
		open := store.open
		store.open = func(ctx context.Context) (*Bucket, error) {
			_, err := askStreamInfo(ctx, conn, "KV_"+store.name, "")
			if !bus.BucketMissing(err) {
				eventline.APIError("asksFirst", "STREAM.INFO", err)
			}
			if err != nil {
				return nil, fmt.Errorf("open bucket %s: %w", store.name, err)
			}
			bucket, err := open(ctx)
			if err != nil {
				err = afterAnAnswer(err)
			}
			return bucket, err
		}
	}
	return g
}
