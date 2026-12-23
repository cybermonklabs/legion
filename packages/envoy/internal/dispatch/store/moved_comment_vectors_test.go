package store_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// movedCopies is what moved_comment_vectors holds, or must hold, by window id: the comment, the
// project, a digest of the vector, the covered blocks, the model, embedded_at, embedded_hash,
// content_hash and the partition that holds the copy.
func (p *mirrorPosts) movedCopies(query string) map[string]string {
	p.t.Helper()
	rows := p.values(query)
	copies := make(map[string]string, len(rows))
	for _, row := range rows {
		id, columns, _ := strings.Cut(row, " ")
		copies[id] = columns
	}
	return copies
}

// expectCopies holds moved_comment_vectors to the comment_block windows marked moved that hold a
// vector, a model and a project and whose comment still stands, column by column, each copy in its
// project's own partition, or in the default one for a project made after the partitions were.
func (p *mirrorPosts) expectCopies(what string) {
	p.t.Helper()
	want := p.movedCopies(`
		select e.id || ' ' || row(split_part(split_part(e.id, '#', 1), '/', 2), e.project_key, md5(e.embedding::text), e.covers,
		                          e.model, e.embedded_at, e.embedded_hash, e.content_hash,
		                          coalesce(to_regclass(moved_comment_vectors_partition_name(e.project_key))::text,
		                                   'moved_comment_vectors_default'))::text
		from embeddings e
		where e.kind = 'comment_block' and e.moved and e.embedding is not null and e.model is not null
		  and e.project_key is not null
		  and exists (select from comments c where c.id::text = split_part(split_part(e.id, '#', 1), '/', 2))`)
	held := p.movedCopies(`
		select v.id || ' ' || row(v.comment_id::text, v.project_key, md5(v.embedding::text), v.covers, v.model, v.embedded_at,
		                          v.embedded_hash, v.content_hash, v.tableoid::regclass::text)::text
		from moved_comment_vectors v`)
	for id, columns := range want {
		switch copied, ok := held[id]; {
		case !ok:
			p.t.Errorf("%s: moved_comment_vectors holds no copy of window %s, want %s", what, id, columns)
		case copied != columns:
			p.t.Errorf("%s: moved_comment_vectors holds %s of window %s, want %s", what, copied, id, columns)
		}
	}
	for id, copied := range held {
		if _, ok := want[id]; !ok {
			p.t.Errorf("%s: moved_comment_vectors holds %s of window %s, which no marked window with a vector, a project and a comment stands for",
				what, copied, id)
		}
	}
}

// expectCopy holds whether moved_comment_vectors holds a copy of window id to want, so a row the
// comparison would pass with both sides empty fails.
func (p *mirrorPosts) expectCopy(what, id string, want bool) {
	p.t.Helper()
	if copied := p.value(p.t, `select exists (select from moved_comment_vectors where id = $1)::text`, id); copied != fmt.Sprint(want) {
		p.t.Errorf("%s: moved_comment_vectors holds a copy of window %s: %s, want %t", what, id, copied, want)
	}
}

