package rolestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
)

type groups struct {
	bucket *Bucket
	seen   *Seen
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

// Read asks for the store's clock last, so its answer is never older than the records. An older record than
// one that was read before counts as none: Bucket.Read has logged and counted it.
func (g groups) Read(ctx context.Context) (roleservice.Groups, error) {
	small, inSmall, err := g.record(ctx, bus.RoleGroupSmall)
	if err != nil {
		return roleservice.Groups{}, err
	}
	rest, _, err := g.record(ctx, bus.RoleGroupRest)
	if err != nil {
		return roleservice.Groups{}, err
	}
	info, err := g.bucket.info(ctx)
	if err != nil {
		return roleservice.Groups{}, err
	}
	if small.Side == roleservice.SideMissing {
		return roleservice.Groups{StoreTime: info.TimeStamp}, nil
	}
	read := roleservice.Groups{Small: small, Rest: rest, InSmall: inSmall, StoreTime: info.TimeStamp}
	g.seen.note(read)
	return read, nil
}

func (g groups) record(ctx context.Context, key string) (roleservice.Group, map[string]bool, error) {
	record, err := g.bucket.Read(ctx, key)
	if errors.Is(err, roles.ErrOlderGroup) {
		return roleservice.Group{}, nil, nil
	}
	if err != nil {
		return roleservice.Group{}, nil, fmt.Errorf("read %s: %w", key, err)
	}
	if !record.Found {
		return roleservice.Group{}, nil, nil
	}
	group, err := roles.DecodeGroup(key, record.Value)
	if err != nil {
		g.bucket.signals.UnreadableRecord()
		return roleservice.Group{}, nil, err
	}
	named := make(map[string]bool, len(group.Roles))
	for _, role := range group.Roles {
		named[role] = true
	}
	return roleservice.Group{
		Side: sides[group.Side], StartedAt: group.StartedAt, LeasesLostAt: group.LeasesLostAt, RestoredAt: group.RestoredAt,
	}, named, nil
}
