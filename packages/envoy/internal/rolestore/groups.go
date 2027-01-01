package rolestore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
)

var (
	groupBuckets = [...]string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}
	groupKeys    = []string{bus.RoleGroupSmall, bus.RoleGroupRest}
)

type groups struct {
	stores  [len(groupBuckets)]*groupStore
	seen    *Seen
	signals *roleservice.Signals
	logger  *slog.Logger
}

type groupStore struct {
	name   string
	open   func(ctx context.Context) (*Bucket, error)
	ask    func(key string) (judge func(revision uint64, text []byte) error)
	bucket atomic.Pointer[Bucket]
}

// storedGroup is what a store gave of a group. found says that it has a value of the key, also if the store failed
// after it gave that one, and covered that a spoiled value lies over the record.
type storedGroup struct {
	roles.GroupAnswer
	why            error
	found, covered bool
}

type groupsRead struct {
	records map[string]storedGroup
	at      time.Time
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

// looksAt reads the stores of the groups' records, each of which is opened at its first read.
func looksAt(conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) groups {
	g := groups{seen: seen, signals: signals, logger: logger}
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{
			name: name,
			open: func(ctx context.Context) (*Bucket, error) { return openBucket(ctx, conn, name, signals, logger) },
			ask:  func(key string) func(uint64, []byte) error { return seen.groups.Ask(i, key) },
		}
	}
	return g
}

