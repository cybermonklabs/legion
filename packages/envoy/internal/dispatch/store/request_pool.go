package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/pgdsn"
)

const requestPoolName = "request"

type requestPart struct {
	requestObservation
	system     *Pool
	form       settingsForm
	itemClaims bool
}

// OpenRequestPool opens a pool of up to size connections, which run as RequestRole and whose SQL requires a viewer.
// It refuses effective ownership and privileges that can bypass row security. Closing system closes the request pool.
func OpenRequestPool(ctx context.Context, system *Pool, size int) (*Pool, error) {
	return openRequestPool(ctx, system, asRequestRole, int32(size))
}

// ErrRequestRolesUnusable refuses a request store where row security could not hold requests: the database lacks one of
// their roles, the login may not work as it, or the role can pass the policies. The text around it names each fault.
var ErrRequestRolesUnusable = errors.New("the database roles of requests cannot hold them")

// OpenRequestStore copies system with a request pool in place of its owner-authorized pool. It answers
// ErrRequestRolesUnusable before it opens a connection where the catalog shows a fault of a role.
func OpenRequestStore(ctx context.Context, system *Store) (*Store, error) {
	unusable, err := requestRolesUnusable(ctx, system.Pool)
	if err != nil {
		return nil, err
	}
	if len(unusable) > 0 {
		return nil, fmt.Errorf("store: %w: %s", ErrRequestRolesUnusable, strings.Join(unusable, "; "))
	}
	request, _ := system.Pool.SharedParts()
	pool, err := OpenRequestPool(ctx, system.Pool, request)
	if err != nil {
		return nil, err
	}
	return system.RequestStore(pool), nil
}

func requestRolesUnusable(ctx context.Context, q Queryer) ([]string, error) {
	var unusable []string
	for _, role := range requestRoles {
		var login string
		var exists, takes bool
		if err := q.QueryRow(ctx, `select session_user::text, to_regrole($1) is not null, coalesce(pg_catalog.pg_has_role(session_user, to_regrole($1)::oid, 'SET'), false)`, role).Scan(&login, &exists, &takes); err != nil {
			return nil, fmt.Errorf("store: read whether the login may work as the role %s: %w", role, err)
		}
		if !exists {
			unusable = append(unusable, fmt.Sprintf("the database has no role %s, which the migrations make with its rights and policies: make the role, and restore those with it", role))
			continue
		}
		if !takes {
			unusable = append(unusable, fmt.Sprintf("the login %q may not work as the role %s, which a database administrator allows with GRANT %[2]s TO %[3]s WITH SET TRUE, INHERIT FALSE", login, role, pgx.Identifier{login}.Sanitize()))
		}
		_, faults, err := roleFaults(ctx, q, &role)
		if err != nil {
			return nil, err
		}
		if len(faults) > 0 {
			unusable = append(unusable, fmt.Sprintf("the role %s %s, so row security would not hold a request that works as it", role, strings.Join(faults, " and ")))
		}
	}
	return unusable, nil
}

