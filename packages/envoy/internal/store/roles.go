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
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type RoleClaim struct {
	HolderSessionID        string `json:"holder_session_id"`
	ClaimedAt              int64  `json:"claimed_at"`
	PreviousSessionID      string `json:"previous_session_id"`
	GrantID                string `json:"grant_id,omitempty"`
	BoundEpoch             uint64 `json:"holder_epoch,omitempty"`
	BoundGrantID           string `json:"holder_epoch_grant_id,omitempty"`
	ClientInstanceID       string `json:"client_instance_id,omitempty"`
	RenewedAt              int64  `json:"renewed_at,omitempty"`
	RenewedWithoutProcess  bool   `json:"renewed_without_process,omitempty"`
	HandedBack             bool   `json:"handed_back,omitempty"`
	InterestOrder          uint64 `json:"interest_order,omitempty"`
	InterestOrderGrant     string `json:"interest_order_grant,omitempty"`
	InterestOrderRenewedAt int64  `json:"interest_order_renewed_at,omitempty"`
	Revision               uint64 `json:"-"`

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

// RecordedOrder is the interest order a numbered registration recorded on the claim
// (InterestOrder) where it was recorded on the claim's current grant (InterestOrderGrant, the
// grant's random id, which an epoch raise keeps) and on its current renewal (InterestOrderRenewedAt,
// the RenewedAt the claim had when the order was recorded); otherwise the claim's order is unknown,
// which is never order 0. A renewal binds to its new RenewedAt the higher of its own order and the
// one the claim recorded, and a renewal with no order clears the order. A listener that does not
// know the fields carries them over and moves RenewedAt, so the order it carries is unknown there,
// and so is the order a takeover carries onto a new grant, whose id differs. A recorded order of 0
// is unknown too.
func (c RoleClaim) RecordedOrder() (uint64, bool) {
	if c.InterestOrder == 0 || c.InterestOrderGrant == "" || c.InterestOrderRenewedAt != c.RenewedAt {
		return 0, false
	}
	if _, id, ok := parseEpochGrantID(c.GrantID); !ok || id != c.InterestOrderGrant {
		return 0, false
	}
	return c.InterestOrder, true
}

func (c *RoleClaim) recordOrder(order uint64) bool {
	_, id, ok := parseEpochGrantID(c.GrantID)
	if order == 0 || !ok {
		return false
	}
	if recorded, known := c.RecordedOrder(); known && recorded >= order {
		return false
	}
	c.InterestOrder, c.InterestOrderGrant, c.InterestOrderRenewedAt = order, id, c.RenewedAt
	return true
}

func (c *RoleClaim) renew(at int64, order uint64) {
	if recorded, known := c.RecordedOrder(); known && order > 0 {
		order = max(order, recorded)
	}
	c.RenewedAt = at
	c.InterestOrder, c.InterestOrderGrant, c.InterestOrderRenewedAt = 0, "", 0
	c.recordOrder(order)
}

func (c RoleClaim) releasableAt(read RoleClaim, order uint64) bool {
	if order == 0 {
		return true
	}
	recorded, known := c.RecordedOrder()
	if known && recorded > order {
		return false
	}
	return c.Revision == read.Revision || known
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

// HolderEpochs is the holder epochs a request states, by the claim key of each role
// (RoleClaimKeyOf).
type HolderEpochs map[string]uint64

// JudgeableBy is the error of the first role of e whose rule could not be read, and nil where rule
// answers each, whatever it answers.
func (e HolderEpochs) JudgeableBy(rule RoleRule) error {
	if rule == nil {
		return nil
	}
	for role := range e {
		if _, err := rule(role); err != nil {
			return fmt.Errorf("weigh the holder epoch stated for role %s: %w", DiagnosticName(role), err)
		}
	}
	return nil
}

type HolderShown func(ctx context.Context, holderSessionID string) bool

// RoleRule is a caller's rule over the roles a request may hold, keyed by the role's claim key
// (RoleClaimKeyOf), and asked once for each role: by a release where it weighs that role's claim,
// so the answer is read when the effect it decides acts, and by a renewal for all its roles before
// its first write (Registry.RenewRoleClaims says why). holds false is a role the request may not
// hold, and an error is a rule that could not be read then, which decides nothing. A nil rule holds
// every role.
type RoleRule func(roleKey string) (holds bool, err error)

func (rule RoleRule) refuses(roleKey string) bool {
	if rule == nil {
		return false
	}
	holds, err := rule(roleKey)
	return err == nil && !holds
}

// HolderStatement is a request's stated holder epochs together with the holder test they are
// weighed under, one value so that no route can state the epochs and leave the test behind. It
// holds the epochs as the caller stated them and no rule over which roles the request may hold,
// which a release asks where it weighs each claim and a renewal before it writes any (RoleRule). The
// zero value states nothing.
type HolderStatement struct {
	epochs     HolderEpochs
	shown      HolderShown
	own        map[string]RoleClaim
	refused    map[string]uint64
	adoptsNone bool
	onRecord   []string
	order      uint64
}

// NewHolderStatement is the statement of epochs, weighed against the claims whose holder shown
// shows; a nil shown shows every holder.
func NewHolderStatement(epochs HolderEpochs, shown HolderShown) HolderStatement {
	return HolderStatement{epochs: epochs, shown: shown}
}

// AdoptingNone is s for the renewal of a registration that is answered an outage met before its
// renewal or by it: that renewal keeps the claims the registration's process already renews, and
// takes over none that names no process yet (Registry.RenewRoleClaims).
func (s HolderStatement) AdoptingNone() HolderStatement {
	s.adoptsNone = true
	return s
}

// OnRecord is s for the renewal that follows Registry.RecordRenewalFailures, and roles are those
// that it answered. A renewal of one that fails adds no record, and one that writes clears it.
func (s HolderStatement) OnRecord(roles []string) HolderStatement {
	s.onRecord = roles
	return s
}

// AtOrder is s for the renewal of a registration that carries interest order order: each claim
// it renews, and each claim of the session that another process renews, records order where the
// claim's grant records a lower order or none (RoleClaim.RecordedOrder), so a release of an older
// registration leaves the claim standing.
func (s HolderStatement) AtOrder(order uint64) HolderStatement {
	s.order = order
	return s
}

// Epoch is the holder epoch s states for the role keyed roleKey, as its caller stated it, 0 for
// none.
func (s HolderStatement) Epoch(roleKey string) uint64 {
	return s.epochs[roleKey]
}

// JudgedBy is s as the request's next renewal weighs it once renewal, a renewal under s
// (Registry.RenewRoleClaims), has weighed the epochs s states. Each role renewal refused is refused
// again with the epoch renewal answered for it, and its claim is neither read nor written. Every
// other role s names is weighed against the stated epoch, as under s, except that the claim
// renewal's own write of the role stored is not refused: an adoption raises the claim's epoch past
// the one stated, so the request's own write refuses nothing it stated. That holds whether the
// write was answered or its answer was lost, which leaves unknown whether it landed. The claim is
// the request's own where it carries the session, the process, the grant and the epoch the write
// sent, so a claim granted after that write, to the same process too, and one that another process of
// the session adopted are refused as superseded.
func (s HolderStatement) JudgedBy(renewal RoleRenewal) HolderStatement {
	judged := HolderStatement{epochs: s.epochs, shown: s.shown, own: renewal.sent, adoptsNone: s.adoptsNone, order: s.order}
	if len(renewal.Superseded) > 0 {
		judged.refused = make(map[string]uint64, len(renewal.Superseded))
		for _, superseded := range renewal.Superseded {
			judged.refused[superseded.Role] = superseded.HolderEpoch
		}
	}
	return judged
}

// Refused reports whether the renewal s was judged by (JudgedBy) refused the role keyed roleKey
// as superseded: s answers that refusal again, which that renewal answered first.
func (s HolderStatement) Refused(roleKey string) bool {
	_, refused := s.refused[roleKey]
	return refused
}

func (s HolderStatement) of(roleKey string) roleEpochStatement {
	epoch := s.epochs[roleKey]
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: s.shown, own: s.own[roleKey], adoptsNone: s.adoptsNone, onRecord: slices.Contains(s.onRecord, roleKey), order: s.order}
}

func (s HolderStatement) namedRoles() []string {
	var roles []string
	for role := range s.epochs {
		if s.of(role).named {
			roles = append(roles, role)
		}
	}
	return roles
}

type roleEpochStatement struct {
	epoch      uint64
	named      bool
	shown      HolderShown
	own        RoleClaim
	adoptsNone bool
	onRecord   bool
	order      uint64
}

func (s roleEpochStatement) sent(claim RoleClaim) bool {
	return claim.HolderSessionID == s.own.HolderSessionID && claim.ClientInstanceID == s.own.ClientInstanceID &&
		claim.HolderEpoch() == s.own.HolderEpoch() && claim.sameGrant(s.own)
}

func (s roleEpochStatement) supersededBy(ctx context.Context, claim RoleClaim) bool {
	if !s.named || claim.HolderSessionID == "" {
		return false
	}
	if s.shown != nil && !s.shown(ctx, claim.HolderSessionID) {
		return false
	}
	return s.epoch < claim.HolderEpoch() && !s.sent(claim)
}

func (s roleEpochStatement) readClaim(ctx context.Context, r *Registry, role string) (RoleClaim, error) {
	if s.named {
		return r.RoleClaimFromLeader(ctx, role)
	}
	return r.RoleClaim(ctx, role)
}

type roleClaimWrite struct {
	role       string
	attempts   int
	stated     roleEpochStatement
	fromLeader bool
	writes     func(claim RoleClaim) bool
	prepare    func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error)
	landed     func(claim RoleClaim, revision, epoch uint64)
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
		write, err := w.prepare(ctx, claim)
		if err != nil {
			return roleClaimWriteFailed, claim, err
		}
		epoch := r.roleViewEpoch()
		revision, answered, err := bus.BoundedOn(ctx, r.roles(), write)
		switch {
		case !answered:
			return roleClaimWriteFailed, claim, err
		case err == nil:
			w.landed(claim, revision, epoch)
			return roleClaimWriteLanded, claim, nil
		case errors.Is(err, nats.ErrKeyNotFound):
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteMissing)
		case !bus.IsCASConflict(err):
			return roleClaimWriteFailed, claim, err
		case attempt == w.attempts:
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteRaced)
		}
		if w.fromLeader {
			claim, err = r.RoleClaimFromLeader(ctx, w.role)
		} else {
			claim, err = w.stated.readClaim(ctx, r, w.role)
		}
		if err != nil {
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

// CopiedRoleHolder is the session this registry's copy of the role bucket names as role's holder,
// "" where it names none. It makes no bucket call; where the copy cannot be served it answers the
// copy's error (RoleViewErr).
func (r *Registry) CopiedRoleHolder(role string) (string, error) {
	if err := r.RoleViewErr(); err != nil {
		return "", err
	}
	r.holdersMu.RLock()
	defer r.holdersMu.RUnlock()
	holder, _ := r.roleHolders.Get(role)
	return holder, nil
}

// RolesHeld is how many roles the role claim watcher's copy of the bucket names a holder of: the
// claims that stand, which leaves out a deleted claim, whose delete marker the bucket's own count
// of its messages holds. It makes no bucket call, and answers whatever the copy holds, ready or
// not. The listener's event Log marks it (eventline.RegisterRolesHeld).
func (r *Registry) RolesHeld() int {
	r.holdersMu.RLock()
	defer r.holdersMu.RUnlock()
	return r.roleHolders.Len()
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
	eventline.APIError("Registry.RoleClaim", "DIRECT.GET", err)
	if !answered {
		return RoleClaim{}, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), err)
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
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), ctx.Err())
	case !answered, err != nil:
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), err)
	case leader.Kind == bus.LeaderAbsent:
		return RoleClaim{}, 0, 0, nil
	case leader.Kind == bus.LeaderMarker:
		return RoleClaim{}, leader.Revision, parseHeaderEpoch(leader.Header), nil
	case leader.Kind == bus.LeaderServerWritten:
		return RoleClaim{}, 0, 0, fmt.Errorf("%w: role %s's key holds a message the server wrote", ErrMalformedRoleClaim, DiagnosticName(role))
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
			return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", DiagnosticName(role), err)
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
