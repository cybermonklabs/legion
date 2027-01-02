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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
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
	gone   atomic.Bool

	decoded sync.Map
}

type decodedGroup struct {
	revision uint64
	text     []byte
	group    roles.Group
	err      error
}

type storedGroup struct {
	roles.GroupAnswer
	why     error
	silent  bool
	covered error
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
	groupKey  = map[contracts.CutoffGroup]string{contracts.CutoffSmall: bus.RoleGroupSmall, contracts.CutoffRest: bus.RoleGroupRest}
	ruleSides = map[roles.GroupSide]rolelease.Side{roles.GroupListener: rolelease.SideListener, roles.GroupService: rolelease.SideService}
)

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
	var silent error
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
		case store.name == bus.RoleGroupsBucket && !bus.BucketMissing(err):
			silent = err
		}
		away = append(away, err)
	}
	if silent != nil && !seen.groupsWritten.Load() {
		if len(away) < len(g.stores) {
			read := g.stores[1].read(ctx, groupKeys)
			for _, key := range groupKeys {
				seen.groups.Ask(key).Hears(1, read.records[key].GroupAnswer)
			}
		}
		if !seen.groupsWritten.Load() {
			return groups{}, fmt.Errorf("nobody can say whether the records of the groups are written yet: %w", silent)
		}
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
		Side: sides[record.Side], From: sides[record.From], Goal: sides[record.Goal],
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
		stored.silent = stored.silent || err != nil
		if stored.found() {
			s.seen.found.Store(true)
		}
		if stored.given() {
			s.seen.groupsWritten.Store(true)
		}
		if err != nil && stored.Said != roles.GroupNewer {
			stored = storedGroup{GroupAnswer: roles.GroupAnswer{Said: roles.GroupUnread, Read: stored.Read}, why: err, silent: true, newest: stored.newest}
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

func (s *groupStore) decode(key string, e bus.LeaderEntry) (roles.Group, error) {
	if kept, known := s.decoded.Load(key); known {
		if last := kept.(decodedGroup); last.revision == e.Revision && bytes.Equal(last.text, e.Value) {
			return last.group, last.err
		}
	}
	group, err := roles.DecodeGroup(key, e.Value)
	s.decoded.Store(key, decodedGroup{e.Revision, e.Value, group, err})
	return group, err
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
			group, err := s.decode(key, e)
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
	stored := storedGroup{GroupAnswer: roles.GroupAnswer{Read: read}, newest: newest, silent: err != nil && !errors.Is(err, bus.ErrNoGoodValue)}
	group, undecoded := s.decode(key, last)
	switch {
	case err != nil && newer || err == nil && errors.Is(undecoded, roles.ErrNewerGroup):
		stored.Said, stored.why = roles.GroupNewer, roles.ErrNewerGroup
	case errors.Is(err, bus.ErrNoGoodValue) || err == nil && last.Kind != bus.LeaderPut && newest > 0:
		stored.Said, stored.why = roles.GroupSpoiled, spoiled(cmp.Or(err, bus.ErrNoGoodValue))
	case err != nil:
		stored.Said, stored.why = roles.GroupUnread, err
	case group.Number < read.Number:
		stored.Said, stored.Group, stored.number = roles.GroupOlder, group, group.Number
	case last.Kind == bus.LeaderPut:
		stored.Said, stored.Group, stored.number = roles.GroupGood, group, group.Number
	}
	if last.Kind == bus.LeaderPut && !stored.silent {
		stored.text = last.Value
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
	return s.given() || s.Said == roles.GroupSpoiled
}

func (s storedGroup) given() bool {
	return s.Read.Number > 0 || s.Said == roles.GroupGood || s.Said == roles.GroupNewer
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

// MakeWhole only copies. Over a lower, a missing or a spoiled record it writes the text of the record that counts, as
// the other store holds it, and over a spoiled value the last good one of the same key and store. So no pass gives a
// record a number or a time that nobody wrote.
//
// It copies from one store into the other only what both gave in this read, since a store that is silent can hold a
// later record. A store's own good value goes back without the other one, before more spoiled ones push it out, but
// not below a number that this process has read: whoever has read that one does not follow the record.
//
// It judges by the number of the record that a store holds. Said and Group can be those of a newer one instead, which
// another call has read since this one began (roles.GroupMemory.Ask), or an earlier try of this one.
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

func (g groups) giveUpStop(ctx context.Context, group contracts.CutoffGroup, number uint64, known time.Duration) error {
	key := groupKey[group]
	read, joined := g.both(ctx, groupKeys)
	record, first := joined[key].Group, read[0].records[key]
	if joined[key].Stop != "" || record.Number != number {
		return nil
	}
	next, may := rolelease.GiveUpStop(rolelease.GroupNote{
		Side: ruleSides[record.From], Stopped: record.Side == roles.GroupMoving, Number: record.Number, Place: record.Place,
	}, !first.silent && first.Said == roles.GroupGood, known)
	if !may {
		return nil
	}
	record.Side, record.From, record.StartedAt, record.Goal, record.Read = record.From, "", time.Time{}, "", nil
	record.Number, record.Place = next.Number, next.Place
	counts, err := g.replace(ctx, key, record, read)
	if counts {
		g.logger.WarnContext(ctx, "a stop took too long, and the side that the group was leaving serves it again", "key", key, "side", record.Side, "number", record.Number)
	}
	if err != nil {
		return fmt.Errorf("give up the stop of %s: %w", key, err)
	}
	return nil
}

func (g groups) endDeadMove(ctx context.Context, group contracts.CutoffGroup) error {
	key := groupKey[group]
	read, joined := g.both(ctx, groupKeys)
	record, first := joined[key].Group, read[0].records[key]
	if joined[key].Stop != "" || first.silent || first.Said != roles.GroupGood ||
		!rolelease.MoveDied(ruleSides[record.Side], ruleSides[record.Goal], record.StartedAt, read[0].at) {
		return nil
	}
	startedAt, goal := record.StartedAt, record.Goal
	record.StartedAt, record.Goal, record.Read = time.Time{}, "", nil
	record.Number++
	counts, err := g.replace(ctx, key, record, read)
	if counts {
		g.logger.WarnContext(ctx, "a move has died before it opened the other side, and its start time is taken out of the record", "key", key,
			"side", record.Side, "number", record.Number, "started_at", startedAt, "goal", goal)
	}
	if err != nil {
		return fmt.Errorf("take the start time of a dead move out of %s: %w", key, err)
	}
	return nil
}

// replace writes record over what read holds, into the first store first. The record counts from that write on, so the
// answer says whether the write landed, and the second store is not written without it.
func (g groups) replace(ctx context.Context, key string, record roles.Group, read [len(groupBuckets)]groupsRead) (counts bool, err error) {
	text, err := roles.EncodeGroup(key, record)
	if err != nil {
		return false, err
	}
	for i, store := range g.stores {
		stored := read[i].records[key]
		if stored.silent {
			return counts, nil
		}
		landed, err := store.bucket.Load().Write(ctx, key, text, stored.newest)
		if err != nil {
			return counts, fmt.Errorf("bucket %s: %w", store.name, err)
		}
		if !landed {
			return counts, nil
		}
		counts = true
	}
	return counts, nil
}

func waitsForAPerson(stored [len(groupBuckets)]storedGroup, counts roles.JoinedGroup) bool {
	if stored[0].silent || stored[1].silent {
		return false
	}
	switch counts.Stop {
	case roles.StopMissing, roles.StopOlder, roles.StopContradicted:
		return true
	case roles.StopUnread:
		return stored[0].why != nil || stored[1].why != nil
	}
	return false
}

func textToCopy(stored [len(groupBuckets)]storedGroup, counts roles.JoinedGroup) *storedGroup {
	if counts.Stop != "" || stored[0].silent || stored[1].silent {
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
	case copied != nil && (s.covered != nil || s.number != copied.number):
		return copied.text
	case s.covered != nil && (s.Said == roles.GroupNewer || s.Said == roles.GroupGood && s.number >= remembered):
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
	if landed && (over.covered != nil || over.Said == roles.GroupSpoiled) {
		bucket.logger.ErrorContext(ctx, "a stored value was spoiled, and a good record lies over it", "bucket", s.name, "key", key)
		bucket.signals.Foreign()
	}
	return nil
}