func openRequestPool(ctx context.Context, system *Pool, form settingsForm, size int32) (*Pool, error) {
	if system.IsRequest() {
		return nil, errors.New("store: a request pool opens beside the system pool, not beside another request pool")
	}
	config := system.ConfigNamed(requestPoolName)
	config.MaxConns = size
	config.MinConns = min(config.MinConns, size)
	config.MinIdleConns = min(config.MinIdleConns, size)
	notesItemClaimMarks(config.ConnConfig)
	if mode := config.ConnConfig.DefaultQueryExecMode; mode != pgx.QueryExecModeCacheStatement {
		return nil, fmt.Errorf("store: a request pool sends each statement in one batch with its viewer, so it opens in the query mode %s alone, not %s", pgx.QueryExecModeCacheStatement, mode)
	}
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "standard_conforming_strings", "on")
	if form == asRequestRole {
		pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "role", RequestRole)
		previousAfterConnect := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if previousAfterConnect != nil {
				if err := previousAfterConnect(ctx, conn); err != nil {
					return err
				}
			}
			_, err := conn.Exec(ctx, `set role `+RequestRole)
			return err
		}
	}
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("store: open the request pool: %w", err)
	}
	if form == asRequestRole {
		for _, role := range requestRoles {
			if err := checkRoleOfRequests(ctx, opened, role); err != nil {
				opened.Close()
				return nil, err
			}
		}
	}
	itemClaims, err := itemClaimMarksInstalled(ctx, opened)
	if err != nil {
		opened.Close()
		return nil, err
	}
	request := (&Pool{
		pool: opened, roles: system.roles, poolSizes: system.poolSizes, baseAppName: system.baseAppName,
		identity: system.identity, turns: system.turns,
		request: &requestPart{requestObservation: newRequestObservation(), system: system, form: form, itemClaims: itemClaims},
	}).under(system.decorators)
	if err := system.adopt(request); err != nil {
		opened.Close()
		return nil, err
	}
	return request, nil
}

func checkRoleOfRequests(ctx context.Context, pool *pgxpool.Pool, role string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, role); err != nil {
			return fmt.Errorf("store: take the role %s, which a request can get: %w", role, err)
		}
		return checkRequestRole(ctx, tx, role)
	})
}

func checkRequestRole(ctx context.Context, q Queryer, want string) error {
	role, faults, err := roleFaults(ctx, q, nil)
	if err != nil {
		return err
	}
	if role != want {
		faults = slices.Insert(faults, 0, "is not "+want)
	}
	if len(faults) == 0 {
		return nil
	}
	return fmt.Errorf("store: requests would run as the role %q, which %s, so row security would not hold them", role, strings.Join(faults, " and "))
}

func roleFaults(ctx context.Context, q Queryer, named *string) (role string, faults []string, err error) {
	var superuser, bypasses, createsRoles, replicates, createsObjects, administersRoles, serverFiles, unfiltered, ownsFunctions, inheritsOpen bool
	var owned, inherited int
	if err := q.QueryRow(ctx, `select r.rolname::text, r.rolsuper, r.rolbypassrls, r.rolcreaterole, r.rolreplication,
		(select count(*) from pg_catalog.pg_class c where c.relowner = r.oid and c.relnamespace = 'public'::regnamespace),
		(select count(*) from pg_catalog.pg_class c where c.relowner <> r.oid and c.relnamespace = 'public'::regnamespace and pg_catalog.pg_has_role(r.oid, c.relowner, 'USAGE')),
		pg_catalog.has_schema_privilege(r.oid, 'public', 'CREATE'),
		exists (select from pg_catalog.pg_roles other where other.oid <> r.oid and pg_catalog.pg_has_role(r.oid, other.oid, 'MEMBER WITH ADMIN OPTION')),
		exists (select from pg_catalog.pg_roles other where other.rolname in ('pg_read_server_files', 'pg_write_server_files', 'pg_execute_server_program') and pg_catalog.pg_has_role(r.oid, other.oid, 'USAGE')),
		exists (select from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relrowsecurity and (pg_catalog.has_table_privilege(r.oid, c.oid, 'TRUNCATE, TRIGGER') or pg_catalog.has_any_column_privilege(r.oid, c.oid, 'REFERENCES'))),
		exists (select from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_has_role(r.oid, p.proowner, 'USAGE')),
		exists (select from pg_catalog.pg_roles other where other.rolname = '`+OpenRole+`' and other.oid <> r.oid and pg_catalog.pg_has_role(r.oid, other.oid, 'USAGE'))
		from pg_catalog.pg_roles r where r.rolname = coalesce($1::text, current_user::text)`, named).Scan(&role, &superuser, &bypasses, &createsRoles, &replicates,
		&owned, &inherited, &createsObjects, &administersRoles, &serverFiles, &unfiltered, &ownsFunctions, &inheritsOpen); err != nil {
		return "", nil, fmt.Errorf("store: read the role that requests run as: %w", err)
	}
	if superuser {
		faults = append(faults, "is a superuser")
	}
	if bypasses {
		faults = append(faults, "can bypass row security")
	}
	if createsRoles {
		faults = append(faults, "can create roles")
	}
	if replicates {
		faults = append(faults, "can replicate database contents")
	}
	if owned > 0 {
		faults = append(faults, fmt.Sprintf("owns %d relations of schema public", owned))
	}
	if inherited > 0 {
		faults = append(faults, fmt.Sprintf("inherits ownership of %d relations of schema public", inherited))
	}
	if createsObjects {
		faults = append(faults, "can create objects in schema public")
	}
	if administersRoles {
		faults = append(faults, "can administer another role")
	}
	if serverFiles {
		faults = append(faults, "inherits server file or program privileges")
	}
	if unfiltered {
		faults = append(faults, "holds TRUNCATE, TRIGGER or REFERENCES on a relation with row security")
	}
	if ownsFunctions {
		faults = append(faults, "owns or inherits ownership of functions in schema public")
	}
	if inheritsOpen {
		faults = append(faults, "inherits from "+OpenRole+", whose policy shows every row")
	}
	return role, faults, nil
}