// TestTheMovedCopiesFollowTheirWindows writes the windows of moved posts as each build writes them,
// on a database it migrates one migration at a time, and after each write holds
// moved_comment_vectors to the comment_block windows marked moved that hold a vector and a project
// and whose comment stands (expectCopies), in their projects' partitions.
//   - After each migration from the arm (movedFirstCarryMigration) to the last one
//     before the copy, the base writes by SQL a message, a comment_block window of the comment the
//     mirror inserted, as its tick writes one, and then a vector on it, as its embed scan commits
//     one.
//   - Right after the migrations, the partition step envoy-dispatch migrate and a step-off boot
//     run, which moves the copies of the migration window into MIRROR's own partition, and the
//     repair of the posts it queues.
//   - After the copy: the vector copy's twin of a window embedded before the migrations; the park
//     twin of a window pending at them, and its vector; a moved post of a project made later, whose
//     copy is in the default partition; the attach of that project's partition, held after it has
//     locked the default partition, meeting a base delete of that post and an embed of another's
//     window, both planned against the partition map before the attach: the embed fails with
//     SQLSTATE 23514 and its rows wait for their claim's end, after which it copies the window into
//     the project's partition, and the delete deletes nothing in the default partition and leaves
//     the post's copy in the project's partition until the attach's queued repair takes it; a base
//     window the mirror twins, and the vector a base scan commits on the message row, which the
//     mirror carries; a release-1 reply's pending window and its later vector; a text rewrite that
//     keeps the old vector pending; a claim and an extension of the claim on that window, which
//     leave its copy's row where it was; a re-embed; a model change; the coverage pass's drop of
//     another embedder's vectors and the queue's embed of them again; a window an edit drops; the
//     base's delete of a moved post, whose tombstone takes its windows; release 1's delete of one; a
//     direct delete of a marked comment, which leaves its windows and takes their copies; a moved
//     direct post's window, which has no project and no copy; an unmarked release-1 post's window,
//     which has no copy; and a truncate of embeddings.
//
// Production change that fails it: the copy triggers dropped (a mirrored base write leaves no
// copy); embeddings_moved_copy without its delete on an update that clears the vector (the cleared
// window's copy stays); comments_moved_delete_key without its delete branch (the directly deleted
// comment's copies stay); the copy triggers created after the arm (the base's window
// written in between has no copy); or no repair of the posts an attach moved
// (RepairMovedCommentVectors: the deleted post's copy stays).
func TestTheMovedCopiesFollowTheirWindows(t *testing.T) {
	t.Parallel()
	p, migrations := openMovedWindowPosts(t)
	posts := 0
	post := func() string {
		posts++
		return movedPostID(posts)
	}

	parked, embedded := post(), post()
	p.baseMessage(parked, "MIRROR-1", "A post whose window waits for its vector.")
	p.baseWindow("message", parked, "b1", "A post whose window waits for its vector.")
	p.baseMessage(embedded, "MIRROR-1", "A post whose window holds a vector.")
	p.baseWindow("message", embedded, "b1", "A post whose window holds a vector.")
	p.embedWindow("message_block", windowOf("message", embedded, "b1"), "base-model", 0.5)

	p.migrateOneAtATime(migrationsIn(migrations, 0, movedFirstCarryMigration), nil)
	p.migrateOneAtATime(migrationsIn(migrations, movedFirstCarryMigration, movedCommentsCopyMigration), func(version int) {
		at := func(what string) string { return fmt.Sprintf("after migration %d, %s", version, what) }
		message := post()
		p.baseMessage(message, "MIRROR-1", "A message the base writes in the migration window.")
		p.baseWindow("comment", message, "b1", "A message the base writes in the migration window.")
		p.expectCopies(at("the base's pending comment_block window of the comment the mirror inserted"))
		p.embedWindow("comment_block", windowOf("comment", message, "b1"), "base-model", 0.25)
		p.expectCopy(at("the base's vector on that window"), windowOf("comment", message, "b1"), true)
		p.expectCopies(at("the base's vector on that window"))
	})
	p.migrateOneAtATime(migrationsIn(migrations, movedCommentsCopyMigration, math.MaxInt), nil)
	// Right after the migrations, envoy-dispatch migrate or a step-off boot gives each project its
	// partition (cmd/dispatch's ensureMovedCommentVectorPartitions): the copies the base wrote in the
	// migration window move out of the default, and the attach queues their posts for repair.
	if err := p.database.EnsureMovedCommentVectorPartitions(p.ctx); err != nil {
		t.Fatalf("give each project its partition after the migrations: %v", err)
	}
	if partition := p.value(t, `select coalesce(to_regclass(moved_comment_vectors_partition_name('MIRROR'))::text, '<none>')`); partition != "moved_comment_vectors_p_mirror" {
		t.Fatalf("after the partition step MIRROR's partition is %s, want moved_comment_vectors_p_mirror", partition)
	}
	queued := p.value(t, `select count(distinct comment_id)::text from moved_comment_vector_repairs`)
	if queued == "0" {
		t.Fatal("the partition step queued no post: the base wrote no copy in the migration window for it to move")
	}
	if repaired, err := store.RepairMovedCommentVectors(p.ctx, p.database.Pool, store.MovedCommentVectorRepairBatch); err != nil || fmt.Sprint(repaired) != queued {
		t.Fatalf("the repair of the posts the partition step moved repaired %d posts (%v), want %s", repaired, err, queued)
	}
	p.expectCopies("after the copy and the partition step")

	p.copyMovedVectors()
	p.expectCopy("the vector copy's twin of the embedded window", windowOf("comment", embedded, "b1"), true)
	p.expectCopies("after the vector copy")
	parkTwin := windowOf("comment", parked, "b1")
	p.expectCopy("the park twin before its vector", parkTwin, false)
	p.embedWindow("comment_block", parkTwin, "test-model", 0.75)
	p.expectCopy("the park twin's vector", parkTwin, true)
	p.expectCopies("the park twin's vector")

	p.exec("make a project after the migrations", `insert into projects (key, name, default_assignee) values ('LATER', 'Later', 'alice')`)
	p.exec("make its issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('LATER-1', 'LATER', 1, 'Later', $1, 'U0001')`, mirrorAlice)
	later := post()
	p.baseMessage(later, "LATER-1", "A post on a project made after the migrations.")
	p.baseWindow("message", later, "b1", "A post on a project made after the migrations.")
	p.embedWindow("comment_block", windowOf("comment", later, "b1"), "test-model", 0.25)
	if partition := p.value(t, `select coalesce((select tableoid::regclass::text from moved_comment_vectors where id = $1), '<no copy>')`,
		windowOf("comment", later, "b1")); partition != "moved_comment_vectors_default" {
		t.Errorf("the copy of a window of project LATER, made after the migrations, is in %s, want the default partition", partition)
	}
	p.expectCopies("a moved post of a project made later")

	// The attach of LATER's partition, held after it has locked the default partition and moved
	// LATER's copies into the new partition (a trigger on the queue of repairs it then writes waits
	// for gate), meets a base delete of a moved post and a vector write of another, each issued then
	// and so planned against the partition map before the attach: a write issued before it would
	// hold the default partition and time the attach out under its 500 ms.
	deps := embedqueue.Deps{Store: p.database, Embedder: embed.NewDev()}
	laterWindow := windowOf("comment", later, "b1")
	pending := post()
	pendingWindow := windowOf("comment", pending, "b1")
	p.baseMessage(pending, "LATER-1", "A second post on the project made after the migrations.")
	p.baseWindow("message", pending, "b1", "A second post on the project made after the migrations.")
	p.expectCopy("the pending window of LATER's second post", pendingWindow, false)
	gate, err := p.database.Pool.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	var gatePID int
	if err := gate.QueryRow(p.ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(p.ctx, `select pg_advisory_xact_lock(672253567)`); err != nil {
		t.Fatal(err)
	}
	p.exec("hold the attach at its queue of repairs", `create function public.test_hold_moved_attach() returns trigger language plpgsql as $$
		begin
		  perform set_config('lock_timeout', '0', true);
		  perform pg_advisory_xact_lock(672253567);
		  return new;
		end $$;
		create trigger test_hold_moved_attach before insert on public.moved_comment_vector_repairs
		for each row execute function public.test_hold_moved_attach()`)
	attached := make(chan error, 1)
	go func() { attached <- p.database.EnsureMovedCommentVectorPartitions(p.ctx) }()
	testwait.Eventually(t, "the attach to reach its queue of repairs holding the default partition", func() bool {
		var held bool
		if err := p.database.Pool.QueryRow(p.ctx, `select exists (select from pg_stat_activity
			where $1::int = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`
			  and query like '%moved_comment_vector_repairs%')`, gatePID).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	})
	deleted := make(chan error, 1)
	go func() {
		deleted <- pgx.BeginFunc(p.ctx, p.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(p.ctx, `insert into post_body_history (message_id, body, edited_by) select id, body, $2 from messages where id = $1`,
				later, mirrorAlice); err != nil {
				return err
			}
			if _, err := tx.Exec(p.ctx, `update messages set body = '', deleted_at = now(), deleted_by = $2 where id = $1`, later, mirrorAlice); err != nil {
				return err
			}
			if err := storetest.IndexBaseMessage(p.ctx, tx, later, time.Now(), mirrorOrigins); err != nil {
				return err
			}
			return storetest.TombstoneBaseMessage(p.ctx, tx, later)
		})
	}()
	vectored := make(chan error, 1)
	go func() {
		_, _, _, _, err := embedqueue.ProcessBatch(p.ctx, deps)
		vectored <- err
	}()
	testwait.Eventually(t, "the base's delete and the embed to wait for the default partition", func() bool {
		var waiting int
		if err := p.database.Pool.QueryRow(p.ctx, `select count(distinct pid) from pg_locks
			where not granted and relation = 'public.moved_comment_vectors_default'::regclass`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 2
	})
	if err := gate.Rollback(p.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the attach of LATER's partition", attached); err != nil {
		t.Fatalf("give LATER its partition: %v", err)
	}
	if err := testwait.Receive(t, "the base's delete of "+later, deleted); err != nil {
		t.Fatalf("the base's delete of %s, planned before the attach: %v", later, err)
	}
	if err := testwait.Receive(t, "the embed of "+pendingWindow, vectored); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("the embed of %s, planned before the attach, ended with %v, want SQLSTATE %s", pendingWindow, err, pgerrcode.CheckViolation)
	}
	p.exec("drop the attach's hold", `drop trigger test_hold_moved_attach on public.moved_comment_vector_repairs; drop function public.test_hold_moved_attach()`)
	if partition := p.value(t, `select coalesce(to_regclass(moved_comment_vectors_partition_name('LATER'))::text, '<none>')`); partition != "moved_comment_vectors_p_later" {
		t.Fatalf("after the attach LATER's partition is %s, want moved_comment_vectors_p_later", partition)
	}
	if left := p.value(t, `select count(*)::text from moved_comment_vectors_default where project_key = 'LATER'`); left != "0" {
		t.Errorf("after the attach the default partition holds %s copies of LATER, want none", left)
	}
	if row := p.value(t, `select (select count(*) from embeddings where kind = 'comment_block' and id = $1)::text || ' ' ||
		coalesce((select tableoid::regclass::text from moved_comment_vectors where id = $1), '<no copy>')`, laterWindow); row != "0 moved_comment_vectors_p_later" {
		t.Errorf("after the base's delete planned before the attach, %s's window count and copy read %q, want its window gone and its copy left in LATER's partition",
			later, row)
	}
	if row := p.value(t, `select (embedding is null)::text || ' ' || (next_attempt_at > now() + interval '1 minute')::text || ' ' || attempt_count::text
		from embeddings where kind = 'comment_block' and id = $1`, pendingWindow); row != "true true 0" {
		t.Errorf("after the failed embed %s reads vector unset, claimed and attempt count %q, want %q: tried again only when its claim ends", pendingWindow, row, "true true 0")
	}
	p.expectCopy("the window whose embed the attach failed", pendingWindow, false)
	if ended := p.exec("end the claims of the failed embed's rows, as their claim's end does", `
		update embeddings set next_attempt_at = now() where embedded_hash is distinct from content_hash and next_attempt_at > now()`); ended == 0 {
		t.Fatal("the failed embed left no claimed row")
	}
	p.embedPending(deps)
	if partition := p.value(t, `select coalesce((select tableoid::regclass::text from moved_comment_vectors where id = $1), '<no copy>')`,
		pendingWindow); partition != "moved_comment_vectors_p_later" {
		t.Errorf("the embed tried again after the attach copied %s into %s, want LATER's partition", pendingWindow, partition)
	}
	if repaired, err := store.RepairMovedCommentVectors(p.ctx, p.database.Pool, store.MovedCommentVectorRepairBatch); err != nil || repaired != 1 {
		t.Errorf("the repair of the attach's queued posts repaired %d posts (%v), want %s's", repaired, err, later)
	}
	p.expectCopy("the deleted post's window after the repair", laterWindow, false)
	p.expectCopies("the attach of a later project's partition, its writes planned before it and its repair")

	mirrored := post()
	p.baseMessage(mirrored, "MIRROR-1", "A post the base writes after the copy.")
	p.baseWindow("message", mirrored, "b1", "A post the base writes after the copy.")
	p.expectCopies("the twin of the base's pending window")
	p.embedWindow("message_block", windowOf("message", mirrored, "b1"), "base-model", 0.5)
	p.expectCopy("the vector a base scan commits on the message window, mirrored to its twin", windowOf("comment", mirrored, "b1"), true)
	p.expectCopies("the vector a base scan commits on the message window")

	reply := post()
	replyWindow := windowOf("comment", reply, "b1")
	p.releaseOnePost(reply, "MIRROR-1", "", embedded, "A reply release 1 writes in the moved thread.")
	p.index(refs.ItemComment, reply)
	p.windows(refs.ItemComment, reply)
	p.expectCopy("release 1's reply's pending window", replyWindow, false)
	p.expectCopies("release 1's reply's pending window")
	p.embedWindow("comment_block", replyWindow, "test-model", 0.25)
	p.expectCopy("the vector of release 1's reply's window", replyWindow, true)
	p.expectCopies("the vector of release 1's reply's window")

	p.releaseOneEdit(reply, "A reply release 1 writes in the moved thread, rewritten.\n\n# A second part\n\nIts own window.")
	p.windows(refs.ItemComment, reply)
	if pending := p.value(t, `
		select (embedding is not null and embedded_hash is distinct from content_hash)::text
		from embeddings where kind = 'comment_block' and id = $1`, replyWindow); pending != "true" {
		t.Errorf("after the text rewrite %s holds its old vector pending: %s, want true", replyWindow, pending)
	}
	p.expectCopies("a text rewrite that keeps the old vector pending")

	location := func() string {
		return p.value(t, `select coalesce((select ctid::text from moved_comment_vectors where id = $1), '<no copy>')`, replyWindow)
	}
	before := location()
	if claimed := p.exec("claim the pending window as the scan does (embedqueue's scanPending)", `
		with head as (
			select kind, id from embeddings
			where kind = 'comment_block' and id = $1 and embedded_hash is distinct from content_hash and next_attempt_at <= now() and not dead
			for update skip locked
		)
		update embeddings e set next_attempt_at = now() + interval '10 minutes'
		from head where e.kind = head.kind and e.id = head.id`, replyWindow); claimed != 1 {
		t.Fatalf("the scan's claim of %s changed %d rows, want 1", replyWindow, claimed)
	}
	if extended := p.exec("extend the claim as extendClaim does", `
		update embeddings e set next_attempt_at = now() + interval '10 minutes'
		where e.kind = 'comment_block' and e.id = $1 and e.content_hash = (select content_hash from embeddings where kind = 'comment_block' and id = $1)`,
		replyWindow); extended != 1 {
		t.Fatalf("the claim's extension of %s changed %d rows, want 1", replyWindow, extended)
	}
	if after := location(); after != before {
		t.Errorf("a claim and its extension of %s moved its copy's row from %s to %s, want it left where it was", replyWindow, before, after)
	}
	p.expectCopies("a claim and an extension of the claim of a pending window that holds a vector")

	p.embedWindow("comment_block", replyWindow, "test-model", 0.5)
	p.expectCopies("a re-embed")
	p.embedWindow("comment_block", replyWindow, "other-model", 0.5)
	p.expectCopies("a model change")

	if err := embedqueue.Cover(p.ctx, deps); err != nil {
		t.Fatalf("run the coverage pass: %v", err)
	}
	p.expectCopy("the window whose vector the coverage pass dropped for another embedder's", replyWindow, false)
	p.expectCopies("the coverage pass's drop of another embedder's vectors")
	p.embedPending(deps)
	p.expectCopy("the window the queue embedded again", replyWindow, true)
	p.expectCopies("the queue's embed of the cleared windows")

	secondWindow := windowOf("comment", reply, "b2")
	p.expectCopy("the second window before the edit that drops it", secondWindow, true)
	p.releaseOneEdit(reply, "A reply release 1 writes in the moved thread, rewritten.")
	p.windows(refs.ItemComment, reply)
	p.expectCopy("the window an edit drops", secondWindow, false)
	p.expectCopies("a window an edit drops")

	p.deleteOn(refs.ItemMessage, embedded)
	p.expectCopy("the window of the post the base deleted", windowOf("comment", embedded, "b1"), false)
	p.expectCopies("the base's delete of a moved post")
	p.deleteOn(refs.ItemComment, parked)
	p.expectCopy("the window of the post release 1 deleted", parkTwin, false)
	p.expectCopies("release 1's delete of a moved post")

	mirroredWindow := windowOf("comment", mirrored, "b1")
	p.expectCopy("the window of the comment before its direct delete", mirroredWindow, true)
	p.exec("delete the marked comment directly", `delete from comments where id = $1`, mirrored)
	if stands := p.value(t, `select exists (select from embeddings where kind = 'comment_block' and id = $1)::text`, mirroredWindow); stands != "true" {
		t.Errorf("the direct delete of comment %s took its window %s, want the window left", mirrored, mirroredWindow)
	}
	p.expectCopy("the window of the comment deleted directly", mirroredWindow, false)
	p.expectCopies("a direct delete of a marked comment")

	direct := post()
	directWindow := windowOf("comment", direct, "b1")
	p.baseDirectMessage(direct, "s-direct", "A direct message the base writes.")
	p.baseWindow("message", direct, "b1", "A direct message the base writes.")
	p.embedWindow("comment_block", directWindow, "test-model", 0.25)
	if row := p.value(t, `select moved::text || ' ' || (embedding is not null)::text || ' ' || coalesce(project_key, '<none>')
		from embeddings where kind = 'comment_block' and id = $1`, directWindow); row != "true true <none>" {
		t.Errorf("the moved direct post's window %s reads moved, vector and project %q, want %q", directWindow, row, "true true <none>")
	}
	p.expectCopy("the moved direct post's window, which has no project", directWindow, false)
	p.expectCopies("a moved direct post's window")

	unmarked := post()
	unmarkedWindow := windowOf("comment", unmarked, "b1")
	p.releaseOnePost(unmarked, "MIRROR-1", "", "", "A conversation release 1 starts on the issue.")
	p.index(refs.ItemComment, unmarked)
	p.windows(refs.ItemComment, unmarked)
	p.embedWindow("comment_block", unmarkedWindow, "test-model", 0.25)
	if row := p.value(t, `select moved::text || ' ' || coalesce(project_key, '<none>') from embeddings where kind = 'comment_block' and id = $1`,
		unmarkedWindow); row != "false MIRROR" {
		t.Errorf("release 1's unmarked post's window %s reads moved and project %q, want %q", unmarkedWindow, row, "false MIRROR")
	}
	p.expectCopy("the window of release 1's unmarked post", unmarkedWindow, false)
	p.expectCopies("an unmarked release-1 post's window")

	p.exec("truncate embeddings", `truncate embeddings`)
	if left := p.value(t, `select count(*)::text from moved_comment_vectors`); left != "0" {
		t.Errorf("after a truncate of embeddings moved_comment_vectors holds %s copies, want none", left)
	}
	p.expectCopies("a truncate of embeddings")
}
