package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func namesHoldingKey(t *testing.T, db *Store, key string) []string {
	t.Helper()
	tx := readerTx(t, db)
	readerSQL(t, tx, "set local role "+readerProbeRole(t, tx))
	rows, err := tx.Query(t.Context(), `with held(at, text) as (
			select 'relation', relname::text from pg_class
			union all select 'bound of ' || relname, pg_get_expr(relpartbound, 0) from pg_class where relispartition
			union all select 'constraint', conname::text from pg_constraint
			union all select 'definition of ' || conname, pg_get_constraintdef(oid) from pg_constraint
			union all select 'index ' || indexrelid::regclass::text, pg_get_indexdef(indexrelid) from pg_index
			union all select 'type', typname::text from pg_type
			union all select 'trigger', tgname::text from pg_trigger
			union all select 'policy ' || polname, coalesce(pg_get_expr(polqual, polrelid), '') || coalesce(pg_get_expr(polwithcheck, polrelid), '') from pg_policy
			union all select 'function', proname::text from pg_proc
			union all select 'comment', description from pg_description
			union all select 'first try of ' || index_name, table_name from public.index_build_declarations
		)
		select distinct at || ': ' || text from held where position(lower($1) in lower(text)) > 0 order by 1`, key)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return found
}

type partitionedProject struct {
	db               *Store
	key              string
	partition, notes string
	first            map[string]string
}

const vectorRowSQL = `to_jsonb(v) - 'embedding' - 'embedding_prefix' - 'item_vector'`

