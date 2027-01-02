package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

// LeasePoolSize bounds the pool the once-overall leases (duty.Exclusive), the intakes' holds
// (duty.Hold: the delivery intake's, the Legion state intake's and the CI intake's) and the holds of
// the keyword fill, the search upkeep and the embedding queue are taken on, and the batches of the
// keyword fill and of the search upkeep run on, in a process running all roles at the default size. The requirement is one connection per caller that can be using one at
// the same moment, and it is a caller and not a lease or a hold that needs one. Every caller below is
// of the worker role, so a process without it reserves none and opens no lease connection
// (LeaseCallersFor).
//
// Exclusive takes its connection before it learns whether the lease is held, so a pass that skips
// because the other process holds the lease holds a connection for that round trip too.
// Thirty-three names are leased. The sixteen timer loops also record each pass in duty_passes
// (migration 0115), in a row per lease and period:
//   - delivery-reconcile: the delivery reconcile.
//   - webhook-redelivery: the GitHub webhook redelivery sweep.
//   - ci-reconcile: the CI reconcile pass (cireconcile.Lease), beside the redelivery sweep in
//     what it recovers.
//   - document-compaction: the hourly document compaction sweep
//     (docs.Service.RunCompactionSweep), first tick at start, with or without NATS.
//   - block-index: the block-index reconciliation.
//   - object-nodes: the object pass (docs.ObjectNodesLease), apart from the block index because it can
//     hold its lease for more than a minute.
//   - refs-forms-one-source: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own, one lease for its five live queues and two bootstrap
//     queues and one pass of each active queue per tick.
//   - search-term-stats: the term-statistics refresh.
//   - issue-ask-repair: the repair of closed and reopened issues' asks (usecases.RunIssueAskRepair).
//   - suggestion-outcomes: the keyed writes' maintenance sweep (usecases.RunMaintenanceSweep).
//   - delivery-resume: the resume of owed deliveries (conversations.RunDeliveryResume), apart from the
//     maintenance sweep's lease.
//   - settlement-resumption: the document settlement resumption
//     (docs.Service.RunSettlementResumption).
//   - server-processes: the server process registry's prune (processes.RunPrune).
//   - text-tree-fill: the display tree fill (texttreefill.Run, texttreefill.fillLease).
//   - hnsw-freeze: the HNSW freeze (hnswfreeze.Lease).
//   - search-coverage-report: the search coverage report (embedqueue.RunReport).
//
// The two leased woken loops bring those loops' names to eighteen:
//   - reference-excerpts: the reference-excerpt reconciliation.
//   - edit-notices: the edit-notice sweep.
//
// The other leased names are:
//   - ci-verify: every CI verify pass (cireconcile.VerifyLease), apart from a reconcile pass
//     that can hold its own lease for minutes.
//   - delivery-consumer-delivery-events and delivery-consumer-legion-state-events: one per
//     durable for its intake's take-over (delivery.consumerLease), the delivery intake's and the
//     Legion state intake's.
//   - block-text-compaction: the paced past-text pass (docs.Service.RunBlockTextCompaction), whose
//     own row says when it is due.
//   - key-fill: the fill of the rows' keys (search.RunKeyFill).
//   - meaning-vectors-fill: the meaning vector fill (search.RunMeaningVectorsFill).
//   - search-items-fill: the BM25 counts fill (search.RunSearchCounts).
//   - search-word-counts-fill: the search word counts' walk (search.RunSearchCounts), which
//     goes before the BM25 counts fill in one job on one caller.
//   - anchor-artifact-spelling-fill: the anchor artifact spelling fill
//     (documents.RunAnchorArtifactSpellingFill).
//   - parent-status-repair-once-ready, retire-plain-refresh-tokens and rewrite-links: the three
//     sequential boot repairs (bootRepairJobs in cmd/dispatch), which share one caller.
//   - merge-window-reconcile: the merge window reconcile (delivery.WindowReconcile).
//   - merge-window-github-readiness-repair: event-driven reads that can run while a census holds its lease.
//   - merge-window-github-readiness-sweep: the independent completeness census and check reads.
//   - merge-window: the merge window's evaluator (mergewindow.Run).
//
// Each other name has one caller; each intake takes its own durable's name from its own goroutine, so each
// of them can be inside Exclusive at once.
// The key, meaning vector and anchor artifact spelling fills are not loops of a cadence: each runs
// until its progress reads done. Each holds a connection for its pass and retries after a failed or
// skipped pass; an operator can pause the key fill and the meaning fill. Each connection goes back
// once its pass is done, so each fill is counted like any other caller.
// The search items worker (search.RunSearchItemsWorker) is not among them: each of its batches holds
// the lease search-items-worker for its own transaction alone (duty.TryTransactionLease,
// TryDrainSearchItemsQueue), on the shared pool's connection that runs the batch, so it takes no
// connection here, and a process whose try finds it held ends its pass. Nor is the search index
// compaction (search.RunSearchIndexCompaction), each of whose steps holds the lease
// search-index-compaction in the same way (CompactSearchIndex), and each of whose looks for a
// session that waits for a step the lease search-index-compaction-end
// (EndSearchIndexStepWaitedFor), nor the search index write-out
// (search.RunSearchIndexWriteOut) with the lease search-index-write-out, nor the count of the lengths of the
// search items, each of which holds search-item-lengths so (CountSearchItemLengths), nor the builders
// of the search words of document versions (search.RunVersionWords), each of whose transactions holds
// a lease of one version's own (version-words:<id>) in the same way (FillVersionWords). Nor is the suggestion
// outcome sweep: it takes no lease, since the
// cursor row each of its pages holds for update serialises two processes by itself
// (api/asks/suggestion_outcomes.go).
//
// The check states settler (delivery.(*Server).RunCheckStates) is one caller too, with leases of a name per
// issue rather than one name: each settle of an issue holds that issue's lease
// (check-states:<issue>) on a connection of this pool while its computation reads through the
// shared pool, which a connection of the shared pool held that long could not do
// (poolguard.ErrNestedAcquire). Its passes run one at a time on its one goroutine, the pass after
// each LISTEN of the process's hub that settles a mark whose notification no process received
// among them, so one connection serves it.
//
// The merge bot's staging step (mergebot.Bot.StagingLeases) is one caller too, with a lease of a
// name per repository (merge-bot-staging:<repo>): each staging step of a repository holds it on a
// connection of this pool for the whole step, which can outlast the staging claim that paces the
// steps, so no two processes step one repository's stagings at once. The bot's steps run one at a
// time and step the repositories one after another, so one connection serves it.
//
// Each of the two take-over intakes holds its durable's hold, every statement of which runs alone
// on a connection of this pool. Two can be in flight per intake at once: the hold's renewal
// goroutine (duty.Hold's renew, every 5 s, each bounded by the renew interval), and the intake's own
// goroutine (duty.HoldToken, duty.TryHold, SetToken, Release, one at a time), whose SetToken runs
// inside the take-over beside its lease's connection. That is four more callers. The CI copy,
// receipt, and repair holds each have two callers: renewal and the intake goroutine, with no
// take-over (delivery.ReserveCIIntakeLeases).
// The pull request intake runs in place of the delivery intake when there is no GitHub
// reader. Its standalone CI record watch adds two callers, for its own hold and renewal.
//
// The keyword fill (textversions.Run) holds a hold of its own, search-text-versions-fill, for as
// long as its process fills the keyword table. Its own goroutine takes and releases the hold and
// runs the fill's batches and reads on this pool, one statement or one batch's transaction at a
// time, and the hold's renewal goroutine renews it beside them, so a renewal never waits behind a
// batch: that is two more callers (textversions.LeaseCallers).
//
// LeasePoolSize is exactly those callers: the headroom is zero. A renewal that waited
// for a connection behind a compaction pass, which holds its lease for minutes, would see its hold
// reported lost at the loss deadline and the durable's delivery stop, so the next caller added
// here - a leased loop, or another hold - takes a connection of its own in this count. They
// cannot come from the shared pool: a lease is held for the whole pass, which is minutes for the
// compaction, and the shared pool's sharedPoolSize connections are what every request reads
// through. The pass over the search pages (search.RunSearchPagesWarm) is the exception: one process
// of all holds its lease search-pages-warm on a connection of the shared pool, for the minutes that
// it reads, once after each start of the database. The document compaction holds only its lease here: each document it compacts reads and
// writes on the compaction pool (Pool.Compaction).
//
// The Legion state intake (legion.Intake) is three of those callers - its durable's consumer
// lease, its hold's statements and its hold's renewal (legion.ReserveLeases) - the keyword fill's
// hold two more, the CI verify loop one more, the reference forms drain one more, the merge window
// reconcile one more, the merge window's evaluator one more, the BM25 counts fill and the search
// word counts' walk one more, the anchor artifact spelling fill one more, the meaning vector fill
// one more, the key fill one more, the past-text pass one more, the check states settler one more,
// the HNSW freeze one more, the delivery resume one more, the object pass one more, the two sequential boot repairs
// one more, the three CI intake holds
// and renewals six more, the push sender's hold and renewal two more, and the search coverage
// report one more. The search upkeep (upkeep.LeaseCallers) and the embedding queue
// (embedqueue.LeaseCallers) hold one hold each and renew it: four more, all of the worker role.
// The parent status repair before a process serves uses issue owner locks instead of a lease.
// The HNSW freeze also opens one direct work connection (HNSWFreezeConnections).
// The merge window readiness repair and sweep reserve two more leases, and the merge bot's staging
// step one more.
// A process running all roles at the default sizes opens at most 143 connections
// (ConnectionsPerProcess, including healthRetirementAllowance). Count serving, surge and terminating
// pods and other clients together, and read SHOW max_connections before changing replica or roll
// limits.
//
// Each caller of a process's roles reserves one of these connections by name before the server
// starts any of its loops, whether or not this configuration runs that loop (LeaseCallers.For,
// cmd/dispatch/startup_leases.go), and the server refuses to serve unless the reservations are exactly the callers its roles declare (LeaseCallers.Complete).
// So a leased loop or a hold added without a declared caller, and a declared caller that reserves
// nothing, stops the process at its start rather than leaving a renewal to wait behind a pass that
// runs for minutes.
//
// The check sees only callers that reserve a name. For hands every name the same pool, so a
// goroutine added inside a caller that has reserved already, and one reservation passed to a
// second consumer, take a connection nothing counted, and the count still matches: each caller
// that can hold a connection while another does needs a reservation of its own.
const LeasePoolSize = 53

