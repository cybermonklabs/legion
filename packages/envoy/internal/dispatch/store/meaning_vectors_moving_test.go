package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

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

// Between a project's return to public and the first build of its graphs, the repeat pass takes each
// queued owner that holds a mark: a stale one keeps a window that repeats nothing any more out of
// every filtered read. An owner without a mark stays queued for the build, which marks it.
func TestTheRepeatPassClearsAStaleMarkBeforeTheFirstGraphBuild(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		attached bool
	}{
		{"back in its partition", true},
		{"still in the default partition", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := textRepeatFixture(t)
			ctx := testwait.Context(t)
			readyMeaningFill(t, ctx, db)
			p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
			p.jobs(t)
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
			if row.attached {
				p.runPass(t, meaningVectorMoveBatch)
			}
			if p.attached(t) != row.attached || repairCount(t, db, `select count(*) from pg_class where relname like 'meaning_vectors_p_labl%hnsw'`) != 0 {
				t.Fatalf("control: LABL's partition is attached: %t, want %t and no graph", p.attached(t), row.attached)
			}
			execFixture(t, ctx, db, "take away the other document's mark", `update meaning_vectors set text_repeat = false where owner_id = $1`, textRepeatOtherDocument)
			execFixture(t, ctx, db, "queue the other document alone", `with emptied as (delete from meaning_vectors_repeat_queue)
				insert into meaning_vectors_repeat_queue (project_key, kind, owner_id) values ('LABL', 'document_block', $1)`, textRepeatOtherDocument)
			execFixture(t, ctx, db, "change b1's text", `update embeddings set content_hash = 'new' where id = $1`, textRepeatDocument+"#b1")
			comment, other := "comment/"+textRepeatComment+"#b2", textRepeatOtherDocument+"#b2"
			if got := repeats(t, ctx, db); !slices.Equal(got, []string{comment, textRepeatDocument + "#b2"}) {
				t.Fatalf("control: before the pass the marked copies are %q, want the comment's b2 and the changed document's", got)
			}

			owners, err := MarkMeaningVectorRepeats(ctx, db.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if got := repeats(t, ctx, db); owners != 1 || !slices.Equal(got, []string{comment}) {
				t.Errorf("the pass marked %d owners and leaves the marked copies %q, want the changed document's mark cleared alone", owners, got)
			}
			if got := repeatQueue(t, ctx, db); !slices.Equal(got, []string{"LABL document_block " + textRepeatOtherDocument}) {
				t.Errorf("the pass leaves %q queued, want the document without a mark alone", got)
			}

			p.jobs(t)
			if got := repeats(t, ctx, db); !slices.Equal(got, []string{comment, other}) {
				t.Errorf("after the first graph build the marked copies are %q, want the comment's b2 and the other document's", got)
			}
			if got := repeatQueue(t, ctx, db); len(got) != 0 {
				t.Errorf("the first graph build leaves %q queued, want none", got)
			}
		})
	}
}

// The repeat pass finds none of a project's vectors, or a part of them, while its partition stands
// detached, so each queued owner of the project waits, whether its queue row names the project or
// not. Where the switch to private is cancelled then, the partition comes back with its graphs, and
// the next pass clears the marks that went stale. The pass does not even try the owners of a project
// that moves: a move queues each owner that it moves, and they would use up the pass's time.
func TestTheRepeatPassLeavesTheOwnersOfAProjectThatMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		moved bool
	}{
		{"detached before a vector moves", false},
		{"detached and half moved out", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := textRepeatFixture(t)
			ctx := testwait.Context(t)
			readyMeaningFill(t, ctx, db)
			p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
			p.jobs(t)
			comment, document, other := "comment/"+textRepeatComment+"#b2", textRepeatDocument+"#b2", textRepeatOtherDocument+"#b2"
			if got := repeats(t, ctx, db); !slices.Equal(got, []string{comment, document, other}) {
				t.Fatalf("control: the marked copies are %q, want each b2", got)
			}
			p.record(t, "private", 1, "committed")
			p.step(t)
			if row.moved {
				p.step(t)
			}
			if p.attached(t) || (p.rowsIn(t, "meaning_vectors_default") != 0) != row.moved {
				t.Fatalf("control: the partition is attached: %t, and %d vectors moved", p.attached(t), p.rowsIn(t, "meaning_vectors_default"))
			}
			execFixture(t, ctx, db, "empty the queue", `delete from meaning_vectors_repeat_queue`)
			execFixture(t, ctx, db, "change each first window's text", `update embeddings set content_hash = 'new' where id = any($1)`,
				[]string{"comment/" + textRepeatComment + "#b1", textRepeatDocument + "#b1"})
			execFixture(t, ctx, db, "count each try to change a mark", `create sequence mark_tries;
				create function count_mark_tries() returns trigger language plpgsql as $$ begin perform nextval('mark_tries'); return new; end $$;
				create trigger count_mark_tries before update of text_repeat on meaning_vectors for each row execute function count_mark_tries()`)
			queued := []string{"LABL comment_block " + textRepeatComment, "LABL document_block " + textRepeatDocument}
			leaves := func(what string, want []string) {
				t.Helper()
				if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 0 {
					t.Errorf("%s: the pass marked %d owners (%v), want none", what, owners, err)
				}
				if got := repeatQueue(t, ctx, db); !slices.Equal(got, want) {
					t.Errorf("%s: the pass leaves %q queued, want %q", what, got, want)
				}
			}
			leaves("rows that name the project", queued)
			if tries := repairCount(t, db, `select count(*) from mark_tries where is_called`); tries != 0 {
				t.Error("the pass tried to change a mark of a project that moves")
			}
			execFixture(t, ctx, db, "take the project off the queue rows", `update meaning_vectors_repeat_queue set project_key = null`)
			leaves("rows that name no project", []string{"- comment_block " + textRepeatComment, "- document_block " + textRepeatDocument})
			execFixture(t, ctx, db, "stop counting", `drop trigger count_mark_tries on meaning_vectors`)

			p.record(t, "public", 2, "cancelled")
			p.runPass(t, meaningVectorMoveBatch)
			if !p.attached(t) {
				t.Fatal("the way back left the partition detached")
			}
			p.jobs(t)
			if _, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil {
				t.Fatal(err)
			}
			if got, left := repeats(t, ctx, db), repeatQueue(t, ctx, db); !slices.Equal(got, []string{other}) || len(left) != 0 {
				t.Errorf("once the partition is back the marked copies are %q and the queue names %q, want the unchanged document's b2 and none", got, left)
			}
		})
	}
}

