package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const meaningVectorsPartitionAttachLockKey int64 = 0x4d56454350415254

const meaningVectorProjectHasPartition = `exists (
		  select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		   join pg_namespace n on n.oid=c.relnamespace
		  where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public'
		    and c.relname=public.meaning_vectors_partition_name(p.key))`

const meaningVectorUncheckedSuffix = "_unchecked"

// MeaningPartitionOwedSQL is the condition under which the project p still waits for its partition of meaning_vectors.
const MeaningPartitionOwedSQL = `(not ` + meaningVectorProjectHasPartition + `
	or to_regclass('public.' || public.meaning_vectors_partition_name(p.key) || '` + meaningVectorUncheckedSuffix + `') is not null) and not ` + HiddenProjectSQL

const (
	meaningVectorMoveSlice = 5 * time.Second
	meaningVectorGiveWay   = time.Second
)

// EnsureMeaningVectorPartitions first takes away the partition of each project that is private or whose privacy
// preparation stands, since every database login can read the names, bounds and constraints of all tables and those of
// a partition hold its project's key. Then it gives each other project a partition of meaning_vectors. While the vectors
// of a project move, in either direction, a reader of meaning_vectors finds only those that stand in one of its
// partitions at that moment.
//
// Before all that it closes each partition of every partitioned table that a server of the release before made
// (protectPartitions), so that a partition is closed when it leaves its table.
//
// meaningVectorReturn is the way back of a project's vectors into its partition.
// On the way back look for the project's vectors in the default partition with a range of
// project_key, not with project_key = $1, and order by project_key, kind, id, which only the
// primary key can answer in order. The table's statistics are from before the batches and promise
// many vectors, so with = the planner can take the index on (kind, id), or no index, and read the
// vectors of every other project before it finds the few that are left, while writers wait for the
// step's locks.
//
// A batch on the way back runs with PlanByKey. It starts behind the
// last vector of the batch before, by a row comparison that begins with project_key. The planner
// estimates that comparison by project_key alone, so its choice hangs on the sizes of the other
// projects: in a small partition it collected and sorted all vectors of the project for each batch.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	if err := s.protectPartitions(ctx); err != nil {
		return err
	}
	if err := (&meaningVectorPass{store: s, batch: meaningVectorMoveBatch, slice: meaningVectorMoveSlice}).run(ctx); err != nil {
		return err
	}
	return s.setMeaningVectorVacuums(ctx)
}

// meaningVectorVacuum is how PostgreSQL's own vacuum treats each partition (README.md, "Meaning
// vectors"). meaningVectorPartitionsWithoutVacuum looks for the same two values.
const meaningVectorVacuum = `vacuum_index_cleanup = on, autovacuum_vacuum_scale_factor = 0.05`

const meaningVectorPartitionsWithoutVacuum = `select c.relname
	from pg_inherits i join pg_class c on c.oid = i.inhrelid
	where i.inhparent = 'public.meaning_vectors'::regclass
	  and not coalesce(c.reloptions, '{}') @> array['vacuum_index_cleanup=on', 'autovacuum_vacuum_scale_factor=0.05']
	order by c.relname`

func (s *Store) setMeaningVectorVacuums(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, meaningVectorPartitionsWithoutVacuum)
	if err != nil {
		return fmt.Errorf("list the meaning vector partitions without their vacuum settings: %w", err)
	}
	partitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the meaning vector partitions without their vacuum settings: %w", err)
	}
	for _, partition := range partitions {
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, meaningVectorLockWait); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `alter table `+pgx.Identifier{"public", partition}.Sanitize()+` set (`+meaningVectorVacuum+`)`)
			return err
		})
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return ctx.Err()
		case ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
			slog.Info("dispatch: setting a meaning vector partition's vacuum timed out, and the next pass tries again", "partition", partition, "error", err)
		default:
			slog.Error("dispatch: setting a meaning vector partition's vacuum failed", "partition", partition, "error", err)
		}
	}
	return nil
}

type meaningVectorPass struct {
	store   *Store
	batch   int
	slice   time.Duration
	stopped map[string]bool
	outs    map[string]*meaningVectorWalk
	returns map[string]*meaningVectorReturn
}

func (pass *meaningVectorPass) run(ctx context.Context) error {
	ctx = WithBackgroundPass(ctx)
	for {
		out, err := pass.dropHidden(ctx)
		if err != nil {
			return err
		}
		if back, err := pass.attachMissing(ctx); err != nil || !out && !back {
			return err
		}
	}
}

func (pass *meaningVectorPass) stop(key string) {
	if pass.stopped == nil {
		pass.stopped = map[string]bool{}
	}
	pass.stopped[key] = true
}

