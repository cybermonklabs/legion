package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// HiddenProjectSQL is the condition under which nothing that everybody can read may name the project p: it is private,
// or its newest switch is not a cancelled one.
const HiddenProjectSQL = `(p.visibility = 'private' or coalesce((select latest.state <> 'cancelled'
	from public.project_privacy_preparations latest where latest.project_key = p.key order by latest.revision desc limit 1), false))`

const meaningVectorPartitionStands = `exists (select from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(p.key))`

const meaningVectorPartitionMustGo = HiddenProjectSQL + ` and ` + meaningVectorPartitionStands

const (
	meaningVectorMoveBatch  = 500
	meaningVectorLockWait   = `set local lock_timeout = '500ms'`
	meaningVectorVacuumWait = `set local lock_timeout = '5s'`
)

var (
	errMeaningVectorPartitionsBusy = errors.New("another transaction held the partitions or the vectors of meaning_vectors")
	errProjectNotHidden            = errors.New("the project is public and no privacy preparation of it stands")
)

// MeaningVectorNamesHoldKey reports whether the partition of a project still stands, attached or detached, or an index
// of it or a partition bound with the project's key: every login can read those names in pg_catalog, and the
// partition's constraints stand and go with it. It searches no other name, since a key can be a word that other tables
// have in theirs.
func (s *Store) MeaningVectorNamesHoldKey(ctx context.Context, key string) (bool, error) {
	var held bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
			and (c.relname = named.partition or starts_with(c.relname, named.partition || '_')))
		or exists (select from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'public.meaning_vectors'::regclass and strpos(pg_get_expr(c.relpartbound, 0), quote_literal($1::text)) > 0)
		from (select public.meaning_vectors_partition_name($1) as partition) named`, key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether a name of meaning_vectors holds the key %s: %w", key, err)
	}
	return held, nil
}

type meaningVectorWalk struct {
	kind, id string
	moved    bool
}

func (walk *meaningVectorWalk) pick(ctx context.Context, tx pgx.Tx, part meaningVectorPartition, batch int) (rows string, picked int, err error) {
	err = tx.QueryRow(ctx, `with picked as materialized (
			select ctid as at, kind, id from `+part.sql()+` where (kind, id) > ($1, $2) order by kind, id limit $3
		)
		select coalesce(array_agg(at), '{}')::text, count(*), coalesce(max(kind), ''),
			coalesce(max(id) filter (where kind = (select max(kind) from picked)), '') from picked`,
		walk.kind, walk.id, batch).Scan(&rows, &picked, &walk.kind, &walk.id)
	return rows, picked, err
}

// end ends a walk of a move, in either direction, and says whether the move is through with its batches. Left says that
// more vectors are left than its last step may take. A walk passes over the vectors that a writer holds, so the next one
// takes them. After a walk that moved nothing they stay for a later pass, because the walks would follow each other
// without a pause for as long as the writer holds them.
func (walk *meaningVectorWalk) end(left bool) (through bool, err error) {
	moved := walk.moved
	*walk = meaningVectorWalk{}
	if left && !moved {
		return false, errMeaningVectorPartitionsBusy
	}
	return !left, nil
}

func (s *Store) dropMeaningVectorPartition(ctx context.Context, key string, batch int, walk *meaningVectorWalk, until time.Time) (dropped bool, err error) {
	for {
		if err := s.meaningVectorStep(ctx, func(tx pgx.Tx) (err error) {
			dropped, err = dropMeaningVectorPartitionStep(ctx, tx, key, batch, walk)
			return err
		}); err != nil {
			return false, fmt.Errorf("drop the meaning vector partition of %s: %w", key, err)
		}
		if dropped || !time.Now().Before(until) {
			return dropped, nil
		}
	}
}

func (s *Store) meaningVectorStep(ctx context.Context, step func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.Pool, step)
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return errMeaningVectorPartitionsBusy
	}
	return err
}

type meaningVectorPartition struct {
	table                                      string
	hidden, stands, attached, graph, unchecked bool
}

func (part meaningVectorPartition) sql() string {
	return pgx.Identifier{"public", part.table}.Sanitize()
}

func (part meaningVectorPartition) uncheckedSQL() string {
	return pgx.Identifier{"public", part.table + meaningVectorUncheckedSuffix}.Sanitize()
}

// endMeaningVectorVacuum ends a routine autovacuum of the project's partition and of the default partition, and keeps
// the next one away until the transaction ends. PostgreSQL cancels an autovacuum only for a lock request that has waited
// deadlock_timeout, so this wait outlasts it. A step calls it before it takes an advisory lock, the project's owner lock
// above all: every write of the project waits for that one. No writer waits for this lock, because SHARE UPDATE
// EXCLUSIVE conflicts with a vacuum and with no write, so one that holds the owner lock cannot cross with the step.
func endMeaningVectorVacuum(ctx context.Context, tx pgx.Tx, part meaningVectorPartition) error {
	tables := `public.meaning_vectors_default`
	if part.stands {
		tables = part.sql() + `, ` + tables
	}
	if _, err := tx.Exec(ctx, meaningVectorVacuumWait); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `lock table `+tables+` in share update exclusive mode`)
	if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return errMeaningVectorPartitionsBusy
	}
	return err
}

func heldMeaningVectorPartition(ctx context.Context, tx pgx.Tx, key string, exclusive func(meaningVectorPartition) bool) (part meaningVectorPartition, err error) {
	if part, err = readMeaningVectorPartition(ctx, tx, key); err != nil {
		return part, err
	}
	if exclusive(part) {
		if err := endMeaningVectorVacuum(ctx, tx, part); err != nil {
			return part, err
		}
	}
	return lockMeaningVectorPartition(ctx, tx, key)
}

func lockMeaningVectorPartition(ctx context.Context, tx pgx.Tx, key string, owners ...Owner) (part meaningVectorPartition, err error) {
	if _, err := tx.Exec(ctx, meaningVectorLockWait); err != nil {
		return part, err
	}
	if err := LockOwners(ctx, tx, owners...); err != nil {
		return part, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&held); err != nil {
		return part, err
	}
	if !held {
		return part, errMeaningVectorPartitionsBusy
	}
	return readMeaningVectorPartition(ctx, tx, key)
}

func readMeaningVectorPartition(ctx context.Context, tx pgx.Tx, key string) (part meaningVectorPartition, err error) {
	err = tx.QueryRow(ctx, `select named.partition,
			coalesce((select `+HiddenProjectSQL+` from public.projects p where p.key = $1), true),
			c.oid is not null, h.inhrelid is not null,
			to_regclass('public.' || named.partition || '_hnsw') is not null,
			to_regclass('public.' || named.partition || '`+meaningVectorUncheckedSuffix+`') is not null
		from (select public.meaning_vectors_partition_name($1) as partition) named
		left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = named.partition
		left join pg_inherits h on h.inhrelid = c.oid and h.inhparent = 'public.meaning_vectors'::regclass`, key).
		Scan(&part.table, &part.hidden, &part.stands, &part.attached, &part.graph, &part.unchecked)
	return part, err
}

func dropMeaningVectorPartitionStep(ctx context.Context, tx pgx.Tx, key string, batch int, walk *meaningVectorWalk) (dropped bool, err error) {
	part, err := heldMeaningVectorPartition(ctx, tx, key, func(part meaningVectorPartition) bool { return part.attached })
	switch {
	case err != nil:
		return false, err
	case !part.hidden:
		return false, errProjectNotHidden
	case !part.stands:
		return true, nil
	case part.attached:
		_, err := tx.Exec(ctx, `alter table public.meaning_vectors detach partition `+part.sql())
		return false, err
	}
	rows, picked, err := walk.pick(ctx, tx, part, batch)
	if err != nil {
		return false, err
	}
	if picked != 0 {
		moved, err := moveMeaningVectorsOut(ctx, tx, part, rows)
		walk.moved = walk.moved || moved
		return false, err
	}
	var left bool
	if err := tx.QueryRow(ctx, `select exists (select from `+part.sql()+`)`).Scan(&left); err != nil {
		return false, err
	}
	if through, err := walk.end(left); err != nil || !through {
		return false, err
	}
	if _, err := tx.Exec(ctx, meaningVectorVacuumWait); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `drop table if exists `+part.sql()+`, `+part.uncheckedSQL())
	return err == nil, err
}

const noMeaningVectors = "{}"

func moveMeaningVectorsOut(ctx context.Context, tx pgx.Tx, part meaningVectorPartition, rows string) (moved bool, err error) {
	free, _, err := tryMeaningVectorOwners(ctx, tx, part, rows)
	if err != nil || free == noMeaningVectors {
		return false, err
	}
	_, err = tx.Exec(ctx, `with v as (
			delete from `+part.sql()+` where ctid = any($1::text::tid[])
			returning project_key, kind, id, owner_id, author_kind, model, embedding
		), moved as materialized (
			select v.*, `+meaningVectorHasSource+` as sourced, `+meaningVectorInItsProject+` as placed from v
		), queued as (
			insert into public.meaning_vectors_owner_repairs (kind, owner_id)
			select distinct v.kind, `+meaningVectorRepairOwner+` from moved v where not (v.sourced and v.placed)
		)
		insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, id, owner_id, author_kind, model, embedding from moved where sourced
		on conflict (project_key, kind, id) do nothing`, free)
	return true, err
}

// meaningVectorHasSource holds until the end of a transaction that has the key of the vector's owner. A batch out may
// drop a vector for this reason alone, because a move or a deletion of the owner itself takes no such key.
const meaningVectorHasSource = `exists (select from public.embeddings e
				where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null)`

const meaningVectorInItsProject = `(select o.project_key from public.meaning_vectors_owner(v.kind, v.id) o) is not distinct from v.project_key`

const meaningVectorRepairOwner = `case when v.kind = 'issue' then v.id else split_part(v.id, '#', 1) end`

func tryMeaningVectorOwners(ctx context.Context, tx pgx.Tx, part meaningVectorPartition, rows string) (free, held string, err error) {
	if err := tx.QueryRow(ctx, `with owners as materialized (
			select distinct kind, split_part(id, '#', 1) as owner from `+part.sql()+` where ctid = any($1::text::tid[])
		), tried as materialized (
			select kind, owner, pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || kind || '/' || owner, 0)) as free from owners
		)
		select coalesce(array_agg(v.ctid) filter (where tried.free), '{}')::text, coalesce(array_agg(v.ctid) filter (where not tried.free), '{}')::text
		from `+part.sql()+` v join tried on tried.kind = v.kind and tried.owner = split_part(v.id, '#', 1)
		where v.ctid = any($1::text::tid[])`, rows).Scan(&free, &held); err != nil {
		return "", "", fmt.Errorf("try the keys of the vectors' owners: %w", err)
	}
	return free, held, nil
}

func queueMeaningVectorRepairs(ctx context.Context, tx pgx.Tx, part meaningVectorPartition, rows, held string) error {
	if _, err := tx.Exec(ctx, `insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct v.kind, `+meaningVectorRepairOwner+`
		from `+part.sql()+` v where v.ctid = any($1::text::tid[]) and (v.ctid = any($2::text::tid[]) or not (`+meaningVectorHasSource+` and `+meaningVectorInItsProject+`))`, rows, held); err != nil {
		return fmt.Errorf("queue the repairs of the vectors' owners: %w", err)
	}
	return nil
}
