package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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

// repairClockBound is how far a database sample may stand outside the host's readings around it
// before the meter charges the key's largest allowance and refuses.
const repairClockBound = 5 * time.Second

// repairPruneAge is how old a minute row is before an admission of its key deletes it.
const repairPruneAge = 2 * time.Hour

// Why a meter admits nothing this pass (RepairFence.Closed).
const (
	// FenceClosed is the fence's opened_at null, or less than RepairOpenWait before the pass.
	FenceClosed = "closed"
	// FenceOlderBuild is a live registry row of a build that is not metered: the pass closed the
	// fence.
	FenceOlderBuild = "closed_by_older_build"
	// FenceRegistryUnseen is this process's own live row not read in the registry, or its last
	// heartbeat failed.
	FenceRegistryUnseen = "registry_unseen"
	// FenceUnreadable is a fence or registry the database did not answer.
	FenceUnreadable = "registry_unreadable"
)

var errFlightClosed = errors.New("githubapp: the CI repair request's flight is closed")

// repairCountLock is the lock of one key's count ($1, the key as text), held to the admission's
// commit.
const repairCountLock = `select pg_advisory_xact_lock(hashtext('ci_repair_calls'), hashtext($1::text))`

// RepairMeter counts every wire request of the CI repair's GitHub client before it is sent
// (WithRepairMeter): in one transaction under its key's lock it checks the database's clock
// against the host's, this process's own live row in the registry of server processes, the
// registry for a build that is not metered, and the fence (ci_repair_open); then it sums the
// key's minute rows of ci_repair_calls from RepairWindowRows-1 minutes before its own on, and
// admits the request only below the key's allowance, adding it to its own minute's row before
// the request is sent. Key 0 is every request the App's JWT signs. It fails closed: a request it
// cannot count is not sent.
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

	mu    sync.Mutex
	stats repairStats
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

// NewRepairMeter builds the meter of one process: holder names it in logs, build is the commit
// the process runs, which the fence counts as metered once RegisterBuild or AddRepairBuild adds
// it. A meter with no registration (WithRegistration) admits nothing.
func NewRepairMeter(pool *store.Pool, holder, build string, options ...RepairMeterOption) *RepairMeter {
	m := &RepairMeter{pool: pool, holder: holder, build: build, lookup: RepairLookupAllowance, hostNow: time.Now,
		writeWindow: 30 * time.Second}
	for _, option := range options {
		option(m)
	}
	m.stats.reset()
	return m
}

// Build is the commit the meter's process runs.
func (m *RepairMeter) Build() string { return m.build }

// Holder is the name of the meter's process in logs.
func (m *RepairMeter) Holder() string { return m.holder }

// RegisterBuild adds the meter's build to the builds the fence counts as metered.
func (m *RepairMeter) RegisterBuild(ctx context.Context) error {
	_, err := m.pool.Exec(ctx, addRepairBuild, m.build)
	return err
}

const addRepairBuild = `update ci_repair_open set builds = array_append(builds, $1::text) where id and not ($1::text = any(builds))`

// AddRepairBuild adds commit to the builds the fence counts as metered, in tx: the registry's
// admission of a process (cmd/dispatch's registry precondition) adds its build before the process
// counts as live, so a live row of a metered build never closes the fence.
func AddRepairBuild(ctx context.Context, tx pgx.Tx, commit string) error {
	_, err := tx.Exec(ctx, addRepairBuild, commit)
	return err
}

// RepairFence is the fence as a pass found it: when it opened, and why it admits nothing where it
// does not (FenceClosed, FenceOlderBuild, FenceRegistryUnseen, FenceUnreadable), with the
// builds that are not metered whose live rows closed it.
type RepairFence struct {
	OpenSince   time.Time
	Closed      string
	OlderBuilds []string
}