// The preparation of the first graph builds gives up a partition that its project's move takes
// away: it builds none of its graphs, and each owner whose repeats it has not marked by then stays
// queued.
func TestTheFirstMarkingGivesUpAPartitionThatMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, hold string
		turn       func(t *testing.T, p partitionedProject, holder pgx.Tx)
		queued     []string
		comment    bool
	}{
		{
			name: "its project turns private before the marking", hold: `lock table meaning_vectors_p_labl in access exclusive mode`,
			turn: func(t *testing.T, p partitionedProject, holder pgx.Tx) {
				if _, err := holder.Exec(t.Context(), recordSwitchSQL, p.key, "private", 1, "committed"); err != nil {
					t.Fatal(err)
				}
			},
			queued: []string{"LABL comment_block " + textRepeatComment, "LABL document_block " + textRepeatDocument, "LABL document_block " + textRepeatOtherDocument},
		},
		{
			name: "it is detached between two ranges of the marking", hold: `select from meaning_vectors_repeat_queue where owner_id = '` + textRepeatDocument + `' for update`,
			turn: func(t *testing.T, p partitionedProject, _ pgx.Tx) {
				p.record(t, "private", 1, "committed")
				p.step(t)
			},
			queued:  []string{"LABL document_block " + textRepeatDocument, "LABL document_block " + textRepeatOtherDocument},
			comment: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := textRepeatFixture(t)
			ctx := testwait.Context(t)
			readyMeaningFill(t, ctx, db)
			p := partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}
			execFixture(t, ctx, db, "queue each owner once", `delete from meaning_vectors_repeat_queue q
				where exists (select from meaning_vectors_repeat_queue o where (o.kind, o.owner_id) = (q.kind, q.owner_id) and o.id < q.id)`)
			holder, err := connectForTest(t, ctx, db).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, row.hold); err != nil {
				t.Fatal(err)
			}
			type prepared struct {
				builds []MeaningGraphBuild
				err    error
			}
			coordinator := connectForTest(t, ctx, db)
			answered := make(chan prepared, 1)
			go func() {
				builds, err := prepareAwaitedMeaningGraphs(ctx, coordinator)
				answered <- prepared{builds, err}
			}()
			if early, ended := awaitBlockedBy(t, db, holder.Conn().PgConn().PID(), coordinator.PgConn().PID(), answered); ended {
				t.Fatalf("control: the preparation answered %+v beside the holder, want it to wait", early)
			}
			row.turn(t, p, holder)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the preparation of the first graph builds", answered)
			if got.err != nil {
				t.Fatalf("prepare the builds: %v", got.err)
			}
			for _, build := range got.builds {
				if build.Partition == p.partition {
					t.Errorf("the preparation goes on to build %s, want no graph of a partition that moves", build.Index.Index)
				}
			}
			if left := repeatQueue(t, ctx, db); !slices.Equal(left, row.queued) {
				t.Errorf("the preparation leaves %q queued, want %q", left, row.queued)
			}
			if marked := repairCount(t, db, `select count(*) from public.meaning_vectors_p_labl where text_repeat and kind = 'comment_block'`) == 1; marked != row.comment {
				t.Errorf("control: the preparation marked the comment's repeat: %t, want %t", marked, row.comment)
			}
		})
	}
}
