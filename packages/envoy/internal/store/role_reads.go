package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const togetherRefusedFor = 10 * time.Minute

var cutoffGroups = []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest}

type claimRead struct {
	claim RoleClaim
	err   error
}

type rolesRead struct {
	claims map[string]claimRead
	cutoff RoleCutoffOf
}

func (read rolesRead) of(role string) *claimRead {
	if claim, is := read.claims[role]; is {
		return &claim
	}
	return nil
}

func (r *Registry) readRoles(ctx context.Context, moves RoleMoves, roles []string, notBelow uint64) rolesRead {
	bucket := r.unguardedRoles()
	read := rolesRead{claims: make(map[string]claimRead, len(roles)), cutoff: readOnce(moves.Cutoff)}
	if entries, together := r.readTogether(ctx, bucket, roles, notBelow); together {
		for _, role := range roles {
			claim, _, _, err := claimOfEntry(role, entries[role])
			read.claims[role] = claimRead{claim, err}
		}
		read.cutoff = func(_ context.Context, group contracts.CutoffGroup) (uint64, error) {
			return contracts.ReadCutoff(entries[contracts.CutoffKey(group)].Value).Number, nil
		}
		return read
	}
	for _, role := range roles {
		claim, _, _, err := readRoleRecordFromLeaderOf(ctx, bucket, role)
		read.claims[role] = claimRead{claim, err}
	}
	return read
}

func readOnce(cutoff RoleCutoffOf) RoleCutoffOf {
	type answer struct {
		number uint64
		err    error
	}
	read := map[contracts.CutoffGroup]answer{}
	return func(ctx context.Context, group contracts.CutoffGroup) (uint64, error) {
		got, is := read[group]
		if !is {
			got.number, got.err = cutoff(ctx, group)
			read[group] = got
		}
		return got.number, got.err
	}
}

func (r *Registry) readTogether(ctx context.Context, bucket bus.KeyValue, roles []string, notBelow uint64) (map[string]bus.LeaderEntry, bool) {
	now := r.now()
	if until := r.togetherRefused.Load(); until != nil && now.Before(*until) {
		return nil, false
	}
	keys := append(make([]string, 0, len(roles)+len(cutoffGroups)), roles...)
	for _, group := range cutoffGroups {
		keys = append(keys, contracts.CutoffKey(group))
	}
	entries, answered, err := bus.BoundedOn(ctx, bucket, func() (map[string]bus.LeaderEntry, error) { return bucket.ReadTogether(ctx, keys, notBelow) })
	if errors.Is(err, bus.ErrPublishDenied) {
		until := now.Add(togetherRefusedFor)
		r.togetherRefused.Store(&until)
		r.logger().Info("role registry may not read the claims of several roles in one request, so it reads one after the other at the leader and asks again in ten minutes",
			slog.String("error", err.Error()))
	}
	return entries, answered && err == nil
}

func claimOfEntry(role string, entry bus.LeaderEntry) (claim RoleClaim, writeRev, floorEpoch uint64, err error) {
	switch entry.Kind {
	case bus.LeaderAbsent:
		return RoleClaim{}, 0, 0, nil
	case bus.LeaderMarker:
		return RoleClaim{}, entry.Revision, parseHeaderEpoch(entry.Header), nil
	case bus.LeaderServerWritten:
		return RoleClaim{}, 0, 0, fmt.Errorf("%w: role %s's key holds a message the server wrote", ErrMalformedRoleClaim, DiagnosticName(role))
	}
	claim, err = DecodeRoleClaim(entry.Value)
	if err != nil {
		return RoleClaim{}, 0, 0, err
	}
	claim.Revision = entry.Revision
	return claim, entry.Revision, claim.epochFloor(), nil
}

func readRoleRecordFromLeaderOf(ctx context.Context, bucket bus.KeyValue, role string) (claim RoleClaim, writeRev, floorEpoch uint64, err error) {
	leader, answered, err := bus.BoundedOn(ctx, bucket, func() (bus.LeaderEntry, error) { return bucket.ReadFromLeader(ctx, role) })
	switch {
	case answered && ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), ctx.Err())
	case !answered, err != nil:
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), err)
	}
	return claimOfEntry(role, leader)
}
