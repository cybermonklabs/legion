package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type RoleClaim struct {
	HolderSessionID       string `json:"holder_session_id"`
	ClaimedAt             int64  `json:"claimed_at"`
	PreviousSessionID     string `json:"previous_session_id"`
	GrantID               string `json:"grant_id,omitempty"`
	BoundEpoch            uint64 `json:"holder_epoch,omitempty"`
	BoundGrantID          string `json:"holder_epoch_grant_id,omitempty"`
	ClientInstanceID      string `json:"client_instance_id,omitempty"`
	RenewedAt             int64  `json:"renewed_at,omitempty"`
	RenewedWithoutProcess bool   `json:"renewed_without_process,omitempty"`
	HandedBack            bool   `json:"handed_back,omitempty"`
	Revision              uint64 `json:"-"`

	Created time.Time `json:"-"`

	unknown map[string]json.RawMessage
}

var roleClaimKeys = JSONKeys(reflect.TypeFor[RoleClaim]())

func (c RoleClaim) LastAnsweredAt() int64 {
	if c.RenewedAt > 0 {
		return c.RenewedAt
	}
	return c.ClaimedAt
}

func (c RoleClaim) HeldByProcess(instance string) bool {
	return instance != "" && c.ClientInstanceID == instance
}

// HeldByClaimant reports whether the claim names the session sessionID and the client instance
// instance (HeldByProcess). An empty instance holds no claim.
func (c RoleClaim) HeldByClaimant(sessionID, instance string) bool {
	return c.HolderSessionID == sessionID && c.HeldByProcess(instance)
}

func (c RoleClaim) HolderEpoch() uint64 {
	if ep, _, ok := parseEpochGrantID(c.GrantID); ok {
		return ep
	}
	if c.BoundGrantID == c.GrantID {
		return c.BoundEpoch
	}
	return 0
}

func (c RoleClaim) epochFloor() uint64 {
	return max(c.HolderEpoch(), c.BoundEpoch)
}

func (c RoleClaim) sameGrant(read RoleClaim) bool {
	if c.GrantID != "" {
		if _, cID, ok := parseEpochGrantID(c.GrantID); ok {
			if _, readID, ok := parseEpochGrantID(read.GrantID); ok {
				return cID == readID
			}
		}
		return c.GrantID == read.GrantID
	}
	return c.ClaimedAt == read.ClaimedAt
}

type ExpiredRoleClaimRelease uint8

const (
	ExpiredRoleClaimReleased ExpiredRoleClaimRelease = iota
	ExpiredRoleClaimMissing
	ExpiredRoleClaimSuperseded
	ExpiredRoleClaimRetained
)

type scannedRoleClaim struct {
	Role  string
	Claim RoleClaim
	Err   error
}

func (r *Registry) roleClaimsUntil(ctx context.Context) ([]scannedRoleClaim, error) {
	claims := map[string]scannedRoleClaim{}
	_, err := kvwatch.ScanExistingKeysOn(context.WithoutCancel(ctx), r.roles(), jetstream.AllKeys, "role claims", kvwatch.ScanIdleTimeout, r.timerClock(), r.logger(), func(entry kvwatch.Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if scanned, ok := claims[entry.Key]; ok && scanned.Claim.Revision >= entry.Revision {
			return nil
		}
		claim, decodeErr := DecodeRoleClaim(entry.Value)
		claim.Revision, claim.Created = entry.Revision, entry.Created
		claims[entry.Key] = scannedRoleClaim{Role: entry.Key, Claim: claim, Err: decodeErr}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return slices.SortedFunc(maps.Values(claims), func(a, b scannedRoleClaim) int { return strings.Compare(a.Role, b.Role) }), nil
}

var ErrMalformedRoleClaim = errors.New("malformed role claim")

func DecodeRoleClaim(value []byte) (RoleClaim, error) {
	var claim RoleClaim
	unknown, err := DecodeKeeping(value, &claim, roleClaimKeys)
	if err == nil {
		if strings.TrimSpace(claim.HolderSessionID) == "" {
			return RoleClaim{}, fmt.Errorf("%w: it names no holder", ErrMalformedRoleClaim)
		}
		claim.unknown = unknown
		return claim, nil
	}
	if json.Valid(value) {
		return RoleClaim{}, fmt.Errorf("%w: %w", ErrMalformedRoleClaim, err)
	}
	holder := strings.TrimSpace(string(value))
	if holder == "" {
		return RoleClaim{}, fmt.Errorf("%w: a legacy record with an empty holder", ErrMalformedRoleClaim)
	}
	return RoleClaim{HolderSessionID: holder}, nil
}

func encodeRoleClaim(claim RoleClaim) ([]byte, error) {
	return EncodeKeeping(claim, claim.unknown)
}

func newRoleHolderCopy(r *Registry) kvwatch.Copy[string] {
	return kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		claim, err := DecodeRoleClaim(entry.Value)
		if err != nil {
			return "", false, err
		}
		return claim.HolderSessionID, true, nil
	}, Removed: r.roleRepair.swept})
}

