package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (p partitionedProject) switchUnderItsLock(ctx context.Context, visibility string, revision int, state string) error {
	return pgx.BeginFunc(ctx, p.db.Pool, func(tx pgx.Tx) error {
		if err := LockOwner(ctx, tx, ProjectOwner(p.key)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, recordSwitchSQL, p.key, visibility, revision, state)
		return err
	})
}

func (p partitionedProject) partitionTable() string { return p.partition }

func (p partitionedProject) pass(batch int) *meaningVectorPass {
	return &meaningVectorPass{store: p.db, batch: batch}
}

func (p partitionedProject) runPass(t *testing.T, batch int) {
	t.Helper()
	if err := p.pass(batch).run(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (p partitionedProject) takeSlice(t *testing.T, batch int) (unfinished bool) {
	t.Helper()
	unfinished, err := p.pass(batch).attachMissing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return unfinished
}

func (p partitionedProject) rowsIn(t *testing.T, table string) int {
	t.Helper()
	return repairCount(t, p.db, `select count(*) from public.`+pgx.Identifier{table}.Sanitize()+` where project_key = $1`, p.key)
}

func (p partitionedProject) hide(t *testing.T) {
	t.Helper()
	vectors := repairCount(t, p.db, `select count(*) from meaning_vectors where project_key = $1`, p.key)
	p.record(t, "private", 1, "committed")
	p.runPass(t, meaningVectorMoveBatch)
	if left := p.rowsIn(t, "meaning_vectors_default"); left != vectors {
		t.Fatalf("the default partition holds %d vectors of the private project, want %d", left, vectors)
	}
}

func (p partitionedProject) waitingFor(t *testing.T, holder int) (waiting int, waits bool) {
	t.Helper()
	if err := p.db.Pool.QueryRow(context.Background(), `select coalesce(min(pid), 0), count(*) > 0 from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, holder).Scan(&waiting, &waits); err != nil {
		t.Fatal(err)
	}
	return waiting, waits
}

func (p partitionedProject) rows(t *testing.T, query string, args ...any) []string {
	t.Helper()
	rows, err := p.db.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func (p partitionedProject) queued(t *testing.T) []string {
	t.Helper()
	owners := p.rows(t, `select kind || '/' || owner_id from meaning_vectors_owner_repairs`)
	slices.Sort(owners)
	return owners
}

func TestASwitchToPrivateWaitsForTheStepThatNamesTheProject(t *testing.T) {
	t.Parallel()
	const holdKey = "7815264099342"
	for _, step := range []struct {
		name, statement string
		batch           int
		stands          bool
		hold            string
	}{
		{"the attach of a few vectors waits for a writer of the default partition", "create table %", 10, false, `lock table public.meaning_vectors_default in row exclusive mode`},
		{"the table for many vectors is made", "create table %", 1, false, ""},
		{"the last step of a long way back attaches", "alter table public.meaning_vectors attach partition %", 10, true, ""},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			p := seedPartitionedProject(t, db, "MVRACE", 3)
			p.attach(t)
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
			if step.stands {
				for p.rowsIn(t, "meaning_vectors_default") > 0 {
					p.takeSlice(t, 1)
				}
			}
			pause := step.hold == ""
			execFixture(t, ctx, db, "hold the step at its statement", `create function public.hold_the_step() returns event_trigger language plpgsql as $$ begin
					if current_query() like '`+step.statement+`' then
						perform set_config('lock_timeout', '0', true);
						if `+map[bool]string{true: "true", false: "false"}[pause]+` then perform pg_advisory_xact_lock(`+holdKey+`); end if;
					end if;
				end $$;
				create event trigger hold_the_step on ddl_command_start execute function public.hold_the_step()`)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			hold := step.hold
			if pause {
				hold = `select pg_advisory_xact_lock(` + holdKey + `)`
			}
			readerSQL(t, holder, hold)

			passed := make(chan error, 1)
			go func() { passed <- p.pass(step.batch).run(ctx) }()
			naming := testwait.Until(t, "the step that makes the name to wait", func() (int, bool) {
				return p.waitingFor(t, int(holder.Conn().PgConn().PID()))
			})
			switched := make(chan error, 1)
			go func() { switched <- p.switchUnderItsLock(ctx, "private", 3, "committed") }()
			committed := testwait.Until(t, "the switch to commit or to wait for the step", func() (bool, bool) {
				if _, waits := p.waitingFor(t, naming); waits {
					return false, true
				}
				committed := repairCount(t, db, `select count(*) from projects where key = $1 and visibility = 'private'`, p.key) == 1
				return committed, committed
			})
			answers := func() bool {
				t.Helper()
				held, err := db.MeaningVectorNamesHoldKey(ctx, p.key)
				if err != nil {
					t.Fatal(err)
				}
				return held
			}
			said := committed && !answers()
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the pass that makes the name", passed); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the switch to private", switched); err != nil {
				t.Fatal(err)
			}
			if said && answers() {
				t.Error("with the project private no name held its key, and then the step made one")
			}
			if committed {
				t.Error("the switch committed while the step that makes the name was open")
			}
			execFixture(t, ctx, db, "hold no step any more", `drop event trigger hold_the_step`)
			p.runPass(t, 10)
			p.holdsKey(t, "after the pass that comes next", false)
			p.requireVectors(t, "after the pass that comes next", "meaning_vectors_default", "", "")
		})
	}
}

func TestAMoveQueuesARepairForTheOwnersThatChangedMeanwhileAlone(t *testing.T) {
	t.Parallel()
	const batch = 6
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "out of the partition", true: "back into the partition"}[back], func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			execFixture(t, ctx, db, "make another project", `insert into projects (key, name, default_assignee) values ('MVELSE', 'Else', 'alice@example.test')`)
			p := seedPartitionedProject(t, db, "MVMOVED", 12)
			comment := p.rows(t, `insert into comments (issue_key, author, body) values ('MVMOVED-1', '{"kind":"user","id":"alice"}', 'A comment') returning id::text`)[0]
			p.attach(t)
			execFixture(t, ctx, db, "embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
				values ('comment_block', 'comment/' || $1::text || '#b1', 'test', 'hash', array_fill(0.01::real, array[1536])::vector, 'test', now())`, comment)
			if back {
				p.hide(t)
				p.record(t, "public", 2, "cancelled")
				p.takeSlice(t, batch)
				p.takeSlice(t, batch)
			} else {
				p.record(t, "private", 1, "committed")
				p.step(t)
				pastTheComment := &meaningVectorWalk{kind: "issue"}
				p.stepFrom(t, batch, pastTheComment)
			}
			unreachable := p.rows(t, `select id from public.`+p.partition+` where kind = 'issue' order by id`)
			reachable := p.rows(t, `select id from meaning_vectors_default where kind = 'issue' and project_key = $1 order by id`, p.key)
			if len(unreachable) < 5 || len(reachable) < 5 || p.rowsIn(t, p.partition) != len(unreachable)+1 {
				t.Fatalf("halfway the detached partition holds the issues %q and the default partition %q, want five or more in each and the comment detached", unreachable, reachable)
			}
			if queued := p.queued(t); len(queued) != 0 {
				t.Errorf("halfway, with nothing changed, the move has queued %q", queued)
			}

			home, want := "meaning_vectors_default", []string{}
			if back {
				home = p.partition
			}
			for _, half := range [][]string{unreachable, reachable} {
				execFixture(t, ctx, db, "delete a source", `delete from embeddings where kind = 'issue' and id = $1`, half[0])
				execFixture(t, ctx, db, "clear a vector", `update embeddings set embedding = null where kind = 'issue' and id = $1`, half[1])
				execFixture(t, ctx, db, "write a vector", `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = $1`, half[2])
				execFixture(t, ctx, db, "move an issue to another project", `update issues set project_key = 'MVELSE' where key = $1`, half[3])
				want = append(want, half[2]+" "+home+" new", half[3]+" meaning_vectors_p_mvelse first")
				for _, untouched := range half[4:] {
					want = append(want, untouched+" "+home+" first")
				}
			}
			execFixture(t, ctx, db, "delete the comment", `update comments set deleted_at = now() where id = $1`, comment)
			p.repair(t)

			if back {
				for p.takeSlice(t, batch) && !p.attached(t) {
				}
				if left, want := p.rowsIn(t, p.partition), len(unreachable)+1+len(reachable)-3; left != want {
					t.Errorf("at the attach the partition holds %d vectors, want %d: each that stood in it, and of the others those with a source in the project", left, want)
				}
			}
			p.runPass(t, batch)
			missed := []string{"comment_block/comment/" + comment, "issue/" + unreachable[0], "issue/" + unreachable[1], "issue/" + unreachable[3]}
			slices.Sort(missed)
			if queued := p.queued(t); !slices.Equal(queued, missed) {
				t.Errorf("the move queued %q, want the owners whose change missed the detached partition, %q", queued, missed)
			}
			p.repair(t)
			vectors := p.rows(t, `select id || ' ' || tableoid::regclass::text || ' ' || case embedding when array_fill(0.01::real, array[1536])::halfvec(1536) then 'first' else 'new' end
				from meaning_vectors where id like 'MVMOVED-%' or kind = 'comment_block'`)
			slices.Sort(want)
			slices.Sort(vectors)
			if !slices.Equal(vectors, want) {
				t.Errorf("after the repairs the vectors are\n%s\nwant\n%s", strings.Join(vectors, "\n"), strings.Join(want, "\n"))
			}
			p.holdsKey(t, "after the move", back)
			if left := repairCount(t, db, `select count(*) from pg_class where relname = $1`, p.partition+meaningVectorUncheckedSuffix); left != 0 {
				t.Errorf("after the move %s stands", p.partition+meaningVectorUncheckedSuffix)
			}
		})
	}
}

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
				statement, want := `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = $1`, []string{held + " new"}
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

