package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// namesHoldingKey reads as the read login every name, bound, expression and comment of pg_catalog that holds key.
func namesHoldingKey(t *testing.T, db *Store, key string) []string {
	t.Helper()
	var found []string
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		readerExec(t, tx, `do $role$ begin
				if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin nobypassrls; end if;
			end $role$;
			grant dispatch_reader to current_user with set true, inherit false;
			set local role dispatch_reader`)
		rows, err := tx.Query(t.Context(), `with held(at, text) as (
				select 'relation', relname::text from pg_class
				union all select 'bound of ' || relname, pg_get_expr(relpartbound, oid) from pg_class where relispartition
				union all select 'constraint', conname::text from pg_constraint
				union all select 'definition of ' || conname, pg_get_constraintdef(oid) from pg_constraint
				union all select 'index ' || indexrelid::regclass::text, pg_get_indexdef(indexrelid) from pg_index
				union all select 'type', typname::text from pg_type
				union all select 'trigger', tgname::text from pg_trigger
				union all select 'policy ' || polname, coalesce(pg_get_expr(polqual, polrelid), '') || coalesce(pg_get_expr(polwithcheck, polrelid), '') from pg_policy
				union all select 'function', proname::text from pg_proc
				union all select 'comment', description from pg_description
			)
			select distinct at || ': ' || text from held where position(lower($1) in lower(text)) > 0 order by 1`, key)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

// partitionedProject is a project whose issues have vectors, and whose key the name of an unrelated table holds too.
type partitionedProject struct {
	db               *Store
	key              string
	partition, notes string
}

func seedPartitionedProject(t *testing.T, db *Store, key string, issues int) partitionedProject {
	t.Helper()
	p := partitionedProject{db: db, key: key, partition: "meaning_vectors_p_" + strings.ToLower(key), notes: "notes_" + strings.ToLower(key)}
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice@example.test')`, key)
	changeRow(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'An issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, $2::integer) n`, key, issues)
	changeRow(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		select 'issue', key, 'test', 'hash', array_fill(0.01::real, array[1536])::vector, 'test', now() from issues where project_key = $1
		on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model`, key)
	changeRow(t, db, `create table public.`+p.notes+` (id integer)`)
	return p
}

func (p partitionedProject) jobs(t *testing.T) {
	t.Helper()
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.BuildMeaningVectorIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (p partitionedProject) prepare(t *testing.T, revision int, state string) {
	t.Helper()
	changeRow(t, p.db, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, $2, $3, 'alice@example.test', now())`, p.key, revision, state)
}

// step detaches the partition, or moves two of its rows.
func (p partitionedProject) step(t *testing.T) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), p.db.Pool, func(tx pgx.Tx) error {
		_, err := dropMeaningVectorPartitionStep(t.Context(), tx, p.key, 2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (p partitionedProject) repair(t *testing.T) {
	t.Helper()
	testwait.Until(t, "every queued repair of a moved vector's owner to end", func() (int, bool) {
		if _, err := RepairMeaningVectorOwners(t.Context(), p.db.Pool, 1000); err != nil {
			t.Fatal(err)
		}
		left := repairCount(t, p.db, `select count(*) from meaning_vectors_owner_repairs`)
		return left, left == 0
	})
}

func (p partitionedProject) holdsKey(t *testing.T, stage string, want bool) {
	t.Helper()
	names := slices.DeleteFunc(namesHoldingKey(t, p.db, p.key), func(name string) bool { return strings.Contains(name, p.notes) })
	if held := len(names) != 0; held != want {
		t.Errorf("%s: beside %s, the read login finds the key in %q, want it found = %t", stage, p.notes, names, want)
	}
	if answered, err := p.db.MeaningVectorNamesHoldKey(t.Context(), p.key); err != nil || answered != want {
		t.Errorf("%s: MeaningVectorNamesHoldKey = %t (%v), want %t", stage, answered, err, want)
	}
}

// writeMeanwhile embeds one issue again and deletes the embedding of another, both still in the detached partition.
func (p partitionedProject) writeMeanwhile(t *testing.T) (embedded, deleted string) {
	t.Helper()
	if err := p.db.Pool.QueryRow(t.Context(), `select min(id), max(id) from public.`+p.partition).Scan(&embedded, &deleted); err != nil || embedded == deleted {
		t.Fatalf("the detached partition holds the rows %q to %q (%v), want two", embedded, deleted, err)
	}
	changeRow(t, p.db, `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = $1`, embedded)
	changeRow(t, p.db, `delete from embeddings where kind = 'issue' and id = $1`, deleted)
	return embedded, deleted
}

func (p partitionedProject) requireVectors(t *testing.T, stage, table, embedded, deleted string) {
	t.Helper()
	rows, err := p.db.Pool.Query(t.Context(), `select i.key, coalesce(string_agg(v.tableoid::regclass::text || ' ' || round((v.embedding::vector::real[])[1]::numeric, 2), ', '), 'none')
		from issues i left join meaning_vectors v on v.kind = 'issue' and v.id = i.key where i.project_key = $1 group by i.key`, p.key)
	if err != nil {
		t.Fatal(err)
	}
	var issue, held string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &held}, func() error {
		want := table + " 0.01"
		switch issue {
		case embedded:
			want = table + " 0.02"
		case deleted:
			want = "none"
		}
		if held != want {
			t.Errorf("%s: the vectors of %s are %s, want %s", stage, issue, held, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNoNameHoldsTheKeyOfAPrivateProject(t *testing.T) {
	t.Parallel()
	const inDefault = "meaning_vectors_default"
	db := openLabelTestStore(t)
	ctx := t.Context()
	changeRow(t, db, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)

	moved := seedPartitionedProject(t, db, "MVSECRET", 4)
	moved.jobs(t)
	moved.requireVectors(t, "before the move", moved.partition, "", "")
	moved.holdsKey(t, "before the move", true)
	if err := db.DropMeaningVectorPartition(ctx, moved.key); !errors.Is(err, ErrProjectKeyNamed) {
		t.Errorf("the partition of a public project was dropped: %v", err)
	}
	moved.prepare(t, 1, "preparing")
	moved.step(t)
	embedded, deleted := moved.writeMeanwhile(t)
	moved.holdsKey(t, "with the partition detached", true)
	if err := db.DropMeaningVectorPartition(ctx, moved.key); err != nil {
		t.Fatal(err)
	}
	moved.repair(t)
	moved.requireVectors(t, "after the move", inDefault, embedded, deleted)
	moved.holdsKey(t, "after the move", false)
	moved.jobs(t)
	moved.holdsKey(t, "after the job", false)
	changeRow(t, db, `update projects set visibility = 'private' where key = $1`, moved.key)
	moved.prepare(t, 2, "committed")
	moved.jobs(t)
	moved.holdsKey(t, "after the job of a private project", false)
	moved.requireVectors(t, "after the job of a private project", inDefault, embedded, deleted)
	if err := db.DropMeaningVectorPartition(ctx, moved.key); err != nil {
		t.Errorf("a second drop: %v", err)
	}
	if settled, err := db.MeaningVectorWorkSettled(ctx); err != nil || !settled {
		t.Errorf("settled = %t (%v) with a private project that has no partition, want true", settled, err)
	}
	var warned int64
	if err := db.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(new(bool), new(bool), &warned); err != nil || warned != 0 {
		t.Errorf("the index job counts %d misplaced rows in the default partition (%v), want 0", warned, err)
	}

	listed := seedPartitionedProject(t, db, "MVLISTED", 2)
	listed.prepare(t, 1, "preparing")
	if err := db.attachMeaningVectorPartition(ctx, listed.key, listed.partition); err != nil {
		t.Fatal(err)
	}
	listed.jobs(t)
	listed.holdsKey(t, "listed by the job before the preparation", false)
	listed.requireVectors(t, "listed by the job before the preparation", inDefault, "", "")

	cancelled := seedPartitionedProject(t, db, "MVCANCEL", 6)
	cancelled.jobs(t)
	cancelled.prepare(t, 1, "preparing")
	cancelled.step(t)
	cancelled.step(t)
	embedded, deleted = cancelled.writeMeanwhile(t)
	cancelled.prepare(t, 2, "cancelled")
	cancelled.jobs(t)
	cancelled.repair(t)
	cancelled.requireVectors(t, "cancelled during the move", cancelled.partition, embedded, deleted)
	cancelled.holdsKey(t, "cancelled during the move", true)
}

func TestThePartitionJobTakesAwayThePartitionOfAHiddenProject(t *testing.T) {
	t.Parallel()
	const inDefault = "meaning_vectors_default"
	db := openLabelTestStore(t)
	changeRow(t, db, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	settled := func(stage string, want bool) {
		t.Helper()
		if got, err := db.MeaningVectorWorkSettled(t.Context()); err != nil || got != want {
			t.Errorf("%s: settled = %t (%v), want %t", stage, got, err, want)
		}
	}

	halfway := seedPartitionedProject(t, db, "MVHALF", 6)
	halfway.jobs(t)
	halfway.prepare(t, 1, "preparing")
	halfway.step(t)
	halfway.step(t)
	embedded, deleted := halfway.writeMeanwhile(t)
	settled("with a move stopped halfway", false)
	if err := db.attachMissingMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	halfway.holdsKey(t, "control: after a job that only makes partitions", true)
	halfway.jobs(t)
	halfway.holdsKey(t, "after the job that ends the move", false)
	settled("after the job that ends the move", true)
	halfway.repair(t)
	halfway.requireVectors(t, "after the job that ends the move", inDefault, embedded, deleted)

	whole := seedPartitionedProject(t, db, "MVWHOLE", 3)
	whole.jobs(t)
	changeRow(t, db, `update projects set visibility = 'private' where key = $1`, whole.key)
	settled("with a private project whose move nobody began", false)
	whole.jobs(t)
	whole.holdsKey(t, "after the job that makes the whole move", false)
	whole.requireVectors(t, "after the job that makes the whole move", inDefault, "", "")
	changeRow(t, db, `update projects set visibility = 'public' where key = $1`, whole.key)
	whole.jobs(t)
	whole.holdsKey(t, "public again", true)
	whole.requireVectors(t, "public again", whole.partition, "", "")
}

//nolint:paralleltest // it replaces the process-wide logger to read what the job says of each project.
func TestThePartitionOfOneHiddenProjectHoldsUpNoOther(t *testing.T) {
	const inDefault = "meaning_vectors_default"
	db := openLabelTestStore(t)
	again, busy, free := seedPartitionedProject(t, db, "MVAGAIN", 3), seedPartitionedProject(t, db, "MVBUSY", 3), seedPartitionedProject(t, db, "MVFREE", 3)
	free.jobs(t)
	for _, hidden := range []partitionedProject{again, busy, free} {
		hidden.prepare(t, 1, "preparing")
	}
	added := seedPartitionedProject(t, db, "MVNEW", 2)
	changeRow(t, db, `create function public.cancel_preparation() returns trigger language plpgsql as $$ begin
			insert into public.project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values (new.project_key, 2, 'cancelled', 'alice@example.test', now()) on conflict do nothing;
			return null;
		end $$;
		create trigger cancel_preparation after insert on public.meaning_vectors_default
			for each row when (new.project_key = 'MVAGAIN') execute function public.cancel_preparation()`)
	holder, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	readerExec(t, holder, `lock table public.`+busy.partition+` in access share mode`)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	free.jobs(t)
	assertMeaningVectorPartitionLog(t, logs.String(), busy.key, "INFO")
	busy.holdsKey(t, "with the partition held by another transaction", true)
	free.holdsKey(t, "beside a busy partition", false)
	free.requireVectors(t, "beside a busy partition", inDefault, "", "")
	added.requireVectors(t, "a new project beside a busy partition", added.partition, "", "")

	assertMeaningVectorPartitionLog(t, logs.String(), again.key, "INFO")
	again.holdsKey(t, "public again during its move", true)
	again.requireVectors(t, "public again during its move", again.partition, "", "")

	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	busy.jobs(t)
	busy.holdsKey(t, "after the job that comes next", false)
	busy.requireVectors(t, "after the job that comes next", inDefault, "", "")
}
