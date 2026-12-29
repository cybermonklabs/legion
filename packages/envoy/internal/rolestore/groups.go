package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
)

type groups struct {
	first, copied *groupStore
	records       roles.GroupStores
	seen          *Seen
	signals       *roleservice.Signals
	logger        *slog.Logger
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

// Read asks for the clock of a store last, so its answer is never older than the records. A record that nobody
// may follow counts as none, for every role if it is the small group's: only that one says which roles are in it.
func (g groups) Read(ctx context.Context) (roleservice.Groups, error) {
	var small, rest roleservice.Group
	var inSmall map[string]bool
	reads, both := errgroup.WithContext(ctx)
	reads.Go(func() (err error) { small, inSmall, err = g.record(both, bus.RoleGroupSmall); return err })
	reads.Go(func() (err error) { rest, _, err = g.record(both, bus.RoleGroupRest); return err })
	if err := reads.Wait(); err != nil {
		return roleservice.Groups{}, err
	}
	at, err := g.clock(ctx)
	if err != nil {
		return roleservice.Groups{}, err
	}
	if small.Side == roleservice.SideMissing {
		return roleservice.Groups{StoreTime: at}, nil
	}
	read := roleservice.Groups{Small: small, Rest: rest, InSmall: inSmall, StoreTime: at}
	g.seen.note(read)
	return read, nil
}

func (g groups) record(ctx context.Context, key string) (roleservice.Group, map[string]bool, error) {
	group, err := g.records.ReadGroup(ctx, key)
	if errors.Is(err, roles.ErrNoGroup) {
		return roleservice.Group{}, nil, nil
	}
	if errors.Is(err, roles.ErrOlderGroup) || errors.Is(err, roles.ErrNewerGroup) || errors.Is(err, roles.ErrGroupsDiffer) {
		g.logger.ErrorContext(ctx, "nobody may follow the record of a group", "key", key, "error", err)
		g.signals.UnreadableRecord()
		return roleservice.Group{}, nil, nil
	}
	if err != nil {
		return roleservice.Group{}, nil, fmt.Errorf("read %s: %w", key, err)
	}
	named := make(map[string]bool, len(group.Roles))
	for _, role := range group.Roles {
		named[role] = true
	}
	return roleservice.Group{
		Side: sides[group.Side], StartedAt: group.StartedAt, LeasesLostAt: group.LeasesLostAt, RestoredAt: group.RestoredAt,
	}, named, nil
}

func (g groups) clock(ctx context.Context) (time.Time, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		at  time.Time
		err error
	}
	answers := make(chan answer, 2)
	for _, store := range []*groupStore{g.first, g.copied} {
		go func() {
			at, err := clockOf(ctx, store)
			answers <- answer{at, err}
		}()
	}
	one := <-answers
	if one.err != nil {
		other := <-answers
		if other.err == nil {
			return other.at, nil
		}
		return time.Time{}, errors.Join(one.err, other.err)
	}
	return one.at, nil
}

func (g groups) Heal(ctx context.Context) error {
	var heals errgroup.Group
	errs := make([]error, 2)
	for i, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		heals.Go(func() error {
			lost, err := g.records.HealGroup(ctx, key)
			if lost {
				g.logger.ErrorContext(ctx, "a store did not have the latest record of a group", "key", key, "has_it_again", err == nil)
				g.signals.UnreadableRecord()
			}
			if err != nil {
				errs[i] = fmt.Errorf("bring both records of %s in line: %w", key, err)
			}
			return nil
		})
	}
	_ = heals.Wait()
	return errors.Join(errs...)
}

type groupBucket struct{ *Bucket }

func (b groupBucket) Read(ctx context.Context, key string) ([]byte, uint64, error) {
	record, err := b.Bucket.Read(ctx, key)
	return record.Value, record.Revision, err
}

type groupStore = roles.Reopened[groupBucket]

func clockOf(ctx context.Context, store *groupStore) (at time.Time, err error) {
	err = store.On(ctx, func(b groupBucket) error {
		info, err := b.info(ctx)
		at = info.TimeStamp
		return err
	})
	return at, err
}

// OpenGroups opens the two stores of the groups' records alone, for a program that writes them and ends.
func OpenGroups(ctx context.Context, conn *nats.Conn, logger *slog.Logger) (roles.GroupStores, error) {
	g, err := openGroups(ctx, conn, nil, nil, logger)
	if err != nil {
		return roles.GroupStores{}, fmt.Errorf("open the stores of the groups' records: %w", err)
	}
	return g.records, nil
}
