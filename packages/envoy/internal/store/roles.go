package store

import (
	"cmp"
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
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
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

func roleRevisions(ctx context.Context, kv bus.KeyValue, idle time.Duration, idleClock clock.Clock, log *slog.Logger, handed func(claims int)) (map[string]uint64, kvwatch.KeyScan, error) {
	revisions := map[string]uint64{}
	claims := 0
	scan, err := kvwatch.ScanExistingKeysOn(ctx, kv, jetstream.AllKeys, roleClaimScanName, idle, idleClock, log, func(entry kvwatch.Entry) error {
		revisions[entry.Key] = entry.Revision
		claims++
		if handed != nil {
			handed(claims)
		}
		return nil
	}, kvwatch.ScanMetaOnly())
	if err != nil {
		if !strings.HasPrefix(err.Error(), roleClaimScanName+": ") {
			err = fmt.Errorf("%s: the bucket's watch could not be made: %w", roleClaimScanName, err)
		}
		return nil, kvwatch.KeyScan{}, err
	}
	return revisions, scan, nil
}

const roleClaimScanName = "role claim scan"

type roleScanSeams struct {
	clock   clock.Clock
	watch   func(bus.KeyValue) bus.KeyValue
	run     func(n int, started time.Time)
	handed  func(run, claims int)
	noticed func(run int)
}

const (
	roleClaimScanRuns     = 4
	roleClaimScanDeadline = 70 * time.Second
	roleClaimScanPoll     = 250 * time.Millisecond
)

var errRoleClaimScanDeadline = errors.New("the scan's deadline passed")

var errRoleClaimScanLateReconnect = errors.New("the NATS connection reconnected, or began to, after the scan's deadline")

func scanRoleClaims(conn *nats.Conn, kv bus.KeyValue, idle time.Duration, log *slog.Logger, seams roleScanSeams) (map[string]uint64, error) {
	if seams.watch != nil {
		kv = seams.watch(kv)
	}
	c := cmp.Or[clock.Clock](seams.clock, clock.Real())
	changes, unfollow := followConn(conn)
	defer unfollow()
	stop := make(chan struct{})
	defer close(stop)
	scan := &roleClaimScan{kv: kv, idle: idle, clock: c, log: log, seams: seams, readings: readConn(conn, c, stop), changes: changes}
	before := <-scan.readings
	scan.started = c.Now()
	scan.deadline = scan.started.Add(roleClaimScanDeadline)
	for n := 1; ; n++ {
		run, err := scan.run(n, before)
		if err != nil {
			return nil, err
		}
		var again string
		switch {
		case run.after.status == nats.CLOSED:
			return nil, roleClaimScanClosed(n, run.err)
		case run.after.status != nats.CONNECTED:
			again = "the run ended while the NATS connection was not connected"
		case !run.reconnected.IsZero():
			again = "the NATS connection left its server or reconnected while the run was in progress"
		case run.err != nil:
			return nil, run.err
		default:
			log.Info("restored role claims", slog.Int("restored", len(run.revisions)), slog.Int("delete_markers", run.scan.Markers))
			return run.revisions, nil
		}
		if n == roleClaimScanRuns {
			if run.err != nil {
				return nil, fmt.Errorf("role claim scan: none of its %d runs ended complete with no reconnect of the NATS connection; in the last, %s: %w", roleClaimScanRuns, again, run.err)
			}
			return nil, fmt.Errorf("role claim scan: none of its %d runs ended complete with no reconnect of the NATS connection; in the last, %s", roleClaimScanRuns, again)
		}
		if !run.reconnected.IsZero() && !run.reconnected.Before(scan.deadline) {
			return nil, scan.lateReconnect(n)
		}
		before = run.after
		if run.after.status != nats.CONNECTED {
			if before, err = scan.awaitConnected(n); err != nil {
				return nil, err
			}
		} else if !c.Now().Before(scan.deadline) {
			return nil, scan.spannedPastDeadline(n)
		}
		attrs := []any{slog.Int("run", n), slog.String("reason", again)}
		if run.err != nil {
			attrs = append(attrs, slog.String("error", run.err.Error()))
		}
		log.Warn("the role claim scan runs again", attrs...)
	}
}

type roleClaimScan struct {
	kv       bus.KeyValue
	idle     time.Duration
	clock    clock.Clock
	log      *slog.Logger
	seams    roleScanSeams
	readings <-chan connReading
	changes  *connChanges
	started  time.Time
	deadline time.Time
}

type roleClaimRun struct {
	revisions   map[string]uint64
	scan        kvwatch.KeyScan
	err         error
	after       connReading
	reconnected time.Time
}

func (s *roleClaimScan) run(n int, before connReading) (roleClaimRun, error) {
	if s.seams.run != nil {
		s.seams.run(n, s.started)
	}
	var handed func(int)
	if s.seams.handed != nil {
		handed = func(claims int) { s.seams.handed(n, claims) }
	}
	left, _ := s.changes.read()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan roleClaimRun, 1)
	go func() {
		revisions, scan, err := roleRevisions(ctx, s.kv, s.idle, s.clock, s.log, handed)
		ended <- roleClaimRun{revisions: revisions, scan: scan, err: err}
	}()
	end := func(err error) (roleClaimRun, error) {
		cancel()
		return roleClaimRun{}, err
	}
	var reconnected time.Time
	spanned := func() bool {
		reconnected = s.clock.Now()
		if s.seams.noticed != nil {
			s.seams.noticed(n)
		}
		return !reconnected.Before(s.deadline)
	}
	if before.status != nats.CONNECTED {
		spanned()
	}
	deadline := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
	defer deadline.Stop()
	for {
		select {
		case run := <-ended:
			run.reconnected = reconnected
			return s.after(n, before, run)
		case <-s.changes.changed:
			now, closed := s.changes.read()
			if closed {
				return end(roleClaimScanClosed(n, nil))
			}
			if !reconnected.IsZero() || now == left {
				continue
			}
			if spanned() {
				return end(s.lateReconnect(n))
			}
		case reading := <-s.readings:
			if reading.status == nats.CLOSED {
				return end(roleClaimScanClosed(n, nil))
			}
			if !reconnected.IsZero() || reading.reconnects <= before.reconnects {
				continue
			}
			if spanned() {
				return end(s.lateReconnect(n))
			}
		case <-deadline.C():
			if !reconnected.IsZero() {
				return end(s.spannedPastDeadline(n))
			}
		}
	}
}