// BeginPass starts a pass's statistics and reads the fence as the pass's first admission will:
// it closes the fence where the registry holds a live row of a build that is not metered.
func (m *RepairMeter) BeginPass(ctx context.Context) RepairFence {
	m.mu.Lock()
	m.stats.reset()
	m.mu.Unlock()
	fence := m.readFence(ctx)
	m.mu.Lock()
	m.stats.fence = fence
	m.mu.Unlock()
	return fence
}

func (m *RepairMeter) readFence(ctx context.Context) RepairFence {
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return RepairFence{Closed: FenceUnreadable}
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var t time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp() + make_interval(secs => $1)`, m.dbShift.Seconds()).Scan(&t); err != nil {
		return RepairFence{Closed: FenceUnreadable}
	}
	seen, err := m.seeRegistry(ctx, tx, t)
	if err != nil {
		return RepairFence{Closed: FenceUnreadable}
	}
	fence := RepairFence{OlderBuilds: seen.older}
	if seen.opened != nil {
		fence.OpenSince = *seen.opened
	}
	switch {
	case len(seen.older) > 0:
		fence.Closed = FenceOlderBuild
		if seen.opened != nil {
			if err := m.closeForOlderBuild(ctx, tx); err != nil {
				fence.Closed = FenceUnreadable
			}
		}
	case !seen.own:
		fence.Closed = FenceRegistryUnseen
	case seen.opened == nil || seen.opened.After(t.Add(-RepairOpenWait)):
		fence.Closed = FenceClosed
	}
	return fence
}

// RepairKeyStats is one key's statistics for a pass: the requests the meter admitted under it,
// the key's count over its window at its last admission, its allowance and when an operator set
// it, its token mints, redirect hops and connections reused, its commits that answered an error,
// and its longest wait for its count lock and from its admission to its first write.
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

// RepairPassStats is the meter's statistics for a pass: the fence as it began, the database
// clock's largest distance from the host's readings around it, whether a sample outside the
// bound charged a key, each request's time on the wire, and each key's statistics.
type RepairPassStats struct {
	Fence          RepairFence
	ClockOffsetMax time.Duration
	ClockCharged   bool
	RequestTimes   []time.Duration
	Keys           map[int64]RepairKeyStats
}

type repairStats struct {
	fence          RepairFence
	clockOffsetMax time.Duration
	clockCharged   bool
	requestTimes   []time.Duration
	keys           map[int64]*RepairKeyStats
}

func (s *repairStats) reset() {
	*s = repairStats{keys: map[int64]*RepairKeyStats{}}
}

func (s *repairStats) key(key int64) *RepairKeyStats {
	stats := s.keys[key]
	if stats == nil {
		stats = &RepairKeyStats{}
		s.keys[key] = stats
	}
	return stats
}

// EndPass answers the pass's statistics, since BeginPass.
func (m *RepairMeter) EndPass() RepairPassStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	stats := RepairPassStats{Fence: m.stats.fence, ClockOffsetMax: m.stats.clockOffsetMax, ClockCharged: m.stats.clockCharged,
		RequestTimes: slices.Clone(m.stats.requestTimes), Keys: make(map[int64]RepairKeyStats, len(m.stats.keys))}
	for key, s := range m.stats.keys {
		stats.Keys[key] = *s
	}
	return stats
}

func (m *RepairMeter) note(key int64, update func(*RepairKeyStats)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	update(m.stats.key(key))
}

// RepairRefusal is a request the meter refused: it was not sent.
type RepairRefusal struct {
	Key    int64
	Reason string
}

func (e *RepairRefusal) Error() string {
	return fmt.Sprintf("the CI repair meter refused the request under key %d: %s", e.Key, e.Reason)
}

// WithRepairMeter makes the client count each request on m before it is sent, on a transport of
// its own (newMeterTransport) in place of any WithHTTPClient gives: each request dials a
// connection of its own and is never sent again on another, a redirect's hop is counted as a
// request, and a hop to another origin than the API's is refused. A limit GitHub answers or a
// hold the client reads is the request's refusal in its context's register (githubreads.Stops)
// whether or not the client has a meter; with one, a hold the client cannot read refuses the
// request (githubreads.ReasonHeldReadFailed).
func WithRepairMeter(m *RepairMeter) Option {
	return func(c *Client) { c.meter = m }
}

// refuse records a refusal of the meter under key in ctx's register and answers it as the
// request's error.
func (m *RepairMeter) refuse(ctx context.Context, key int64, reason string) error {
	githubreads.NoteRefused(ctx, githubreads.Refusal{Key: key, Reason: reason})
	return &RepairRefusal{Key: key, Reason: reason}
}

// largest is key's largest allowance: the cap for an installation, the lookup allowance for the
// App's key.
func (m *RepairMeter) largest(key int64) int {
	if key == githubreads.AppKey {
		return m.lookup
	}
	return RepairAllowanceCap
}

type registrySeen struct {
	own    bool
	opened *time.Time
	older  []string
}

// seeRegistry reads, at database time t, whether this process's own row is live, when the fence
// opened, and the builds of live rows that are not metered. A process with no registration, or
// whose last heartbeat failed, sees no own row.
func (m *RepairMeter) seeRegistry(ctx context.Context, tx pgx.Tx, t time.Time) (registrySeen, error) {
	var id string
	var beatErr error
	if m.registration != nil {
		id, beatErr = m.registration()
	}
	var seen registrySeen
	err := tx.QueryRow(ctx, `select
		exists (select 1 from server_processes p where p.instance::text = $1 and p.heartbeat_at > $2::timestamptz - make_interval(secs => $3)),
		o.opened_at,
		coalesce((select array_agg(distinct p.commit order by p.commit) from server_processes p
			where p.heartbeat_at > $2::timestamptz - make_interval(secs => $4) and not (p.commit = any(o.builds))), '{}')
		from ci_repair_open o where o.id`, id, t, processes.LiveWindow.Seconds(), processes.PruneAge.Seconds()).
		Scan(&seen.own, &seen.opened, &seen.older)
	if err != nil {
		return registrySeen{}, err
	}
	seen.own = seen.own && id != "" && beatErr == nil
	return seen, nil
}

func (m *RepairMeter) closeForOlderBuild(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `update ci_repair_open set opened_at = null, opened_by = $1 where id`, "closed_by_older_build:"+m.holder); err != nil {
		return err
	}
	return m.commit(ctx, tx)
}

func (m *RepairMeter) commit(ctx context.Context, tx pgx.Tx) error {
	if m.hooks.commit != nil {
		return m.hooks.commit(ctx, tx)
	}
	return tx.Commit(ctx)
}

// lockRepairCount takes key's count lock in tx, waiting up to the transaction's lock_timeout.
func lockRepairCount(ctx context.Context, tx pgx.Tx, key int64) error {
	return store.ExecLockWait(ctx, tx, repairCountLock, strconv.FormatInt(key, 10))
}

// repairAdmission is one admitted request: its key, and when its flight must have written its
// last byte.
type repairAdmission struct {
	key      int64
	admitted time.Time
	deadline time.Time
}

// admit counts one request under key, or refuses it with the reason in ctx's register. A request
// admitted is counted in its key's row of the minute of the database sample the admission checked.
func (m *RepairMeter) admit(ctx context.Context, key int64) (repairAdmission, error) {
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	waited := time.Now()
	if err := lockRepairCount(ctx, tx, key); err != nil {
		if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonLockTimeout)
		}
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	lockWait := time.Since(waited)
	admitted := time.Now()
	w0 := m.hostNow()
	var t time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp() + make_interval(secs => $1)`, m.dbShift.Seconds()).Scan(&t); err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	w1 := m.hostNow()
	offset := max(w1.Sub(t), t.Sub(w0))
	m.mu.Lock()
	m.stats.clockOffsetMax = max(m.stats.clockOffsetMax, offset)
	m.mu.Unlock()
	if !repairClockAdmits(w0, t, w1) {
		if _, err := tx.Exec(ctx, `insert into ci_repair_calls (installation_id, minute, calls)
			values ($1, date_trunc('minute', $2::timestamptz), $3)
			on conflict (installation_id, minute) do update set calls = greatest(ci_repair_calls.calls, excluded.calls)`,
			key, t, m.largest(key)); err == nil && m.commit(ctx, tx) == nil {
			m.mu.Lock()
			m.stats.clockCharged = true
			m.mu.Unlock()
		}
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonClock)
	}
	seen, err := m.seeRegistry(ctx, tx, t)
	if err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonClosed)
	}
	if len(seen.older) > 0 {
		if seen.opened != nil {
			_ = m.closeForOlderBuild(ctx, tx)
		}
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonClosed)
	}
	if !seen.own || seen.opened == nil || seen.opened.After(t.Add(-RepairOpenWait)) {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonClosed)
	}
	if _, err := tx.Exec(ctx, `delete from ci_repair_calls where installation_id = $1
		and minute < date_trunc('minute', $2::timestamptz) - make_interval(secs => $3)`, key, t, repairPruneAge.Seconds()); err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	var sum int64
	if err := tx.QueryRow(ctx, `select coalesce(sum(calls), 0)::bigint from ci_repair_calls where installation_id = $1
		and minute >= date_trunc('minute', $2::timestamptz) - make_interval(mins => $3)`, key, t, RepairWindowRows-1).Scan(&sum); err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	allowance, setAt := int64(m.lookup), time.Time{}
	if key != githubreads.AppKey {
		allowance = RepairAllowanceDefault
		err := tx.QueryRow(ctx, `select calls, set_at from ci_repair_allowances where installation_id = $1`, key).Scan(&allowance, &setAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
		}
	}
	m.note(key, func(s *RepairKeyStats) {
		s.Rolling, s.Allowance, s.AllowanceSetAt = int(sum), int(allowance), setAt
		s.LockWaitMax = max(s.LockWaitMax, lockWait)
	})
	if sum+1 > allowance {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonAllowance)
	}
	if m.hooks.afterSum != nil {
		m.hooks.afterSum(ctx, key)
	}
	if _, err := tx.Exec(ctx, `insert into ci_repair_calls (installation_id, minute, calls)
		values ($1, date_trunc('minute', $2::timestamptz), 1)
		on conflict (installation_id, minute) do update set calls = ci_repair_calls.calls + 1`, key, t); err != nil {
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
	}
	if m.hooks.afterInsert != nil {
		if err := m.hooks.afterInsert(ctx, tx); err != nil {
			return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)
		}
	}
	if err := m.commit(ctx, tx); err != nil {
		m.note(key, func(s *RepairKeyStats) { s.AmbiguousCommits++ })
		return repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonAmbiguousCommit)
	}
	m.note(key, func(s *RepairKeyStats) { s.Calls++; s.Rolling = int(sum) + 1 })
	githubreads.NoteAdmitted(ctx, key)
	return repairAdmission{key: key, admitted: admitted, deadline: admitted.Add(m.writeWindow)}, nil
}

