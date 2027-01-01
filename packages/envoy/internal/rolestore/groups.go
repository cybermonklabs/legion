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
	seen   *Seen
	unfit  func(bucket string, config jetstream.StreamConfig) error
	open   func(ctx context.Context) (*Bucket, error)
	bucket atomic.Pointer[Bucket]
}

type storedGroup struct {
	roles.GroupAnswer
	why     error
	covered bool
	text    []byte
	number  uint64
	newest  uint64
}

type groupsRead struct {
	records map[string]storedGroup
	at      time.Time
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

var (
	errNewestFailed = errors.New("the store that gave the newest record failed then")
	errUnfit        = errors.New("the settings of the bucket are wrong")
)

func looksAt(conn *nats.Conn, seen *Seen, unfit func(bucket string, config jetstream.StreamConfig) error, signals *roleservice.Signals, logger *slog.Logger) groups {
	g := groups{seen: seen, signals: signals, logger: logger}
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{name: name, seen: seen, unfit: unfit, open: func(ctx context.Context) (*Bucket, error) {
			if conn == nil {
				return nil, nats.ErrInvalidConnection
			}
			return openBucket(ctx, conn, name, signals, logger)
		}}
	}
	return g
}

func openGroups(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (groups, error) {
	g := looksAt(conn, seen, unfit, signals, logger)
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
		case store.name == bus.RoleGroupsBucket && !bus.BucketMissing(err) && !seen.groupsWritten.Load() && !seen.found.Load():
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
		if joined[key].Stop == roles.StopUnread {
			return roleservice.Groups{}, unread(key, read[0].records[key], read[1].records[key])
		}
	}
	now, small := roleservice.Groups{StoreTime: cmp.Or(read[0].at, read[1].at)}, joined[bus.RoleGroupSmall]
	if small.Stop != "" {
		return now, nil
	}
	now.Small, now.Rest, now.InSmall = groupOf(small.Group), groupOf(joined[bus.RoleGroupRest].Group), make(map[string]bool, len(small.Group.Roles))
	for _, role := range small.Group.Roles {
		now.InSmall[role] = true
	}
	g.seen.note(now)
	return now, nil
}

func unread(key string, first, second storedGroup) error {
	return fmt.Errorf("read %s: %w", key, cmp.Or(errors.Join(first.why, second.why), errNewestFailed))
}

func groupOf(record roles.Group) roleservice.Group {
	return roleservice.Group{
		Side: sides[record.Side], From: sides[record.From],
		StartedAt: record.StartedAt, LeasesLostAt: record.LeasesLostAt, RestoredAt: record.RestoredAt, Number: record.Number,
	}
}

func (g groups) both(ctx context.Context, keys []string) (read [len(groupBuckets)]groupsRead, joined map[string]roles.JoinedGroup) {
	asks := map[string]*roles.GroupAsk{}
	for _, key := range keys {
		asks[key] = g.seen.groups.Ask(key)
	}
	var asked sync.WaitGroup
	for i, store := range g.stores {
		asked.Go(func() {
			read[i] = store.read(ctx, keys)
			for key, ask := range asks {
				ask.Hears(i, read[i].records[key].GroupAnswer)
			}
		})
	}
	asked.Wait()
	joined = map[string]roles.JoinedGroup{}
	for key, ask := range asks {
		joined[key] = ask.Join()
		for i, said := range joined[key].Said {
			stored := read[i].records[key]
			if stored.GroupAnswer = said; said.Said == roles.GroupOlder {
				stored.why = roles.ErrOlderGroup
				g.signals.UnreadableRecord()
			}
			read[i].records[key] = stored
		}
	}
	return read, joined
}

func (s *groupStore) read(ctx context.Context, keys []string) groupsRead {
	read := groupsRead{records: map[string]storedGroup{}}
	bucket, err := s.opened(ctx)
	for _, key := range keys {
		if err != nil {
			break
		}
		read.records[key], err = s.record(ctx, bucket, key)
		if read.records[key].found() {
			s.seen.unjudged.Add(1)
			defer s.seen.unjudged.Add(-1)
		}
	}
	if err == nil {
		read.at, err = s.clock(ctx, bucket)
	}
	if errors.Is(err, ErrGroupsUnwritten) {
		clear(read.records)
	}
	for _, key := range keys {
		stored := read.records[key]
		if stored.found() {
			s.seen.found.Store(true)
		}
		if err != nil && stored.Said != roles.GroupNewer {
			stored.Said, stored.why = roles.GroupUnread, err
		}
		read.records[key] = stored
	}
	return read
}

func (s *groupStore) clock(ctx context.Context, bucket *Bucket) (time.Time, error) {
	info, err := bucket.info(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if err := s.unfit(s.name, info.Config); err != nil {
		return time.Time{}, fmt.Errorf("%w: %w", errUnfit, err)
	}
	return info.TimeStamp, nil
}

func (s *groupStore) record(ctx context.Context, bucket *Bucket, key string) (storedGroup, error) {
	var stored storedGroup
	last, err := atLeader(ctx, func(ctx context.Context) (last bus.LeaderEntry, err error) {
		last, stored.newest, err = bucket.kv.LastGood(ctx, key, func(value []byte) bool { return bucket.ours(key, value) })
		return last, err
	})
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		stored.Said, stored.why = roles.GroupUnread, err
	case errors.Is(err, bus.ErrNoGoodValue):
		stored.Said, stored.why = roles.GroupSpoiled, err
	case err != nil:
		return stored, fmt.Errorf("read %s of bucket %s: %w", key, s.name, err)
	case last.Kind == bus.LeaderPut:
		stored.Said, stored.covered, stored.text = roles.GroupGood, stored.newest != last.Revision, last.Value
		if stored.Group, stored.why = roles.DecodeGroup(key, last.Value); errors.Is(stored.why, roles.ErrNewerGroup) {
			stored.Said = roles.GroupNewer
		} else if stored.why != nil {
			stored.Said = roles.GroupSpoiled
		}
	case stored.newest > 0:
		stored.Said, stored.why = roles.GroupSpoiled, bus.ErrNoGoodValue
	}
	stored.number = stored.Group.Number
	if stored.why != nil {
		bucket.signals.UnreadableRecord()
	}
	return stored, nil
}

