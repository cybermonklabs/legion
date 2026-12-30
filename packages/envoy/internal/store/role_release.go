package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

type RoleReleaseAuthority struct {
	ClientInstanceID string
	Force            bool
	Stated           HolderStatement
	Rule             RoleRule
	handsBack        bool
	order            uint64
	claims           map[string]RoleClaim
}

var errRoleEffectSuperseded = errors.New("the role's claim carries a later holder epoch than the request states")

func (a RoleReleaseAuthority) frees(claim RoleClaim, sessionID string) bool {
	if claim.HolderSessionID != sessionID {
		return false
	}
	return a.Force || claim.HeldByProcess(a.ClientInstanceID)
}

func (a RoleReleaseAuthority) statementOf(role, sessionID string) (roleEpochStatement, error) {
	stated := a.Stated.of(role)
	if !stated.named || a.Rule == nil {
		return stated, nil
	}
	holds, err := a.Rule(role)
	switch {
	case err != nil:
		return roleEpochStatement{}, fmt.Errorf("weigh the holder epoch stated for role %s: %w", DiagnosticName(role), err)
	case !holds:
		stated.shown = func(_ context.Context, holder string) bool { return holder == sessionID }
	}
	return stated, nil
}

func (r *Registry) releaseRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, []string, error) {
	var kept, superseded []string
	results := make(map[string]bool)
	for _, topic := range topics {
		role, ok := roleOfTopic(topic)
		if !ok {
			continue
		}
		stands, weighed := results[role]
		if !weighed {
			var err error
			stands, err = r.releaseRoleClaim(ctx, sessionID, role, release)
			if errors.Is(err, errRoleEffectSuperseded) {
				superseded = append(superseded, role)
			} else if err != nil {
				return nil, nil, err
			}
			results[role] = stands
		}
		if stands {
			kept = append(kept, topic)
		}
	}
	slices.Sort(superseded)
	return kept, superseded, nil
}