// Leases is the registry of the lease pool's callers. A periodic maintenance loop takes the
// connection it holds its lease on here, so that only one process runs each pass
// (duty.Exclusive): the lease is a session-level advisory lock, so it lives on one connection for
// the length of the pass and dies with it; a connection of the shared pool held that long would
// be one fewer for every request, and a pass that then read through the shared pool - which is
// what a pass does - would be a caller holding two of its connections (poolguard.ErrNestedAcquire). The
// intakes - the delivery intake and the Legion state intake - the keyword fill, the search upkeep and
// the embedding queue take and renew their holds here too (duty.Hold), so a renewal never waits behind
// a request for a shared connection, and the keyword fill and the search upkeep write their batches
// here beside their holds.
//
// The registry is available before its database pool opens. Every call returns
// the same registry, so all reservations count in the same place.
func (p *Pool) Leases() (*LeaseCallers, error) {
	if err := p.refuseOnRequest("the loop leases pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if err := poolTable[leasesPool].checkRoles(p.roles); err != nil {
		return nil, err
	}
	if p.leaseCallers == nil {
		p.leaseCallers = NewLeaseCallers(p.roles)
		p.leaseCallers.pool.owner.Store(p)
	}
	return p.leaseCallers, nil
}

func (p *Pool) UseLeaseCallers(c *LeaseCallers) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if c == nil {
		return errors.New("attach the lease callers: no registry given")
	}
	if c.roles != p.roles {
		return fmt.Errorf("attach the lease callers: registry roles %s differ from pool roles %s", c.roles, p.roles)
	}
	if p.leaseCallers != nil && p.leaseCallers != c {
		return errors.New("attach the lease callers: the pool already has a registry")
	}
	if !c.pool.owner.CompareAndSwap(nil, p) && c.pool.owner.Load() != p {
		return errors.New("attach the lease callers: the registry already belongs to a different pool")
	}
	p.leaseCallers = c
	return nil
}

