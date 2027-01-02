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
	"github.com/sjawhar/envoy/rolelease"
)

type RoleReleaseAuthority struct {
	ClientInstanceID string
	Force            bool
	Stated           HolderStatement
	Rule             RoleRule
	// Elsewhere readies the release of a role that the guard refuses, at the program that serves it, and changes
	// nothing yet. It answers nil where this registry serves the role now. epoch is the one that the caller stated, 0
	// for none.
	Elsewhere func(ctx context.Context, role string, epoch uint64, handsBack bool) (ReleaseElsewhere, error)
	handsBack bool
	all       bool
}

// ReleaseElsewhere carries out a release that is ready, and answers whether the session still holds the role after it.
// Its error is ErrRoleMoved where the role has moved since: then Elsewhere is asked again.
type ReleaseElsewhere func(ctx context.Context) (stands bool, err error)

// ErrReleasedInPart says of a failed release that it had released a role before it failed.
var ErrReleasedInPart = errors.New("the release had begun")

// ErrServedElsewhere is what the guard's refusal of a role is where another program serves the role now.
var ErrServedElsewhere = errors.New("another program serves the role")

// ErrReleaseSuperseded is the answer of a ReleaseElsewhere to a release that states an earlier epoch than the holder's.
var ErrReleaseSuperseded = errRoleEffectSuperseded

// ErrUnnamedRole is all that a failed call says of a role that its caller did not name and may not know of.
var ErrUnnamedRole = errors.New("one of the session's roles cannot be checked or released now")

type unnamedRoleError struct{ cause error }

func (e *unnamedRoleError) Error() string   { return ErrUnnamedRole.Error() }
func (e *unnamedRoleError) Unwrap() []error { return []error{ErrUnnamedRole, e.cause} }

type laneHolderError struct {
	role  string
	cause error
}

func (e *laneHolderError) Error() string { return e.cause.Error() }
func (e *laneHolderError) Unwrap() error { return e.cause }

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

func (a RoleReleaseAuthority) failedAt(role string, err error) error {
	if !a.all || a.Stated.of(role).named {
		return err
	}
	return a.Rule.failedAt(role, err)
}

// FailedAtRow is RoleRule.FailedAtRow for a release that names topics, and so the roles of those topics.
func (a RoleReleaseAuthority) FailedAtRow(topics []string, err error) error {
	return a.Rule.FailedAtRow(err, append(rolesOfTopics(topics), a.Stated.namedRoles()...)...)
}

func (rule RoleRule) failedAt(role string, err error) error {
	if rule == nil {
		return err
	}
	if holds, unread := rule(role); unread == nil && holds {
		return err
	}
	return &unnamedRoleError{cause: err}
}

// FailedAtRow is err as the caller whom rule judges may hear it. A write of a session's interest row reads who holds
// each controller's role whose notices the row follows, and can fail there. Where the caller has not named that role
// and may not know of it, the text is that of ErrUnnamedRole alone.
func (rule RoleRule) FailedAtRow(err error, named ...string) error {
	lane, at := errors.AsType[*laneHolderError](err)
	if !at || slices.Contains(named, lane.role) {
		return err
	}
	return rule.failedAt(lane.role, err)
}

func releasedInPart(begun bool, err error) error {
	if !begun {
		return err
	}
	return fmt.Errorf("%w: %w", ErrReleasedInPart, err)
}

