package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// Elsewhere releases a role whose guard answers ErrServedElsewhere at the program that serves it. It answers
	// whether the session still holds the role after that. epoch is the one that the caller stated, 0 for none.
	Elsewhere func(ctx context.Context, role string, epoch uint64, handsBack bool) (stands bool, err error)
	handsBack bool
}

// ErrServedElsewhere is what the guard's refusal of a role is where another program serves the role now.
var ErrServedElsewhere = errors.New("another program serves the role")

// ErrReleaseSuperseded is Elsewhere's answer to a release that states an earlier epoch than the holder's.
var ErrReleaseSuperseded = errRoleEffectSuperseded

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

func (r *Registry) refusesRelease(release RoleReleaseAuthority, roles ...string) error {
	guard, _ := r.guards()
	if guard == nil {
		return nil
	}
	for _, role := range roles {
		if err := guard(role); err != nil && (release.Elsewhere == nil || !errors.Is(err, ErrServedElsewhere)) {
			return fmt.Errorf("release role %s: %w", DiagnosticName(role), err)
		}
	}
	return nil
}

func (r *Registry) releaseRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, []string, error) {
	var kept, superseded []string
	for _, topic := range topics {
		if role, ok := roleOfTopic(topic); ok {
			if err := r.refusesRelease(release, role); err != nil {
				return nil, nil, err
			}
		}
	}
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
	if release.Elsewhere != nil && !r.Serves(role) {
		return release.Elsewhere(ctx, role, release.Stated.Epoch(role), release.handsBack)
	}
	stated, err := release.statementOf(role, sessionID)
	if err != nil {
		return false, err
	}
	claim, err := stated.readClaim(ctx, r, role)
	if errors.Is(err, bus.ErrRefused) {
		r.logger().Warn("role registry left a stored claim it cannot read to the role reaper", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
}

const roleClaimReleaseAttempts = 3

func (r *Registry) deleteRoleClaim(ctx context.Context, role string, read RoleClaim, stated roleEpochStatement, deletes func(claim RoleClaim) bool) (roleClaimWriteOutcome, RoleClaim, error) {
	return r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		writes:   deletes,
		prepare: func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error) {
			return func() (uint64, error) {
				return 0, r.roles().DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
			}, nil
		},
		landed: func(claim RoleClaim, _, epoch uint64) { r.forgetRoleHolder(role, claim.Revision, epoch) },
	})
}

func (r *Registry) releaseReadRoleClaim(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (bool, error) {
	outcome, stood, err := r.deleteRoleClaim(ctx, role, read, stated, func(claim RoleClaim) bool {
		return release.frees(claim, sessionID) && claim.sameGrant(read)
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
	return stands, r.markRoleClaimHandedBack(ctx, sessionID, role, stood, stated)
}

func (r *Registry) markRoleClaimHandedBack(ctx context.Context, sessionID, role string, read RoleClaim, stated roleEpochStatement) error {
	outcome, _, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		writes: func(claim RoleClaim) bool {
			return claim.HolderSessionID == sessionID && !claim.HandedBack && claim.sameGrant(read) &&
				(read.ClientInstanceID == "" || claim.ClientInstanceID == read.ClientInstanceID)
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
	weighed, viewErr := r.weighedRoles(sessionID, topics)
	if err := r.refusesRelease(release, weighed...); err != nil {
		return nil, nil, err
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