func (p *Pool) openLeases() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if LeaseCallersFor(p.roles) == 0 {
		return nil, poolTable[leasesPool].noCaller(p.roles)
	}
	opened, err := p.openSeparateForRoleLocked(&p.leases, poolTable[leasesPool], p.poolSizes[leasesPool], nil, closeWhenContextEnds)
	if err == nil {
		p.leaseCallers.pool.opened.Store(opened)
	}
	return opened, err
}

// LeaseCallers is the lease pool handed out as reservations, one per caller that can be inside a
// lease or a hold statement at the same moment.
//
// What it counts is the reservations taken, not the goroutines that use them: For hands every
// name the same pool, so a caller that reserves once and then runs a second goroutine on the
// reservation, and a reservation passed to a second consumer, are both outside what Complete can
// see.
type LeaseCallers struct {
	roles roles.Set
	pool  LeasePool
	raw   RawLeasePool
	// mu guards the reserved names, including reservations from separate goroutines.
	mu       sync.Mutex
	reserved []string
}

// NewLeaseCallers creates a registry that can reserve names before a database opens.
func NewLeaseCallers(set roles.Set) *LeaseCallers {
	c := &LeaseCallers{roles: set}
	c.raw.leases = &c.pool
	return c
}

// For reserves a connection for name and returns the lazy handle used to take
// it. Each caller that can hold a connection while another does needs its own
// name, so a repeated reservation is refused. The handle tracks callbacks run
// under duty.Exclusive so serving shutdown can stop waiting for them.
func (c *LeaseCallers) For(name string) (*LeasePool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.reserved, name) {
		return nil, fmt.Errorf("%q has reserved a connection of the lease pool already: each caller that can hold one while another does reserves a name of its own", name)
	}
	c.reserved = append(c.reserved, name)
	return &c.pool, nil
}