// IsRequest reports whether p enforces request-local viewer state.
func (p *Pool) IsRequest() bool { return p.request != nil }

func (p *Pool) adopt(request *Pool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	p.requests = append(p.requests, request)
	return nil
}

func (p *Pool) refuseOnRequest(what string) error {
	if p.request == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, ErrRequestPoolRefuses)
}

type ownerStatementKey struct{}

func (p *Pool) routeStatement(ctx context.Context, sql string) (*Pool, *viewerSettings, error) {
	target, settings, err := p.route(ctx)
	if err == nil && settings != nil {
		err = requireStatementRules(ctx, sql)
	}
	return target, settings, err
}

func (p *Pool) route(ctx context.Context) (*Pool, *viewerSettings, error) {
	if p.request == nil {
		return p, nil, nil
	}
	carried, _ := ctx.Value(scopeKey{}).(*scope)
	if carried == nil {
		return nil, nil, ErrNoViewer
	}
	if carried.system {
		return p.request.system, nil, nil
	}
	if carried.viewer == nil {
		return nil, nil, ErrNoViewer
	}
	form := p.request.form
	if ctx.Value(ownerStatementKey{}) != nil {
		ctx = context.WithValue(ctx, ownerStatementKey{}, nil)
		if form == asRequestRole {
			form = asOwner
		}
	}
	viewer, err := carried.viewer(ctx)
	if err != nil {
		return nil, nil, err
	}
	if viewer == nil {
		return nil, nil, ErrNoViewer
	}
	return p, &viewerSettings{PreparedViewer: viewer, form: form}, nil
}

func (p *Pool) routeTransaction(ctx context.Context, options pgx.TxOptions) (*Pool, *viewerSettings, TransactionViewerSource, error) {
	source, _ := ctx.Value(transactionViewerSourceKey{}).(TransactionViewerSource)
	carried, _ := ctx.Value(scopeKey{}).(*scope)
	oneSnapshot := options.IsoLevel == pgx.RepeatableRead || options.IsoLevel == pgx.Serializable
	if p.request != nil && oneSnapshot && carried != nil && !carried.system {
		if source != nil {
			return p, &viewerSettings{PreparedViewer: closedViewer, form: p.request.form}, source, nil
		}
		if !carried.fixed {
			return nil, nil, nil, ErrNoTransactionViewer
		}
	}
	target, viewer, err := p.route(ctx)
	if viewer == nil {
		source = nil
	}
	return target, viewer, source, err
}

var closedViewer, _ = Prepare(Viewer{})

func (s *transactionState) runUnder(request *requestPart, viewer *viewerSettings) {
	if viewer == nil {
		return
	}
	s.viewed = true
	if viewer.form == asRequestRole {
		s.role = &txRole{}
	}
	s.observer = request.observer(viewer, s.role)
}