func TestTheNewerVectorWinsAfterASwitchBackThatFindsAPassedOverOne(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVNEWER", 5)
	p.attach(t)
	p.record(t, "private", 1, "committed")
	p.step(t)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = 'MVNEWER-1'`)
	p.runPass(t, 5)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if older, newer := p.rowsIn(t, p.partition), p.rowsIn(t, "meaning_vectors_default"); older != 1 || newer != 5 {
		t.Fatalf("before the switch back the detached partition holds %d vectors and the default partition %d, want the older one and all 5", older, newer)
	}
	p.record(t, "public", 2, "cancelled")
	p.runPass(t, 2)
	p.requireVectors(t, "after the way back", p.partition, "MVNEWER-1", "")
}

func TestASourceDeletedWhileItsVectorIsDetached(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name            string
		back            bool
		beforeTheRepair int
	}{
		{"a batch out leaves its vector out", false, 0},
		{"the comparison after the attach finds its vector", true, 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			p := seedPartitionedProject(t, db, "MVGONE", 9)
			if step.back {
				p.startWayBack(t)
				for range 3 {
					p.takeSlice(t, 2)
				}
			} else {
				p.attach(t)
				p.record(t, "private", 1, "committed")
				p.step(t)
				p.step(t)
			}
			gone := p.rows(t, `select max(id) from public.`+p.partition)[0]
			execFixture(t, ctx, db, "delete the source of a detached vector", `delete from embeddings where kind = 'issue' and id = $1`, gone)
			p.runPass(t, 2)
			if copies := repairCount(t, db, `select count(*) from meaning_vectors where id = $1`, gone); copies != step.beforeTheRepair {
				t.Errorf("before any repair %d copies of the deleted source are left, want %d", copies, step.beforeTheRepair)
			}
			if vectors := repairCount(t, db, `select count(*) from meaning_vectors where project_key = $1 and id <> $2`, p.key, gone); vectors != 8 {
				t.Errorf("before any repair %d other vectors are left, want 8", vectors)
			}
			if queued := p.queued(t); !slices.Contains(queued, "issue/"+gone) {
				t.Errorf("the move queued %q, want the owner of the deleted source among them", queued)
			}
			p.repair(t)
			if copies := repairCount(t, db, `select count(*) from meaning_vectors where id = $1`, gone); copies != 0 {
				t.Errorf("after the repairs %d copies of the deleted source are left", copies)
			}
		})
	}
}

const vectorStatesSQL = `select id || ' ' || case embedding when array_fill(0.01::real, array[1536])::halfvec(1536) then 'first' else 'new' end
	from public.meaning_vectors_default where project_key = $1 order by 1`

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
		_, err := db.Pool.Exec(ctx, `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id in ('MVPAIR-1', 'MVPAIR-2')`)
		wrote <- err
	}()
	testwait.Until(t, "the writer to have written its first owner", func() (int, bool) {
		return p.waitingFor(t, int(gate.Conn().PgConn().PID()))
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

func TestTheComparisonQueuesTheOwnerWhoseKeyAWriterHolds(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVKEYED", 5)
	p.startWayBack(t)
	for p.takeSlice(t, 2) && !p.attached(t) {
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:issue/MVKEYED-3', 0))`)
	p.runPass(t, 2)
	if queued := p.queued(t); !slices.Equal(queued, []string{"issue/MVKEYED-3"}) {
		t.Errorf("the comparison queued %q, want the owner whose key the writer holds", queued)
	}
}

