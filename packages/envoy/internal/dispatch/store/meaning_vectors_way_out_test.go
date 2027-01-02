package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const vectorStatesSQL = `select id || ' ' || case embedding when array_fill(0.01::real, array[1536])::halfvec(1536) then 'first' else 'new' end
	from public.meaning_vectors_default where project_key = $1 order by 1`

func TestAMoveOutPassesOverTheOwnerWhoseKeyAWriterHolds(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"MVHELD-1", "MVHELD-9"} {
		for _, deletes := range []bool{true, false} {
			t.Run(map[bool]string{true: "a writer deletes the source of ", false: "a writer writes "}[deletes]+held, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				p := seedPartitionedProject(t, db, "MVHELD", 9)
				p.attach(t)
				p.record(t, "private", 1, "committed")
				p.step(t)
				writer, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
				statement, want := `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = $1`, []string{held + " new"}
				if deletes {
					statement, want = `delete from embeddings where kind = 'issue' and id = $1`, nil
				}
				if _, err := writer.Exec(ctx, statement, held); err != nil {
					t.Fatal(err)
				}
				for _, issue := range []string{"MVHELD-1", "MVHELD-2", "MVHELD-3", "MVHELD-4", "MVHELD-5", "MVHELD-6", "MVHELD-7", "MVHELD-8", "MVHELD-9"} {
					if issue != held {
						want = append(want, issue+" first")
					}
				}
				slices.Sort(want)
				pass := p.pass(2)
				pass.slice = time.Hour
				bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				if err := pass.run(bounded); err != nil {
					t.Errorf("the pass beside the writer did not end by itself: %v", err)
				}
				if stays := p.rows(t, `select id from public.`+p.partition+` order by id`); !slices.Equal(stays, []string{held}) {
					t.Errorf("beside the writer the detached partition keeps %q, want the vector whose owner's key the writer holds", stays)
				}
				if queued := p.queued(t); len(queued) != 0 {
					t.Errorf("beside the writer the move queued %q, want nothing", queued)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				p.runPass(t, 2)
				p.holdsKey(t, "after the writer and the pass that comes next", false)
				if vectors := p.rows(t, vectorStatesSQL, "MVHELD"); !slices.Equal(vectors, want) {
					t.Errorf("after the writer and the next pass, before any repair, the vectors are %q, want %q", vectors, want)
				}
			})
		}
	}
}

func TestABatchOutWaitsForNoWriterOfTwoOwners(t *testing.T) {
	t.Parallel()
	const gateKey = "7815264099343"
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVPAIR", 4)
	p.attach(t)
	p.record(t, "private", 1, "committed")
	p.step(t)
	execFixture(t, ctx, db, "stop the writer between its two owners", `create function public.stop_the_writer() returns trigger language plpgsql as $$ begin
			perform pg_advisory_xact_lock(`+gateKey+`);
			return null;
		end $$;
		create trigger stop_the_writer after insert on public.meaning_vectors_default for each row when (new.id = 'MVPAIR-1') execute function public.stop_the_writer()`)
	gate, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, gate, `select pg_advisory_xact_lock(`+gateKey+`)`)
	wrote := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(ctx, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id in ('MVPAIR-1', 'MVPAIR-2')`)
		wrote <- err
	}()
	testwait.Until(t, "the writer to have written its first owner", func() (int, bool) {
		return p.waitingFor(t, int(BackendPID(gate)))
	})
	p.stepOf(t, 4)
	if stays := p.rows(t, `select id from public.`+p.partition+` order by id`); !slices.Equal(stays, []string{"MVPAIR-1"}) {
		t.Errorf("beside the writer the detached partition keeps %q, want the vector that the writer has written", stays)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the writer of both owners", wrote); err != nil {
		t.Errorf("the writer of both owners: %v", err)
	}
	p.runPass(t, 4)
	p.holdsKey(t, "after the pass that comes next", false)
	if vectors, want := p.rows(t, vectorStatesSQL, "MVPAIR"), []string{"MVPAIR-1 new", "MVPAIR-2 new", "MVPAIR-3 first", "MVPAIR-4 first"}; !slices.Equal(vectors, want) {
		t.Errorf("after the move the vectors are %q, want %q", vectors, want)
	}
}

func TestALongWayOutHoldsUpNoOtherProject(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	long, short := seedPartitionedProject(t, db, "MVBIGOUT", 7), seedPartitionedProject(t, db, "MVSMALLOUT", 1)
	long.attach(t)
	long.record(t, "private", 1, "committed")
	short.record(t, "private", 1, "committed")
	execFixture(t, t.Context(), db, "note at each vector of the long way out whether the other partition is gone", `create table public.other_gone (gone boolean);
		create function public.note_other() returns trigger language plpgsql as $$ begin
			insert into public.other_gone values (to_regclass('public.meaning_vectors_p_mvsmallout') is null);
			return null;
		end $$;
		create trigger note_other after insert on public.meaning_vectors_default for each row when (new.project_key = 'MVBIGOUT') execute function public.note_other()`)
	long.runPass(t, 2)
	if gone := repairCount(t, db, `select count(*) from public.other_gone where gone`); gone == 0 {
		t.Error("the other private project kept its partition until the long way out had ended")
	}
	for _, p := range []partitionedProject{long, short} {
		p.holdsKey(t, "after the pass", false)
		p.requireVectors(t, "after the pass", "meaning_vectors_default", "", "")
	}
}