// ForAll reserves a connection of the lease pool for each caller of names, in order (For), and
// returns the pool they take them from: a group of callers that work together, such as a hold's
// holder and its renewal goroutine, reserves them here at once. The error of a name For refuses
// names that caller, and the names before it stay reserved. No name at all is refused too, since
// a caller reaches the pool only through a reservation.
//
// These callers use the raw pool (RawLeasePool), which tracks nothing: shutdown joins the intakes
// and keyword fill before closing the pool, and hold statements are not leased callbacks.
func (c *LeaseCallers) ForAll(names ...string) (*RawLeasePool, error) {
	if len(names) == 0 {
		return nil, errors.New("reserve the lease pool: no caller named")
	}
	for _, name := range names {
		if _, err := c.For(name); err != nil {
			return nil, fmt.Errorf("reserve the lease pool for %s: %w", name, err)
		}
	}
	return &c.raw, nil
}

// Complete checks that the reservations and the declared callers are the same set, and names the
// difference when they are not. The process checks this before opening the database and starting
// any loop, and refuses to serve on its error: a caller short of a connection waits for one for as
// long as the longest pass, which is minutes for the compaction, and a connection short of a
// caller is one the process counts (ConnectionsFor) and nothing uses. It checks the declared
// callers, not the pool's size, so it holds in a test process whose connection budget opened the
// pool smaller (ScaledPoolSizes) too: what it checks is the wiring a deployment runs, and that
// process's callers take turns at the connections its budget left them.
func (c *LeaseCallers) Complete(declared []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var missing, undeclared []string
	for i, name := range declared {
		if !slices.Contains(c.reserved, name) && !slices.Contains(declared[:i], name) {
			missing = append(missing, name)
		}
	}
	for _, name := range c.reserved {
		if !slices.Contains(declared, name) {
			undeclared = append(undeclared, name)
		}
	}
	if len(missing) == 0 && len(undeclared) == 0 {
		return nil
	}
	return fmt.Errorf("lease callers for roles %s: %d reserved, %d declared; reserved: %q; missing: %q; undeclared: %q",
		c.roles, len(c.reserved), len(declared), c.reserved, missing, undeclared)
}