func openGroups(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (groups, error) {
	g := looksAt(conn, seen, signals, logger)
	var away []error
	for _, store := range g.stores {
		info, err := store.info(ctx)
		switch {
		case err == nil:
			if err := unfit(store.name, info.Config); err != nil {
				return groups{}, err
			}
			if store.name == bus.RoleGroupsBucket {
				seen.groupsWritten.Store(true)
			}
			continue
		case store.name == bus.RoleGroupsBucket && !bus.BucketMissing(err) && !seen.groupsWritten.Load():
			return groups{}, fmt.Errorf("nobody can say whether the records of the groups are written yet: %w", err)
		}
		away = append(away, err)
	}
	if len(away) == len(g.stores) {
		return groups{}, errors.Join(away...)
	}
	return g, nil
}

func (s *groupStore) opened(ctx context.Context) (*Bucket, error) {
	if bucket := s.bucket.Load(); bucket != nil {
		return bucket, nil
	}
	bucket, err := s.open(ctx)
	if err == nil {
		s.bucket.Store(bucket)
	}
	return bucket, err
}

func (s *groupStore) info(ctx context.Context) (jetstream.StreamInfo, error) {
	bucket, err := s.opened(ctx)
	if err != nil {
		return jetstream.StreamInfo{}, err
	}
	return bucket.info(ctx)
}

// Read asks both stores at once, and each for its clock last, so its answer is never older than the records. A
// store that is away, or whose settings would lose a record, says nothing of either group. It writes nothing: a
// spoiled value stays where it lies, and the log and the signal name it.
func (g groups) Read(ctx context.Context) (roleservice.Groups, error) {
	read, joined := g.both(ctx, groupKeys)
	if ctx.Err() == nil {
		g.compare(ctx, read, joined)
	}
	for _, key := range groupKeys {
		if joined[key].Unread {
			return roleservice.Groups{}, fmt.Errorf("read %s: %w", key, errors.Join(read[0].records[key].why, read[1].records[key].why))
		}
	}
	now, small := roleservice.Groups{StoreTime: cmp.Or(read[0].at, read[1].at)}, joined[bus.RoleGroupSmall].Group
	if small.Side == "" {
		return now, nil
	}
	now.Small, now.Rest, now.InSmall = groupOf(small), groupOf(joined[bus.RoleGroupRest].Group), make(map[string]bool, len(small.Roles))
	for _, role := range small.Roles {
		now.InSmall[role] = true
	}
	return now, nil
}

func groupOf(record roles.Group) roleservice.Group {
	return roleservice.Group{Side: sides[record.Side], From: sides[record.From], LeasesLostAt: record.LeasesLostAt, RestoredAt: record.RestoredAt}
}

func (g groups) both(ctx context.Context, keys []string) (read [len(groupBuckets)]groupsRead, joined map[string]roles.JoinedGroup) {
	join := map[string]func(first, second roles.GroupAnswer) roles.JoinedGroup{}
	for _, key := range keys {
		join[key] = g.seen.groups.Join(key)
	}
	var asked sync.WaitGroup
	for i, store := range g.stores {
		asked.Go(func() {
			var err error
			if read[i], err = store.read(ctx, keys); err == nil {
				return
			}
			for _, key := range keys {
				read[i].records[key] = read[i].records[key].cut(err)
			}
		})
	}
	asked.Wait()
	joined = map[string]roles.JoinedGroup{}
	for key, joins := range join {
		joined[key] = joins(read[0].records[key].GroupAnswer, read[1].records[key].GroupAnswer)
	}
	return read, joined
}

func (s storedGroup) cut(why error) storedGroup {
	if s.GroupAnswer = s.Cut(); s.Said == roles.GroupUnread {
		s.why = why
	}
	return s
}

// read gives with an error what it has read before the store failed. What lies in a store that somebody still
// installs was never read: it can be corrected to anything.
func (s *groupStore) read(ctx context.Context, keys []string) (groupsRead, error) {
	read := groupsRead{records: map[string]storedGroup{}}
	bucket, err := s.opened(ctx)
	if err != nil {
		return read, err
	}
	for _, key := range keys {
		if read.records[key], err = s.record(ctx, bucket, key); err != nil {
			return read, err
		}
	}
	info, err := bucket.info(ctx)
	if err != nil {
		return read, err
	}
	if err := unfit(s.name, info.Config); err != nil {
		if errors.Is(err, ErrGroupsUnwritten) {
			clear(read.records)
		}
		return read, fmt.Errorf("the settings of the bucket are wrong: %w", err)
	}
	read.at = info.TimeStamp
	return read, nil
}

// record asks what was seen before, and anew before each try: a write that came in between would make a right
// answer look old, and what another call has learned since makes an old one look right.
func (s *groupStore) record(ctx context.Context, bucket *Bucket, key string) (storedGroup, error) {
	stored, err := atLeader(ctx, func(ctx context.Context) (storedGroup, error) {
		judge := s.ask(key)
		last, newest, err := bucket.kv.LastGood(ctx, key, func(value []byte) bool { return bucket.ours(key, value) })
		switch {
		case errors.Is(err, bus.ErrNoGoodValue):
			return storedGroup{GroupAnswer: roles.GroupAnswer{Said: roles.GroupSpoiled}, why: err, found: true}, nil
		case errors.Is(err, bus.ErrUnreadableSubject):
			return storedGroup{GroupAnswer: roles.GroupAnswer{Said: roles.GroupUnread}, why: err}, nil
		case err != nil:
			return storedGroup{}, err
		}
		stored := storedGroup{GroupAnswer: roles.GroupAnswer{Revision: last.Revision}, found: newest > 0}
		switch {
		case last.Kind == bus.LeaderPut:
			stored.Said, stored.covered = roles.GroupGood, newest != last.Revision
			if stored.Group, stored.why = roles.DecodeGroup(key, last.Value); errors.Is(stored.why, roles.ErrNewerGroup) {
				stored.Said = roles.GroupNewer
			} else if stored.why != nil {
				stored.Said = roles.GroupSpoiled
			}
		case newest > 0:
			stored.Said, stored.why = roles.GroupSpoiled, bus.ErrNoGoodValue
		}
		if older := judge(last.Revision, last.Value); older != nil {
			stored.Said, stored.why = roles.GroupOlder, older
		}
		return stored, nil
	})
	if err != nil {
		return storedGroup{}, fmt.Errorf("read %s of bucket %s: %w", key, s.name, err)
	}
	if stored.why != nil {
		bucket.signals.UnreadableRecord()
	}
	return stored, nil
}

func (g groups) compare(ctx context.Context, read [len(groupBuckets)]groupsRead, joined map[string]roles.JoinedGroup) {
	differ := false
	for _, key := range groupKeys {
		for i, store := range g.stores {
			stored := read[i].records[key]
			if joined[key].Whole && !stored.covered {
				continue
			}
			differ = true
			if why := stored.differs(joined[key].Group); why != "" {
				g.logger.ErrorContext(ctx, "the two stores of the groups' records do not agree", "bucket", store.name, "key", key, "why", why)
			}
		}
	}
	g.signals.GroupStoresDiffer(differ)
}

func (s storedGroup) differs(counts roles.Group) string {
	switch {
	case s.why != nil:
		return s.why.Error()
	case s.Said == roles.GroupAbsent:
		return "it has no record"
	case counts.Side == "":
		return "its record cannot be followed beside that of the other store, or is older than one that was seen"
	case !s.Group.Equal(counts):
		return "its record is not the one that counts"
	case s.covered:
		return "a spoiled value lies over its record"
	}
	return ""
}
