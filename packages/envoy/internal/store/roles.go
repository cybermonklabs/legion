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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// RoleClaim is the durable ownership record for a role lane. Role claims are
// independent of interest records: a listener restart can temporarily age an
// interest out before its still-running holder re-registers.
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

// LastAnsweredAt is the wall clock in milliseconds at which this claim's holder last answered for
// it: RenewedAt where the record carries one, and ClaimedAt, the moment the claim was written,
// where it does not. It is the one reading of a claim's renewal, so a claim stored before this
// build, which carries no RenewedAt, is read at the time it was claimed rather than at the epoch,
// where every window would already have passed. A claim carrying neither is zero, which is older
// than any window.
func (c RoleClaim) LastAnsweredAt() int64 {
	if c.RenewedAt > 0 {
		return c.RenewedAt
	}
	return c.ClaimedAt
}

// HeldByProcess reports whether instance names the very process this claim records as the
// holder's. It is the one strict test of a claim against a process, which every decision that
// weighs the two reads through: the release (RoleReleaseAuthority.frees), a claim of a role held
// under the claimant's own session id (POST /v1/roles/set), and the renewal
// (Registry.renewRoleClaim, which also adopts a claim that names no process at its first
// heartbeat).
//
// An absent id on either side names no process, so it matches nothing: a claim whose claimant
// stated none names none, and a caller that states none says nothing about which process it is.
// That is the opposite of session.InstanceMatches, the loose test the predecessor rule reads,
// where an absent id on either side is a client predating the field and the claim goes through.
func (c RoleClaim) HeldByProcess(instance string) bool {
	return instance != "" && c.ClientInstanceID == instance
}

// HolderEpoch returns the claim's holder epoch: the numeric prefix of a
// grant_id of the exact form `<epoch>-<32 lower-case hex>`, else BoundEpoch
// while BoundGrantID equals GrantID (binding holder_epoch to the grant it
// was set on), else 0.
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

// ExpiredRoleClaimRelease reports what releaseReadExpiredRoleClaim's conditional delete did to
// an expired role claim: ExpiredRoleClaimReleased is the delete that landed, the one outcome the
// sweep counts as reaped (ReapRoleClaims); ExpiredRoleClaimMissing a role whose record was gone
// before the delete, or that never had one; ExpiredRoleClaimSuperseded a claim written again
// between the caller's read and the delete, which the delete's own revision kept; and
// ExpiredRoleClaimRetained a claim left standing, either for the restart grace of a listener
// that has just opened (sessionTTL) or by a delete that failed, which the error beside it names.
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

// ErrMalformedRoleClaim is a role claim record the bucket holds and this build cannot read: one
// that names no holder, or JSON that is not a claim. The bus answered it, so it is not a read that
// failed, and reading it again returns the same record; each error wrapping it names which.
var ErrMalformedRoleClaim = errors.New("malformed role claim")

// DecodeRoleClaim reads a stored role claim record: the fields RoleClaim names, every other key
// into its unknown map, or a bare session id an earlier build stored. Any other record is
// ErrMalformedRoleClaim. Dispatch's outbox reads the role bucket through it too (roles.Buckets),
// so the two readers cannot drift.
//
// A record that carries no client instance id, no renewal, or neither is read, not refused: a
// claim an earlier build wrote names no process and no renewal, and both fields are left zero, as
// they are for the bare session id. A missing field is never ErrMalformedRoleClaim, which is a
// record this build cannot read at all.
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

// BeginRead starts a read of the role claim bucket (kvwatch.Copy.BeginRead). Every holder stays.
// Whether the read repairs the copy, and so counts what it repairs, is the repair's to say
// (roleClaimRepair.begin).
func (c roleCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.BeginRead(read)
	r.roleRepair.begin(read)
}