// releaseEach releases each role once, those of another program first: it asks for all of them before it
// changes anything, so a role that nobody can release now leaves the others as they are.
func (r *Registry) releaseEach(ctx context.Context, sessionID string, roles []string, release RoleReleaseAuthority) (stands map[string]bool, superseded []string, err error) {
	elsewhere := map[string]ReleaseElsewhere{}
	for _, role := range roles {
		refusal := r.refusal(role)
		if refusal == nil || elsewhere[role] != nil {
			continue
		}
		if release.Elsewhere != nil {
			elsewhere[role], refusal = release.Elsewhere(ctx, role, release.Stated.Epoch(role), release.handsBack)
		}
		if refusal != nil {
			return nil, nil, release.failedAt(role, fmt.Errorf("release role %s: %w", DiagnosticName(role), refusal))
		}
	}
	stands = make(map[string]bool, len(roles))
	carryOut := func(role string) error {
		if _, done := stands[role]; done {
			return nil
		}
		still, err := r.releaseWhereServed(ctx, sessionID, role, release, elsewhere[role])
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return releasedInPart(len(stands) != 0, release.failedAt(role, err))
		}
		stands[role] = still
		return nil
	}
	for _, role := range roles {
		if elsewhere[role] != nil {
			if err := carryOut(role); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, role := range roles {
		if err := carryOut(role); err != nil {
			return nil, nil, err
		}
	}
	slices.Sort(superseded)
	return stands, superseded, nil
}

const roleReleaseTries = 3

func (r *Registry) releaseWhereServed(ctx context.Context, sessionID, role string, release RoleReleaseAuthority, elsewhere ReleaseElsewhere) (stands bool, err error) {
	for try := 1; ; try++ {
		if elsewhere != nil {
			stands, err = elsewhere(ctx)
		} else {
			stands, err = r.releaseRoleClaim(ctx, sessionID, role, release)
		}
		if try == roleReleaseTries || release.Elsewhere == nil || !errors.Is(err, ErrRoleMoved) {
			return stands, err
		}
		if elsewhere, err = release.Elsewhere(ctx, role, release.Stated.Epoch(role), release.handsBack); err != nil {
			return false, err
		}
	}
}

func (r *Registry) releaseRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, []string, error) {
	var roles, kept []string
	for _, topic := range topics {
		if role, ok := roleOfTopic(topic); ok {
			roles = append(roles, role)
		}
	}
	stands, superseded, err := r.releaseEach(ctx, sessionID, roles, release)
	if err != nil {
		return nil, nil, err
	}
	for _, topic := range topics {
		if role, ok := roleOfTopic(topic); ok && stands[role] {
			kept = append(kept, topic)
		}
	}
	return kept, superseded, nil
}

func (r *Registry) releaseRoleClaim(ctx context.Context, sessionID, role string, release RoleReleaseAuthority) (bool, error) {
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
	record := r.freeing().Release
	return r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		writes:   deletes,
		prepare: func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error) {
			if record != nil {
				if err := record(ctx, role, claim.HolderSessionID); err != nil {
					return nil, err
				}
				record = nil
			}
			return func() (uint64, error) {
				return 0, r.roles().DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
			}, nil
		},
		landed: func(claim RoleClaim, _, epoch uint64) { r.forgetRoleHolder(role, claim.Revision, epoch) },
	})
}