// ErrRepairFenceRefused is OpenRepairFence's refusal: the fence is as it was.
var ErrRepairFenceRefused = errors.New("the CI repair fence was not opened")

// OpenRepairFence opens the fence (ci_repair_open) under the registry's lock: it refuses on a
// database clock more than 5 s outside the host's readings around it, while the registry holds
// no live row (a process registers only once it serves, and before it serves only with
// DISPATCH_MIGRATE_STEP on), and while a live row has no commit or a commit the fence does not
// count as metered. It stores as opened_at the database sample it checked, and answers it; an
// open fence keeps its first opening. The meter admits RepairOpenWait after it.
func OpenRepairFence(ctx context.Context, pool *store.Pool, by string) (time.Time, error) {
	return openRepairFence(ctx, pool, by, time.Now)
}

func openRepairFence(ctx context.Context, pool *store.Pool, by string, hostNow func() time.Time) (time.Time, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := processes.LockRegistry(ctx, tx); err != nil {
		return time.Time{}, err
	}
	w0 := hostNow()
	var t time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&t); err != nil {
		return time.Time{}, err
	}
	w1 := hostNow()
	if !repairClockAdmits(w0, t, w1) {
		return time.Time{}, fmt.Errorf("%w: the database clock read %s, more than %s outside the host clock's readings %s and %s around it",
			ErrRepairFenceRefused, t.UTC().Format(time.RFC3339Nano), repairClockBound, w0.UTC().Format(time.RFC3339Nano), w1.UTC().Format(time.RFC3339Nano))
	}
	var live, blank int
	var older []string
	if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where p.commit = ''),
		coalesce(array_agg(distinct p.commit order by p.commit) filter (where p.commit <> '' and not (p.commit = any(o.builds))), '{}')
		from server_processes p cross join ci_repair_open o
		where o.id and p.heartbeat_at > $1::timestamptz - make_interval(secs => $2)`, t, processes.PruneAge.Seconds()).
		Scan(&live, &blank, &older); err != nil {
		return time.Time{}, err
	}
	switch {
	case live == 0:
		return time.Time{}, fmt.Errorf("%w: the registry of server processes holds no row with a heartbeat in the last %s; "+
			"a process registers before it serves only with DISPATCH_MIGRATE_STEP on, and the fence opens only once every live process is seen",
			ErrRepairFenceRefused, processes.PruneAge)
	case blank > 0:
		return time.Time{}, fmt.Errorf("%w: %d live server processes have no commit, so the fence cannot tell whether they count their CI repair requests",
			ErrRepairFenceRefused, blank)
	case len(older) > 0:
		return time.Time{}, fmt.Errorf("%w: live server processes run builds that do not count their CI repair requests: %s",
			ErrRepairFenceRefused, strings.Join(older, ", "))
	}
	var opened time.Time
	if err := tx.QueryRow(ctx, `update ci_repair_open set opened_at = coalesce(opened_at, $1::timestamptz),
		opened_by = case when opened_at is null then $2 else opened_by end
		where id returning opened_at`, t, by).Scan(&opened); err != nil {
		return time.Time{}, err
	}
	return opened, tx.Commit(ctx)
}

// CloseRepairFence closes the fence: the meter admits nothing until it opens again.
func CloseRepairFence(ctx context.Context, pool *store.Pool, by string) error {
	_, err := pool.Exec(ctx, `update ci_repair_open set opened_at = null, opened_by = $1 where id`, by)
	return err
}

// RepairCensus is each key's count over its current minute row and the RepairWindowRows-1 before
// it, with any row after it, as an admission counts: the meter's census, which may count more
// requests than reached GitHub (an admission whose request was not sent stays counted).
func RepairCensus(ctx context.Context, q store.Queryer) (map[int64]int, error) {
	rows, err := q.Query(ctx, `select installation_id, sum(calls)::bigint from ci_repair_calls
		where minute >= date_trunc('minute', clock_timestamp()) - make_interval(mins => $1)
		group by installation_id`, RepairWindowRows-1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	census := map[int64]int{}
	for rows.Next() {
		var key, calls int64
		if err := rows.Scan(&key, &calls); err != nil {
			return nil, err
		}
		census[key] = int(calls)
	}
	return census, rows.Err()
}

// repairClockAdmits reports whether a database sample t, taken between the host readings w0 and
// w1, may serve a count: w1 - 5 s <= t <= w0 + 5 s, so the sample is within 5 s of every host time
// between the readings, at both ends.
func repairClockAdmits(w0, t, w1 time.Time) bool {
	return !t.Before(w1.Add(-repairClockBound)) && !t.After(w0.Add(repairClockBound))
}