func TestALongWayBackHoldsUpNoOtherProject(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVLONG", 9)
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	execFixture(t, ctx, db, "make a project during the way back", `create function public.make_a_project() returns trigger language plpgsql as $$ begin
			insert into public.projects (key, name, default_assignee) values ('MVSHORT', 'Short', 'alice@example.test') on conflict do nothing;
			return null;
		end $$;
		create trigger make_a_project after delete on public.meaning_vectors_default for each row when (old.project_key = 'MVLONG') execute function public.make_a_project()`)
	p.runPass(t, 2)
	p.requireVectors(t, "after the way back", p.partition, "", "")
	if order := p.rows(t, `select inhrelid::regclass::text from pg_inherits where inhrelid in ('public.meaning_vectors_p_mvlong'::regclass, 'public.meaning_vectors_p_mvshort'::regclass)
		order by xmin::text::bigint`); !slices.Equal(order, []string{"meaning_vectors_p_mvshort", "meaning_vectors_p_mvlong"}) {
		t.Errorf("the partitions were attached in the order %q, want the new project's before the long way back ends", order)
	}
}

func TestASwitchDuringTheWayBackTurnsItAround(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVTURN", 7)
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	p.takeSlice(t, 2)
	p.takeSlice(t, 2)
	embedded, deleted := p.writeMeanwhile(t)
	execFixture(t, ctx, db, "make the project private during the way back", `create table public.moves_back (step xid8);
		create function public.hide_again() returns trigger language plpgsql as $$ begin
			insert into public.moves_back values (pg_current_xact_id());
			update public.projects set visibility = 'private' where key = 'MVTURN' and visibility = 'public';
			return null;
		end $$;
		create trigger hide_again after delete on public.meaning_vectors_default for each row when (old.project_key = 'MVTURN') execute function public.hide_again()`)
	pass := p.pass(2)
	pass.slice = time.Hour
	if err := pass.run(ctx); err != nil {
		t.Fatal(err)
	}
	if steps := repairCount(t, db, `select count(distinct step) from public.moves_back`); steps != 1 {
		t.Errorf("%d steps moved vectors back, want 1, the one in which the project became private", steps)
	}
	p.holdsKey(t, "after the same pass", false)
	p.repair(t)
	p.requireVectors(t, "after the same pass", "meaning_vectors_default", embedded, deleted)
}