// EndScan says the read's scan has delivered the bucket's whole snapshot (kvwatch.ScanEnd): a
// record delivered after it, while the read waits for its consumer to deliver the newest record of
// the bucket, is a claim written during the read, not drift the read repairs, so it is counted
// as nothing (roleClaimRepair.endScan).
func (c roleCache) EndScan(kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleRepair.endScan()
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered), and logs a claim it could
// not read, which gave its role to nobody, as the interest watcher logs a value it cannot decode.
// What the record did to the role's entry is handed to the repair while a read that repairs is
// scanning (roleClaimRepair.counting); a record delivered while the copy follows its bucket, or
// after the read's scan ended, costs no look at the entry beside its own write.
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

// CompleteRead removes every holder and fence entry the read found no evidence of: the bucket no
// longer holds that role's claim. The repair runs that sweep (roleClaimRepair.sweep), so a read
// that repairs counts each holder the sweep removes as taken out (roleClaimRepair.swept), and no
// removal outside the sweep is counted so. Every completed read, whether it repaired or filled the
// copy, is recorded as the last on the registry's clock, with what it repaired
// (roleClaimRepair.complete); a read that repaired anything logs it at INFO, with the counts and
// the first roleClaimRepairLoggedRoles of the roles it repaired.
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

// HolderEpochs is the holder epoch a holder's request states for each role it acts on, keyed by
// the role's claim key (RoleClaimKeyOf): the epoch of the claim its holder was granted
// (RoleClaim.HolderEpoch). POST /v1/interests/subscribe states it for the renewal
// (RenewRoleClaims) and POST /v1/interests/unsubscribe for the release and the hand-back
// (RoleReleaseAuthority.Stated). An effect on a role named here is refused where the claim
// its conditional write would be made over carries a later epoch (roleClaimWrite.stated), and a
// role not named here gets the effect's own checks alone. An epoch of 0 is none, since a holder
// epoch is never 0: a role mapped to 0 is a role not named here. Nil names none.
type HolderEpochs map[string]uint64

// HolderShown reports whether the request that states holder epochs may learn of the claim
// holderSessionID holds: an edge listener shows a request only the holders its scope shows, and
// any other listener shows a broker token only the holders its private rule does not hide. A
// stated epoch is weighed only against a claim whose holder it shows, since a refusal as
// superseded, or none, tells the request whether that claim's epoch is later than the one it
// stated. A holder it cannot tell it may show, a read that did not answer among them, is one it
// does not show: the effect then gets its own checks alone, which over another session's claim
// write nothing and fail nothing. Nil shows every holder.
type HolderShown func(ctx context.Context, holderSessionID string) bool

// RoleRule is a caller's rule over the roles a request may hold, keyed by the role's claim key
// (RoleClaimKeyOf), and asked once for each role where that role's claim is weighed, so each answer
// is read when the effect it decides acts: holds false is a role the request may not hold, and an
// error is a rule that could not be read then, which decides nothing. A nil rule holds every role.
type RoleRule func(roleKey string) (holds bool, err error)

// refuses reports whether rule refuses the role keyed roleKey. A rule that could not be read
// refuses nothing, so an outage of it frees no claim.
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
// which is asked where each claim is weighed (RoleRule). The zero value states nothing.
type HolderStatement struct {
	epochs HolderEpochs
	shown  HolderShown
	// floors and refused are what a renewal earlier in the same request left (JudgedBy): floors,
	// for each role it renewed that epochs names, the holder epoch of the claim its write left;
	// refused, for each role it refused as superseded, the epoch of the claim that refused it.
	floors  map[string]uint64
	refused map[string]uint64
}

// NewHolderStatement is the statement of epochs, weighed against the claims whose holder shown
// shows; a nil shown shows every holder.
func NewHolderStatement(epochs HolderEpochs, shown HolderShown) HolderStatement {
	return HolderStatement{epochs: epochs, shown: shown}
}

// Epoch is the holder epoch s states for the role keyed roleKey, as its caller stated it, 0 for
// none.
func (s HolderStatement) Epoch(roleKey string) uint64 {
	return s.epochs[roleKey]
}