func (r *Registry) releaseRoleClaim(ctx context.Context, sessionID, role string, release RoleReleaseAuthority) (bool, error) {
	stated, err := release.statementOf(role, sessionID)
	if err != nil {
		return false, err
	}
	var claim RoleClaim
	if release.order > 0 {
		claim = release.claims[role]
	} else if claim, err = stated.readClaim(ctx, r, role); errors.Is(err, bus.ErrRefused) {
		r.logger().Warn("role registry left a stored claim it cannot read to the role reaper", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
}

func (r *Registry) unsubscribeClaims(ctx context.Context, sessionID string, topics, stored []string) (map[string]RoleClaim, error) {
	if len(topics) > 0 {
		return r.readReleaseClaims(ctx, rolesOfTopics(topics))
	}
	weighed, viewErr := r.weighedRoles(sessionID, stored)
	claims, err := r.readReleaseClaims(ctx, weighed)
	if err != nil || viewErr == nil {
		return claims, err
	}
	r.logger().Info("role registry fell back to a scan of the role bucket to release a session's claims; its claim view cannot be served",
		slog.String("session_id", sessionID),
		slog.String("reason", viewErr.Error()),
	)
	scanned, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims: %w", sessionID, err)
	}
	for _, found := range scanned {
		if _, read := claims[found.Role]; read {
			continue
		}
		if err := r.roles().RefusesRead(found.Role); err != nil || found.Err != nil {
			if err == nil {
				r.logger().Warn("role registry could not read a stored claim while releasing a session's claims; it stays in the bucket, unreleased by this deregistration",
					slog.String("session_id", sessionID), slog.String("role", found.Role), slog.String("error", found.Err.Error()))
				continue
			}
			claims[found.Role] = RoleClaim{}
			continue
		}
		claim := found.Claim
		if claim.HolderSessionID == sessionID {
			if claim, err = r.RoleClaimFromLeader(ctx, found.Role); err != nil {
				return nil, err
			}
		}
		claims[found.Role] = claim
	}
	return claims, nil
}

func (r *Registry) readReleaseClaims(ctx context.Context, roles []string) (map[string]RoleClaim, error) {
	claims := make(map[string]RoleClaim, len(roles))
	for _, role := range roles {
		claim, err := r.RoleClaimFromLeader(ctx, role)
		if errors.Is(err, bus.ErrRefused) {
			r.logger().Warn("role registry left a stored claim it cannot read to the role reaper", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
			claim, err = RoleClaim{}, nil
		}
		if err != nil {
			return nil, err
		}
		claims[role] = claim
	}
	return claims, nil
}

const roleClaimReleaseAttempts = 3

func (r *Registry) releaseReadRoleClaim(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (bool, error) {
	outcome, stood, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:       role,
		attempts:   roleClaimReleaseAttempts,
		stated:     stated,
		fromLeader: release.order > 0,
		writes: func(claim RoleClaim) bool {
			return release.frees(claim, sessionID) && claim.sameGrant(read) && claim.releasableAt(read, release.order)
		},
		prepare: func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error) {
			return func() (uint64, error) {
				return 0, r.roles().DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
			}, nil
		},
		landed: func(claim RoleClaim, _, epoch uint64) { r.forgetRoleHolder(role, claim.Revision, epoch) },
	})
	switch {
	case err != nil:
		return false, fmt.Errorf("release role %s's claim held by %s: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return true, errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return false, fmt.Errorf("release role %s's claim held by %s: the claim was renewed under each of this release's %d conditional deletes and is left standing", role, sessionID, roleClaimReleaseAttempts)
	case outcome != roleClaimWriteStood:
		return false, nil
	}
	stands := stood.HolderSessionID == sessionID
	if !release.handsBack {
		return stands, nil
	}
	return stands, r.markRoleClaimHandedBack(ctx, sessionID, role, stood, read, release.order, stated)
}

func (r *Registry) markRoleClaimHandedBack(ctx context.Context, sessionID, role string, read, first RoleClaim, order uint64, stated roleEpochStatement) error {
	outcome, _, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:       role,
		attempts:   roleClaimReleaseAttempts,
		stated:     stated,
		fromLeader: order > 0,
		writes: func(claim RoleClaim) bool {
			return claim.HolderSessionID == sessionID && !claim.HandedBack && claim.sameGrant(read) &&
				(read.ClientInstanceID == "" || claim.ClientInstanceID == read.ClientInstanceID) && claim.releasableAt(first, order)
		},
		prepare: func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error) {
			marked := claim
			marked.HandedBack = true
			data, err := encodeRoleClaim(marked)
			if err != nil {
				return nil, err
			}
			return func() (uint64, error) { return r.roles().UpdateWithin(ctx, role, data, claim.Revision) }, nil
		},
		landed: func(_ RoleClaim, revision, epoch uint64) { r.setOwnRoleHolder(role, sessionID, revision, epoch) },
	})
	switch {
	case err != nil:
		return fmt.Errorf("mark role %s's claim held by %s handed back: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return fmt.Errorf("mark role %s's claim held by %s handed back: the claim was written again under each of this release's %d conditional writes and is left unmarked", role, sessionID, roleClaimReleaseAttempts)
	}
	return nil
}

func (r *Registry) releaseReadExpiredRoleClaim(ctx context.Context, role string, claim RoleClaim, sessionTTL time.Duration) (ExpiredRoleClaimRelease, error) {
	if claim.Revision == 0 {
		return ExpiredRoleClaimMissing, nil
	}
	if since := r.serviceStart(); !claim.HandedBack && sessionTTL > 0 && claim.Created.Before(since) && r.now().Sub(since) < sessionTTL {
		return ExpiredRoleClaimRetained, nil
	}
	epoch := r.roleViewEpoch()
	roles := r.roles()
	_, _, err := bus.BoundedOn(ctx, roles, func() (struct{}, error) {
		return struct{}{}, roles.DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
	})
	switch {
	case err == nil:
		r.forgetRoleHolder(role, claim.Revision, epoch)
		return ExpiredRoleClaimReleased, nil
	case errors.Is(err, nats.ErrKeyNotFound):
		return ExpiredRoleClaimMissing, nil
	case bus.IsCASConflict(err):
		return ExpiredRoleClaimSuperseded, nil
	default:
		return ExpiredRoleClaimRetained, fmt.Errorf("release role %s's expired claim held by %s: %w", role, claim.HolderSessionID, err)
	}
}

