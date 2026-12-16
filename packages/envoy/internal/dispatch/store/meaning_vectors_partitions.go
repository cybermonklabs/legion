package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"
)

const meaningVectorsPartitionAttachLockKey int64 = 0x4d56454350415254

// meaningVectorPartitionPolicies is each policy a partition of meaning_vectors holds: its name, and
// what follows `create policy <name> on <partition>` in the statement that makes it. A partition
// takes its parent's class, EM (RowSecurityClasses), and the three policies the parent's
// row-security migration (migrations/*_row_security_meaning_vectors.up.sql) gives meaning_vectors
// and meaning_vectors_default, in the same words: a query of the parent applies the parent's
// policies, and a query of a partition, which the read login may make, applies the partition's own.
var meaningVectorPartitionPolicies = []struct{ name, clauses string }{
	{"viewer", `for all to dispatch_app
		using (public.dispatch_rule_em(project_key, kind, id))
		with check (public.dispatch_rule_em(project_key, kind, id))`},
	{"other_roles", `for all to public
		using (not public.dispatch_request_role())
		with check (not public.dispatch_request_role())`},
	{"limited_reader", `as restrictive for select to dispatch_row_limited
		using (public.dispatch_limited_rule_em(project_key, kind, id))`},
}

// EnsureMeaningVectorPartitions creates missing project partitions outside request transactions,
// then gives each attached partition that lacks them row security and its parent's policies
// (secureMeaningVectorPartitions).
// The default partition keeps a project's rows until the attach transaction moves them.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `select p.key, public.meaning_vectors_partition_name(p.key)
		from public.projects p
		where not exists (
		  select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		   join pg_namespace n on n.oid=c.relnamespace
		  where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public'
		    and c.relname=public.meaning_vectors_partition_name(p.key))
		order by p.key`)
	if err != nil {
		return fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	type project struct{ key, table string }
	var missing []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.key, &p.table); err != nil {
			rows.Close()
			return fmt.Errorf("scan missing meaning vector partitions: %w", err)
		}
		missing = append(missing, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	for _, p := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.attachMeaningVectorPartition(ctx, p.key, p.table); err != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			if isLockNotAvailable(err) {
				slog.Info("dispatch: meaning vector partition attach timed out", "project", p.key, "error", err)
			} else {
				slog.Error("dispatch: meaning vector partition attach failed", "project", p.key, "error", err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil // control: the repair pass is not run
}

// secureMeaningVectorPartitions gives each attached partition of meaning_vectors that lacks row
// security, or one of meaningVectorPartitionPolicies by name, what it lacks: a partition that a
// release before this one attached before the attach made them. Enabling row security and creating
// a policy each take ACCESS EXCLUSIVE on the partition, which waits behind its readers, so each
// partition is a transaction of its own under the attach's lock_timeout of 500 ms; one that times
// out, or finds the attach lock held, is tried again at the next pass.
func (s *Store) secureMeaningVectorPartitions(ctx context.Context) error {
	names := make([]string, len(meaningVectorPartitionPolicies))
	for i, policy := range meaningVectorPartitionPolicies {
		names[i] = policy.name
	}
	rows, err := s.Pool.Query(ctx, `select c.relname::text from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace
		where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public'
		  and (not c.relrowsecurity or exists (select 1 from unnest($1::text[]) as wanted(name)
		    where not exists (select 1 from pg_policy p where p.polrelid=c.oid and p.polname=wanted.name)))
		order by c.relname`, names)
	if err != nil {
		return fmt.Errorf("list meaning vector partitions lacking row security: %w", err)
	}
	unsecured, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list meaning vector partitions lacking row security: %w", err)
	}
	for _, table := range unsecured {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.secureMeaningVectorPartition(ctx, table); err != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			if isLockNotAvailable(err) {
				slog.Info("dispatch: meaning vector partition row security timed out", "partition", table, "error", err)
			} else {
				slog.Error("dispatch: meaning vector partition row security failed", "partition", table, "error", err)
			}
		}
	}
	return ctx.Err()
}

// secureMeaningVectorPartition gives the attached partition table what it lacks of row security and
// meaningVectorPartitionPolicies, in one transaction, and leaves each policy it holds as it is.
func (s *Store) secureMeaningVectorPartition(ctx context.Context, table string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
			return err
		}
		// The attach's own lock: no attach or repair of any process runs beside this one, so no
		// other transaction gives the partition a policy between the read below and the statements
		// after it, and create policy, which has no if not exists, never meets one made meanwhile.
		var locked bool
		if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return nil
		}
		var rowSecurity bool
		var held []string
		err := tx.QueryRow(ctx, `select c.relrowsecurity, array(select p.polname::text from pg_policy p where p.polrelid=c.oid)
			from pg_inherits h join pg_class c on c.oid=h.inhrelid
			join pg_namespace n on n.oid=c.relnamespace
			where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public' and c.relname=$1`, table).Scan(&rowSecurity, &held)
		if errors.Is(err, pgx.ErrNoRows) {
			// No longer an attached partition of meaning_vectors, so there is nothing to give it.
			return nil
		}
		if err != nil {
			return err
		}
		return giveMeaningVectorPartitionPolicies(ctx, tx, pgx.Identifier{"public", table}.Sanitize(), rowSecurity, held)
	})
}