func (r *Registry) releaseReadRoleClaim(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (stands bool, err error) {
	superseded := false
	_, err = r.inTurn(ctx, rolelease.ActRelease, role, func() (written roleWritten, err error) {
		stands, written, err = r.writeRoleRelease(ctx, sessionID, role, read, release, stated)
		if superseded = errors.Is(err, errRoleEffectSuperseded); superseded {
			return nil, nil
		}
		return written, err
	})
	if err == nil && superseded {
		err = errRoleEffectSuperseded
	}
	return stands, err
}

func (r *Registry) writeRoleRelease(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (stands bool, written roleWritten, err error) {
	outcome, stood, err := r.deleteRoleClaim(ctx, role, read, stated, func(claim RoleClaim) bool {
		return release.frees(claim, sessionID) && claim.sameGrant(read)
	})
	switch {
	case err != nil:
		return false, nil, fmt.Errorf("release role %s's claim held by %s: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return true, nil, errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return false, nil, fmt.Errorf("release role %s's claim held by %s: the claim was renewed under each of this release's %d conditional deletes and is left standing", role, sessionID, roleClaimReleaseAttempts)
	case outcome == roleClaimWriteLanded:
		return false, writtenRelease(read), nil
	case outcome != roleClaimWriteStood:
		return false, nil, nil
	}
	stands = stood.HolderSessionID == sessionID
	if !release.handsBack {
		return stands, nil, nil
	}
	marked, err := r.markRoleClaimHandedBack(ctx, sessionID, role, stood, stated)
	if marked {
		written = writtenRelease(stood)
	}
	return stands, written, err
}

func (r *Registry) markRoleClaimHandedBack(ctx context.Context, sessionID, role string, read RoleClaim, stated roleEpochStatement) (marked bool, err error) {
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
		return false, fmt.Errorf("mark role %s's claim held by %s handed back: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return false, errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return false, fmt.Errorf("mark role %s's claim held by %s handed back: the claim was written again under each of this release's %d conditional writes and is left unmarked", role, sessionID, roleClaimReleaseAttempts)
	}
	return outcome == roleClaimWriteLanded, nil
}

func (r *Registry) releaseReadExpiredRoleClaim(ctx context.Context, role string, claim RoleClaim, sessionTTL time.Duration, record func(ctx context.Context, role, holder string) error) (ExpiredRoleClaimRelease, error) {
	if claim.Revision == 0 {
		return ExpiredRoleClaimMissing, nil
	}
	if since := r.serviceStart(); !claim.HandedBack && sessionTTL > 0 && claim.Created.Before(since) && r.now().Sub(since) < sessionTTL {
		return ExpiredRoleClaimRetained, nil
	}
	failed := func(err error) (ExpiredRoleClaimRelease, error) {
		return ExpiredRoleClaimRetained, fmt.Errorf("release role %s's expired claim held by %s: %w", role, claim.HolderSessionID, err)
	}
	if record != nil {
		if err := record(ctx, role, claim.HolderSessionID); err != nil {
			return failed(err)
		}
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
		return failed(err)
	}
}

func (r *Registry) releaseAllRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) (weighed, superseded []string, err error) {
	release.all = true
	weighed, viewErr := r.weighedRoles(sessionID, topics)
	var scanned []scannedRoleClaim
	if viewErr != nil {
		if scanned, err = r.scanClaimsToRelease(ctx, sessionID, weighed, viewErr, release); err != nil {
			return nil, nil, err
		}
	}
	if _, superseded, err = r.releaseEach(ctx, sessionID, weighed, release); err != nil {
		return nil, nil, err
	}
	if viewErr != nil {
		tried, scannedSuperseded, err := r.releaseScannedClaims(ctx, sessionID, weighed, scanned, release)
		if err != nil {
			return nil, nil, err
		}
		weighed = append(weighed, tried...)
		superseded = append(superseded, scannedSuperseded...)
		slices.Sort(superseded)
	}
	return weighed, superseded, nil
}

func (r *Registry) scanClaimsToRelease(ctx context.Context, sessionID string, weighed []string, viewErr error, release RoleReleaseAuthority) ([]scannedRoleClaim, error) {
	r.logger().Info("role registry fell back to a scan of the role bucket to release a session's claims; its claim view cannot be served",
		slog.String("session_id", sessionID),
		slog.String("reason", viewErr.Error()),
	)
	claims, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims: %w", sessionID, err)
	}
	here := claims[:0]
	for _, scanned := range claims {
		role := scanned.Role
		refusal := r.refusal(role)
		switch {
		case errors.Is(refusal, ErrServedElsewhere):
			continue
		case refusal != nil && release.frees(scanned.Claim, sessionID) && !slices.Contains(weighed, role) && r.roles().RefusesRead(role) == nil:
			return nil, release.failedAt(role, fmt.Errorf("release role %s: %w", DiagnosticName(role), refusal))
		}
		here = append(here, scanned)
	}
	return here, nil
}

func (r *Registry) releaseScannedClaims(ctx context.Context, sessionID string, weighed []string, claims []scannedRoleClaim, release RoleReleaseAuthority) (tried, superseded []string, err error) {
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
	begun := len(weighed) != 0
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
			return nil, nil, releasedInPart(begun, err)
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
				return nil, nil, releasedInPart(begun, err)
			}
		}
		_, err = r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, nil, releasedInPart(begun, release.failedAt(role, err))
		}
		begun = begun || err == nil && release.frees(claim, sessionID)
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