func TestTheComparisonIsStillOwedAfterASwitch(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "to private", true: "to private and back"}[back], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			p := seedPartitionedProject(t, db, "MVOWED", 6)
			p.attach(t)
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
			p.takeSlice(t, 2)
			p.takeSlice(t, 2)
			execFixture(t, ctx, db, "delete a source whose vector stands in the detached partition", `delete from embeddings where kind = 'issue'
				and id = (select min(id) from public.`+p.partition+`)`)
			for p.takeSlice(t, 2) && !p.attached(t) {
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
			p.settled(t, "attached with its graph, and not compared with the sources", false)
			home := "meaning_vectors_default"
			p.record(t, "private", 3, "committed")
			if back {
				home = p.partition
				p.step(t)
				p.record(t, "public", 4, "cancelled")
			}
			p.runPass(t, 2)
			p.holdsKey(t, "after the pass", back)
			p.settled(t, "after the pass", true)
			p.repair(t)
			if left := p.rowsIn(t, home); left != 5 {
				t.Errorf("after the repairs %s holds %d vectors, want the 5 that have a source", home, left)
			}
		})
	}
}

func TestTheLastStepBackMovesOnlyWhatIsLeft(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVLAST", 5)
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	p.takeSlice(t, 2)
	step := func(run func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db.Pool, run); err != nil {
			t.Fatal(err)
		}
	}
	write := func(ids ...string) {
		t.Helper()
		execFixture(t, ctx, db, "write newer vectors", `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = any($1)`, ids)
	}
	back := &meaningVectorReturn{key: p.key, step: fillMeaningVectors}
	fill := func(tx pgx.Tx) error { return back.fill(ctx, tx, 2) }
	step(fill)
	step(fill)
	write("MVLAST-1", "MVLAST-2", "MVLAST-3")
	for back.step == fillMeaningVectors {
		step(fill)
	}
	if left := p.rowsIn(t, "meaning_vectors_default"); left > 2 {
		t.Errorf("%d vectors are left for the step that locks the default partition, want at most a batch of 2", left)
	}
	write("MVLAST-5")
	step(func(tx pgx.Tx) error {
		_, err := attachMeaningVectorPartitionInTx(ctx, tx, p.key, 2)
		return err
	})
	if newer := p.rows(t, `select id from public.`+p.partition+` where embedding = array_fill(0.02::real, array[1536])::halfvec(1536) order by id`); !slices.Equal(newer, []string{"MVLAST-1", "MVLAST-2", "MVLAST-3", "MVLAST-5"}) {
		t.Errorf("the attached partition holds the newer vectors of %q, want those of 1, 2, 3 and 5", newer)
	}
}