// giveMeaningVectorPartitionPolicies enables row security on child, a sanitized table name, unless
// rowSecurity says it is on already, and creates each of meaningVectorPartitionPolicies whose name
// held does not hold. Its caller reads rowSecurity and held in tx, behind the attach lock, since
// create policy has no if not exists; a table tx created holds neither.
func giveMeaningVectorPartitionPolicies(ctx context.Context, tx pgx.Tx, child string, rowSecurity bool, held []string) error {
	if !rowSecurity {
		if _, err := tx.Exec(ctx, `alter table `+child+` enable row level security`); err != nil {
			return err
		}
	}
	for _, policy := range meaningVectorPartitionPolicies {
		if slices.Contains(held, policy.name) {
			continue
		}
		if _, err := tx.Exec(ctx, `create policy `+policy.name+` on `+child+` `+policy.clauses); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) attachMeaningVectorPartition(ctx context.Context, key, table string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return attachMeaningVectorPartitionInTx(ctx, tx, key, table)
	})
}

func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
		return err
	}
	// Serialize attach attempts without taking any lock in a project creation request.
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	var attached bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace where h.inhparent='public.meaning_vectors'::regclass
		and n.nspname='public' and c.relname=$1)`, table).Scan(&attached); err != nil {
		return err
	}
	if attached {
		return nil
	}
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		return err
	}
	var literal string
	if err := tx.QueryRow(ctx, `select quote_literal($1::text)`, key).Scan(&literal); err != nil {
		return err
	}
	child := pgx.Identifier{"public", table}.Sanitize()
	constraint := pgx.Identifier{table + "_project_check"}.Sanitize()
	if _, err := tx.Exec(ctx, `create table `+child+` (like public.meaning_vectors including all)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `alter table `+child+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
		return err
	}
	// The table holds row security and its parent's policies before attach makes it a partition, so
	// no query of a partition ever finds one without them.
	if err := giveMeaningVectorPartitionPolicies(ctx, tx, child, false, nil); err != nil {
		return err
	}
	// A sync planned before attach commits can still target the default partition
	// after these rows move. Repair each moved owner after older writers drain.
	// embedding_prefix is generated, so the move names every column it writes.
	if _, err := tx.Exec(ctx, `with moved as (delete from public.meaning_vectors_default where project_key=$1
		returning project_key, kind, id, owner_id, author_kind, model, embedding),
		copied as (insert into `+child+` (project_key, kind, id, owner_id, author_kind, model, embedding)
		  select * from moved returning kind, id)
		insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct kind, case when kind = 'issue' then id else split_part(id, '#', 1) end from copied`, key); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `alter table public.meaning_vectors attach partition `+child+` for values in (`+literal+`)`)
	return err
}