func (r *Registry) releaseAllRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) (weighed, superseded []string, err error) {
	var viewErr error
	if release.order > 0 {
		weighed = slices.Sorted(maps.Keys(release.claims))
	} else {
		weighed, viewErr = r.weighedRoles(sessionID, topics)
	}
	for _, role := range weighed {
		_, err := r.releaseRoleClaim(ctx, sessionID, role, release)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, nil, err
		}
	}
	if viewErr != nil {
		tried, scannedSuperseded, err := r.releaseAllRoleClaimsByScan(ctx, sessionID, weighed, viewErr, release)
		if err != nil {
			return nil, nil, err
		}
		weighed = append(weighed, tried...)
		superseded = append(superseded, scannedSuperseded...)
		slices.Sort(superseded)
	}
	return weighed, superseded, nil
}

func (r *Registry) releaseAllRoleClaimsByScan(ctx context.Context, sessionID string, weighed []string, viewErr error, release RoleReleaseAuthority) (tried, superseded []string, err error) {
	r.logger().Info("role registry fell back to a scan of the role bucket to release a session's claims; its claim view cannot be served",
		slog.String("session_id", sessionID),
		slog.String("reason", viewErr.Error()),
	)
	refusedKeys := claimsLeft{
		message: "role registry left stored claims it cannot read to the role reaper while releasing a session's claims; key_bytes and error are the first claim's",
		example: func(key string) slog.Attr { return slog.Int("key_bytes", len(key)) },
	}
	undecodable := claimsLeft{
		message: "role registry could not read stored claims while releasing a session's claims; they stay in the bucket, unreleased by this deregistration, and role and error are the first claim's",
		example: func(role string) slog.Attr { return slog.String("role", role) },
	}
	defer undecodable.report(r.logger(), sessionID)
	defer refusedKeys.report(r.logger(), sessionID)
	claims, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, nil, fmt.Errorf("list the role bucket's keys to release %s's claims: %w", sessionID, err)
	}
	found := make(map[string]*scannedRoleClaim, len(claims))
	roles := release.Stated.namedRoles()
	for i := range claims {
		found[claims[i].Role] = &claims[i]
		roles = append(roles, claims[i].Role)
	}
	slices.Sort(roles)
	for _, role := range slices.Compact(roles) {
		if slices.Contains(weighed, role) {
			continue
		}
		stated, err := release.statementOf(role, sessionID)
		if err != nil {
			return nil, nil, err
		}
		scanned := found[role]
		if scanned == nil {
			continue
		}
		if err := r.roles().RefusesRead(role); err != nil {
			refusedKeys.met(role, err)
			tried = append(tried, role)
			continue
		}
		if scanned.Err != nil {
			undecodable.met(role, scanned.Err)
			continue
		}
		claim := scanned.Claim
		if stated.named && claim.HolderSessionID == sessionID {
			if claim, err = r.RoleClaimFromLeader(ctx, role); err != nil {
				return nil, nil, err
			}
		}
		_, err = r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, nil, err
		}
		tried = append(tried, role)
	}
	return tried, superseded, nil
}

type claimsLeft struct {
	message string
	example func(role string) slog.Attr

	count int
	role  string
	err   error
}

func (c *claimsLeft) met(role string, err error) {
	c.count++
	if c.count == 1 {
		c.role, c.err = role, err
	}
}

func (c *claimsLeft) report(log *slog.Logger, sessionID string) {
	if c.count == 0 {
		return
	}
	log.Warn(c.message,
		slog.String("session_id", sessionID),
		slog.Int("claims", c.count),
		c.example(c.role),
		slog.String("error", c.err.Error()),
	)
}
