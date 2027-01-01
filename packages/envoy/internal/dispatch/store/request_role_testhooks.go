//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/pgdsn"
)

// OpenRequestPool opens a pool of up to size connections, which run as RequestRole and whose SQL requires a viewer.
// It refuses effective ownership and privileges that can bypass row security. Closing system closes the request pool.
func OpenRequestPool(ctx context.Context, system *Pool, size int) (*Pool, error) {
	return openRequestPool(ctx, system, asRequestRole, int32(size))
}

// OpenRequestStore copies system with a request pool in place of its owner-authorized pool.
func OpenRequestStore(ctx context.Context, system *Store) (*Store, error) {
	request, _ := system.Pool.SharedParts()
	pool, err := OpenRequestPool(ctx, system.Pool, request)
	if err != nil {
		return nil, err
	}
	return system.RequestStore(pool), nil
}

// RequestStore is s with pool in place of its owner-authorized pool, for the SQL that requests send.
// It holds no copy of how keyword search ranks, so that a decision s makes later holds for it too.
func (s *Store) RequestStore(pool *Pool) *Store {
	return &Store{
		Pool: pool,
		storeSettings: storeSettings{
			TextVersionsReachMargin: s.TextVersionsReachMargin,
			FileSearch:              s.FileSearch,
			locking:                 s.locking,
		},
		system: s,
	}
}

func openRequestPool(ctx context.Context, system *Pool, form settingsForm, size int32) (*Pool, error) {
	if system.IsRequest() {
		return nil, errors.New("store: a request pool opens beside the system pool, not beside another request pool")
	}
	config := system.ConfigNamed(requestPoolName)
	config.MaxConns = size
	config.MinConns = min(config.MinConns, size)
	config.MinIdleConns = min(config.MinIdleConns, size)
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
		if err := checkRequestRole(ctx, opened); err != nil {
			opened.Close()
			return nil, err
		}
	}
	request := (&Pool{
		pool: opened, roles: system.roles, poolSizes: system.poolSizes, baseAppName: system.baseAppName,
		turns: system.turns, request: &requestPart{system: system, form: form},
	}).under(system.decorators)
	if err := system.adopt(request); err != nil {
		opened.Close()
		return nil, err
	}
	return request, nil
}

func checkRequestRole(ctx context.Context, q Queryer) error {
	var role string
	var superuser, bypasses, createsRoles, replicates, createsObjects, administersRoles, serverFiles, unfiltered, ownsFunctions bool
	var owned, inherited int
	if err := q.QueryRow(ctx, `select r.rolname::text, r.rolsuper, r.rolbypassrls, r.rolcreaterole, r.rolreplication,
		(select count(*) from pg_catalog.pg_class c where c.relowner = r.oid and c.relnamespace = 'public'::regnamespace),
		(select count(*) from pg_catalog.pg_class c where c.relowner <> r.oid and c.relnamespace = 'public'::regnamespace and pg_catalog.pg_has_role(r.oid, c.relowner, 'USAGE')),
		pg_catalog.has_schema_privilege(r.oid, 'public', 'CREATE'),
		exists (select from pg_catalog.pg_roles other where other.oid <> r.oid and pg_catalog.pg_has_role(r.oid, other.oid, 'MEMBER WITH ADMIN OPTION')),
		exists (select from pg_catalog.pg_roles other where other.rolname in ('pg_read_server_files', 'pg_write_server_files', 'pg_execute_server_program') and pg_catalog.pg_has_role(r.oid, other.oid, 'USAGE')),
		exists (select from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relrowsecurity and (pg_catalog.has_table_privilege(r.oid, c.oid, 'TRUNCATE, TRIGGER') or pg_catalog.has_any_column_privilege(r.oid, c.oid, 'REFERENCES'))),
		exists (select from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_has_role(r.oid, p.proowner, 'USAGE'))
		from pg_catalog.pg_roles r where r.rolname = current_user`).Scan(&role, &superuser, &bypasses, &createsRoles, &replicates,
		&owned, &inherited, &createsObjects, &administersRoles, &serverFiles, &unfiltered, &ownsFunctions); err != nil {
		return fmt.Errorf("store: read the role that requests run as: %w", err)
	}
	var faults []string
	if role != RequestRole {
		faults = append(faults, "is not "+RequestRole)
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
	if len(faults) == 0 {
		return nil
	}
	return fmt.Errorf("store: requests would run as the role %q, which %s, so row security would not hold them", role, strings.Join(faults, " and "))
}

func (p *Pool) adopt(request *Pool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	p.requests = append(p.requests, request)
	return nil
}

// TransactionContext returns the context returned by this transaction's viewer source, and nil when no source ran.
func TransactionContext(tx pgx.Tx) context.Context { return stateOf(tx).viewerContext }

// QueueAsOwner confines a write phase's derived effects to a declared owner operation.
// It returns no protected row to the request's caller.
func QueueAsOwner(b *WriteBatch, rule OwnerRule, queue func(*WriteBatch)) {
	b.ownerRules = append(b.ownerRules, rule)
	// The last entry has no back while its queue still runs.
	at := len(b.switches)
	if at != 0 && b.switches[at-1].back == 0 {
		queue(b)
		return
	}
	b.switches = append(b.switches, ownerSwitches{to: b.batch.Len()})
	b.Queue("run as the owner", switchToOwnerSQL)
	queue(b)
	b.switches[at].back = b.batch.Len()
	b.Queue("give the transaction back to "+RequestRole, switchBackSQL)
}

// WithViewerSource installs an ordinary viewer source, replacing any system-work mark.
func WithViewerSource(ctx context.Context, source ViewerSource) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{viewer: source})
}

// WithTransactionViewerSource installs the resolver called at every explicit request transaction boundary.
func WithTransactionViewerSource(ctx context.Context, source TransactionViewerSource) context.Context {
	return context.WithValue(ctx, transactionViewerSourceKey{}, source)
}

// WithViewer installs a fixed viewer, including for standalone callers with no authoritative grant source.
func WithViewer(ctx context.Context, viewer Viewer) context.Context {
	prepared, err := Prepare(viewer)
	return context.WithValue(ctx, scopeKey{}, &scope{fixed: true, viewer: func(context.Context) (*PreparedViewer, error) { return prepared, err }})
}

// SetViewer replaces all five transaction-local settings without changing the transaction's role.
func SetViewer(ctx context.Context, tx pgx.Tx, viewer Viewer) error {
	prepared, err := Prepare(viewer)
	if err != nil {
		return err
	}
	return installViewer(ctx, tx, &viewerSettings{PreparedViewer: prepared, form: keepingRole})
}