type roleCache struct{ r *Registry }

func (c roleCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.BeginRead(read)
	r.roleRepair.begin(read)
}

func (c roleCache) EndScan(kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleRepair.endScan()
}

func (c roleCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	var malformed error
	if r.roleRepair.counting() {
		before, held := r.roleHolders.Get(entry.Key)
		malformed = r.roleHolders.Delivered(entry)
		after, holds := r.roleHolders.Get(entry.Key)
		r.roleRepair.delivered(entry.Key, before, held, after, holds)
	} else {
		malformed = r.roleHolders.Delivered(entry)
	}
	r.holdersMu.Unlock()
	if malformed != nil {
		r.logger().Warn("role claim watcher found a claim it cannot read; it names no holder",
			slog.String("role", entry.Key),
			slog.Uint64("revision", entry.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

func (c roleCache) CompleteRead(read kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	r.roleRepair.sweep(&r.roleHolders)
	found := r.roleRepair.complete(read, r.now())
	r.holdersMu.Unlock()
	if found.putBack > 0 || found.tookOut > 0 {
		r.logger().Info(fmt.Sprintf("role claim repair put back %d claims and took out %d", found.putBack, found.tookOut),
			slog.Int("put_back", found.putBack),
			slog.Int("took_out", found.tookOut),
			slog.Any("put_back_roles", found.putBackRoles),
			slog.Any("took_out_roles", found.tookOutRoles),
		)
	}
}

func (r *Registry) setOwnRoleHolder(role, holder string, revision, epoch uint64) {
	if r.roleWatcher == nil {
		return
	}
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.Put(r.roleWatcher, epoch, role, holder, revision)
}

func (r *Registry) forgetRoleHolder(role string, revision, epoch uint64) {
	if r.roleWatcher == nil {
		return
	}
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.Evict(r.roleWatcher, epoch, role, revision+1)
}

func (r *Registry) roleViewEpoch() uint64 {
	if r.roleWatcher == nil {
		return 0
	}
	_, epoch := r.roleWatcher.Handle()
	return epoch
}

type HolderEpochs map[string]uint64

type HolderShown func(ctx context.Context, holderSessionID string) bool

func (e HolderEpochs) of(role string, shown HolderShown) roleEpochStatement {
	epoch := e[role]
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: shown}
}

type roleEpochStatement struct {
	epoch uint64
	named bool
	shown HolderShown
}

func (s roleEpochStatement) supersededBy(ctx context.Context, claim RoleClaim) bool {
	return s.named && s.epoch < claim.HolderEpoch() && (s.shown == nil || s.shown(ctx, claim.HolderSessionID))
}

func (s roleEpochStatement) readClaim(ctx context.Context, r *Registry, role string) (RoleClaim, error) {
	if s.named {
		return r.RoleClaimFromLeader(ctx, role)
	}
	return r.RoleClaim(ctx, role)
}

type roleClaimWrite struct {
	role     string
	attempts int
	stated   roleEpochStatement
	writes   func(claim RoleClaim) bool
	send     func(ctx context.Context, claim RoleClaim) (uint64, error)
	landed   func(claim RoleClaim, revision, epoch uint64)
}

type roleClaimWriteOutcome uint8

const (
	roleClaimWriteFailed roleClaimWriteOutcome = iota
	roleClaimWriteLanded
	roleClaimWriteStood
	roleClaimWriteMissing
	roleClaimWriteRaced
	roleClaimWriteSuperseded
)

func (r *Registry) writeRoleClaim(ctx context.Context, claim RoleClaim, w roleClaimWrite) (roleClaimWriteOutcome, RoleClaim, error) {
	for attempt := 1; ; attempt++ {
		if claim.Revision == 0 {
			return roleClaimWriteStood, claim, nil
		}
		if w.stated.supersededBy(ctx, claim) {
			return roleClaimWriteSuperseded, claim, nil
		}
		if !w.writes(claim) {
			return roleClaimWriteStood, claim, nil
		}
		at := claim
		epoch := r.roleViewEpoch()
		revision, answered, err := bus.BoundedOn(ctx, r.roles(), func() (uint64, error) { return w.send(ctx, at) })
		switch {
		case !answered:
			return roleClaimWriteFailed, claim, err
		case err == nil:
			w.landed(at, revision, epoch)
			return roleClaimWriteLanded, at, nil
		case errors.Is(err, nats.ErrKeyNotFound):
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteMissing)
		case !bus.IsCASConflict(err):
			return roleClaimWriteFailed, claim, err
		case attempt == w.attempts:
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteRaced)
		}
		if claim, err = w.stated.readClaim(ctx, r, w.role); err != nil {
			return roleClaimWriteFailed, claim, err
		}
	}
}

func (r *Registry) refusedRoleClaimWrite(ctx context.Context, w roleClaimWrite, claim RoleClaim, outcome roleClaimWriteOutcome) (roleClaimWriteOutcome, RoleClaim, error) {
	if !w.stated.named {
		return outcome, claim, nil
	}
	standing, err := r.RoleClaimFromLeader(ctx, w.role)
	if err != nil {
		return roleClaimWriteFailed, claim, err
	}
	if w.stated.supersededBy(ctx, standing) {
		return roleClaimWriteSuperseded, standing, nil
	}
	return outcome, claim, nil
}

var ErrRoleViewNotReady = errors.New("the role claim view cannot be served")

func (r *Registry) RolesHeldBy(sessionID string) ([]string, error) {
	if err := r.RoleViewErr(); err != nil {
		return nil, err
	}
	roles := []string{}
	r.holdersMu.RLock()
	for role, holder := range r.roleHolders.All() {
		if holder == sessionID {
			roles = append(roles, role)
		}
	}
	r.holdersMu.RUnlock()
	sort.Strings(roles)
	return roles, nil
}

func (r *Registry) RolesBySession() (map[string][]string, error) {
	return r.rolesBySession(nil)
}

func (r *Registry) RolesOf(ids []string) (map[string][]string, error) {
	only := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		only[id] = struct{}{}
	}
	return r.rolesBySession(only)
}

