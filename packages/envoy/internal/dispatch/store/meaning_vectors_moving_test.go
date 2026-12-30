package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ReadMeaningReach answers moving for a project exactly while its vectors stand partly outside
// meaning_vectors, in each state that a step out of the partition or back into it commits, and
// never for the project beside it.
func TestAProjectIsReachedAsMovingWhileItsVectorsMove(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	execFixture(t, t.Context(), db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	p, beside := seedPartitionedProject(t, db, "MVREACH", 5), seedPartitionedProject(t, db, "MVBESIDE", 2)
	p.attach(t)
	reached := func(stage string, want MeaningReachState) {
		t.Helper()
		reach, err := ReadMeaningReach(t.Context(), db.Pool, []string{p.key, beside.key}, MeaningGraphKinds)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range MeaningGraphKinds {
			if got := reach[kind.Key][p.key]; got.State != want {
				t.Errorf("%s: the %s slice of %s is reached as %d, want %d", stage, kind.Key, p.key, got.State, want)
			}
			if got := reach[kind.Key][beside.key]; got.State != MeaningReachExact {
				t.Errorf("%s: the %s slice of %s is reached as %d, want %d", stage, kind.Key, beside.key, got.State, MeaningReachExact)
			}
		}
	}
	stands := func() bool {
		t.Helper()
		return repairCount(t, db, `select count(*) from pg_class where oid = to_regclass($1)`, "public."+p.partition) == 1
	}
	const steps = 20
	move := func(way string, step func(), ended func() bool) {
		t.Helper()
		halfway := 0
		for range steps {
			step()
			if ended() {
				reached(way+", ended", MeaningReachExact)
				if halfway < 2 {
					t.Errorf("%s: %d steps committed a halfway state, want 2 or more", way, halfway)
				}
				return
			}
			want := MeaningReachExact
			if stands() && !p.attached(t) {
				want = MeaningReachMoving
				halfway++
			}
			reached(way+", halfway", want)
		}
		t.Fatalf("%s: the move did not end in %d steps", way, steps)
	}

	reached("attached", MeaningReachExact)
	p.record(t, "private", 1, "committed")
	reached("private, before the move", MeaningReachExact)
	move("out", func() { p.step(t) }, func() bool { return !stands() })
	p.record(t, "public", 2, "cancelled")
	reached("public again, before the move", MeaningReachExact)
	move("back", func() { p.takeSlice(t, 2) }, func() bool { return p.attached(t) })
}

// A repeat keeps its mark on the way out of the partition and back, where the bulk marking of a
// first graph build does not run. The repeat pass takes a private project's queued owners too,
// though its vectors have no graph.
func TestARepeatKeepsItsMarkWhileItsProjectMoves(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
	p.jobs(t)
	pass := func(stage string) {
		t.Helper()
		if _, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
		if left := repeatQueue(t, ctx, db); len(left) != 0 {
			t.Errorf("%s: the repeat pass leaves %q queued, want none", stage, left)
		}
	}
	marked := func(stage string, want []string) {
		t.Helper()
		if got := repeats(t, ctx, db); !slices.Equal(got, want) {
			t.Errorf("%s: the marked copies are %q, want %q", stage, got, want)
		}
	}
	every := []string{"comment/" + textRepeatComment + "#b2", textRepeatDocument + "#b2", textRepeatOtherDocument + "#b2"}
	pass("attached")
	marked("attached", every)

	p.hide(t)
	marked("private, before a repeat pass", every)
	pass("private")
	marked("private", every)
	execFixture(t, ctx, db, "change b1's text, which leaves its vector of the old text", `update embeddings set content_hash = 'new' where id = $1`, textRepeatDocument+"#b1")
	if len(repeatQueue(t, ctx, db)) == 0 {
		t.Fatal("control: the changed text queued no owner")
	}
	pass("private, once b1 changed")
	left := []string{every[0], every[2]}
	marked("private, once b1 changed", left)

	p.record(t, "public", 2, "cancelled")
	p.runPass(t, meaningVectorMoveBatch)
	if !p.attached(t) {
		t.Fatal("the way back left the partition detached")
	}
	marked("public again, before its graphs", left)
	p.jobs(t)
	pass("public again")
	marked("public again", left)
}

// A document vector written while its project is private queues its owner, and one repeat pass
// empties the queue, although the project never had a graph.
func TestTheRepeatPassEmptiesTheQueueOfAPrivateProject(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
	p.hide(t)
	execFixture(t, ctx, db, "empty the queue", `delete from meaning_vectors_repeat_queue`)
	execFixture(t, ctx, db, "write a repeated document vector", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b5', 'text', 'same', 'same', `+readableCopiesVector+`, 'model', now())`, textRepeatDocument)
	if got := repeatQueue(t, ctx, db); !slices.Equal(got, []string{"LABL document_block " + textRepeatDocument}) {
		t.Fatalf("control: after the write the queue names %q, want the written document", got)
	}
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 1 {
		t.Fatalf("the pass marked %d owners (%v), want the written document", owners, err)
	}
	if left := repeatQueue(t, ctx, db); len(left) != 0 {
		t.Errorf("the pass leaves %q queued, want none", left)
	}
	if got := repeats(t, ctx, db); !slices.Contains(got, textRepeatDocument+"#b5") {
		t.Errorf("the marked copies are %q, want the written repeat among them", got)
	}
}

// While a project moves, its windows stand partly outside meaning_vectors, where the marking does not
// see them, so a repeat pass leaves the project's owners queued. A document's text changes after its
// project became private and before its own windows moved. The queue names the document once with
// its project and once without, as a write that cannot tell the project leaves it. Once the move has
// ended, a pass empties the queue, and the document's second window is no repeat any more.
func TestTheRepeatPassLeavesAnOwnerQueuedWhileItsProjectMoves(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
	p.jobs(t)
	pass := func() {
		t.Helper()
		if _, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	p.record(t, "private", 1, "committed")
	p.step(t)
	if p.attached(t) || p.rowsIn(t, p.partition) == 0 {
		t.Fatal("control: after one step the partition is attached or empty, so the project does not move")
	}
	execFixture(t, ctx, db, "change b1's text", `update embeddings set content_hash = 'new' where id = $1`, textRepeatDocument+"#b1")
	execFixture(t, ctx, db, "queue the document without its project", `insert into meaning_vectors_repeat_queue (project_key, kind, owner_id) values (null, 'document_block', $1)`, textRepeatDocument)
	pass()
	left := repeatQueue(t, ctx, db)
	for _, want := range []string{"- document_block " + textRepeatDocument, "LABL document_block " + textRepeatDocument} {
		if !slices.Contains(left, want) {
			t.Errorf("a pass beside the move leaves %q queued, want %q among them", left, want)
		}
	}
	p.runPass(t, meaningVectorMoveBatch)
	if left := p.rowsIn(t, "meaning_vectors_default"); left == 0 {
		t.Fatal("the move did not end in the default partition")
	}
	pass()
	if left := repeatQueue(t, ctx, db); len(left) != 0 {
		t.Errorf("the pass after the move leaves %q queued, want none", left)
	}
	if got, want := repeats(t, ctx, db), []string{"comment/" + textRepeatComment + "#b2", textRepeatOtherDocument + "#b2"}; !slices.Equal(got, want) {
		t.Errorf("after the move the marked copies are %q, want %q", got, want)
	}
}

// A public project with no graph, as one is after its way back from private, has its owners marked
// once the fill is done, behind the owners of every other project. An owner whose queue row another
// transaction deletes at that moment, as the project's graph build does, stays for a later pass and
// fails none. A window whose earlier copy changed loses its mark, so an exact read finds it again.
func TestTheRepeatPassTakesAPublicProjectWithoutAGraphLast(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	pass := func(stage string, want int) {
		t.Helper()
		if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != want {
			t.Fatalf("%s: the pass marked %d owners (%v), want %d", stage, owners, err, want)
		}
	}
	marked := func(stage string, want ...string) {
		t.Helper()
		if got := repeats(t, ctx, db); !slices.Equal(got, want) {
			t.Errorf("%s: the marked copies are %q, want %q", stage, got, want)
		}
	}
	pass("while the fill runs", 0)
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)

	execFixture(t, ctx, db, "queue another project's owner behind LABL's", `insert into meaning_vectors_repeat_queue (project_key, kind, owner_id) values ('OTHER', 'document_block', 'other')`)
	var first, kind, owner string
	var ids []int64
	if err := db.Pool.QueryRow(ctx, meaningVectorRepeatBatchSQL, []string{"OTHER"}, nil, 1, []string{"LABL"}).Scan(&first, &kind, &owner, &ids); err != nil || first != "OTHER" {
		t.Errorf("the pass takes an owner of %q first (%v), want OTHER's, though LABL's were queued before it", first, err)
	}
	execFixture(t, ctx, db, "take the other owner away", `delete from meaning_vectors_repeat_queue where project_key = 'OTHER'`)

	build, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer build.Rollback(context.Background())
	if _, err := build.Exec(ctx, `delete from meaning_vectors_repeat_queue where owner_id = $1`, textRepeatDocument); err != nil {
		t.Fatal(err)
	}
	pass("beside a transaction that deletes the document's row", 2)
	if err := build.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pass("once that transaction ended", 1)
	marked("with every owner marked", "comment/"+textRepeatComment+"#b2", textRepeatDocument+"#b2", textRepeatOtherDocument+"#b2")
	execFixture(t, ctx, db, "change b1's text", `update embeddings set content_hash = 'new' where id = $1`, textRepeatDocument+"#b1")
	pass("once b1 changed", 1)
	marked("once b1 changed", "comment/"+textRepeatComment+"#b2", textRepeatOtherDocument+"#b2")
}
