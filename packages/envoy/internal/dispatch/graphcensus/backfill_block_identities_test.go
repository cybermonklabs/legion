package graphcensus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// R5: a mention "runs from the comment, issue message or document block that holds it to the
// identity it points at". R9: a version a release before this one writes takes its tuples once,
// from the backfill or the block-index tick's catch-up.
//
// The store's own release states a document's blocks and their revision fence and no identity
// mention (migration 20261122100124). Three documents of CORE-1, each with one paragraph naming
// dave: the first indexed and stated by that release; the second by that release too, whose
// paragraph already mentions dave (a later pass of this release stated it); the third by this
// release. The backfill's block identity pass marks the first two owed this release's block index
// (store_owed_at, at the marking rule), which states the mention at the version each stands at,
// and sets identities_stated on both; the third holds it from its insert. The second is marked
// though its paragraph's node mentions dave already: the pass reads the text alone
// (blockNamesIdentity), since a version that release writes can name another identity beside one
// a mention stands to, and the index it owes appends no mention that stands. A second run reads no
// row. Its control is the pass taken out of inboxPasses: the first document stays unmarked, and no
// pass of this release would read it again.
func TestTheBackfillMarksADocumentAnOlderBuildStatedWithoutItsIdentityMentions(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedMentionsIssue(t, database)
	older := mentionsDocument(t, database, "older", true, false)
	stated := mentionsDocument(t, database, "stated", true, true)
	here := mentionsDocument(t, database, "here", false, false)

	for name, want := range map[string]struct {
		id   string
		want mentionsStand
	}{"the older build's document": {older, mentionsStand{false, false}}, "the stated document": {stated, mentionsStand{false, false}}, "this build's document": {here, mentionsStand{false, true}}} {
		if got := readMentionsStand(t, database, want.id); got != want.want {
			t.Fatalf("before the backfill %s reads %+v, want %+v: this test proves nothing", name, got, want.want)
		}
	}

	report := backfillInboxOnce(t, database)
	if done := reportedKind(t, report, blockIdentitiesKind); done.Rows != 2 {
		t.Errorf("the block identity pass reports %#v, want the two documents the older build stated read", done)
	}
	for name, want := range map[string]struct {
		id   string
		want mentionsStand
	}{"the older build's document": {older, mentionsStand{true, true}}, "the stated document": {stated, mentionsStand{true, true}}, "this build's document": {here, mentionsStand{false, true}}} {
		if got := readMentionsStand(t, database, want.id); got != want.want {
			t.Errorf("after the backfill %s reads owed=%t identities_stated=%t, want owed=%t identities_stated=%t",
				name, got.owed, got.identities, want.want.owed, want.want.identities)
		}
	}
	var rule int
	if err := database.Pool.QueryRow(ctx, `select store_owed_rule from document_block_versions where artifact_id = $1::uuid`, older).Scan(&rule); err != nil {
		t.Fatalf("read the rule of the older build's document's mark: %v", err)
	}
	if rule != refs.BlockIndexMarkingRule {
		t.Errorf("the older build's document is marked at rule %d, want this build's %d", rule, refs.BlockIndexMarkingRule)
	}
	requireASecondRunAppendsNothing(t, database)

	// A later write of the row by that release - its window arm's, which leaves a mark of a higher
	// rule than its own standing, as its fence does - says it again: the next run reads it.
	updateAsAnOlderBuild(t, database, "write the row as the release before's window arm does", `
		update document_block_versions set windows_owed_at = null where artifact_id = $1::uuid
	`, older)
	if got := readMentionsStand(t, database, older); got.identities {
		t.Fatalf("the older build's write of the row left identities_stated true, want the trigger to say it again")
	}
	backfillInboxOnce(t, database)
	if got := readMentionsStand(t, database, older); !got.owed || !got.identities {
		t.Errorf("after the older build drained the mark the next run reads owed=%t identities_stated=%t, want it marked again", got.owed, got.identities)
	}
}

