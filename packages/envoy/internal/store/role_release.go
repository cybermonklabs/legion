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

// RoleReleaseAuthority is how a release of a session's role claims is authorised: the process
// that asked for it, or an administrator's force. Registry.Remove takes one, stated by its
// caller rather than inferred from the rest of the request, because the two routes that reach
// Remove are authorised differently and nothing in the shape of a request says which: POST
// /v1/interests/unsubscribe is a client handing back the roles its own process holds, and DELETE
// /v1/interests/<session_id> is an operator removing a session's interests whoever holds them.
//
// The zero value frees nothing, and that is the point of the type: a session id names no
// process, so a release that cannot say which process it is looks exactly like the release a
// second process that resumed a live session's id would send, and the live holder's claim is
// what that release would take.
type RoleReleaseAuthority struct {
	ClientInstanceID string
	Force            bool
	// Stated is what the release's request states of the roles it acts on (HolderStatement),
	// which only POST /v1/interests/unsubscribe states. A role it states an epoch for, and Rule
	// holds, is read from the role bucket stream's leader for every decision of its release, and
	// its claim is neither freed nor marked where that claim carries a later epoch and names a
	// holder the statement's holder test shows: the release is a former holder's, refused as
	// superseded (errRoleEffectSuperseded), and the role's lane topic stays. Any other role gets
	// the release's own checks alone.
	Stated HolderStatement
	// Rule is the caller's rule over the roles the request may hold (RoleRule), nil for one that
	// holds every role, asked once for each role Stated names an epoch for, where the release
	// weighs that role's claim (statementOf).
	Rule      RoleRule
	handsBack bool
}

var errRoleEffectSuperseded = errors.New("the role's claim carries a later holder epoch than the request states")

func (a RoleReleaseAuthority) frees(claim RoleClaim, sessionID string) bool {
	if claim.HolderSessionID != sessionID {
		return false
	}
	return a.Force || claim.HeldByProcess(a.ClientInstanceID)
}

// statementOf is the statement this release weighs role's claim under, decided once, from one ask
// of Rule: a role Stated names an epoch for is weighed as stated where Rule holds it, and with no
// statement where Rule refuses it, as a role the request may not learn the claim of. Where Rule
// could not be read the release cannot tell which of the two applies, so the role is neither freed
// nor marked, and the error wraps Rule's. A role Stated names no epoch for asks nothing.
func (a RoleReleaseAuthority) statementOf(role string) (roleEpochStatement, error) {
	stated := a.Stated.of(role)
	if !stated.named || a.Rule == nil {
		return stated, nil
	}
	holds, err := a.Rule(role)
	switch {
	case err != nil:
		return roleEpochStatement{}, fmt.Errorf("weigh the holder epoch stated for role %s: %w", DiagnosticName(role), err)
	case !holds:
		return roleEpochStatement{}, nil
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
	stated, err := release.statementOf(role)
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

func (r *Registry) releaseReadRoleClaim(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (bool, error) {
	outcome, stood, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		writes:   func(claim RoleClaim) bool { return release.frees(claim, sessionID) && claim.sameGrant(read) },
		send: func(ctx context.Context, claim RoleClaim) (uint64, error) {
			return 0, r.roles().DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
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
		send: func(ctx context.Context, claim RoleClaim) (uint64, error) {
			marked := claim
			marked.HandedBack = true
			data, err := encodeRoleClaim(marked)
			if err != nil {
				return 0, err
			}
			return r.roles().UpdateWithin(ctx, role, data, claim.Revision)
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
	r.mu.RLock()
	restoredRevision, restored := r.restoredRoleRevisions[role]
	r.mu.RUnlock()
	if restored && restoredRevision == claim.Revision && !claim.HandedBack && sessionTTL > 0 && r.now().Sub(r.openedAt) < sessionTTL {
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

func (r *Registry) releaseAllRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, error) {
	weighed, viewErr := r.weighedRoles(sessionID, topics)
	var superseded []string
	for _, role := range weighed {
		_, err := r.releaseRoleClaim(ctx, sessionID, role, release)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, err
		}
	}
	if viewErr != nil {
		scanned, err := r.releaseAllRoleClaimsByScan(ctx, sessionID, weighed, viewErr, release)
		if err != nil {
			return nil, err
		}
		superseded = append(superseded, scanned...)
		slices.Sort(superseded)
	}
	return superseded, nil
}

func (r *Registry) releaseAllRoleClaimsByScan(ctx context.Context, sessionID string, weighed []string, viewErr error, release RoleReleaseAuthority) ([]string, error) {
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
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims: %w", sessionID, err)
	}
	var superseded []string
	named := release.Stated.namedRoles()
	for scannedIndex, namedIndex := 0, 0; scannedIndex < len(claims) || namedIndex < len(named); {
		var role string
		var scanned *scannedRoleClaim
		if scannedIndex < len(claims) && (namedIndex == len(named) || claims[scannedIndex].Role <= named[namedIndex]) {
			scanned = &claims[scannedIndex]
			role = scanned.Role
			scannedIndex++
		} else {
			role = named[namedIndex]
		}
		if namedIndex < len(named) && named[namedIndex] == role {
			namedIndex++
		}
		if slices.Contains(weighed, role) {
			continue
		}
		stated, err := release.statementOf(role)
		if err != nil {
			return nil, err
		}
		if scanned == nil {
			continue
		}
		if err := r.roles().RefusesRead(role); err != nil {
			refusedKeys.met(role, err)
			continue
		}
		if scanned.Err != nil {
			undecodable.met(role, scanned.Err)
			continue
		}
		// A role weighed under a stated epoch is decided on the leader's record and not on the
		// scan's copy, which can still hold a delete marker or a former holder's claim; every
		// other role on the record the scan delivered.
		claim := scanned.Claim
		if stated.named {
			if claim, err = r.RoleClaimFromLeader(ctx, role); err != nil {
				return nil, err
			}
		}
		_, err = r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, err
		}
	}
	return superseded, nil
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