func (pass *meaningVectorPass) dropHidden(ctx context.Context) (unfinished bool, err error) {
	rows, err := pass.store.Pool.Query(ctx, `select p.key from public.projects p where `+MeaningPartitionMustGoSQL+` order by p.key`)
	if err != nil {
		return false, fmt.Errorf("list the meaning vector partitions of hidden projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list the meaning vector partitions of hidden projects: %w", err)
	}
	outs := map[string]*meaningVectorWalk{}
	for _, key := range keys {
		if pass.stopped[key] {
			continue
		}
		walk := pass.outs[key]
		if walk == nil {
			walk = &meaningVectorWalk{}
		}
		outs[key] = walk
		dropped, err := pass.store.dropMeaningVectorPartition(ctx, key, pass.batch, walk, time.Now().Add(pass.slice))
		if err := ctx.Err(); err != nil {
			return false, err
		}
		switch {
		case err == nil:
			unfinished = unfinished || !dropped
		case errors.Is(err, errProjectNotHidden):
			slog.Info("dispatch: meaning vector partition removal ended; the project gets its partition back", "project", key)
		case errors.Is(err, errMeaningVectorPartitionsBusy):
			pass.stop(key)
			slog.Info("dispatch: meaning vector partition removal stopped; a later pass goes on from there", "project", key, "error", err)
		default:
			pass.stop(key)
			slog.Error("dispatch: meaning vector partition removal failed", "project", key, "error", err)
		}
	}
	pass.outs = outs
	return unfinished, nil
}

func (pass *meaningVectorPass) attachMissing(ctx context.Context) (unfinished bool, err error) {
	rows, err := pass.store.Pool.Query(ctx, `select p.key, `+meaningVectorPartitionStands+`, `+meaningVectorProjectHasPartition+`
		from public.projects p where `+MeaningPartitionOwedSQL+` order by p.key`)
	if err != nil {
		return false, fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	type project struct {
		Key              string
		Stands, Attached bool
	}
	missing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[project])
	if err != nil {
		return false, fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	returns := map[string]*meaningVectorReturn{}
	for _, p := range missing {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if pass.stopped[p.Key] {
			continue
		}
		back := pass.returns[p.Key]
		switch {
		case p.Attached:
			back = &meaningVectorReturn{key: p.Key, step: checkMeaningVectors}
		case !p.Stands:
			back = &meaningVectorReturn{key: p.Key, step: attachMeaningVectors}
		case back == nil || back.step != fillMeaningVectors:
			back = &meaningVectorReturn{key: p.Key, step: fillMeaningVectors}
		}
		returns[p.Key] = back
		done, err := back.run(ctx, pass.store, pass.batch, time.Now().Add(pass.slice))
		if err := ctx.Err(); err != nil {
			return false, err
		}
		switch {
		case err == nil:
			unfinished = unfinished || !done
		case errors.Is(err, errMeaningVectorPartitionsBusy), errors.Is(err, errMeaningVectorProjectBusy):
			pass.stop(p.Key)
			slog.Info("dispatch: meaning vector partition attach stopped; a later pass goes on from there", "project", p.Key, "error", err)
		default:
			pass.stop(p.Key)
			slog.Error("dispatch: meaning vector partition attach failed", "project", p.Key, "error", err)
		}
	}
	pass.returns = returns
	return unfinished, ctx.Err()
}

type meaningVectorReturnStep int

const (
	attachMeaningVectors meaningVectorReturnStep = iota
	fillMeaningVectors
	checkMeaningVectors
	endMeaningVectors
	listMeaningVectorsAgain
)

type meaningVectorReturn struct {
	key  string
	step meaningVectorReturnStep
	walk meaningVectorWalk
}

func (back *meaningVectorReturn) run(ctx context.Context, s *Store, batch int, until time.Time) (done bool, err error) {
	for {
		if back.step == attachMeaningVectors {
			back.step, err = s.attachMeaningVectorPartition(ctx, back.key, batch)
		} else {
			err = s.meaningVectorStep(ctx, func(tx pgx.Tx) (err error) {
				switch back.step {
				case fillMeaningVectors:
					err = back.fill(ctx, tx, batch)
				case checkMeaningVectors:
					back.step, err = checkMeaningVectorPartitionStep(ctx, tx, back.key, batch)
				}
				return err
			})
		}
		if err != nil {
			return false, err
		}
		switch {
		case back.step == endMeaningVectors:
			return true, nil
		case back.step == listMeaningVectorsAgain, back.step != attachMeaningVectors && !time.Now().Before(until):
			return false, nil
		}
	}
}

func (s *Store) attachMeaningVectorPartition(ctx context.Context, key string, batch int) (next meaningVectorReturnStep, err error) {
	var more bool
	if err := s.meaningVectorStep(ctx, func(tx pgx.Tx) (err error) {
		next, more, err = prepareMeaningVectorAttach(ctx, tx, key, batch)
		return err
	}); err != nil || next != attachMeaningVectors {
		return next, err
	}
	err = s.Pool.InBackground(ctx, BackgroundStep{
		Name: "meaning-vector-attach", Subject: key, GiveWay: meaningVectorGiveWay, Wait: meaningVectorMoveSlice, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return LockOwner(ctx, tx, ProjectOwner(key))
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			next, err = attachMeaningVectorPartitionInTx(ctx, tx, key, batch, more)
			return err
		},
	})
	switch {
	case errors.Is(err, ErrStepWaited):
		return attachMeaningVectors, errMeaningVectorProjectBusy
	case ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return attachMeaningVectors, errMeaningVectorPartitionsBusy
	}
	return next, err
}