func (s *roleClaimScan) after(n int, before connReading, run roleClaimRun) (roleClaimRun, error) {
	endedAt := s.clock.Now()
	var deadline <-chan time.Time
	if !run.reconnected.IsZero() {
		timer := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
		defer timer.Stop()
		deadline = timer.C()
	}
	for {
		select {
		case reading := <-s.readings:
			if run.reconnected.IsZero() && reading.reconnects > before.reconnects {
				run.reconnected = s.clock.Now()
			}
			if reading.at.Before(endedAt) {
				continue
			}
			run.after = reading
			return run, nil
		case <-s.changes.changed:
			if _, closed := s.changes.read(); closed {
				return roleClaimRun{}, roleClaimScanClosed(n, run.err)
			}
		case <-deadline:
			return roleClaimRun{}, s.spannedPastDeadline(n)
		}
	}
}

func (s *roleClaimScan) awaitConnected(n int) (connReading, error) {
	notConnected := fmt.Errorf("role claim scan: run %d ended while the NATS connection was not connected, and it was not connected again %s after the first run started: %w", n, roleClaimScanDeadline, errRoleClaimScanDeadline)
	deadline := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
	defer deadline.Stop()
	for {
		select {
		case reading := <-s.readings:
			switch {
			case reading.status == nats.CLOSED:
				return connReading{}, roleClaimScanClosed(n, nil)
			case !s.clock.Now().Before(s.deadline):
				return connReading{}, notConnected
			case reading.status == nats.CONNECTED:
				return reading, nil
			}
		case <-s.changes.changed:
			if _, closed := s.changes.read(); closed {
				return connReading{}, roleClaimScanClosed(n, nil)
			}
		case <-deadline.C():
			return connReading{}, notConnected
		}
	}
}

func (s *roleClaimScan) spannedPastDeadline(n int) error {
	return fmt.Errorf("role claim scan: the NATS connection left its server or reconnected during run %d, and no run had read the whole bucket %s after the first run started: %w", n, roleClaimScanDeadline, errRoleClaimScanDeadline)
}

func (s *roleClaimScan) lateReconnect(n int) error {
	return fmt.Errorf("role claim scan: the NATS connection left its server or reconnected during run %d, more than %s after the first run started, and no run may follow a reconnect past the deadline: %w", n, roleClaimScanDeadline, errRoleClaimScanLateReconnect)
}

func roleClaimScanClosed(n int, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("role claim scan: run %d ended on a closed NATS connection, which never reconnects (the run: %v): %w", n, runErr, nats.ErrConnectionClosed)
	}
	return fmt.Errorf("role claim scan: run %d ended on a closed NATS connection, which never reconnects: %w", n, nats.ErrConnectionClosed)
}

type connReading struct {
	status     nats.Status
	reconnects uint64
	at         time.Time
}

func readConn(conn *nats.Conn, c clock.Clock, stop <-chan struct{}) <-chan connReading {
	readings := make(chan connReading)
	go func() {
		for {
			at := c.Now()
			status := conn.Status()
			reading := connReading{status: status, reconnects: conn.Stats().Reconnects, at: at}
			select {
			case readings <- reading:
			case <-stop:
				return
			}
			poll := c.NewTimer(roleClaimScanPoll)
			select {
			case <-poll.C():
			case <-stop:
				poll.Stop()
				return
			}
		}
	}()
	return readings
}

type connChanges struct {
	mu      sync.Mutex
	left    int
	closed  bool
	changed chan struct{}
}

func (c *connChanges) read() (left int, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left, c.closed
}

func followConn(conn *nats.Conn) (*connChanges, func()) {
	notices := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	c := &connChanges{changed: make(chan struct{}, 1)}
	go func() {
		for status := range notices {
			c.mu.Lock()
			if status == nats.CLOSED {
				c.closed = true
			} else {
				c.left++
			}
			c.mu.Unlock()
			select {
			case c.changed <- struct{}{}:
			default:
			}
		}
	}()
	return c, func() { go conn.RemoveStatusListener(notices) }
}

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
		claim.Revision = entry.Revision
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
// that it answered. Each has its record already, so a renewal of one that fails adds none, and one
// that writes clears it.
func (s HolderStatement) OnRecord(roles []string) HolderStatement {
	s.onRecord = roles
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
	judged := HolderStatement{epochs: s.epochs, shown: s.shown, own: renewal.sent, adoptsNone: s.adoptsNone}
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
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: s.shown, own: s.own[roleKey], adoptsNone: s.adoptsNone, onRecord: slices.Contains(s.onRecord, roleKey)}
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
	role     string
	attempts int
	stated   roleEpochStatement
	writes   func(claim RoleClaim) bool
	prepare  func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error)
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
	claim.Revision = entry.Revision()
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