func restartingViewer[T any](ctx context.Context, source TransactionViewerSource, attempt func(context.Context, TransactionViewerSource) (T, error)) (T, error) {
	if ctx.Value(transactionViewerAttemptKey{}) != nil {
		ctx = context.WithValue(ctx, transactionViewerAttemptKey{}, struct{}{})
	}
	opened, err := attempt(ctx, source)
	var restart *TransactionViewerRestartError
	if !errors.As(err, &restart) {
		return opened, err
	}
	var none T
	work, cancel := context.WithDeadlineCause(ctx, restart.Deadline, restart.Expired)
	defer cancel()
	ended := func() bool { return ctx.Err() == nil && work.Err() != nil }
	for {
		if work.Err() != nil {
			return none, context.Cause(work)
		}
		if err := restart.AfterRollback(work); err != nil {
			if ended() {
				return none, context.Cause(work)
			}
			return none, err
		}
		sourceContext := context.WithValue(ctx, transactionViewerAttemptKey{}, work)
		opened, err = attempt(work, func(_ context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return source(sourceContext, tx, options)
		})
		if err != nil && ended() {
			return none, context.Cause(work)
		}
		if !errors.As(err, &restart) {
			return opened, err
		}
	}
}

func (t *classedTx) takeViewer(ctx context.Context, options pgx.TxOptions, installed *viewerSettings, source TransactionViewerSource) error {
	if source != nil {
		if err := t.resolveViewer(ctx, options, installed, source); err != nil {
			return fmt.Errorf("store: resolve the transaction viewer: %w", err)
		}
	}
	_, err := observeRequestViewer(ctx, t, beginText(options))
	return err
}

func (t *classedTx) resolveViewer(ctx context.Context, options pgx.TxOptions, installed *viewerSettings, source TransactionViewerSource) error {
	viewerContext, viewer, err := source(ctx, t, options)
	if err != nil {
		return err
	}
	if viewerContext == nil {
		return errors.New("store: the transaction viewer source returned no context")
	}
	if viewer == nil {
		return ErrNoViewer
	}
	if err := errors.Join(ctx.Err(), viewerContext.Err()); err != nil {
		return err
	}
	if viewer != installed.PreparedViewer {
		started := time.Now()
		err := installViewer(ctx, t, &viewerSettings{PreparedViewer: viewer, form: installed.form})
		accesslog.TimingOf(ctx).AddAccessCheck(time.Since(started))
		if err != nil {
			return err
		}
	}
	t.state.viewerContext, t.state.viewer = viewerContext, viewer
	return nil
}

// CallersStatements excludes SQL that the store adds for viewer installation and owner-role switching.
func CallersStatements(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	added := func(query *pgx.QueuedQuery) bool { return slices.Contains(roleStatements, query.SQL) }
	if !slices.ContainsFunc(batch.QueuedQueries, added) {
		return batch.QueuedQueries, false
	}
	return slices.DeleteFunc(slices.Clone(batch.QueuedQueries), added), true
}

var roleStatements = slices.Concat(settingsSQL[:], []string{switchToOwnerSQL, switchBackSQL}, observerStatements())

func (p *Pool) sendViewed(ctx context.Context, settings *viewerSettings, queued []*pgx.QueuedQuery) (pgx.BatchResults, error) {
	p.request.observeBatch(ctx, settings, queued)
	observation, readObservation := observeViewedBatch(ctx, queued[0].SQL)
	attempt := AttemptFrom(ctx)
	callers := attempt.batch(&pgx.Batch{QueuedQueries: queued})
	batch := &pgx.Batch{QueuedQueries: slices.Concat([]*pgx.QueuedQuery{settings.statement()}, observation, callers.QueuedQueries)}
	conn, err := checkedConn(ctx, p.pool)
	if err != nil {
		return nil, err
	}
	takeItemClaimWriter(conn.Conn())
	results := &itemClaimBatchResults{BatchResults: attempt.results(conn.SendBatch(ctx, batch)), ctx: ctx, conn: conn, commit: p.itemClaimCommit()}
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return readObservation(results)
}