func (r *Registry) rolesBySession(only map[string]struct{}) (map[string][]string, error) {
	if err := r.RoleViewErr(); err != nil {
		return nil, err
	}
	held := map[string][]string{}
	r.holdersMu.RLock()
	for role, holder := range r.roleHolders.All() {
		if only != nil {
			if _, named := only[holder]; !named {
				continue
			}
		}
		held[holder] = append(held[holder], role)
	}
	r.holdersMu.RUnlock()
	for _, roles := range held {
		sort.Strings(roles)
	}
	return held, nil
}

func (r *Registry) RoleViewErr() error {
	if r.roleWatcher == nil {
		return fmt.Errorf("%w: no watcher follows the role claims", ErrRoleViewNotReady)
	}
	if err := r.roleWatcher.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrRoleViewNotReady, err)
	}
	if err := r.roleWatcher.Servable(); err != nil {
		return fmt.Errorf("%w: %w", ErrRoleViewNotReady, err)
	}
	return nil
}

type ErrRoleHeld struct {
	Role        string
	Holder      string
	HolderEpoch uint64
}

func (e *ErrRoleHeld) Error() string {
	return fmt.Sprintf("role %s is held by %s", e.Role, e.Holder)
}

type ErrRoleClaimRevisionMismatch struct {
	Role        string
	Expected    uint64
	Actual      uint64
	Holder      string
	HolderEpoch uint64
}

