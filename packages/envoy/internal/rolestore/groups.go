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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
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
	open   func(ctx context.Context) (*Bucket, error)
	bucket atomic.Pointer[Bucket]
	gone   atomic.Bool
}

type storedGroup struct {
	roles.GroupAnswer
	why     error
	covered error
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
)

func looksAt(conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) groups {
	g := groups{seen: seen, signals: signals, logger: logger}
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{name: name, seen: seen, open: func(ctx context.Context) (*Bucket, error) {
			if conn == nil {
				return nil, nats.ErrInvalidConnection
			}
			return openBucket(ctx, conn, name, signals, logger)
		}}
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
	return now, nil
}

func unread(key string, first, second storedGroup) error {
	return fmt.Errorf("read %s: %w", key, cmp.Or(errors.Join(first.why, second.why), errNewestFailed))
}

func groupOf(record roles.Group) roleservice.Group {
	return roleservice.Group{Side: sides[record.Side], From: sides[record.From], Number: record.Number, LeasesLostAt: record.LeasesLostAt, RestoredAt: record.RestoredAt}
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
				if said.Group.Number > 0 {
					g.signals.UnreadableRecord()
				}
			}
			read[i].records[key] = stored
		}
	}
	return read, joined
}

func (s *groupStore) read(ctx context.Context, keys []string) groupsRead {
	read := groupsRead{records: map[string]storedGroup{}}
	found := false
	finds := func() {
		if !found {
			found = true
			s.seen.unjudged.Add(1)
		}
	}
	defer func() {
		if found {
			s.seen.unjudged.Add(-1)
		}
	}()
	bucket, err := s.opened(ctx)
	heard := false
	for _, key := range keys {
		if err != nil {
			break
		}
		read.records[key], err = s.record(ctx, bucket, key, finds)
		if err == nil {
			heard = true
			s.gone.Store(false)
		}
		if read.records[key].found() {
			finds()
		}
	}
	if err == nil {
		read.at, err = s.clock(ctx, bucket)
	}
	switch {
	case err == nil || bucket == nil:
	case bus.BucketMissing(err):
		s.gone.Store(true)
	case heard || !s.gone.Load() || !Silent(err):
		s.gone.Store(false)
		err = afterAnAnswer(err)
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
			stored = storedGroup{GroupAnswer: roles.GroupAnswer{Said: roles.GroupUnread, Read: stored.Read}, why: err}
		}
		read.records[key] = stored
	}
	return read
}

func (s *groupStore) clock(ctx context.Context, bucket *Bucket) (time.Time, error) {
	info, err := bucket.info(ctx)
	if err == nil {
		err = unfit(s.name, info.Config)
	}
	if err != nil {
		return time.Time{}, err
	}
	return info.TimeStamp, nil
}

// record calls finds at the first value of key that a client wrote, before the store has said whether its records count.
func (s *groupStore) record(ctx context.Context, bucket *Bucket, key string, finds func()) (storedGroup, error) {
	var newest, readAt, refusedAt uint64
	var read roles.Group
	var refused error
	var newer bool
	last, err := atLeader(ctx, func(ctx context.Context) (last bus.LeaderEntry, err error) {
		last, newest, err = bucket.kv.LastGood(ctx, key, func(e bus.LeaderEntry) bool {
			finds()
			group, err := roles.DecodeGroup(key, e.Value)
			later := errors.Is(err, roles.ErrNewerGroup)
			switch {
			case later:
				newer = true
			case err != nil && e.Revision > refusedAt:
				refused, refusedAt = err, e.Revision
			case group.Number > read.Number || group.Number > 0 && group.Number == read.Number && e.Revision > readAt:
				read, readAt = group, e.Revision
			}
			return err == nil || later
		})
		return last, err
	})
	spoiled := func(why error) error {
		if refused == nil {
			return why
		}
		return fmt.Errorf("%w: %w", why, refused)
	}
	stored := storedGroup{GroupAnswer: roles.GroupAnswer{Read: read}}
	group, undecoded := roles.DecodeGroup(key, last.Value)
	switch {
	case err != nil && newer || err == nil && errors.Is(undecoded, roles.ErrNewerGroup):
		stored.Said, stored.why = roles.GroupNewer, roles.ErrNewerGroup
	case errors.Is(err, bus.ErrNoGoodValue) || err == nil && last.Kind != bus.LeaderPut && newest > 0:
		stored.Said, stored.why = roles.GroupSpoiled, spoiled(cmp.Or(err, bus.ErrNoGoodValue))
	case err != nil:
		stored.Said, stored.why = roles.GroupUnread, err
	case group.Number < read.Number:
		stored.Said, stored.Group = roles.GroupOlder, group
	case last.Kind == bus.LeaderPut:
		stored.Said, stored.Group = roles.GroupGood, group
		if newest != last.Revision {
			stored.covered = spoiled(ErrGroupCovered)
		}
	}
	if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, bus.ErrNoGoodValue) {
		return stored, fmt.Errorf("read %s of bucket %s: %w", key, s.name, err)
	}
	if stored.why != nil {
		bucket.signals.UnreadableRecord()
	}
	return stored, nil
}

func (s storedGroup) found() bool {
	return s.Read.Number > 0 || s.Said != roles.GroupAbsent && s.Said != roles.GroupUnread
}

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
	case s.Said == roles.GroupAbsent || s.Said == roles.GroupOlder && s.Group.Number == 0:
		return "it has no record"
	case s.why != nil:
		return s.why.Error()
	case counts.Stop == roles.StopContradicted && s.Group.Number == counts.Remembered:
		return "another record was read under its number"
	case counts.Stop != "":
		return "its record does not count now"
	case !s.Group.Equal(counts.Group):
		return "its record is not the one that counts"
	case s.covered != nil:
		return s.covered.Error()
	}
	return ""
}
