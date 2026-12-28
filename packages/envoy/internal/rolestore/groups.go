package rolestore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
)

type groups struct {
	bucket *Bucket
	seen   *SeenLeases
}

var sides = map[roles.GroupSide]roleservice.Side{
	roles.GroupMoving: roleservice.SideMoving, roles.GroupListener: roleservice.SideListener, roles.GroupService: roleservice.SideService,
}

// Read asks for the store's clock last, so its answer is never older than the records.
func (g groups) Read(ctx context.Context) (roleservice.Groups, error) {
	small, inSmall, err := g.record(ctx, bus.RoleGroupSmall)
	if err != nil {
		return roleservice.Groups{}, err
	}
	rest, _, err := g.record(ctx, bus.RoleGroupRest)
	if err != nil {
		return roleservice.Groups{}, err
	}
	g.seen.note(small.LeasesLostAt, small.RestoredAt, rest.LeasesLostAt, rest.RestoredAt)
	info, err := g.bucket.info(ctx)
	if err != nil {
		return roleservice.Groups{}, err
	}
	if small.Side == roleservice.SideMissing {
		return roleservice.Groups{StoreTime: info.TimeStamp}, nil
	}
	return roleservice.Groups{Small: small, Rest: rest, InSmall: inSmall, StoreTime: info.TimeStamp}, nil
}

func (g groups) record(ctx context.Context, key string) (roleservice.Group, map[string]bool, error) {
	record, err := g.bucket.Read(ctx, key)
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