// LeasePool is the handle For returns. It opens the lease pool on demand, once the registry is
// attached to a Store's Pool. SQL runs on an acquired connection; duty.Exclusive registers that
// connection while running its pass.
type LeasePool struct {
	owner  atomic.Pointer[Pool]
	opened atomic.Pointer[pgxpool.Pool]

	mu         sync.Mutex
	exitPassed bool
	active     map[*pgxpool.Conn]leasePass
}

type leasePass struct {
	ctx      context.Context
	detached *pgx.Conn
}

func (p *LeasePool) Pool() (*pgxpool.Pool, error) {
	if opened := p.opened.Load(); opened != nil {
		return opened, nil
	}
	owner := p.owner.Load()
	if owner == nil {
		return nil, errors.New("open the lease pool: the caller registry is not attached to a database pool")
	}
	return owner.openLeases()
}

func (p *LeasePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	pool, err := p.Pool()
	if err != nil {
		return nil, unconnectedError{err}
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, unconnectedError{err}
	}
	return conn, nil
}

// StartLeasePass registers the session only for the callback, which does not use conn.
// A cancelled callback that has not started by the exit deadline must not start one now.
func (p *LeasePool) StartLeasePass(ctx context.Context, conn *pgxpool.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exitPassed && ctx.Err() != nil {
		return false
	}
	if p.active == nil {
		p.active = make(map[*pgxpool.Conn]leasePass)
	}
	p.active[conn] = leasePass{ctx: ctx}
	return true
}

// FinishLeasePass stops tracking conn before the caller can touch it again. A non-nil return
// hands the caller the detached session to close instead of recording or unlocking through conn.
func (p *LeasePool) FinishLeasePass(conn *pgxpool.Conn) *pgx.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	pass := p.active[conn]
	delete(p.active, conn)
	return pass.detached
}

func (p *LeasePool) detachStoppedPasses() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exitPassed = true
	for conn, pass := range p.active {
		if pass.ctx.Err() == nil {
			continue
		}
		// Hijack removes the session from pgxpool's close wait without using the socket or
		// unlocking. Only the callback's return (or process exit) may end the session.
		pass.detached = conn.Hijack()
		p.active[conn] = pass
	}
}

type RawLeasePool struct {
	leases *LeasePool
}

func (p *RawLeasePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	return p.leases.Acquire(ctx)
}

func (p *RawLeasePool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return pool.Exec(ctx, sql, args...)
}

func (p *RawLeasePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return heldRow{row: conn.QueryRow(ctx, sql, args...), release: conn.Release}
}

func (p *RawLeasePool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return nil, err
	}
	return pool.Query(ctx, sql, args...)
}

func (p *RawLeasePool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

func (p *RawLeasePool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return nil, err
	}
	return pool.BeginTx(ctx, options)
}

// ArmLeaseExit gives serving shutdown's deadline to Close. It bounds only Close's wait for
// cancelled callbacks still running under duty.Exclusive, not its wait for database statements.
func (p *Pool) ArmLeaseExit(deadline time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaseExit = deadline
}
