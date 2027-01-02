//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/meaningwork"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (p partitionedProject) settled(t *testing.T, stage string, want bool) {
	t.Helper()
	if got, err := meaningwork.Settled(t.Context(), p.db.Pool, meaningwork.Conditions{
		PartitionOwed: MeaningPartitionOwedSQL, PartitionMustGo: MeaningPartitionMustGoSQL, AwaitsGraph: MeaningPartitionAwaitsGraphSQL,
	}); err != nil || got != want {
		t.Errorf("%s: settled = %t (%v), want %t", stage, got, err, want)
	}
}

func TestNoNameHoldsTheKeyOfAPrivateProject(t *testing.T) {
	t.Parallel()
	const inDefault = "meaning_vectors_default"
	db := openLabelTestStore(t)
	ctx := t.Context()
	execFixture(t, t.Context(), db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)

	t.Run("made private under a preparation", func(t *testing.T) {
		p := seedPartitionedProject(t, db, "MVSECRET", 4)
		p.attach(t)
		p.requireVectors(t, "before the move", p.partition, "", "")
		p.holdsKey(t, "before the move", true)
		if _, err := db.dropMeaningVectorPartition(ctx, p.key, meaningVectorMoveBatch, &meaningVectorWalk{}, time.Now().Add(time.Hour)); !errors.Is(err, errProjectNotHidden) {
			t.Errorf("the partition of a public project was dropped: %v", err)
		}
		p.record(t, "private", 1, "preparing")
		p.step(t)
		embedded, deleted := p.writeMeanwhile(t)
		p.holdsKey(t, "with the partition detached", true)
		p.endMove(t, embedded)
		p.holdsKey(t, "after the job", false)
		p.requireVectors(t, "after the job", inDefault, embedded, deleted)
		p.jobs(t)
		p.holdsKey(t, "after the second job", false)
		p.requireVectors(t, "after the second job", inDefault, embedded, deleted)
		p.record(t, "private", 2, "committed")
		p.jobs(t)
		p.holdsKey(t, "after the job that comes when the preparation has ended", false)
		p.requireVectors(t, "after the job that comes when the preparation has ended", inDefault, embedded, deleted)
		if _, err := db.dropMeaningVectorPartition(ctx, p.key, meaningVectorMoveBatch, &meaningVectorWalk{}, time.Now().Add(time.Hour)); err != nil {
			t.Errorf("a second drop: %v", err)
		}
		p.settled(t, "with a private project that has no partition", true)
		var warned int64
		if err := db.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(new(bool), new(bool), &warned); err != nil || warned != 0 {
			t.Errorf("the index job counts %d misplaced rows in the default partition (%v), want 0", warned, err)
		}
	})

	t.Run("private without a preparation, and the move stopped halfway", func(t *testing.T) {
		p := seedPartitionedProject(t, db, "MVRESTORED", 6)
		p.attach(t)
		execFixture(t, t.Context(), db, "make the project private", `update projects set visibility = 'private' where key = $1`, p.key)
		p.step(t)
		p.step(t)
		embedded, deleted := p.writeMeanwhile(t)
		p.holdsKey(t, "with the move stopped halfway", true)
		p.settled(t, "with the move stopped halfway", false)
		if _, err := (&meaningVectorPass{store: db, batch: meaningVectorMoveBatch}).attachMissing(ctx); err != nil {
			t.Fatal(err)
		}
		p.holdsKey(t, "control: after a job that only makes partitions", true)
		p.endMove(t, embedded)
		p.holdsKey(t, "after the job that ends the move", false)
		p.requireVectors(t, "after the job that ends the move", inDefault, embedded, deleted)
		p.settled(t, "after the job that ends the move", true)
	})

	t.Run("made private after the job has listed it", func(t *testing.T) {
		earlier, p := seedPartitionedProject(t, db, "MVEARLIER", 1), seedPartitionedProject(t, db, "MVLISTED", 2)
		execFixture(t, t.Context(), db, "hide the listed project during the pass", `create function public.hide_listed() returns trigger language plpgsql as $$ begin
				update public.projects set visibility = 'private' where key = 'MVLISTED';
				return null;
			end $$;
			create trigger hide_listed after insert on public.meaning_vectors_owner_repairs
				for each row when (new.owner_id = 'MVEARLIER-1') execute function public.hide_listed()`)
		p.jobs(t)
		earlier.requireVectors(t, "the project before it in the job's list", earlier.partition, "", "")
		var visibility string
		if err := db.Pool.QueryRow(ctx, `select visibility from projects where key = $1`, p.key).Scan(&visibility); err != nil || visibility != "private" {
			t.Fatalf("while the job ran, the project stayed %s (%v), want it made private", visibility, err)
		}
		p.holdsKey(t, "after the job that had listed it", false)
		p.requireVectors(t, "after the job that had listed it", inDefault, "", "")
	})

	t.Run("cancelled during the move", func(t *testing.T) {
		p := seedPartitionedProject(t, db, "MVCANCEL", 6)
		p.attach(t)
		p.record(t, "private", 1, "preparing")
		p.step(t)
		p.step(t)
		embedded, deleted := p.writeMeanwhile(t)
		p.record(t, "public", 2, "cancelled")
		p.endMove(t, embedded)
		p.requireVectors(t, "after the job", p.partition, embedded, deleted)
		p.holdsKey(t, "after the job", true)
	})
}