func prepareMeaningVectorAttach(ctx context.Context, tx pgx.Tx, key string, batch int) (next meaningVectorReturnStep, more bool, err error) {
	part, err := readMeaningVectorPartition(ctx, tx, key)
	if err != nil {
		return attachMeaningVectors, false, err
	}
	if part.attached {
		return listMeaningVectorsAgain, false, nil
	}
	if err := endMeaningVectorVacuum(ctx, tx, part); err != nil {
		return attachMeaningVectors, false, err
	}
	more, err = moreMeaningVectorsWait(ctx, tx, key, batch)
	return attachMeaningVectors, more, err
}

func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key string, batch int, more bool) (next meaningVectorReturnStep, err error) {
	if _, err := tx.Exec(ctx, meaningVectorLockWait); err != nil {
		return attachMeaningVectors, err
	}
	part, err := readMeaningVectorPartition(ctx, tx, key)
	if err != nil {
		return attachMeaningVectors, err
	}
	if part.hidden || part.attached {
		return listMeaningVectorsAgain, nil
	}
	if err := lockMeaningVectorTables(ctx, tx, part); err != nil {
		return attachMeaningVectors, err
	}
	if part, err = lockMeaningVectorPartition(ctx, tx, key); err != nil {
		return attachMeaningVectors, err
	}
	if part.hidden || part.attached {
		return listMeaningVectorsAgain, nil
	}
	var literal string
	if err := tx.QueryRow(ctx, `select quote_literal($1::text)`, key).Scan(&literal); err != nil {
		return attachMeaningVectors, err
	}
	if !part.stands {
		constraint := pgx.Identifier{part.table + "_project_check"}.Sanitize()
		if _, err := tx.Exec(ctx, `create table `+part.sql()+` (like public.meaning_vectors including all) with (`+meaningVectorVacuum+`)`); err != nil {
			return attachMeaningVectors, err
		}
		if _, err := tx.Exec(ctx, `alter table `+part.sql()+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
			return attachMeaningVectors, err
		}
	}
	if err := protectPartition(ctx, tx, "meaning_vectors", part.table); err != nil {
		return attachMeaningVectors, err
	}
	if more {
		return fillMeaningVectors, nil
	}
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		return attachMeaningVectors, err
	}
	var left int
	if err := tx.QueryRow(ctx, `with waiting as materialized (
			select ctid as at from public.meaning_vectors_default where project_key >= $1 and project_key <= $1 order by project_key, kind, id limit $2 + 1
		), moved as (
			delete from public.meaning_vectors_default where ctid = any(array(select at from waiting where (select count(*) from waiting) <= $2))
			returning project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat
		), copied as (
			insert into `+part.sql()+` (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat)
			select * from moved `+meaningVectorNewerWins+` returning kind, id
		), queued as (
			insert into public.meaning_vectors_owner_repairs (kind, owner_id)
			select distinct v.kind, `+meaningVectorRepairOwner+` from copied v
		)
		select count(*) from waiting`, key, batch).Scan(&left); err != nil {
		return attachMeaningVectors, err
	}
	if left > batch {
		return fillMeaningVectors, nil
	}
	next = endMeaningVectors
	if part.stands {
		next = checkMeaningVectors
		if _, err := tx.Exec(ctx, `drop table if exists `+part.uncheckedSQL()); err != nil {
			return attachMeaningVectors, err
		}
		if _, err := tx.Exec(ctx, `create table `+part.uncheckedSQL()+` as select ''::text as kind, ''::text as id`); err != nil {
			return attachMeaningVectors, err
		}
		if _, err := tx.Exec(ctx, `alter table `+part.uncheckedSQL()+` enable row level security; `+closedToRequestsPolicy.createSQL(part.uncheckedSQL())); err != nil {
			return attachMeaningVectors, err
		}
	}
	_, err = tx.Exec(ctx, `alter table public.meaning_vectors attach partition `+part.sql()+` for values in (`+literal+`)`)
	return next, err
}

