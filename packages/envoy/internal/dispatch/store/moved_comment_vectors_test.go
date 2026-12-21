package store_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
//   - After each migration from the first mirror trigger migration to the last one before the copy,
//     the base writes by SQL a message, a comment_block window of the comment the mirror inserted,
//     as its tick writes one, and then a vector on it, as its embed scan commits one.
//   - After the copy: the vector copy's twin of a window embedded before the migrations; the park
//     twin of a window pending at them, and its vector; a moved post of a project made later, whose
//     copy is in the default partition; a base window the mirror twins, and the vector a base scan
//     commits on the message row, which the mirror carries; a release-1 reply's pending window and
//     its later vector; a text rewrite that keeps the old vector pending; a claim and an extension
//     of the claim on that window, which leave its copy's row where it was; a re-embed; a model
//     change; the coverage pass's drop of another embedder's vectors and the queue's embed of them
//     again; a window an edit drops; the base's delete of a moved post, whose tombstone takes its
//     windows; release 1's delete of one; a direct delete of a marked comment, which leaves its
//     windows and takes their copies; a moved direct post's window, which has no project and no
//     copy; an unmarked release-1 post's window, which has no copy; and a truncate of embeddings.
//
// The partitions of projects made after the migrations, which a background pass makes and fills
// from the default partition, are not this test's.
//
// Production change that fails it: the copy triggers dropped (a mirrored base write leaves no
// copy); embeddings_moved_copy without its delete on an update that clears the vector (the cleared
// window's copy stays); comments_moved_delete_key without its delete branch (the directly deleted
// comment's copies stay); or the copy triggers created after the first mirror trigger migration
// (the base's window written in between has no copy).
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

	p.migrateOneAtATime(migrationsIn(migrations, 0, movedFirstMirrorTriggerMigration), nil)
	p.migrateOneAtATime(migrationsIn(migrations, movedFirstMirrorTriggerMigration, movedCommentsCopyMigration), func(version int) {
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
	p.expectCopies("after the copy")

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

	deps := embedqueue.Deps{Store: p.database, Embedder: embed.NewDev()}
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