func (p partitionedProject) startWayBack(t *testing.T) {
	t.Helper()
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	execFixture(t, t.Context(), p.db, "note each vector that leaves the default partition", `create table public.moves_back (step xid8, exclusive boolean);
		create function public.note_move() returns trigger language plpgsql as $$ begin
			insert into public.moves_back values (pg_current_xact_id(), exists (select from pg_locks where pid = pg_backend_pid() and granted
				and relation = 'public.meaning_vectors_default'::regclass and mode = 'AccessExclusiveLock'));
			return null;
		end $$;
		create trigger note_move after delete on public.meaning_vectors_default for each row when (old.project_key = '`+p.key+`') execute function public.note_move()`)
}

func (p partitionedProject) requireOnlyABatchUnderTheLock(t *testing.T, batch int) {
	t.Helper()
	if moved := repairCount(t, p.db, `select coalesce(max(vectors), 0) from (select count(*) as vectors from public.moves_back where exclusive group by step) steps`); moved > batch {
		t.Errorf("one step moved %d vectors while it had the default partition locked exclusively, want at most a batch of %d", moved, batch)
	}
	if !p.attached(t) {
		t.Error("the partition is not attached")
	}
}

func (p partitionedProject) hold(t *testing.T, ctx context.Context, ids ...string) pgx.Tx {
	t.Helper()
	writer, err := p.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.WithoutCancel(ctx)) })
	if held, err := writer.Exec(ctx, `select from public.meaning_vectors_default where id = any($1) for update`, ids); err != nil || held.RowsAffected() != int64(len(ids)) {
		t.Fatalf("the writer holds %d vectors (%v), want %d", held.RowsAffected(), err, len(ids))
	}
	return writer
}

func TestTwoWorkersOnTheSameWayBackMoveOnlyABatchUnderTheLock(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVTWO", 9)
	p.startWayBack(t)
	first, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.WithoutCancel(ctx)) }()
	if next, err := attachMeaningVectorPartitionInTx(ctx, first, p.key, 2); err != nil || next != fillMeaningVectors {
		t.Fatalf("the first worker's step: next %d, %v", next, err)
	}
	passed := make(chan error, 1)
	go func() { passed <- p.pass(2).run(ctx) }()
	testwait.Until(t, "the second worker to wait for the first one's step", func() (int, bool) {
		return p.waitingFor(t, int(first.Conn().PgConn().PID()))
	})
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second worker's pass", passed); err != nil {
		t.Fatal(err)
	}
	p.requireOnlyABatchUnderTheLock(t, 2)
	p.requireVectors(t, "after both workers", p.partition, "", "")
}

func TestVectorsThatAWriterLetsGoBeforeTheAttachMoveInBatches(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVFREED", 6)
	p.startWayBack(t)
	p.takeSlice(t, 2)
	writer := p.hold(t, ctx, "MVFREED-1", "MVFREED-2", "MVFREED-3", "MVFREED-4", "MVFREED-5")
	back := &meaningVectorReturn{key: p.key, step: fillMeaningVectors}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return back.fill(ctx, tx, 2) }); err != nil {
		t.Fatal(err)
	}
	if moved := p.rowsIn(t, p.partition); moved != 1 {
		t.Fatalf("the step beside the writer moved %d vectors, want the one that is free", moved)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if done, err := back.run(ctx, db, 2, time.Now().Add(time.Hour)); err != nil || !done {
		t.Fatalf("the rest of the way back: done %t, %v", done, err)
	}
	p.requireOnlyABatchUnderTheLock(t, 2)
	p.requireVectors(t, "after the way back", p.partition, "", "")
}