func moreMeaningVectorsWait(ctx context.Context, tx pgx.Tx, key string, batch int) (more bool, err error) {
	err = tx.QueryRow(ctx, `select count(*) > $2 from (
		select from public.meaning_vectors_default where project_key >= $1 and project_key <= $1 order by project_key, kind, id limit $2 + 1) waiting`, key, batch).Scan(&more)
	return more, err
}

const meaningVectorNewerWins = `on conflict (project_key, kind, id) do update
	set owner_id = excluded.owner_id, author_kind = excluded.author_kind, model = excluded.model, embedding = excluded.embedding,
		text_repeat = excluded.text_repeat`

func (back *meaningVectorReturn) fill(ctx context.Context, tx pgx.Tx, batch int) error {
	part, err := heldMeaningVectorPartition(ctx, tx, back.key, func(part meaningVectorPartition) bool { return part.graph })
	if err != nil {
		return err
	}
	if part.hidden || part.attached || !part.stands {
		back.step = listMeaningVectorsAgain
		return nil
	}
	if part.graph {
		waiting, err := moreMeaningVectorsWait(ctx, tx, back.key, 0)
		if err != nil {
			return err
		}
		if waiting {
			if err := dropMeaningVectorGraphs(ctx, tx, part); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, PlanByKey); err != nil {
		return err
	}
	var picked int
	if err := tx.QueryRow(ctx, `with picked as materialized (
			select ctid as at, kind, id from public.meaning_vectors_default where (project_key, kind, id) > ($1, $2, $3) and project_key <= $1
			order by project_key, kind, id limit $4 for update skip locked
		), moved as (
			delete from public.meaning_vectors_default where ctid = any(array(select at from picked))
			returning project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat
		), copied as (
			insert into `+part.sql()+` (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat)
			select * from moved `+meaningVectorNewerWins+`
		)
		select count(*), coalesce(max(kind), ''), coalesce(max(id) filter (where kind = (select max(kind) from picked)), '') from picked`,
		back.key, back.walk.kind, back.walk.id, batch).Scan(&picked, &back.walk.kind, &back.walk.id); err != nil {
		return err
	}
	if picked != 0 {
		back.walk.moved = true
		return nil
	}
	more, err := moreMeaningVectorsWait(ctx, tx, back.key, batch)
	if err != nil {
		return err
	}
	through, err := back.walk.end(more)
	if through {
		back.step = attachMeaningVectors
	}
	return err
}

func checkMeaningVectorPartitionStep(ctx context.Context, tx pgx.Tx, key string, batch int) (next meaningVectorReturnStep, err error) {
	part, err := lockMeaningVectorPartition(ctx, tx, key)
	if err != nil {
		return checkMeaningVectors, err
	}
	if part.hidden || !part.attached || !part.unchecked {
		return listMeaningVectorsAgain, nil
	}
	var walk meaningVectorWalk
	if err := tx.QueryRow(ctx, `select kind, id from `+part.uncheckedSQL()).Scan(&walk.kind, &walk.id); err != nil {
		return checkMeaningVectors, err
	}
	rows, picked, err := walk.pick(ctx, tx, part, batch)
	if err != nil {
		return checkMeaningVectors, err
	}
	if picked == 0 {
		_, err := tx.Exec(ctx, `drop table `+part.uncheckedSQL())
		return endMeaningVectors, err
	}
	_, held, err := tryMeaningVectorOwners(ctx, tx, part, rows)
	if err != nil {
		return checkMeaningVectors, err
	}
	if err := queueMeaningVectorRepairs(ctx, tx, part, rows, held); err != nil {
		return checkMeaningVectors, err
	}
	_, err = tx.Exec(ctx, `update `+part.uncheckedSQL()+` set kind = $1, id = $2`, walk.kind, walk.id)
	return checkMeaningVectors, err
}

const meaningVectorAsItsOwner = `exists (select from public.meaning_vectors_owner(v.kind, v.id) o
			where (o.project_key, o.owner_id, o.author_kind) is not distinct from (v.project_key, v.owner_id, v.author_kind))`

func queueMeaningVectorRepairs(ctx context.Context, tx pgx.Tx, part meaningVectorPartition, rows, held string) error {
	if _, err := tx.Exec(ctx, `insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct v.kind, `+meaningVectorRepairOwner+`
		from `+part.sql()+` v where v.ctid = any($1::text::tid[]) and (v.ctid = any($2::text::tid[]) or not (`+meaningVectorHasSource+` and `+meaningVectorAsItsOwner+`))`, rows, held); err != nil {
		return fmt.Errorf("queue the repairs of the vectors' owners: %w", err)
	}
	return nil
}