type viewedStatement interface {
	Query() (pgx.Rows, error)
	Exec() (pgconn.CommandTag, error)
}

type viewedStatementEnd func(error) error

func (p *Pool) startViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (viewedStatement, viewedStatementEnd, error) {
	if queues(args) {
		results, err := p.sendViewed(ctx, settings, []*pgx.QueuedQuery{{SQL: sql, Arguments: args}})
		if err != nil {
			return nil, nil, err
		}
		return results, func(error) error { return results.Close() }, nil
	}
	tx, err := p.beginStatement(ctx, pgx.TxOptions{}, settings, sql)
	if err != nil {
		return nil, nil, err
	}
	return txStatement{ctx: ctx, tx: tx, sql: sql, args: args}, func(failed error) error { return endStatement(ctx, tx, failed) }, nil
}

func (p *Pool) beginStatement(ctx context.Context, options pgx.TxOptions, viewer *viewerSettings, sql string) (pgx.Tx, error) {
	conn, err := checkedConn(ctx, p.pool)
	if err != nil {
		return nil, err
	}
	state := &transactionState{readOnly: options.AccessMode == pgx.ReadOnly, itemClaims: p.itemClaimCommit(), release: func() {}}
	state.runUnder(p.request, viewer)
	tx, err := beginOn(ctx, conn, BeginOptions{TxOptions: options}.begins(viewer), state)
	if err != nil || viewer == nil {
		return tx, err
	}
	return observeRequestViewer(ctx, tx, sql)
}

func queues(args []any) bool {
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return false
		case pgx.QueryRewriter:
			continue
		}
		return true
	}
	return true
}

type txStatement struct {
	ctx  context.Context
	tx   pgx.Tx
	sql  string
	args []any
}

func (s txStatement) Query() (pgx.Rows, error)         { return s.tx.Query(s.ctx, s.sql, s.args...) }
func (s txStatement) Exec() (pgconn.CommandTag, error) { return s.tx.Exec(s.ctx, s.sql, s.args...) }

const statementCommitTimeout = 5 * time.Second

func endStatement(ctx context.Context, tx pgx.Tx, failed error) error {
	if failed != nil {
		RollbackDetached(ctx, tx)
		return failed
	}
	commit, cancel := context.WithTimeout(ctx, statementCommitTimeout)
	defer cancel()
	return tx.Commit(commit)
}

func (p *Pool) queryViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgx.Rows, error) {
	statement, end, err := p.startViewed(ctx, settings, sql, args)
	if err != nil {
		return nil, err
	}
	rows, err := statement.Query()
	if err != nil {
		_ = end(err)
		return nil, err
	}
	return &viewedRows{Rows: rows, end: end}, nil
}

type viewedRows struct {
	pgx.Rows
	end   viewedStatementEnd
	ended bool
	err   error
}

func (r *viewedRows) finish() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	r.err = r.end(r.Rows.Err())
}
func (r *viewedRows) Close() { r.finish() }
func (r *viewedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.finish()
	return false
}
func (r *viewedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.finish()
	}
	return err
}
func (r *viewedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.finish()
	}
	return values, err
}
func (r *viewedRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

func (p *Pool) queryRowViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) pgx.Row {
	rows, err := p.queryViewed(ctx, settings, sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return batchRow{rows: rows}
}

func (p *Pool) execViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgconn.CommandTag, error) {
	statement, end, err := p.startViewed(ctx, settings, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := statement.Exec()
	if err := end(err); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

func (p *Pool) sendBatchViewed(ctx context.Context, settings *viewerSettings, batch *pgx.Batch) pgx.BatchResults {
	if err := requireBatchRules(ctx, batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if batch.Len() == 0 {
		return &unnamedResults{}
	}
	results, err := p.sendViewed(ctx, settings, batch.QueuedQueries)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return results
}