func (s storedGroup) found() bool { return s.Said != roles.GroupAbsent && s.Said != roles.GroupUnread }

func (g groups) compare(ctx context.Context, read [len(groupBuckets)]groupsRead, joined map[string]roles.JoinedGroup) {
	differ := false
	for _, key := range groupKeys {
		counts := joined[key]
		if counts.Remembered == 0 && counts.Stop == roles.StopUnread && errors.Is(read[0].records[key].why, ErrGroupsUnwritten) {
			continue
		}
		for i, store := range g.stores {
			stored := read[i].records[key]
			if why := stored.differs(counts); why != "" {
				differ = true
				g.logger.ErrorContext(ctx, "the two stores of the groups' records do not agree, or nobody serves the group", "bucket", store.name, "key", key,
					"number", stored.Group.Number, "remembered", counts.Remembered, "stop", counts.Stop, "why", why)
			}
		}
	}
	g.signals.GroupStoresDiffer(differ)
}

func (s storedGroup) differs(counts roles.JoinedGroup) string {
	switch {
	case s.why != nil:
		return s.why.Error()
	case s.Said == roles.GroupAbsent:
		return "it has no record"
	case counts.Stop == roles.StopContradicted && s.Group.Number == counts.Remembered:
		return "another record was read under its number"
	case counts.Stop != "":
		return "its record does not count now"
	case !s.Group.Equal(counts.Group):
		return "its record is not the one that counts"
	case s.covered:
		return "a spoiled value lies over its record"
	}
	return ""
}

// MakeWhole only copies. Over a lower, a missing or a spoiled record it writes the text of the record that counts, as
// the other store holds it, and over a spoiled value the last good one of the same key and store. So no pass gives a
// record a number or a time that nobody wrote.
//
// It copies from one store into the other only what both gave in this read, since a store that is silent can hold a
// later record. A store's own good value goes back without the other one, before more spoiled ones push it out, but
// not below a number that this process has read: whoever has read that one does not follow the record.
//
// It judges by the number that each store gave. Said and Group can be those of a newer record instead, which another
// call has read since this one began (roles.GroupMemory.Ask).
//
// The rest waits for a person, and the log says so.
func (g groups) MakeWhole(ctx context.Context) error {
	read, joined := g.both(ctx, groupKeys)
	var failed []error
	for _, key := range groupKeys {
		stored, counts := [len(groupBuckets)]storedGroup{read[0].records[key], read[1].records[key]}, joined[key]
		if waitsForAPerson(stored, counts) {
			g.logger.ErrorContext(ctx, "nobody serves a group until a person writes its record with change-group --side",
				"key", key, "stop", counts.Stop, "remembered", counts.Remembered)
		}
		copied := textToCopy(stored, counts)
		for i, store := range g.stores {
			if text := stored[i].better(copied, counts.Remembered); text != nil {
				failed = append(failed, store.write(ctx, key, text, stored[i]))
			}
		}
	}
	return errors.Join(failed...)
}

func waitsForAPerson(stored [len(groupBuckets)]storedGroup, counts roles.JoinedGroup) bool {
	if stored[0].Said == roles.GroupUnread || stored[1].Said == roles.GroupUnread {
		return false
	}
	switch counts.Stop {
	case roles.StopMissing, roles.StopOlder, roles.StopContradicted:
		return true
	case roles.StopUnread:
		return stored[0].Said == roles.GroupSpoiled || stored[1].Said == roles.GroupSpoiled
	}
	return false
}

func textToCopy(stored [len(groupBuckets)]storedGroup, counts roles.JoinedGroup) *storedGroup {
	if counts.Stop != "" || stored[0].Said == roles.GroupUnread || stored[1].Said == roles.GroupUnread {
		return nil
	}
	for i := range stored {
		if stored[i].number == counts.Group.Number {
			return &stored[i]
		}
	}
	return nil
}

func (s storedGroup) better(copied *storedGroup, remembered uint64) []byte {
	switch {
	case copied != nil && (s.covered || s.number != copied.number):
		return copied.text
	case s.covered && (s.Said == roles.GroupNewer || s.Said == roles.GroupGood && s.number >= remembered):
		return s.text
	}
	return nil
}

func (s *groupStore) write(ctx context.Context, key string, text []byte, over storedGroup) error {
	bucket := s.bucket.Load()
	landed, err := bucket.Write(ctx, key, text, over.newest)
	if err != nil {
		return fmt.Errorf("write %s in bucket %s: %w", key, s.name, err)
	}
	if landed && (over.covered || over.Said == roles.GroupSpoiled) {
		bucket.logger.ErrorContext(ctx, "a stored value was spoiled, and a good record lies over it", "bucket", s.name, "key", key)
		bucket.signals.Foreign()
	}
	return nil
}
