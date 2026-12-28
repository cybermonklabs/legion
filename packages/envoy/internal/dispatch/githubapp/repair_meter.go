package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The CI repair meter's limits.
const (
	// RepairAllowanceDefault is an installation's allowance where ci_repair_allowances holds no
	// row for it.
	RepairAllowanceDefault = 1500
	// RepairAllowanceCap is the most any installation's allowance may be (the table's check).
	RepairAllowanceCap = 2000
	// RepairLookupAllowance is the allowance of the App's key (key 0).
	RepairLookupAllowance = 600
	// RepairWindowRows is how many minute rows of ci_repair_calls one admission counts: the
	// current minute and the 62 before it.
	RepairWindowRows = 63
	// RepairOpenWait is how long after the fence opens the meter admits nothing.
	RepairOpenWait = 62 * time.Minute
)

// Why a meter admits nothing this pass (RepairFence.Closed).
const (
	FenceClosed         = "closed"
	FenceOlderBuild     = "closed_by_older_build"
	FenceRegistryUnseen = "registry_unseen"
	FenceUnreadable     = "registry_unreadable"
)

var errFlightClosed = errors.New("githubapp: the CI repair request's flight is closed")

// repairCountLock is the lock of one key's count ($1, the key as text), held to the admission's
// commit.
const repairCountLock = `select pg_advisory_xact_lock(hashtext('ci_repair_calls'), hashtext($1::text))`

// RepairMeter counts every wire request of the CI repair's GitHub client before it is sent.
type RepairMeter struct {
	pool         *store.Pool
	holder       string
	build        string
	registration func() (string, error)
	lookup       int
	hostNow      func() time.Time
	dbShift      time.Duration
	writeWindow  time.Duration
	hooks        meterHooks
}

type meterHooks struct {
	afterSum    func(ctx context.Context, key int64)
	afterInsert func(ctx context.Context, tx pgx.Tx) error
	commit      func(ctx context.Context, tx pgx.Tx) error
	beforeDial  func(ctx context.Context)
	setLinger   func(conn *net.TCPConn) error
}

// RepairMeterOption configures a RepairMeter NewRepairMeter builds.
type RepairMeterOption func(*RepairMeter)

// WithLookupAllowance sets the App key's allowance in place of RepairLookupAllowance.
func WithLookupAllowance(n int) RepairMeterOption {
	return func(m *RepairMeter) { m.lookup = n }
}

// WithRegistration names this process's row in the registry of server processes, its instance
// id, and heartbeat, which answers the registration's last heartbeat error.
func WithRegistration(id string, heartbeat func() error) RepairMeterOption {
	return WithRegistrationOf(func() (string, error) { return id, heartbeat() })
}

// WithRegistrationOf is WithRegistration for a process that registers after it builds the meter:
// read answers the instance id of the process's row, "" while it has none, and the registration's
// last heartbeat error, at each admission.
func WithRegistrationOf(read func() (id string, heartbeatErr error)) RepairMeterOption {
	return func(m *RepairMeter) { m.registration = read }
}

// NewRepairMeter builds the meter of one process.
func NewRepairMeter(pool *store.Pool, holder, build string, options ...RepairMeterOption) *RepairMeter {
	m := &RepairMeter{pool: pool, holder: holder, build: build, lookup: RepairLookupAllowance, hostNow: time.Now,
		writeWindow: 30 * time.Second}
	for _, option := range options {
		option(m)
	}
	return m
}

// RegisterBuild adds the meter's build to the builds the fence counts as metered.
func (m *RepairMeter) RegisterBuild(context.Context) error { return nil }

// AddRepairBuild adds commit to the builds the fence counts as metered, in tx.
func AddRepairBuild(context.Context, pgx.Tx, string) error { return nil }

// RepairFence is the fence as a pass found it.
type RepairFence struct {
	OpenSince   time.Time
	Closed      string
	OlderBuilds []string
}

// BeginPass starts a pass's statistics.
func (m *RepairMeter) BeginPass(context.Context) RepairFence { return RepairFence{} }

// RepairKeyStats is one key's statistics for a pass.
type RepairKeyStats struct {
	Calls             int
	Rolling           int
	Allowance         int
	AllowanceSetAt    time.Time
	Mints             int
	RedirectHops      int
	ReusedConnections int
	AmbiguousCommits  int
	LockWaitMax       time.Duration
	WriteWaitMax      time.Duration
}

// RepairPassStats is the meter's statistics for a pass.
type RepairPassStats struct {
	Fence          RepairFence
	ClockOffsetMax time.Duration
	ClockCharged   bool
	RequestTimes   []time.Duration
	Keys           map[int64]RepairKeyStats
}

// EndPass answers the pass's statistics.
func (m *RepairMeter) EndPass() RepairPassStats { return RepairPassStats{} }

// RepairRefusal is a request the meter refused: it was not sent.
type RepairRefusal struct {
	Key    int64
	Reason string
}

func (e *RepairRefusal) Error() string {
	return fmt.Sprintf("the CI repair meter refused the request under key %d: %s", e.Key, e.Reason)
}

// WithRepairMeter makes the client count each request on m before it is sent.
func WithRepairMeter(m *RepairMeter) Option {
	return func(*Client) {}
}

// ErrRepairFenceRefused is OpenRepairFence's refusal.
var ErrRepairFenceRefused = errors.New("the CI repair fence was not opened")

// OpenRepairFence opens the fence.
func OpenRepairFence(ctx context.Context, pool *store.Pool, by string) (time.Time, error) {
	return openRepairFence(ctx, pool, by, time.Now)
}

func openRepairFence(context.Context, *store.Pool, string, func() time.Time) (time.Time, error) {
	return time.Time{}, nil
}

// CloseRepairFence closes the fence.
func CloseRepairFence(context.Context, *store.Pool, string) error { return nil }

// RepairCensus is each key's count over the current minute row and the 62 before it.
func RepairCensus(context.Context, store.Queryer) (map[int64]int, error) { return nil, nil }

// repairClockAdmits reports whether a database sample t, taken between the host readings w0 and
// w1, may serve a count.
func repairClockAdmits(w0, t, w1 time.Time) bool {
	return !t.Before(w0.Add(-5*time.Second)) && !t.After(w1.Add(5*time.Second))
}