// The backfill's block identity pass leaves out a retired document an older build stated without
// its identity mentions, and marks a live document of the same shape.
//
// Two documents of CORE-1, each with one paragraph naming dave, indexed and stated by the store's
// own release, so each one's document_block_versions row stands at its version, unmarked, with
// identities_stated false: the shape the pass marks, so the live twin's mark is what says the pass
// ran over that shape and the retired document's want of one is the retirement's. The retired
// document is retired before the run. Its row stands after the run as it stood, read with the
// transaction that last wrote it, the pass counts nothing of it as owed, and the block-index
// tick's probe owes no catch-up for it. With the retirement clause of the pass's owed rows
// (blockIdentitiesOwed) taken out, the run still counts the retired document's row owed, so the
// kind reads incomplete and the tick's probe owes its catch-up; with the mark's clause
// (BlockIdentitiesMarkStatement) taken out as well, the run marks the retired document.
func TestTheBackfillsIdentityPassLeavesARetiredDocumentUnmarked(t *testing.T) {
	database := storetest.Open(t)
	seedMentionsIssue(t, database)
	retired := mentionsDocument(t, database, "retired", true, false)
	live := mentionsDocument(t, database, "live", true, false)
	if _, err := database.Pool.Exec(context.Background(), retireMentionsDocument, retired); err != nil {
		t.Fatalf("retire %s: %v", retired, err)
	}
	for _, document := range []string{retired, live} {
		if got := readMentionsStand(t, database, document); got != (mentionsStand{}) {
			t.Fatalf("before the backfill %s reads owed=%t identities_stated=%t, want neither: the identity pass has nothing to read", document, got.owed, got.identities)
		}
	}
	retiredBefore := mentionsRow(t, database, retired)

	report := backfillInboxOnce(t, database)

	if got := readMentionsStand(t, database, live); !got.owed || !got.identities {
		t.Fatalf("after the backfill the live twin reads owed=%t identities_stated=%t, want it marked and stated: the identity pass never ran over the shape, so this test proves nothing",
			got.owed, got.identities)
	}
	if row := mentionsRow(t, database, retired); row != retiredBefore {
		t.Errorf("the backfill moved the retired document's block index row from %s to %s, want it left as it stood: unmarked, its identities_stated false", retiredBefore, row)
	}
	if done := reportedKind(t, report, blockIdentitiesKind); done.Rows != 1 || done.Remaining != 0 || !done.Complete {
		t.Errorf("the block identity pass reports %#v, want the live twin alone read, nothing remaining and the kind complete", done)
	}
	// The probe over no event reads only what the catch-up owes without one, which the identity
	// pass's owed rows are (rollOwedByEvents).
	if eventsOwe(t, database, 0, 0) {
		t.Errorf("after the backfill the block-index tick owes its catch-up with no event read, want nothing owed: the retired document's row reads as owed an identity pass")
	}
}

// An identity batch that waited on a document's owner lock while the document was retired marks
// nothing of it, and still marks the live document of the batch.
//
// The two documents of the test above, of one issue, so one owner lock covers both. A transaction
// takes CORE-1's owner lock first, as docs' RetireDocument takes it (lockArtifactOwner), and the
// identity pass runs alone on a connection of its own: its batch reads both documents, neither
// retired yet, and waits behind that lock (lockBlockDocuments). The transaction retires one of
// them and commits, and the batch, let through, marks under the lock. Its selection was read
// before the retirement, so the mark's own read (BlockIdentitiesMarkStatement) alone keeps it off
// the retired document: with that read's retirement clause taken out, the batch marks the retired
// document and sets its identities_stated.
func TestAnIdentityBatchThatWaitedOnARetirementMarksNothingOfTheRetiredDocument(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedMentionsIssue(t, database)
	retiring := mentionsDocument(t, database, "retiring", true, false)
	live := mentionsDocument(t, database, "live", true, false)
	for _, document := range []string{retiring, live} {
		if got := readMentionsStand(t, database, document); got != (mentionsStand{}) {
			t.Fatalf("before the pass %s reads owed=%t identities_stated=%t, want neither: the identity pass has nothing to read", document, got.owed, got.identities)
		}
	}
	retiringBefore := mentionsRow(t, database, retiring)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("the retirement could not take the owner lock of CORE-1: %v", err)
	}
	pid, answered := startRun(t, database, func(ctx context.Context, database *store.Store) (BackfillReport, error) {
		done, err := runInboxPass(ctx, database, blockIdentitiesPass(), &storeGrowth{})
		return BackfillReport{Kinds: []KindBackfill{done}}, err
	})
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("the identity pass answered (report %#v, err %v) without waiting on the owner lock of CORE-1: no batch read the documents before the retirement, so this test proves nothing",
			early.report, early.err)
	}
	if waited := lockstep.WaitingStatement(t, database, pid); !strings.HasPrefix(strings.ToLower(waited), lockstep.OwnerLockStatement) {
		t.Fatalf("the identity pass waits behind the retirement at %q, want the documents' owner lock (%q)", waited, lockstep.OwnerLockStatement)
	}
	if _, err := holder.Exec(ctx, retireMentionsDocument, retiring); err != nil {
		t.Fatalf("retire %s while the identity batch waits on its owner lock: %v", retiring, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement of %s: %v", retiring, err)
	}
	report := awaitBackfill(t, answered)

	if got := readMentionsStand(t, database, live); !got.owed || !got.identities {
		t.Fatalf("after the pass the live document reads owed=%t identities_stated=%t, want it marked and stated: the batch never marked, so this test proves nothing",
			got.owed, got.identities)
	}
	if row := mentionsRow(t, database, retiring); row != retiringBefore {
		t.Errorf("the identity batch moved the block index row of the document retired while it waited from %s to %s, want it left as it stood: unmarked, its identities_stated false",
			retiringBefore, row)
	}
	if done := reportedKind(t, report, blockIdentitiesKind); done.Rows != 1 || done.Remaining != 0 || !done.Complete {
		t.Errorf("the block identity pass reports %#v, want the live document alone marked, nothing remaining and the kind complete", done)
	}
}

