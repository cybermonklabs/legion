package rolestore

import (
	"bytes"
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

var errUnfit = errors.New("the settings of the bucket are wrong")

type groupStore struct {
	name   string
	open   func(ctx context.Context) (*Bucket, error)
	unfit  func(bucket string, config jetstream.StreamConfig) error
	bucket atomic.Pointer[Bucket]
}

// storedGroup is what a store gave of a group. Its Revision is the newest one of the key where the record does not
// count, for a write over it.
type storedGroup struct {
	roles.GroupAnswer
	text []byte
	why  error
}

type groupsRead struct {
	records map[string]storedGroup
	at      time.Time
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

func openGroups(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (groups, error) {
	g := groups{seen: seen, signals: signals, logger: logger}
	var away []error
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{name: name, unfit: unfit, open: func(ctx context.Context) (*Bucket, error) {
			bucket, err := openBucket(ctx, conn, name, signals, logger)
			if err == nil {
				bucket.ask = seen.judges(i)
			}
			return bucket, err
		}}
		info, err := g.stores[i].info(ctx)
		switch {
		case err == nil:
			if err := unfit(name, info.Config); err != nil {
				return groups{}, err
			}
			if name == bus.RoleGroupsBucket {
				seen.groupsWritten.Store(true)
			}
			continue
		case name == bus.RoleGroupsBucket && !bus.BucketMissing(err) && !seen.groupsWritten.Load():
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
// store that is away, or whose settings would lose a record, says nothing of either group. Bucket.Read has
// logged and counted what it could not read. The answer has the store's clock beside an error too, if one gave it.
func (g groups) Read(ctx context.Context) (roleservice.Groups, error) {
	read, joined := g.both(ctx, groupKeys)
	if ctx.Err() == nil {
		g.compare(ctx, read, joined)
	}
	now := roleservice.Groups{StoreTime: cmp.Or(read[0].at, read[1].at)}
	for _, key := range groupKeys {
		if joined[key].Unread {
			return now, fmt.Errorf("read %s: %w", key, errors.Join(read[0].records[key].why, read[1].records[key].why))
		}
	}
	small := joined[bus.RoleGroupSmall].Group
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
	return roleservice.Group{Side: sides[record.Side], From: sides[record.From], LeasesLostAt: record.LeasesLostAt, RestoredAt: record.RestoredAt, Number: record.Number}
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
		if read.records[key], err = bucket.group(ctx, key); err != nil {
			return read, err
		}
	}
	info, err := bucket.info(ctx)
	if err != nil {
		return read, err
	}
	err = s.unfit(s.name, info.Config)
	switch {
	case errors.Is(err, ErrGroupsUnwritten):
		clear(read.records)
	case err == nil:
		read.at = info.TimeStamp
		return read, nil
	}
	return read, fmt.Errorf("%w: %w", errUnfit, err)
}

func (b *Bucket) group(ctx context.Context, key string) (storedGroup, error) {
	record, covered, err := b.last(ctx, key)
	stored := storedGroup{GroupAnswer: roles.GroupAnswer{Revision: record.Revision}, text: record.Value, why: err}
	switch {
	case errors.Is(err, roles.ErrOlderGroup):
		stored.Said = roles.GroupOlder
		stored.Group, _ = roles.DecodeGroup(key, record.Value)
	case errors.Is(err, bus.ErrNoGoodValue):
		stored.Said = roles.GroupSpoiled
	case errors.Is(err, bus.ErrUnreadableSubject):
		stored.Said = roles.GroupUnread
	case err != nil:
		return storedGroup{}, fmt.Errorf("read %s of bucket %s: %w", key, b.kv.Bucket(), err)
	case record.Found:
		stored.Said = roles.GroupGood
		if stored.Group, stored.why = roles.DecodeGroup(key, record.Value); stored.why == nil {
			if covered {
				stored.why = ErrGroupCovered
			}
			break
		}
		b.signals.UnreadableRecord()
		stored.Said = roles.GroupSpoiled
		if errors.Is(stored.why, roles.ErrNewerGroup) {
			stored.Said = roles.GroupNewer
		}
	case record.Revision > 0:
		stored.Said, stored.why = roles.GroupSpoiled, bus.ErrNoGoodValue
	}
	return stored, nil
}

func (g groups) compare(ctx context.Context, read [len(groupBuckets)]groupsRead, joined map[string]roles.JoinedGroup) {
	differ := false
	for _, key := range groupKeys {
		if joined[key].Whole {
			continue
		}
		differ = true
		for i, store := range g.stores {
			if why := read[i].records[key].differs(joined[key].Group); why != "" {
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
	}
	return ""
}

// MakeWhole brings each store up to the record that counts. Where nobody may serve a group, only a person can
// say which record is right, so it leaves that one alone, and a store that it could not read as well.
//
// A record without a number goes by its revision (roles.GroupMemory), and in a store that was made again that
// one starts anew: no process that has read the former store follows it. So after such a write MakeWhole looks
// again, and gives the record a number.
//
// After a write it reads both stores once more, so that the signal and the log say what they hold now.
func (g groups) MakeWhole(ctx context.Context) error {
	wrote, err := g.repair(ctx)
	if errors.Is(err, roles.ErrOlderGroup) {
		wrote, err = g.repair(ctx)
	}
	if wrote {
		_, readErr := g.Read(ctx)
		err = errors.Join(err, readErr)
	}
	return err
}

func (g groups) repair(ctx context.Context) (wrote bool, err error) {
	read, joined := g.both(ctx, groupKeys)
	var failed []error
	for _, key := range groupKeys {
		if counts := joined[key]; counts.Group.Side != "" && !counts.Whole {
			landed, err := g.write(ctx, key, counts.Group, read[0].records[key], read[1].records[key])
			wrote, failed = wrote || landed, append(failed, err)
		}
	}
	return wrote, errors.Join(failed...)
}

func (g groups) write(ctx context.Context, key string, counts roles.Group, stored ...storedGroup) (wrote bool, err error) {
	var text []byte
	for _, s := range stored {
		if text == nil && s.Said == roles.GroupGood && s.Group.Equal(counts) {
			text = s.text
		}
	}
	for _, s := range stored {
		if s.Said == roles.GroupOlder && bytes.Equal(s.text, text) {
			text = nil
		}
	}
	if text == nil {
		counts.Number = max(uint64(g.seen.now().Unix()), counts.Number+1)
		if text, err = roles.EncodeGroup(key, counts); err != nil {
			return false, err
		}
	}
	for i, s := range stored {
		if s.Said == roles.GroupUnread || s.Said == roles.GroupGood && bytes.Equal(s.text, text) {
			continue
		}
		landed, err := g.stores[i].bucket.Load().Write(ctx, key, text, s.Revision)
		if err != nil {
			return wrote, fmt.Errorf("write %s in bucket %s: %w", key, g.stores[i].name, err)
		}
		if !landed {
			return wrote, nil
		}
		wrote = true
	}
	return wrote, nil
}