func TestTheVectorsOfAPrivateProjectAnswerFromTheDefaultPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	execFixture(t, t.Context(), db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	p := seedPartitionedProject(t, db, "MVWHOLE", 3)
	execFixture(t, t.Context(), db, "tell the vectors apart", `update embeddings e set embedded_hash = content_hash, embedding = (select array_agg(case when g <= 100 * i.number then 1 else 0.1 end::real order by g) from generate_series(1, 1536) g)::vector
		from issues i where i.key = e.id and e.kind = 'issue' and i.project_key = $1`, p.key)
	nearest := func(stage, table string) {
		t.Helper()
		rows, err := db.Pool.Query(t.Context(), `select tableoid::regclass::text || ' ' || id from meaning_vectors where project_key = $1
			order by embedding_prefix <=> (select array_agg(case when g <= 100 then 1 else 0.1 end::real order by g) from generate_series(1, 1024) g)::halfvec(1024) limit 3`, p.key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{table + " MVWHOLE-1", table + " MVWHOLE-2", table + " MVWHOLE-3"}; !slices.Equal(got, want) {
			t.Errorf("%s: the nearest vectors are %q, want %q", stage, got, want)
		}
	}
	p.jobs(t)
	nearest("public", p.partition)
	execFixture(t, t.Context(), db, "make the project private", `update projects set visibility = 'private' where key = $1`, p.key)
	p.settled(t, "with a private project whose move nobody began", false)
	p.jobs(t)
	p.holdsKey(t, "after the job that makes the whole move", false)
	nearest("private", "meaning_vectors_default")
	execFixture(t, t.Context(), db, "make the project public", `update projects set visibility = 'public' where key = $1`, p.key)
	p.settled(t, "public again, before the job", false)
	p.jobs(t)
	p.holdsKey(t, "public again", true)
	nearest("public again", p.partition)
	p.settled(t, "public again, after the job", true)
}

func TestAProjectMadePrivateWhileAGraphIsBuiltGetsNoGraph(t *testing.T) {
	t.Parallel()
	for name, otherServer := range map[string]bool{"one server": false, "another server's pass during the build": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, t.Context(), db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			building, listed, public := seedPartitionedProject(t, db, "MVBUILDA", 2), seedPartitionedProject(t, db, "MVBUILDB", 2), seedPartitionedProject(t, db, "MVBUILDC", 2)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, writer, `lock table public.`+building.partition+` in row exclusive mode`)
			type result struct {
				built []string
				err   error
			}
			done := make(chan result, 1)
			go func() {
				built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
				done <- result{built, err}
			}()
			testwait.Until(t, "the build of the first graph to wait for a writer of its partition", func() (bool, bool) {
				var waits bool
				if err := db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
					and query ilike 'create index concurrently%' || $1 || '%' and $2 = any(pg_blocking_pids(pid)))`,
					building.partition, BackendPID(writer)).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})

			execFixture(t, t.Context(), db, "make two projects private", `update projects set visibility = 'private' where key = any($1)`, []string{building.key, listed.key})
			if otherServer {
				if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
					t.Fatal(err)
				}
				building.requireVectors(t, "while its graph is built", building.partition, "", "")
				listed.holdsKey(t, "after another server's pass", false)
			}
			if err := writer.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the pass that builds the graphs", done)
			var want []string
			for _, kind := range MeaningGraphKinds {
				want = append(want, MeaningGraphName("meaning_vectors_p_labl", kind.Key))
			}
			want = append(want, MeaningGraphName(building.partition, MeaningGraphKinds[0].Key))
			for _, kind := range MeaningGraphKinds {
				want = append(want, MeaningGraphName(public.partition, kind.Key))
			}
			slices.Sort(got.built)
			slices.Sort(want)
			if got.err != nil || !slices.Equal(got.built, want) {
				t.Errorf("the pass built %q (%v), want %q", got.built, got.err, want)
			}

			public.jobs(t)
			for _, hidden := range []partitionedProject{building, listed} {
				hidden.holdsKey(t, "after the next pass", false)
				hidden.requireVectors(t, "after the next pass", "meaning_vectors_default", "", "")
			}
			public.requireVectors(t, "a public project beside them", public.partition, "", "")
			public.settled(t, "after the next pass", true)
		})
	}
}