func (e *ErrRoleClaimRevisionMismatch) Error() string {
	if e.Actual == e.Expected {
		return fmt.Sprintf("role %s's claim changed after this claim read it at revision %d: its conditional write lost to a write that landed since", e.Role, e.Expected)
	}
	return fmt.Sprintf("role %s's claim is at revision %d, not the %d this claim required", e.Role, e.Actual, e.Expected)
}

func (r *Registry) RoleClaim(ctx context.Context, role string) (RoleClaim, error) {
	roles := r.roles()
	entry, answered, err := bus.BoundedOn(ctx, roles, func() (nats.KeyValueEntry, error) { return roles.Get(role) })
	if !answered {
		return RoleClaim{}, fmt.Errorf("read role %s's claim: %w", role, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return RoleClaim{}, nil
	}
	if err != nil {
		return RoleClaim{}, err
	}
	return decodeReadRoleClaim(entry)
}

func decodeReadRoleClaim(entry nats.KeyValueEntry) (RoleClaim, error) {
	claim, err := DecodeRoleClaim(entry.Value())
	if err != nil {
		return RoleClaim{}, err
	}
	claim.Revision, claim.Created = entry.Revision(), entry.Created()
	return claim, nil
}

func (r *Registry) RoleClaimFromLeader(ctx context.Context, role string) (RoleClaim, error) {
	claim, _, _, err := r.readRoleRecordFromLeader(ctx, role)
	return claim, err
}

func (r *Registry) readRoleRecordFromLeader(ctx context.Context, role string) (claim RoleClaim, writeRev uint64, floorEpoch uint64, err error) {
	roles := r.roles()
	leader, answered, err := bus.BoundedOn(ctx, roles, func() (bus.LeaderEntry, error) { return roles.ReadFromLeader(ctx, role) })
	switch {
	case answered && ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, ctx.Err())
	case !answered, err != nil:
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, err)
	case leader.Kind == bus.LeaderAbsent:
		return RoleClaim{}, 0, 0, nil
	case leader.Kind == bus.LeaderMarker:
		return RoleClaim{}, leader.Revision, parseHeaderEpoch(leader.Header), nil
	case leader.Kind == bus.LeaderServerWritten:
		return RoleClaim{}, 0, 0, fmt.Errorf("%w: role %s's key holds a message the server wrote", ErrMalformedRoleClaim, role)
	}
	claim, err = DecodeRoleClaim(leader.Value)
	if err != nil {
		return RoleClaim{}, 0, 0, err
	}
	claim.Revision = leader.Revision
	return claim, leader.Revision, claim.epochFloor(), nil
}

func (r *Registry) readRoleRecordPastFromLeader(ctx context.Context, role string, writeRev uint64) (RoleClaim, uint64, uint64, error) {
	for {
		claim, revision, floorEpoch, err := r.readRoleRecordFromLeader(ctx, role)
		if err != nil || revision != writeRev {
			return claim, revision, floorEpoch, err
		}
		if err := clock.Real().Sleep(ctx, roleEpochWaitMin); err != nil {
			return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, err)
		}
	}
}

func (r *Registry) RoleHolder(role string) (string, error) {
	claim, err := r.RoleClaim(context.Background(), role)
	if err != nil {
		return "", err
	}
	return claim.HolderSessionID, nil
}