func seedPartitionedProject(t *testing.T, db *Store, key string, issues int) partitionedProject {
	t.Helper()
	p := partitionedProject{db: db, key: key, partition: "meaning_vectors_p_" + strings.ToLower(key), notes: "notes_" + strings.ToLower(key), first: map[string]string{}}
	execFixture(t, t.Context(), db, "make the project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice@example.test')`, key)
	execFixture(t, t.Context(), db, "make its issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'An issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, $2::integer) n`, key, issues)
	execFixture(t, t.Context(), db, "embed them", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'issue', key, 'test', 'hash', 'hash', array_fill(0.01::real, array[1536])::vector, 'test', now() from issues where project_key = $1
		on conflict (kind, id) do update set embedded_hash = excluded.embedded_hash, embedding = excluded.embedding, model = excluded.model`, key)
	execFixture(t, t.Context(), db, "make a table with the key in its name", `create table public.`+p.notes+` (id integer)`)
	rows, err := db.Pool.Query(t.Context(), `select id, (`+vectorRowSQL+`)::text from meaning_vectors v where project_key = $1`, key)
	if err != nil {
		t.Fatal(err)
	}
	var issue, row string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &row}, func() error { p.first[issue] = row; return nil }); err != nil || len(p.first) != issues {
		t.Fatalf("%d issues of %s have a vector (%v), want %d", len(p.first), key, err, issues)
	}
	return p
}

func (p partitionedProject) jobs(t *testing.T) {
	t.Helper()
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
}

const recordSwitchSQL = `with changed as (update projects set visibility = $2 where key = $1)
	insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
	values ($1, $3, $4, 'alice@example.test', now())`

func (p partitionedProject) record(t *testing.T, visibility string, revision int, state string) {
	t.Helper()
	execFixture(t, t.Context(), p.db, "record the switch", recordSwitchSQL, p.key, visibility, revision, state)
}

func (p partitionedProject) step(t *testing.T) {
	t.Helper()
	p.stepOf(t, 2)
}

func (p partitionedProject) stepOf(t *testing.T, batch int) {
	t.Helper()
	p.stepFrom(t, batch, &meaningVectorWalk{})
}

func (p partitionedProject) stepFrom(t *testing.T, batch int, walk *meaningVectorWalk) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), p.db.Pool, func(tx pgx.Tx) error {
		_, err := dropMeaningVectorPartitionStep(t.Context(), tx, p.key, batch, walk)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (p partitionedProject) attached(t *testing.T) bool {
	t.Helper()
	return repairCount(t, p.db, `select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass and inhrelid = to_regclass($1)`, "public."+p.partition) == 1
}

func (p partitionedProject) attach(t *testing.T) {
	t.Helper()
	p.jobs(t)
	p.repair(t)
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
	found := namesHoldingKey(t, p.db, p.key)
	names := slices.DeleteFunc(slices.Clone(found), func(name string) bool { return strings.Contains(name, p.notes) })
	if len(names) == len(found) {
		t.Errorf("%s: the read login does not find the key in the name of %s", stage, p.notes)
	}
	if held := len(names) != 0; held != want {
		t.Errorf("%s: beside %s, the read login finds the key in %q, want it found = %t", stage, p.notes, names, want)
	}
	if answered, err := p.db.MeaningVectorNamesHoldKey(t.Context(), p.key); err != nil || answered != want {
		t.Errorf("%s: MeaningVectorNamesHoldKey = %t (%v), want %t", stage, answered, err, want)
	}
}

func (p partitionedProject) writeMeanwhile(t *testing.T) (embedded, deleted string) {
	t.Helper()
	if err := p.db.Pool.QueryRow(t.Context(), `select min(id), max(id) from public.`+p.partition).Scan(&embedded, &deleted); err != nil || embedded == deleted {
		t.Fatalf("the detached partition holds the rows %q to %q (%v), want two", embedded, deleted, err)
	}
	execFixture(t, t.Context(), p.db, "write a vector meanwhile", `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = $1`, embedded)
	execFixture(t, t.Context(), p.db, "delete a source meanwhile", `delete from embeddings where kind = 'issue' and id = $1`, deleted)
	p.repair(t)
	return embedded, deleted
}

func (p partitionedProject) endMove(t *testing.T, embedded string) {
	t.Helper()
	p.jobs(t)
	if vectors := repairCount(t, p.db, `select count(*) from meaning_vectors where id = $1 and embedding = array_fill(0.02::real, array[1536])::halfvec(1536)`, embedded); vectors != 1 {
		t.Errorf("before the repairs that the move queues, it leaves %d new vectors of %s, want 1", vectors, embedded)
	}
	p.repair(t)
}

func (p partitionedProject) requireVectors(t *testing.T, stage, table, embedded, deleted string) {
	t.Helper()
	rows, err := p.db.Pool.Query(t.Context(), `select i.key, coalesce(string_agg(v.tableoid::regclass::text || ' ' ||
			case v.embedding when array_fill(0.01::real, array[1536])::halfvec(1536) then 'first' when array_fill(0.02::real, array[1536])::halfvec(1536) then 'new' else 'other' end ||
			case when v.item_vector = v.embedding then ' ' else ' and another item_vector ' end || (`+vectorRowSQL+`)::text, ', '), 'none')
		from issues i left join meaning_vectors v on v.kind = 'issue' and v.id = i.key where i.project_key = $1 group by i.key`, p.key)
	if err != nil {
		t.Fatal(err)
	}
	var issue, held string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &held}, func() error {
		want := table + " first " + p.first[issue]
		switch issue {
		case embedded:
			want = table + " new " + p.first[issue]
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

//nolint:paralleltest // it replaces the process-wide logger to read what the job says of each project.
func TestThePartitionOfOneHiddenProjectHoldsUpNoOther(t *testing.T) {
	const inDefault = "meaning_vectors_default"
	db := openLabelTestStore(t)
	again, busy, free := seedPartitionedProject(t, db, "MVAGAIN", 3), seedPartitionedProject(t, db, "MVBUSY", 3), seedPartitionedProject(t, db, "MVFREE", 3)
	free.jobs(t)
	for _, hidden := range []partitionedProject{again, busy, free} {
		hidden.record(t, "public", 1, "preparing")
	}
	added := seedPartitionedProject(t, db, "MVNEW", 2)
	execFixture(t, t.Context(), db, "cancel the preparation during the move", `create function public.cancel_preparation() returns trigger language plpgsql as $$ begin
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
	readerSQL(t, holder, `lock table public.`+busy.partition+` in access share mode`)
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

// MeaningVectorNamesHoldKey reports whether the partition of a project still stands, attached or detached, or an index
// of it, a partition bound with the project's key or the first try of a graph of it in index_build_declarations: every login
// can read those names in pg_catalog and the read login that table, and the partition's constraints stand and go with it.
// It searches no other name, since a key can be a word that other tables have in theirs.
func (s *Store) MeaningVectorNamesHoldKey(ctx context.Context, key string) (bool, error) {
	var held bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
			and (c.relname = named.partition or starts_with(c.relname, named.partition || '_')))
		or exists (select from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'public.meaning_vectors'::regclass and strpos(pg_get_expr(c.relpartbound, 0), quote_literal($1::text)) > 0)
		or exists (select from public.index_build_declarations d where d.schema = 'public' and d.table_name = named.partition)
		from (select public.meaning_vectors_partition_name($1) as partition) named`, key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether a name of meaning_vectors holds the key %s: %w", key, err)
	}
	return held, nil
}