func TestVectorsCommittedWhileTheAttachWaitsMoveInBatches(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVLATE", 6)
	p.startWayBack(t)
	p.takeSlice(t, 2)
	back := &meaningVectorReturn{key: p.key, step: fillMeaningVectors}
	written := []string{"MVLATE-1", "MVLATE-2", "MVLATE-3", "MVLATE-4", "MVLATE-5"}
	for waited := false; !waited; {
		for back.step == fillMeaningVectors {
			if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return back.fill(ctx, tx, 2) }); err != nil {
				t.Fatal(err)
			}
		}
		writer, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(ctx, `update embeddings set embedding = array_fill(0.02::real, array[1536])::vector where kind = 'issue' and id = any($1)`, written); err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() {
			_, err := back.run(ctx, db, 2, time.Now().Add(time.Hour))
			ended <- err
		}()
		testwait.Until(t, "the attach to wait for the writer", func() (int, bool) {
			return p.waitingFor(t, int(writer.Conn().PgConn().PID()))
		})
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		switch err := testwait.Receive(t, "the rest of the way back", ended); {
		case err == nil:
			waited = true
		case errors.Is(err, errMeaningVectorPartitionsBusy):
			back = &meaningVectorReturn{key: p.key, step: fillMeaningVectors}
		default:
			t.Fatal(err)
		}
	}
	p.requireOnlyABatchUnderTheLock(t, 2)
	newer := p.rows(t, `select id from public.`+p.partition+` where embedding = array_fill(0.02::real, array[1536])::halfvec(1536) order by id`)
	if !slices.Equal(newer, written) {
		t.Errorf("the partition holds the newer vectors of %q, want those of %q", newer, written)
	}
}

func TestAnAttachWaitsForNoOtherServersAttach(t *testing.T) {
	t.Parallel()
	const holdKey = "7815264099343"
	for name, same := range map[string]bool{"of another project": false, "of the same project": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			first, second := seedPartitionedProject(t, db, "MVFIRST", 3), seedPartitionedProject(t, db, "MVSECOND", 3)
			if same {
				second = first
			}
			execFixture(t, ctx, db, "hold the first attach before its exclusive lock", `create function public.hold_the_attach() returns event_trigger language plpgsql as $$ begin
					if current_query() like 'create table "public"."`+first.partition+`" %' then
						perform set_config('lock_timeout', '0', true);
						perform pg_advisory_xact_lock(`+holdKey+`);
						perform set_config('lock_timeout', '500ms', true);
					end if;
				end $$;
				create event trigger hold_the_attach on ddl_command_start execute function public.hold_the_attach()`)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, holder, `select pg_advisory_xact_lock(`+holdKey+`)`)

			begin := func(p partitionedProject) <-chan error {
				ended := make(chan error, 1)
				go func() {
					_, err := (&meaningVectorReturn{key: p.key, step: attachMeaningVectors}).run(ctx, db, 10, time.Now().Add(time.Hour))
					ended <- err
				}()
				return ended
			}
			firstEnded := begin(first)
			held := testwait.Until(t, "the first attach to stand before its exclusive lock", func() (int, bool) {
				return first.waitingFor(t, int(holder.Conn().PgConn().PID()))
			})
			secondEnded := begin(second)
			testwait.Until(t, "the second attach to wait for the first one", func() (int, bool) {
				return first.waitingFor(t, held)
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the first attach", firstEnded); err != nil {
				t.Errorf("the first attach, with the second one behind it: %v", err)
			}
			if err := testwait.Receive(t, "the second attach", secondEnded); err != nil {
				t.Errorf("the second attach: %v", err)
			}
			for _, p := range []partitionedProject{first, second} {
				if !p.attached(t) {
					t.Errorf("the partition of %s is not attached", p.key)
				}
			}
		})
	}
}

func (p partitionedProject) readsOfTheAttach(ctx context.Context, tx pgx.Tx) (rows, looks int, err error) {
	reads := func() (rows, looks int, err error) {
		err = tx.QueryRow(ctx, `select seq_tup_read, idx_scan from pg_stat_xact_user_tables where relid = 'public.meaning_vectors_default'::regclass`).Scan(&rows, &looks)
		return rows, looks, err
	}
	rowsBefore, looksBefore, err := reads()
	if err != nil {
		return 0, 0, err
	}
	if _, err := attachMeaningVectorPartitionInTx(ctx, tx, p.key, 500); err != nil {
		return 0, 0, err
	}
	rows, looks, err = reads()
	return rows - rowsBefore, looks - looksBefore, err
}