// mentionsParagraph is the one paragraph of each document mentionsDocument writes, which names
// dave.
const mentionsParagraph = "Over to [the copy owner](dispatch://person/dave@example.com) for the notes."

// seedMentionsIssue writes project CORE and its issue CORE-1, the issue of every document
// mentionsDocument writes.
func seedMentionsIssue(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed CORE-1: %v", err)
	}
}

// mentionsDocument writes a document of CORE-1, slug, at version 1, whose one paragraph names dave
// (mentionsParagraph), and its blocks as the pass of the build that indexed that version states
// them: the paragraph's node, its document_blocks row naming it, its text, and the revision fence
// at version 1 (store_version). older writes it all as the store's own release does, with this
// build's marker writer setting off, so its document_block_versions row holds identities_stated
// false (migration 20261122100124); mentioned states the paragraph's mention of dave, as a later
// pass of this release states it. It answers the document's id.
func mentionsDocument(t *testing.T, database *store.Store, slug string, older, mentioned bool) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if older {
		if _, err := tx.Exec(ctx, `select set_config($1, 'off', true)`, store.StoreMarkerWriterSetting); err != nil {
			t.Fatalf("take this build's marker writer setting off: %v", err)
		}
	}
	var id, refKey string
	var at time.Time
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key, now()
	`, slug).Scan(&id, &refKey, &at); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, '# Notes' || chr(10) || chr(10) || $2, '[{"kind":"user","id":"alice"}]')
	`, id, mentionsParagraph); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	address := refKey + "#b1"
	if err := graphstore.Write(ctx, tx, []graphstore.Node{{
		Kind: graphstore.KindBlock, ID: address, Supertag: graphstore.KindBlock, Visibility: graphstore.VisibilityProject,
		State: graphstore.StateLive, Project: "CORE", MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
	}}, nil); err != nil {
		t.Fatalf("state the paragraph's node of %s: %v", slug, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, 'b1', $2, 'paragraph', '', $3, 1, now(), $4, $2)
	`, id, address, mentionsParagraph, graphstore.KindBlock); err != nil {
		t.Fatalf("write the paragraph of %s: %v", slug, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, 'b1', 1, $2)
	`, id, mentionsParagraph); err != nil {
		t.Fatalf("write the paragraph's text of %s: %v", slug, err)
	}
	if mentioned {
		if err := graphstore.ToPerson(ctx, tx, []graphstore.Tuple{{
			FromKind: graphstore.KindBlock, FromID: address, Kind: graphstore.TupleMentions,
			ToKind: graphstore.KindPerson, ToID: "dave@example.com", At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		}}); err != nil {
			t.Fatalf("state the paragraph's mention of dave in %s: %v", slug, err)
		}
	}
	// The revision fence, as the pass of the build that indexed the version writes it.
	if tag, err := tx.Exec(ctx, `
		update document_block_versions set version = 1, store_version = 1 where artifact_id = $1::uuid
	`, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stand the blocks of %s at version 1: %d rows, %v", slug, tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

// retireMentionsDocument retires the document $1 as docs.RetireDocument records a retirement: its
// artifact_retirements row, with its newest version as its version mark. A document
// mentionsDocument writes holds no role for a retirement to clear.
const retireMentionsDocument = `
	insert into artifact_retirements (artifact_id, versions_through)
	values ($1::uuid, coalesce((select max(number) from artifact_versions where artifact_id = $1::uuid), 0))`

// mentionsStand is what the block identity pass reads and writes of a document's
// document_block_versions row: whether it holds a mark (store_owed_at), and identities_stated.
type mentionsStand struct{ owed, identities bool }

// readMentionsStand reads the mentionsStand of the document id.
func readMentionsStand(t *testing.T, database *store.Store, id string) mentionsStand {
	t.Helper()
	var held mentionsStand
	if err := database.Pool.QueryRow(context.Background(), `
		select store_owed_at is not null, identities_stated from document_block_versions where artifact_id = $1::uuid
	`, id).Scan(&held.owed, &held.identities); err != nil {
		t.Fatalf("read the block index row of %s: %v", id, err)
	}
	return held
}

// mentionsRow is the document_block_versions row of document as a reading any write of it would
// change: its values, with the transaction that last wrote it (xmin).
func mentionsRow(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select v::text || '@' || v.xmin::text from document_block_versions v where v.artifact_id = $1::uuid
	`, document).Scan(&row); err != nil {
		t.Fatalf("read the block index row of %s: %v", document, err)
	}
	return row
}