// JudgedBy is s as the request's next renewal weighs it once renewal, a renewal under s
// (Registry.RenewRoleClaims), has weighed the epochs s states. Each role renewal refused is refused
// again with the epoch renewal answered for it, and its claim is neither read nor written. Each
// role renewal renewed that s names an epoch for is weighed against the later of the stated epoch
// and the epoch of the claim renewal's write left: an adoption raises the claim's epoch past the
// one stated, so the request's own write refuses nothing it stated, while a claim granted after
// that write carries a later epoch still and is refused as superseded. Every other role s names -
// one whose renewal failed or was dropped, and one outside renewal's set - is weighed against the
// stated epoch, as under s.
func (s HolderStatement) JudgedBy(renewal RoleRenewal) HolderStatement {
	judged := HolderStatement{epochs: s.epochs, shown: s.shown}
	for role, landed := range renewal.landed {
		if s.epochs[role] == 0 {
			continue
		}
		if judged.floors == nil {
			judged.floors = make(map[string]uint64, len(renewal.landed))
		}
		judged.floors[role] = landed
	}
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
	epoch := max(s.epochs[roleKey], s.floors[roleKey])
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: s.shown}
}

func (s HolderStatement) namedRoles() []string {
	var roles []string
	for role := range s.epochs {
		if s.of(role).named {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles
}

type roleEpochStatement struct {
	epoch uint64
	named bool
	shown HolderShown
}

func (s roleEpochStatement) supersededBy(ctx context.Context, claim RoleClaim) bool {
	if !s.named || claim.HolderSessionID == "" {
		return false
	}
	if s.shown != nil && !s.shown(ctx, claim.HolderSessionID) {
		return false
	}
	return s.epoch < claim.HolderEpoch()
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

// ErrRoleViewNotReady is RolesHeldBy's answer when its view of the role claims cannot be served,
// so it cannot say which roles a session holds: the watcher has not completed a read of the bucket,
// its copy has not followed the bucket for longer than the stale bound
// (kvwatch.Watcher.Servable), the watcher has ended and not been replaced, or no watcher follows
// the claims. It is a read that did not answer, never the answer that a session holds no roles.
var ErrRoleViewNotReady = errors.New("the role claim view cannot be served")

// RolesHeldBy returns the roles whose claims name sessionID, sorted, from the role claim
// watcher's copy of the bucket, so it makes no bucket call. A session holds a role exactly when
// the role's claim names it; its interest record's topics say nothing about that. It answers only
// while that copy can be served (kvwatch.Watcher.Servable): a read of the bucket has completed and
// the copy follows it, or stopped following it no longer ago than the stale bound. Otherwise it
// returns ErrRoleViewNotReady, wrapped, with the reason RoleViewErr gives, the one test of the
// view's state, which /healthz makes too. A read whose scan timed out is read again by the
// watcher itself, so a view it refuses becomes servable without a Rewatch.
//
// The copy keeps every holder through a read and removes the ones the read found no evidence of
// only once it completes (roleCache), so a read of it during a refill answers the copy it had, not
// a part of the bucket, and no answer is ever a session's roles stripped by a read in flight.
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

// RolesBySession is RolesHeldBy for every session at once: each holder's roles, sorted, read in
// one pass over the claim copy under one lock, for a caller that would otherwise ask per row
// (GET /v1/sessions, whose answer carries every listed session's roles). It refuses on the same
// terms, and a session no claim names is simply absent from the map, which a caller reads as no
// roles.
func (r *Registry) RolesBySession() (map[string][]string, error) {
	return r.rolesBySession(nil)
}

// RolesOf returns the same cached claims as RolesBySession, grouped and sorted for the named
// holders alone. It refuses on the same terms and omits sessions with no claims.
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

// RoleViewErr is nil while the role claim view would answer a read, and otherwise the wrapped
// ErrRoleViewNotReady that RolesHeldBy refuses that read with, naming the same reason: it is the
// one test of the view's state, so a report that the view answers and a read it refuses can never
// disagree. It makes no bucket call, so a caller reports the view without waiting on the bus.
//
// /healthz reports it as a degraded dependency, and it is deliberately not part of Ping or
// WatchErr: those feed the listener's self-health monitor, which restarts the listener over a
// terminal failure that survives its recovery attempts, and no rebuild completes a read the
// bucket keeps timing out on. What does complete it is the role claim watcher's own re-read,
// which needs nothing from the listener.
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

// ErrRoleHeld reports a soft claim that found the role held by another session.
// The holder is carried on the error so callers can report who has it.
type ErrRoleHeld struct {
	Role        string
	Holder      string
	HolderEpoch uint64
}

func (e *ErrRoleHeld) Error() string {
	return fmt.Sprintf("role %s is held by %s", e.Role, e.Holder)
}

// ErrRoleClaimRevisionMismatch reports a conditional claim the role bucket did not hold the
// revision for: the caller named the revision it had read the role's claim at
// (SetRoleWithPrevious's ifClaimRevision) and the bucket holds another one, either when the claim
// was read or by the time its conditional write reached the bucket. Expected is the revision the
// caller named, Actual the revision the bucket holds as this call last read it - zero on either
// side names no claim record at all - and Holder the session the stored claim names, empty when
// there is none. No claim record was written: the role is left exactly as the claim that stands
// left it, and a claim that lost the write's compare-and-swap rolled its own topic back unless
// the winning claim names the claimant itself.
//
// The two revisions are equal only for a claim whose write lost its compare-and-swap and whose
// read after that, from the role bucket stream's leader once it holds a record past the one the
// write was conditional on (readRoleRecordPastFromLeader), found the revision the claim required:
// 0, when a claim landed after this claim's read and was released before the read after it, so
// the role has no claim record again but its key a newer entry than the one the write was
// conditional on (readRoleRecordFromLeader). Error then says the write lost, rather than naming
// one revision twice as the one held and the one required.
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

// RoleClaim reads role's claim from the bucket, waiting no longer than ctx (bus.BoundedOn). The
// claim it returns carries the entry's revision (RoleClaim.Revision), which is what a conditional
// claim compares against and what GET /v1/roles/<role> reports as claim_revision; a role
// with no claim record returns a zero claim without an error, so a zero revision names a role no
// record claims, and a JSON record that is not a claim returns ErrMalformedRoleClaim. A value
// that is not JSON is read as an earlier build's bare holder id (DecodeRoleClaim), not as
// malformed, unless it is empty or blank, which names no holder and returns ErrMalformedRoleClaim.
//
// That revision is the whole of what the entry the read answered says beyond the claim itself,
// which is why this hands back no entry: a caller testing whether the bucket holds a record for
// the role reads claim.Revision == 0, and one writing conditionally over the record it read names
// claim.Revision, as releaseReadRoleClaim already does.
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
	claim.Revision = entry.Revision()
	return claim, nil
}

// RoleClaimFromLeader reads role's claim as RoleClaim does, from the role bucket stream's leader
// (bus.KeyValue.ReadFromLeader) rather than by a direct get, which on a replicated bucket any copy
// near enough to current answers: a copy that has not applied a takeover answers the previous
// holder's claim. It is the read for a decision a stale claim would get wrong for good, such as the
// session relay's judgement of whether a role message still belongs to the session it was stored
// for. A role with no claim, or a delete or purge marker, is the zero claim without an error; a
// message the server wrote under the role's key is ErrMalformedRoleClaim, as a value no claim
// decodes from is.
//
// The read is bounded by its connection as RoleClaim's direct get is (bus.BoundedOn): one whose
// connection is lost before the leader answers fails at the drop with
// bus.ErrRequestLostWithConnection rather than waiting out ctx, since nats.go fails no request its
// connection drops. A read that did not answer is an error, never the zero claim of a role no
// record claims.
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

// RoleHolder returns the authoritative session ID for role, read with no deadline of its own. Only
// tests call it, to read what a claim left behind; the listener reads RoleClaim within a deadline,
// its routes and its role lane through the one resolution (roles.ResolveHolder, internal/roles)
// and its kept lane directly. An unclaimed role returns an empty holder without an error.
func (r *Registry) RoleHolder(role string) (string, error) {
	claim, err := r.RoleClaim(context.Background(), role)
	if err != nil {
		return "", err
	}
	return claim.HolderSessionID, nil
}