func TestTheAttachDoesNotReadOtherProjectsVectorsToFindItsOwn(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVINDEX", 4)
	execFixture(t, ctx, db, "keep the statistics from before the batches", `alter table meaning_vectors_default set (autovacuum_enabled = off)`)
	execFixture(t, ctx, db, "add the other project's vectors", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select key, 'issue', key || '-' || n, key || '-' || n, 'user', 'test', array_fill(0.01::real, array[1536])::halfvec(1536)
		from unnest(array['MVINDEX', 'MVBESIDE']) key, generate_series(10, 2000) n`)
	execFixture(t, ctx, db, "record the statistics", `analyze meaning_vectors_default`)
	execFixture(t, ctx, db, "leave only the first vectors in the default partition", `delete from meaning_vectors_default where project_key = 'MVINDEX' and split_part(id, '-', 2)::int >= 10`)
	unrelated := repairCount(t, db, `select count(*) from meaning_vectors_default where project_key <> 'MVINDEX'`)
	var read int
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		read, _, err = p.readsOfTheAttach(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if read > unrelated {
		t.Errorf("the attach read %d rows of the default partition one after the other, want at most the %d of other projects, which PostgreSQL checks once", read, unrelated)
	}
	p.requireVectors(t, "after the attach", p.partition, "", "")
}

func TestTheAttachLooksForTheVectorsOnceUnderTheOwnerLock(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVLOOK", 4)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockOwner(ctx, holder, ProjectOwner(p.key)); err != nil {
		t.Fatal(err)
	}
	type result struct {
		looks int
		err   error
	}
	ended := make(chan result, 1)
	go func() {
		for {
			var r result
			r.err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
					return err
				}
				_, looks, err := p.readsOfTheAttach(ctx, tx)
				r.looks = looks
				return err
			})
			if !ReadSQLState(r.err).Is(pgerrcode.LockNotAvailable) {
				ended <- r
				return
			}
		}
	}()
	looked := testwait.Until(t, "the attach to wait for the project's owner lock", func() (looked, waits bool) {
		if err := db.Pool.QueryRow(ctx, `select coalesce(bool_or(exists (select from pg_locks looked where looked.pid = waiting.pid and looked.granted
				and looked.mode = 'AccessShareLock' and looked.relation = 'public.meaning_vectors_default'::regclass)), false), count(*) > 0
			from pg_locks waiting where not waiting.granted and waiting.locktype = 'advisory' and $1 = any(pg_blocking_pids(waiting.pid))`,
			int(holder.Conn().PgConn().PID())).Scan(&looked, &waits); err != nil {
			t.Fatal(err)
		}
		return looked, waits
	})
	if !looked {
		t.Error("the attach waits for the project's owner lock before it has looked for the vectors")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	r := testwait.Receive(t, "the attach", ended)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.looks != 2 {
		t.Errorf("the attach looked for the project's vectors %d times, want 2: before the owner lock and under it", r.looks)
	}
	p.requireVectors(t, "after the attach", p.partition, "", "")
}

func TestTheWayBackEndsWhileAWriterHoldsMoreThanABatch(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVKEPT", 9)
	p.startWayBack(t)
	writer := p.hold(t, ctx, "MVKEPT-1", "MVKEPT-2", "MVKEPT-3", "MVKEPT-4", "MVKEPT-5")
	pass := p.pass(2)
	pass.slice = time.Hour
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := pass.run(bounded); err != nil {
		t.Errorf("the pass beside a writer that holds 5 of 9 vectors did not end by itself: %v", err)
	}
	if moved := p.rowsIn(t, p.partition); moved != 4 || p.attached(t) {
		t.Errorf("beside the writer the pass moved %d vectors, attached = %t, want the 4 free ones and no attach", moved, p.attached(t))
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	p.runPass(t, 2)
	p.requireOnlyABatchUnderTheLock(t, 2)
	p.requireVectors(t, "after the pass that comes next", p.partition, "", "")
}

func TestTheQuestionForAProjectsNamesWaitsForNoLockOnAPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	p, other := seedPartitionedProject(t, db, "MVASKED", 1), seedPartitionedProject(t, db, "MVOTHER", 1)
	p.attach(t)
	p.hide(t)
	holder, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	readerSQL(t, holder, `lock table public.`+other.partition+` in access exclusive mode`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if held, err := db.MeaningVectorNamesHoldKey(ctx, p.key); err != nil || held {
		t.Errorf("beside a lock on another project's partition MeaningVectorNamesHoldKey = %t (%v), want false", held, err)
	}
}

func TestTheWayBackPassesOverAVectorThatAWriterHolds(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVBUSY", 5)
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	p.takeSlice(t, 2)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `delete from embeddings where kind = 'issue' and id = 'MVBUSY-1'`)
	p.takeSlice(t, 2)
	p.takeSlice(t, 2)
	if moved := p.rowsIn(t, p.partition); moved != 4 {
		t.Errorf("beside a writer that holds one of 5 vectors the way back has moved %d, want the other 4", moved)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	p.runPass(t, 2)
	if left := p.rowsIn(t, p.partition); left != 4 || !p.attached(t) {
		t.Errorf("after the way back the partition holds %d vectors, attached %t, want 4 and true", left, p.attached(t))
	}
}

func TestAMoveOutlastsAVacuumAndHoldsUpNoWriterMeanwhile(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name      string
		vacuumed  func(p partitionedProject) string
		before    func(t *testing.T, p partitionedProject)
		partition bool
	}{
		{name: "the detach waits for the partition", vacuumed: partitionedProject.partitionTable, before: func(t *testing.T, p partitionedProject) {
			p.record(t, "private", 1, "committed")
		}},
		{name: "the drop waits for the detached table", vacuumed: partitionedProject.partitionTable, before: func(t *testing.T, p partitionedProject) {
			p.record(t, "private", 1, "committed")
			p.step(t)
		}},
		{name: "the drop of the graph waits for the detached table", partition: true, vacuumed: partitionedProject.partitionTable, before: func(t *testing.T, p partitionedProject) {
			p.record(t, "private", 1, "committed")
			p.step(t)
			p.step(t)
			p.record(t, "public", 2, "cancelled")
		}},
		{name: "the attach waits for the default partition", partition: true, vacuumed: func(partitionedProject) string { return "meaning_vectors_default" }, before: func(t *testing.T, p partitionedProject) {
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
		}},
		{name: "the attach waits for the detached table", partition: true, vacuumed: partitionedProject.partitionTable, before: func(t *testing.T, p partitionedProject) {
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
			p.takeSlice(t, 2)
			back := &meaningVectorReturn{key: p.key, step: fillMeaningVectors}
			for back.step == fillMeaningVectors {
				if err := pgx.BeginFunc(t.Context(), p.db.Pool, func(tx pgx.Tx) error { return back.fill(t.Context(), tx, 2) }); err != nil {
					t.Fatal(err)
				}
			}
			if p.attached(t) {
				t.Fatal("the partition is attached before the vacuum, want the attach left")
			}
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			execFixture(t, ctx, db, "make another private project", `insert into projects (key, name, default_assignee, visibility) values ('MVWRITER', 'Writer', 'alice@example.test', 'private')`)
			p := seedPartitionedProject(t, db, "MVVACUUM", 5)
			p.attach(t)
			step.before(t, p)
			vacuum, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = vacuum.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, vacuum, `lock table public.`+step.vacuumed(p)+` in share update exclusive mode`)
			passed := make(chan error, 1)
			go func() { passed <- p.pass(2).run(ctx) }()
			testwait.Until(t, "the step to wait for the vacuum", func() (int, bool) {
				return p.waitingFor(t, int(vacuum.Conn().PgConn().PID()))
			})
			if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
					return err
				}
				if err := LockOwner(ctx, tx, ProjectOwner(p.key)); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
					values ('MVWRITER', 'issue', 'MVWRITER-1', 'MVWRITER-1', 'test', array_fill(0.01::real, array[1536])::halfvec(1536))`)
				return err
			}); err != nil {
				t.Errorf("a write that takes the project's owner lock and writes to the default partition, while the step waits for the vacuum: %v", err)
			}
			readerSQL(t, vacuum, `select pg_sleep(0.7)`)
			if err := vacuum.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the pass", passed); err != nil {
				t.Fatal(err)
			}
			home := "meaning_vectors_default"
			if step.partition {
				home = p.partition
			}
			if stands := repairCount(t, db, `select count(*) from pg_class where relname = $1`, p.partition) == 1; stands != step.partition || p.attached(t) != step.partition {
				t.Errorf("after the vacuum and the pass the partition stands = %t, attached = %t, want both %t", stands, p.attached(t), step.partition)
			}
			p.requireVectors(t, "after the vacuum and the pass", home, "", "")
		})
	}
}

func TestTheWayBackDropsTheGraphOnlyBeforeItMovesAVector(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "switched back before a vector moved", true: "switched back halfway"}[moved], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			p := seedPartitionedProject(t, db, "MVGRAPH", 5)
			p.attach(t)
			graph := func() string {
				return p.rows(t, `select coalesce(to_regclass('public.meaning_vectors_p_mvgraph_issue_hnsw')::oid::text, 'none')`)[0]
			}
			first := graph()
			p.record(t, "private", 1, "preparing")
			p.step(t)
			if moved {
				p.step(t)
			}
			p.record(t, "public", 2, "cancelled")
			p.takeSlice(t, 2)
			want := first
			if moved {
				want = "none"
			}
			if left := graph(); first == "none" || left != want {
				t.Errorf("after the first step back the graph is %s, want %s, and it was %s", left, want, first)
			}
			p.jobs(t)
			p.repair(t)
			p.requireVectors(t, "after the way back", p.partition, "", "")
			if graph() == "none" {
				t.Error("after the way back and the index job the partition has no graph")
			}
		})
	}
}
