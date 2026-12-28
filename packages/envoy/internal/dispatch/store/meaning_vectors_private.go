package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// projectKeyUnnamed says that no name in the database may hold the key of the project p, since every login can read the
// names, bounds and constraints of all tables: the project is private, or its latest privacy preparation stands.
const projectKeyUnnamed = `(p.visibility = 'private' or coalesce((select latest.state <> 'cancelled'
	from public.project_privacy_preparations latest where latest.project_key = p.key order by latest.revision desc limit 1), false))`

const meaningVectorMoveBatch = 500

// ErrMeaningVectorPartitionsBusy says that another transaction holds the partitions of meaning_vectors. What was done
// stands, and a later call goes on from there.
var ErrMeaningVectorPartitionsBusy = errors.New("another transaction holds the partitions of meaning_vectors")

// ErrProjectKeyNamed refuses to drop the partition of a project whose key a name may hold: the next pass would make it again.
var ErrProjectKeyNamed = errors.New("the project is public and no privacy preparation of it stands")

// DropMeaningVectorPartition moves the rows of a project from its partition to the default partition and drops the
// partition, after which no name in the database holds the project's key (MeaningVectorNamesHoldKey). It holds the lock
// on meaning_vectors only while it detaches the partition. Until its rows have moved, a reader of meaning_vectors finds
// fewer of them. A call that stops at any step leaves a state that the next call goes on from.
func (s *Store) DropMeaningVectorPartition(ctx context.Context, key string) error {
	return s.dropMeaningVectorPartition(ctx, key, dropMeaningVectorPartitionStep)
}

// finishMeaningVectorDrop ends a drop that stopped after it detached the partition of a project whose key a name may
// hold again, so that the partition can be made anew with every row of the project.
func (s *Store) finishMeaningVectorDrop(ctx context.Context, key string) error {
	return s.dropMeaningVectorPartition(ctx, key, finishMeaningVectorDropStep)
}

func (s *Store) dropMeaningVectorPartition(ctx context.Context, key string,
	step func(ctx context.Context, tx pgx.Tx, key string, batch int) (dropped bool, err error)) error {
	for {
		var dropped bool
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var err error
			dropped, err = step(ctx, tx, key, meaningVectorMoveBatch)
			return err
		})
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			err = ErrMeaningVectorPartitionsBusy
		}
		if err != nil {
			return fmt.Errorf("drop the meaning vector partition of %s: %w", key, err)
		}
		if dropped {
			return nil
		}
	}
}

type meaningVectorPartition struct {
	table                     string
	unnamed, stands, attached bool
}

func heldMeaningVectorPartition(ctx context.Context, tx pgx.Tx, key string) (part meaningVectorPartition, err error) {
	if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil {
		return part, err
	} else if !held {
		return part, ErrMeaningVectorPartitionsBusy
	}
	err = tx.QueryRow(ctx, `select public.meaning_vectors_partition_name($1),
			coalesce((select `+projectKeyUnnamed+` from public.projects p where p.key = $1), true),
			c.oid is not null, h.inhrelid is not null
		from (values (1)) one(n)
		left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name($1)
		left join pg_inherits h on h.inhrelid = c.oid and h.inhparent = 'public.meaning_vectors'::regclass`, key).
		Scan(&part.table, &part.unnamed, &part.stands, &part.attached)
	return part, err
}

func dropMeaningVectorPartitionStep(ctx context.Context, tx pgx.Tx, key string, batch int) (dropped bool, err error) {
	part, err := heldMeaningVectorPartition(ctx, tx, key)
	switch {
	case err != nil:
		return false, err
	case !part.unnamed:
		return false, ErrProjectKeyNamed
	case !part.stands:
		return true, nil
	case part.attached:
		_, err := tx.Exec(ctx, `alter table public.meaning_vectors detach partition `+pgx.Identifier{"public", part.table}.Sanitize())
		return false, err
	}
	return emptyMeaningVectorPartition(ctx, tx, part.table, batch)
}

func finishMeaningVectorDropStep(ctx context.Context, tx pgx.Tx, key string, batch int) (dropped bool, err error) {
	part, err := heldMeaningVectorPartition(ctx, tx, key)
	if err != nil || part.unnamed || !part.stands || part.attached {
		return err == nil, err
	}
	return emptyMeaningVectorPartition(ctx, tx, part.table, batch)
}

// emptyMeaningVectorPartition moves at most batch rows of a detached partition to meaning_vectors, where a row written since
// the detach wins, and drops the partition once it has none. The repair that each row's owner is owed removes a row
// whose source went while the partition was detached.
func emptyMeaningVectorPartition(ctx context.Context, tx pgx.Tx, table string, batch int) (dropped bool, err error) {
	partition := pgx.Identifier{"public", table}.Sanitize()
	var moved int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from `+partition+` where ctid = any(array(select ctid from `+partition+` limit $1))
			returning project_key, kind, id, owner_id, author_kind, model, embedding
		), copied as (
			insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			select * from moved on conflict (project_key, kind, id) do nothing returning kind, id
		), owed as (
			insert into public.meaning_vectors_owner_repairs (kind, owner_id)
			select distinct kind, case when kind = 'issue' then id else split_part(id, '#', 1) end from copied
		)
		select count(*) from moved`, batch).Scan(&moved); err != nil {
		return false, err
	}
	if moved != 0 {
		return false, nil
	}
	_, err = tx.Exec(ctx, `drop table `+partition)
	return err == nil, err
}

// MeaningVectorNamesHoldKey reports whether the partition of a project still stands, attached or detached, or an index
// of it or a partition bound with the project's key: every login can read those names in pg_catalog, and the
// partition's constraints stand and go with it. It searches no other name, since a key can be a word that other tables
// have in theirs.
func (s *Store) MeaningVectorNamesHoldKey(ctx context.Context, key string) (bool, error) {
	var held bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
			and (c.relname = named.partition or starts_with(c.relname, named.partition || '_')))
		or exists (select from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'public.meaning_vectors'::regclass and strpos(pg_get_expr(c.relpartbound, c.oid), quote_literal($1::text)) > 0)
		from (select public.meaning_vectors_partition_name($1) as partition) named`, key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether a name of meaning_vectors holds the key %s: %w", key, err)
	}
	return held, nil
}
