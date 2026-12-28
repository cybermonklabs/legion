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

	"github.com/sjawhar/envoy/pgdsn"
)

type requestPart struct {
	system     *Pool
	form       settingsForm
	itemClaims bool
	observe    func(ctx context.Context, sql string, args []any)
}

// OpenRequestPool opens a pool whose connections run as RequestRole and whose SQL requires a viewer.
// It refuses effective ownership and privileges that can bypass row security. Closing system closes the request pool.
func OpenRequestPool(ctx context.Context, system *Pool) (*Pool, error) {
	request, _ := system.SharedParts()
	return openRequestPool(ctx, system, asRequestRole, int32(request))
}

// OpenRequestStore copies system with a request pool in place of its owner-authorized pool.
func OpenRequestStore(ctx context.Context, system *Store) (*Store, error) {
	pool, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		return nil, err
	}
	return system.RequestStore(pool), nil
}

// OpenRequestPoolForTest bounds the request pool by the test's own system pool ceiling.
func OpenRequestPoolForTest(ctx context.Context, system *Pool) (*Pool, error) {
	return openRequestPool(ctx, system, asRequestRole, requestSizeForTest(system))
}

// OpenRequestPoolAsOwnerForTest carries viewer settings without changing to RequestRole.
func OpenRequestPoolAsOwnerForTest(ctx context.Context, system *Pool) (*Pool, error) {
	return openRequestPool(ctx, system, asOwnerForTest, requestSizeForTest(system))
}

func requestSizeForTest(system *Pool) int32 {
	request, _ := system.SharedParts()
	return min(int32(request), system.pool.Config().MaxConns)
}

func openRequestPool(ctx context.Context, system *Pool, form settingsForm, size int32) (*Pool, error) {
	if system.IsRequest() {
		return nil, errors.New("store: a request pool opens beside the system pool, not beside another request pool")
	}
	config := system.Config()
	config.MaxConns = size
	config.MinConns = min(config.MinConns, size)
	config.MinIdleConns = min(config.MinIdleConns, size)
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	notesItemClaimMarks(config.ConnConfig)
=======
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "standard_conforming_strings", "on")
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	itemClaims, err := itemClaimMarksInstalled(ctx, system)
	if err != nil {
		opened.Close()
		return nil, err
	}
	request := &Pool{pool: opened, sizes: system.sizes, request: &requestPart{system: system, form: form, itemClaims: itemClaims, observe: observeRequestStatement}}
=======
	request := (&Pool{
		pool: opened, roles: system.roles, poolSizes: system.poolSizes, baseAppName: system.baseAppName,
		request: &requestPart{system: system, form: form, observe: observeRequestStatement},
	}).under(system.decorators)
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	if err := system.adopt(request); err != nil {
		opened.Close()
		return nil, err
	}
	return request, nil
}

// checkRoleOfRequests takes role as a request's transaction does, so a login that may not take it fails here and not at
// each request.
func checkRoleOfRequests(ctx context.Context, pool *pgxpool.Pool, role string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, role); err != nil {
			return fmt.Errorf("store: take the role %s, which a request can get: %w", role, err)
		}
		return checkRequestRole(ctx, tx, role)
	})
}

func checkRequestRole(ctx context.Context, q Queryer, want string) error {
	var role string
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
		from pg_catalog.pg_roles r where r.rolname = current_user`).Scan(&role, &superuser, &bypasses, &createsRoles, &replicates,
		&owned, &inherited, &createsObjects, &administersRoles, &serverFiles, &unfiltered, &ownsFunctions, &inheritsOpen); err != nil {
		return fmt.Errorf("store: read the role that requests run as: %w", err)
	}
	var faults []string
	if role != want {
		faults = append(faults, "is not "+want)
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
	if len(faults) == 0 {
		return nil
	}
	return fmt.Errorf("store: requests would run as the role %q, which %s, so row security would not hold them", role, strings.Join(faults, " and "))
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

func beginOn(ctx context.Context, pool *pgxpool.Pool, options pgx.TxOptions, settings *viewerSettings) (pgx.Tx, error) {
	if settings != nil {
		options.BeginQuery = settings.beginQuery(options)
	}
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	takeItemClaimWriter(tx.Conn())
	return tx, nil
}

// CallersStatements excludes SQL that the store adds for viewer installation and owner-role switching.
func CallersStatements(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	added := func(query *pgx.QueuedQuery) bool { return slices.Contains(roleStatements, query.SQL) }
	if !slices.ContainsFunc(batch.QueuedQueries, added) {
		return batch.QueuedQueries, false
	}
	return slices.DeleteFunc(slices.Clone(batch.QueuedQueries), added), true
}

var roleStatements = append(slices.Clone(settingsSQL[:]), switchToOwnerSQL, switchBackSQL, requestViewerStateSQL)

func (p *Pool) sendViewed(ctx context.Context, settings *viewerSettings, queued []*pgx.QueuedQuery) (pgx.BatchResults, error) {
	added := []*pgx.QueuedQuery{settings.statement()}
	observe := requestViewerObserverOf(ctx)
	if observe != nil {
		added = append(added, &pgx.QueuedQuery{SQL: requestViewerStateSQL})
	}
	if p.request.observe != nil && settings.form == asRequestRole {
		for _, query := range queued {
			p.request.observe(ctx, query.SQL, query.Arguments)
		}
	}
	results := p.sendBatchThenSettle(ctx, &pgx.Batch{QueuedQueries: append(added, queued...)})
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	if observe != nil {
		state, err := scanRequestViewerState(results.QueryRow(), queued[0].SQL)
		if err != nil {
			_ = results.Close()
			return nil, err
		}
		observe(ctx, state)
	}
	return results, nil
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
	commit := p.itemClaimCommit()
	return txStatement{ctx: ctx, tx: tx, sql: sql, args: args}, func(failed error) error {
		if failed != nil {
			return endStatement(ctx, tx, failed)
		}
		if commit != nil {
			commit.capture(tx.Conn())
		}
		if err := endStatement(ctx, tx, nil); err != nil {
			return err
		}
		if commit != nil {
			commit.committed(ctx)
		}
		return nil
	}, nil
}

func (p *Pool) beginStatement(ctx context.Context, options pgx.TxOptions, settings *viewerSettings, sql string) (pgx.Tx, error) {
	tx, err := beginOn(ctx, p.pool, options, settings)
	if err != nil || settings == nil {
		return tx, err
	}
	if err := observeRequestViewer(ctx, tx, sql); err != nil {
		rollbackBounded(ctx, tx)
		return nil, err
	}
	if settings.form == asRequestRole {
		return p.request.observed(tx, nil), nil
	}
	return tx, nil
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

const (
	statementCommitTimeout = 5 * time.Second
	rollbackTimeout        = time.Second
)

func rollbackBounded(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(rollback)
}

func endStatement(ctx context.Context, tx pgx.Tx, failed error) error {
	if failed != nil {
		rollbackBounded(ctx, tx)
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
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	r.release()
=======
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
		return errRow{err: err}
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
	if batch.Len() == 0 {
		return p.pool.SendBatch(ctx, batch)
	}
	results, err := p.sendViewed(ctx, settings, batch.QueuedQueries)
	if err != nil {
		return errBatchResults{err: err}
	}
	return results
}
