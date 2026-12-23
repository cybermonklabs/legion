package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func highestTuple(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var highest int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(seq), 0) from graph_tuples`).Scan(&highest); err != nil {
		t.Fatalf("read the end of the tuple log: %v", err)
	}
	return highest
}

func tuplesSince(t *testing.T, database *store.Store, artifactID string, seq int64) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples t
		join artifacts a on a.id = $1::uuid
		where t.seq > $2 and t.from_kind = $3 and t.from_id like a.ref_key || '#%'
	`, artifactID, seq, refs.BlockNodeKind).Scan(&count); err != nil {
		t.Fatalf("count the tuples a step appended for %s: %v", artifactID, err)
	}
	return count
}

func parentsNow(t *testing.T, database *store.Store, artifactID string) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx,
		`select block_id, node_id from document_blocks where artifact_id = $1 order by block_id`, artifactID)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	defer rows.Close()
	addresses := map[string]string{}
	for rows.Next() {
		var id, address string
		if err := rows.Scan(&id, &address); err != nil {
			t.Fatalf("scan a block of %s: %v", artifactID, err)
		}
		addresses[id] = address
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	parents := map[string]string{}
	for id, address := range addresses {
		held, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, address, []string{graphstore.TuplePartOf})
		if err != nil {
			t.Fatalf("read the parent of %s: %v", id, err)
		}
		if len(held) != 1 {
			t.Fatalf("block %s holds %d current part_of tuples, want exactly one", id, len(held))
		}
		parents[id] = held[0].ToKind + "/" + held[0].ToID
	}
	return parents
}

func sameParents(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for block, parent := range want {
		if got[block] != parent {
			return false
		}
	}
	return true
}

func flattenedPass(t *testing.T, database *store.Store, artifactID string) (string, []model.ArtifactBlock) {
	t.Helper()
	ctx := context.Background()
	var markdown string
	if err := database.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and markdown is not null
		order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the stored version of %s: %v", artifactID, err)
	}
	rows, err := database.Pool.Query(ctx,
		`select block_id from document_blocks where artifact_id = $1 order by block_id`, artifactID)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	defer rows.Close()
	var blocks []model.ArtifactBlock
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a block of %s: %v", artifactID, err)
		}
		at := len(blocks)
		blocks = append(blocks, model.ArtifactBlock{ID: id, Type: "paragraph", From: at, To: at + 1})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	if len(blocks) < 2 || len(markdown) < len(blocks) {
		t.Fatalf("the fixture document holds %d blocks in %d bytes, want a document of several blocks", len(blocks), len(markdown))
	}
	return markdown, blocks
}

func writeVersionThroughTheRealPath(t *testing.T, service *Service, artifactID, summary string) (VersionResult, int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version write: %v", err)
	}
	defer tx.Rollback(ctx)
	result, event, err := writeVersion(ctx, service, tx, artifactID, nil, summary)
	if err != nil {
		t.Fatal(err)
	}
	return result, event
}

func writeVersion(ctx context.Context, service *Service, tx pgx.Tx, artifactID string, ops []model.EditOp, summary string) (VersionResult, int64, error) {
	alice := model.Actor{Kind: "user", ID: "alice"}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if len(ops) > 0 {
		if _, err := service.ApplyOps(joined, artifactID, ops, alice, nil); err != nil {
			return VersionResult{}, 0, fmt.Errorf("apply the edit the version names: %w", err)
		}
	}
	result, err := service.NamedVersion(joined, artifactID, summary, alice)
	if err != nil {
		return VersionResult{}, 0, fmt.Errorf("write a version through the version write path: %w", err)
	}
	if !result.Wrote {
		return VersionResult{}, 0, errors.New("the version write recorded nothing; the live document must differ from the latest version")
	}
	payload, err := json.Marshal(map[string]any{
		"artifact_id": artifactID,
		"version":     map[string]any{"number": result.Version.Number},
	})
	if err != nil {
		return VersionResult{}, 0, fmt.Errorf("encode the version event's payload: %w", err)
	}
	event, err := documentEvent(ctx, tx, "artifact.version", payload)
	if err != nil {
		return VersionResult{}, 0, err
	}
	if err := causeInWritePhase(joined, tx, result.Blocks, event); err != nil {
		return VersionResult{}, 0, fmt.Errorf("append what the version's block index stated: %w", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		return VersionResult{}, 0, fmt.Errorf("commit the version write: %w", err)
	}
	return result, event, nil
}

func appendDocumentEvent(t *testing.T, ctx context.Context, tx pgx.Tx, kind string, payload []byte) int64 {
	t.Helper()
	event, err := documentEvent(ctx, tx, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func documentEvent(ctx context.Context, tx pgx.Tx, kind string, payload []byte) (int64, error) {
	return recordIssueEvent(ctx, tx, "CORE-1", kind, aliceActor, payload)
}

var aliceActor = []byte(`{"kind":"user","id":"alice"}`)

func recordIssueEvent(ctx context.Context, q store.Queryer, key, kind string, actor, payload []byte) (int64, error) {
	var event int64
	if err := q.QueryRow(ctx, `
		with bumped as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, bumped.last_seq, $2, $3, $4, false
		from bumped
		returning id
	`, key, kind, actor, payload).Scan(&event); err != nil {
		return 0, fmt.Errorf("record the %s event of %s: %w", kind, key, err)
	}
	return event, nil
}

func versionEventPayload(t *testing.T, artifactID, name string, number int) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"artifact_id": artifactID, "name": name, "version": map[string]any{"number": number},
	})
	if err != nil {
		t.Fatalf("encode the payload of version %d of %s: %v", number, artifactID, err)
	}
	return payload
}

const (
	raceVersion1 = ":::callout{#holder kind=\"note\" title=\"\"}\nThe block a newer version moves another under.\n:::\n\n" +
		":::callout{#mover kind=\"note\" title=\"\"}\nThe block the newer version moves.\n:::\n"
	raceVersion2 = "::::callout{#holder kind=\"note\" title=\"\"}\nThe block a newer version moves another under.\n\n" +
		":::callout{#mover kind=\"note\" title=\"\"}\nThe block the newer version moves.\n:::\n\n::::\n"
)

func standsText(stands *int) string {
	if stands == nil {
		return "owed (null)"
	}
	return fmt.Sprintf("version %d", *stands)
}

func blockAddress(t *testing.T, database *store.Store, artifactID, blockID string) string {
	t.Helper()
	var address string
	if err := database.Pool.QueryRow(context.Background(),
		`select node_id from document_blocks where artifact_id = $1 and block_id = $2`, artifactID, blockID).Scan(&address); err != nil {
		t.Fatalf("read the address of block %s of %s: %v", blockID, artifactID, err)
	}
	return address
}

func currentPartOf(t *testing.T, database *store.Store, address string) graphstore.Tuple {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read the parent of %s: %v", address, err)
	}
	if len(held) != 1 {
		t.Fatalf("block %s holds %d current part_of tuples, want exactly one: %+v", address, len(held), held)
	}
	return held[0]
}

// A write that read an older version of a document cannot state a parent a newer version has
// replaced. The race is built rather than waited for: a pass reads the document at the version
// it stands at and is held open before its commit, a newer version that moves one block under
// another parent is written through the real version write path, and the older pass then runs
// on to its commit. The fence refuses it - document_block_versions still holds the newer
// revision, the moved block's current part_of tuple is the one the newer version appended,
// under that version's own event, and the older pass appended no tuple at all - and the same
// pass at a revision above the stored one does state its parents, so it is the fence and not
// the pass's own work that refused.
//
// The fence is one conditional write under the document owner's lock. Each of the writers R23
// holds to it - a version's write, which a person's edit runs through NamedVersion and an upload
// through reference_excerpts.go, the reconciliation tick and the backfill command - decides
// whether it wins the fence in its read phase, under the owner's advisory lock (store.LockOwner,
// through lockArtifactOwner or events.LockOwnerRows), and its write phase writes only what that
// decision let it. Nothing can store a newer revision between that decision and the write: every
// writer of the revision takes the owner's lock before it reads the revision it writes against - a
// version's own index, the trigger a version insert fires, the tick and the backfill, as
// indexOwedDocument's comment states.
//
// Each writer is driven through the same race, its holder standing for the newer pass: a writer
// of this build, which takes the owner's lock and then the document_block_versions row.
// The two version writes are the ones production runs: a person's edit that names its version, through the document
// service's calls the edit route makes (ApplyOps, then NamedVersion), and an upload to a document
// that exists, through the calls the upload route makes to write the version and its index. The
// writer is read waiting at the owner's lock rather than at a later step -
// for a version write by requireTheWriteIsFenced's requireWaitingAtTheOwner call, on the statement
// the write's own connection waits at (statementOf), and for the tick by the same check on its
// backend - and a newer revision is stored while it waits; the writer then decides against that
// revision and commits no tuple below it. The backfill takes the fence row after its owner lock
// and reads its rows again under it, so its holder takes that row alone. That no statement of the
// source tree writes a revision into document_block_versions outside the fence, and that
// refs.IndexOwedItemBlocks, which R23 reads as a writer outside the fence, carries no revision
// test, is the code-rule analyzer revisionfence (internal/lint/revisionfence).
// If this test fails because it is brittle, delete it.
func TestAStaleWriteCannotAssertAParentANewerEditReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := createOwedDocument(t, database, service, "CORE-1", "", "race", raceVersion1, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the first tick indexed %d documents, want the fixture's one", tick.Documents)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != 1 {
		t.Fatalf("the document's blocks stand at %s, want version 1", standsText(stands))
	}
	mover, holder := blockAddress(t, database, document, "mover"), blockAddress(t, database, document, "holder")
	if was := currentPartOf(t, database, mover); was.ToKind != "artifact" {
		t.Fatalf("at version 1 block %s is part of %s/%s, want the document: the newer version must move it", mover, was.ToKind, was.ToID)
	}

	staleMarkdown, staleBlocks := flattenedPass(t, database, document)
	staleConn, err := storetest.Dedicated(t, database.Pool)(ctx, "block-index-stale-pass")
	if err != nil {
		t.Fatalf("open the stale pass's connection: %v", err)
	}
	defer staleConn.Close(ctx)
	staleTx, err := staleConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the stale pass: %v", err)
	}
	defer staleTx.Rollback(ctx)

	if _, err := joinedReplaceText(service, document, raceVersion2, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("edit the document the newer version records: %v", err)
	}
	newer, newerEvent := writeVersionThroughTheRealPath(t, service, document, "The newer edit")
	if newer.Version.Number != 2 {
		t.Fatalf("the newer version is %d, want 2", newer.Version.Number)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != newer.Version.Number {
		t.Fatalf("after the newer version the document's blocks stand at %s, want version %d", standsText(stands), newer.Version.Number)
	}
	moved := currentPartOf(t, database, mover)
	if moved.ToKind != refs.BlockNodeKind || moved.ToID != holder || moved.SourceEvent != newerEvent {
		t.Fatalf("after version %d block %s is part of %s/%s under event %d, want block/%s under the version's event %d",
			newer.Version.Number, mover, moved.ToKind, moved.ToID, moved.SourceEvent, holder, newerEvent)
	}
	stated := parentsNow(t, database, document)

	const staleVersion = 1
	before := highestTuple(t, database)
	_, won, write, err := refs.IndexBlocks(ctx, staleTx, versions.HeadForm, document, staleVersion, time.Now(), staleMarkdown, staleBlocks, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		t.Fatalf("run the stale pass: %v", err)
	}
	if err := graphstore.Caused(ctx, staleTx, write, graphstore.NoEvent); err != nil {
		t.Fatalf("append what the stale pass stated: %v", err)
	}
	if err := staleTx.Commit(ctx); err != nil {
		t.Fatalf("commit the stale pass: %v", err)
	}
	if won {
		t.Errorf("the stale index pass at version %d claimed the document's blocks stand at it, over the stored version %d",
			staleVersion, newer.Version.Number)
	}
	if appended := tuplesSince(t, database, document, before); appended != 0 {
		t.Errorf("the stale index pass at version %d appended %d tuples below the stored version %d, want none",
			staleVersion, appended, newer.Version.Number)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != newer.Version.Number {
		t.Errorf("after the stale index pass at version %d the document's blocks stand at %s, want version %d",
			staleVersion, standsText(stands), newer.Version.Number)
	}
	if now := currentPartOf(t, database, mover); now.Seq != moved.Seq || now.SourceEvent != newerEvent {
		t.Errorf("after the stale index pass at version %d block %s is part of %s/%s (tuple %d, event %d), want the block/%s version %d appended (tuple %d, event %d)",
			staleVersion, mover, now.ToKind, now.ToID, now.Seq, now.SourceEvent, holder, newer.Version.Number, moved.Seq, newerEvent)
	}
	if now := parentsNow(t, database, document); !sameParents(now, stated) {
		t.Errorf("the stale index pass at version %d moved the parents version %d stated from %v to %v",
			staleVersion, newer.Version.Number, stated, now)
	}

	third := nextVersionRow(t, database, document, staleMarkdown)
	controlTx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control pass: %v", err)
	}
	defer controlTx.Rollback(ctx)
	_, won, write, err = refs.IndexBlocks(ctx, controlTx, versions.HeadForm, document, third, time.Now(), staleMarkdown, staleBlocks, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		t.Fatalf("run the control pass: %v", err)
	}
	if err := graphstore.Caused(ctx, controlTx, write, graphstore.NoEvent); err != nil {
		t.Fatalf("append what the control pass stated: %v", err)
	}
	if err := controlTx.Commit(ctx); err != nil {
		t.Fatalf("commit the control pass: %v", err)
	}
	if !won {
		t.Fatalf("the control pass at version %d, above the stored version %d, did not stand", third, newer.Version.Number)
	}
	flattened := parentsNow(t, database, document)
	for block, parent := range flattened {
		if !strings.HasPrefix(parent, "artifact/") {
			t.Errorf("the control pass left block %s part of %s, want the document: it had work the fence refused the stale pass", block, parent)
		}
	}
	if sameParents(flattened, stated) {
		t.Errorf("the control pass changed nothing, so the stale pass proves nothing: parents %v", flattened)
	}

	requireTheVersionWriteIsFenced(t, database, service)
	requireTheUploadIsFenced(t, database, service)
	requireTheTickIsFenced(t, database, service)
	requireTheBackfillIsFenced(t, database)

}

// A mark of a higher marking rule that a writer taking no owner lock commits between a lower-rule
// pass's read phase and its stand survives the stand, the pass still states its version, and the
// higher rule's build then states that version itself.
//
// Four writers of document_block_versions take no owner lock (R23): the tick's marking
// (markVersionedDocuments), oweDocumentIndex, the re-index of a scope and refs.RebuildAll. Each may
// write store_owed_rule while a pass that has read the row is planning, so the stand decides in
// its own statement, against the row as it stands then, whether it clears the mark
// (refs.BlockIndexing.queueStand): from what the read phase saw it would clear a mark of a higher
// rule written meanwhile, and the higher rule's build would then list the document no more. The
// race is built rather than waited for, with the harness of
// TestAStaleWriteCannotAssertAParentANewerEditReplaced: a pass of the lower rule on a connection of
// its own reads the document's index (refs.ReadBlockIndex), the version's row and its render and
// plans the pass (refs.PlanBlocks), on a document whose row stands at the version it indexes, below
// it in store_version, with a mark of the pass's own rule; a statement of the higher rule then
// commits on that row, one statement at a time; and only then does the pass queue its write
// phase (store.RunWrite of refs.BlockIndexing.Queue) and commit.
func TestAHigherRulesMarkWrittenDuringALowerRulesPassSurvivesItsStand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, lower := blockIndexService(t)
	higher := markingRuleBuild(t, database, nextBuildCommit, lower.markingRule+1)
	v, w := lower.markingRule, higher.markingRule
	for _, between := range []struct {
		name  string
		write func(document string) error
	}{
		{"markVersionedDocuments", func(document string) error {
			_, err := database.Pool.Exec(ctx, markVersionedDocuments, []string{document}, w)
			return err
		}},
		{"oweDocumentIndexStatement", func(document string) error {
			return oweDocumentIndex(ctx, database.Pool, document, w)
		}},
	} {
		slug := "raced-" + strings.ToLower(between.name)
		document := createOwedDocument(t, database, lower, "CORE-1", "", slug, nestedSpec(slug), "")
		settle(t, database, document)
		drainBlockIndex(t, lower, "seed of "+slug)
		version := restateAsThePreviousRelease(t, database, lower, document)
		var marked int64
		if err := database.Pool.QueryRow(ctx, markVersionedDocuments, []string{document}, v).Scan(&marked); err != nil || marked != 1 {
			t.Fatalf("the marking of rule %d marked %d document(s) (%v), want %s", v, marked, err, document)
		}
		markdown, blocks, err := lower.TextWithBlocks(ctx, document)
		if err != nil {
			t.Fatalf("read %s: %v", document, err)
		}

		passConn, err := storetest.Dedicated(t, database.Pool)(ctx, "block-index-lower-rule-pass")
		if err != nil {
			t.Fatalf("open the pass's connection: %v", err)
		}
		defer passConn.Close(ctx)
		pass, err := passConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the pass: %v", err)
		}
		defer pass.Rollback(ctx)
		index, err := refs.ReadBlockIndex(ctx, pass, document)
		if err != nil {
			t.Fatal(err)
		}
		record, err := refs.ReadIndexedVersion(ctx, pass, document, version)
		if err != nil {
			t.Fatal(err)
		}
		var versionAt, now time.Time
		if err := pass.QueryRow(ctx, `
			select created_at, now() from artifact_versions where artifact_id = $1 and number = $2
		`, document, version).Scan(&versionAt, &now); err != nil {
			t.Fatalf("read version %d of %s: %v", version, document, err)
		}
		indexing, err := refs.PlanBlocks(ctx, pass, versions.HeadForm, index, v, now, refs.VersionBlocks{
			ArtifactID: document, Record: record, Number: version, At: versionAt, Markdown: markdown, Blocks: blocks,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !indexing.Won() {
			t.Fatalf("the pass of rule %d at version %d of %s lost the fence in its read phase: this test proves nothing", v, version, document)
		}

		if err := between.write(document); err != nil {
			t.Fatalf("commit %s of rule %d: %v", between.name, w, err)
		}
		if err := store.RunWrite(ctx, pass, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}); err != nil {
			t.Fatalf("run the pass's write phase: %v", err)
		}
		if err := graphstore.Caused(ctx, pass, indexing.Stated(), graphstore.NoEvent); err != nil {
			t.Fatalf("append what the pass stated: %v", err)
		}
		if err := pass.Commit(ctx); err != nil {
			t.Fatalf("commit the pass: %v", err)
		}

		raced := fmt.Sprintf("%s of rule %d committed between the read phase and the stand of a pass of rule %d", between.name, w, v)
		row := blockRowOf(t, database, document)
		if !row.standsAt(version) {
			t.Errorf("%s: the pass left %s at version %s and stand %s, want version %d stated",
				raced, document, standsText(row.version), standsText(row.stand), version)
		}
		if !row.marked || row.rule != w {
			t.Errorf("%s: the stand cleared the mark of rule %d on %s, want it left", raced, w, document)
		}
		if _, written := tickWrites(t, higher); !written[document] || !blockRowOf(t, database, document).clearedAt(version) {
			t.Errorf("%s: a build of rule %d then left the version %d of %s unwritten, want it written", raced, w, version, document)
		}
	}
}

func nextVersionRow(t *testing.T, database *store.Store, artifactID, markdown string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, coalesce(max(number), 0) + 1, $2, '[{"kind":"user","id":"alice"}]'
		from artifact_versions where artifact_id = $1
		returning number
	`, artifactID, markdown).Scan(&number); err != nil {
		t.Fatalf("write one more version row: %v", err)
	}
	return number
}

func statementOf(t *testing.T, database *store.Store, pid uint32) string {
	t.Helper()
	var statement string
	if err := database.Pool.QueryRow(context.Background(),
		`select query from pg_stat_activity where pid = $1`, pid).Scan(&statement); err != nil {
		t.Fatalf("read the statement backend %d runs: %v", pid, err)
	}
	return strings.Join(strings.Fields(statement), " ")
}

func holdTheOwner(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("hold issue CORE-1's owner lock as the newer pass: %v", err)
	}
}

func requireWaitingAtTheOwner(t *testing.T, writer, running string) {
	t.Helper()
	t.Logf("%s waits at: %s", writer, running)
	want, at := "as owner_lock", "the owner's advisory lock"
	if !strings.Contains(running, want) {
		t.Errorf("%s waits at %q, want it waiting at %s", writer, running, at)
	}
	if strings.Contains(running, "document_blocks ") || strings.Contains(running, "block_refs") || strings.Contains(running, "graph_") {
		t.Errorf("%s waits at %q, a projection or store write: the owner comes before any of them", writer, running)
	}
}

func requireWaitingAtTheOwedRow(t *testing.T, writer, running string) {
	t.Helper()
	t.Logf("%s waits behind the held document_block_versions row at: %s", writer, running)
	if !strings.Contains(running, "document_block_versions") {
		t.Errorf("%s waits at %q, want it waiting at the document_block_versions row", writer, running)
	}
	if strings.Contains(running, "document_blocks ") || strings.Contains(running, "block_refs") || strings.Contains(running, "graph_") {
		t.Errorf("%s waits at %q, a projection or store write: the fence must be reached before any of them", writer, running)
	}
}

func requireNothingBelowTheRevision(t *testing.T, database *store.Store, writer, artifactID string, seq int64, own, stored int) {
	t.Helper()
	if appended := tuplesSince(t, database, artifactID, seq); appended != 0 {
		t.Errorf("%s committed %d tuples at version %d, below the stored revision %d, want none", writer, appended, own, stored)
	}
	if rows := countRows(t, database, "document_blocks", artifactID); rows != 0 {
		t.Errorf("%s committed %d block rows at version %d, below the stored revision %d, want none", writer, rows, own, stored)
	}
}

type versionWriter func(ctx context.Context, tx pgx.Tx, document string) (int, error)

func requireTheWriteIsFenced(t *testing.T, database *store.Store, service *Service, writer, slug string, write versionWriter) {
	t.Helper()
	ctx := context.Background()
	const own, newer = 2, 3
	document := createOwedDocument(t, database, service, "CORE-1", "", slug, "- alpha\n- beta\n", "")
	settle(t, database, document)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the owner and the owed row of %s: %v", writer, err)
	}
	defer holder.Rollback(ctx)
	holdTheOwner(t, ctx, holder)
	if _, err := holder.Exec(ctx,
		`select 1 from document_block_versions where artifact_id = $1 for no key update`, document); err != nil {
		t.Fatalf("hold the owed row of %s: %v", writer, err)
	}

	before := highestTuple(t, database)
	writeConn, err := storetest.Dedicated(t, database.Pool)(ctx, "block-index-fenced-"+slug)
	if err != nil {
		t.Fatalf("open the connection of %s: %v", writer, err)
	}
	defer writeConn.Close(ctx)
	pid := writeConn.PgConn().PID()
	type written struct {
		version int
		err     error
	}
	answered := make(chan written, 1)
	go func() {
		answered <- func() written {
			tx, err := writeConn.Begin(ctx)
			if err != nil {
				return written{err: err}
			}
			defer tx.Rollback(ctx)
			version, err := write(ctx, tx, document)
			return written{version, err}
		}()
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s answered version %d, %v, without ever waiting on the owner", writer, answer.version, answer.err)
	}
	requireWaitingAtTheOwner(t, writer, statementOf(t, database, pid))

	if _, err := holder.Exec(ctx,
		`update document_block_versions set version = $2 where artifact_id = $1`, document, newer); err != nil {
		t.Fatalf("store revision %d from under %s: %v", newer, writer, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the newer pass's revision: %v", err)
	}
	answer := <-answered
	if answer.err != nil {
		t.Fatalf("%s that waited on the owner: %v", writer, answer.err)
	}
	if answer.version != own {
		t.Fatalf("%s wrote version %d, want %d, the version after the one the document stands at", writer, answer.version, own)
	}
	requireNothingBelowTheRevision(t, database, writer, document, before, own, newer)
	if stands := blockIndexAt(t, database, document); stands != nil {
		t.Errorf("after %s at version %d, which lost the fence to revision %d, the document's blocks stand at %s, want owed (null): the write's own version owes the document an index, and a write that lost the fence records no revision",
			writer, own, newer, standsText(stands))
	}
}

func requireTheVersionWriteIsFenced(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	edit := []model.EditOp{{Op: "replace", Find: "alpha", With: "gamma"}}
	requireTheWriteIsFenced(t, database, service, "the version write (ApplyOps, then NamedVersion)",
		"fenced-version", func(ctx context.Context, tx pgx.Tx, document string) (int, error) {
			result, _, err := writeVersion(ctx, service, tx, document, edit, "The edit the race names")
			return result.Version.Number, err
		})
}

func requireTheUploadIsFenced(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	requireTheWriteIsFenced(t, database, service, "the upload (IndexDocumentReferences)",
		"fenced-upload", func(ctx context.Context, tx pgx.Tx, document string) (int, error) {
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, _, err := lockArtifactOwner(joined, tx, document); err != nil {
				return 0, fmt.Errorf("take the document's owner: %w", err)
			}
			precondition, err := replacementPrecondition(joined, service, document)
			if err != nil {
				return 0, fmt.Errorf("read the document's token: %w", err)
			}
			stored, err := service.ReplaceText(joined, document, "- alpha\n- gamma\n", alice, precondition)
			if err != nil {
				return 0, fmt.Errorf("replace the document's text: %w", err)
			}
			version, err := ledger.QueueVersion(ctx, document, stored.Markdown, []model.Actor{alice}, nil, ledger.SchemaVersionOf(document, stored.Markdown))
			if err != nil {
				return 0, fmt.Errorf("queue the upload's version: %w", err)
			}
			ledger.WroteVersion(document, version)
			_, write, err := service.IndexDocumentReferences(joined, document, version.Number, stored.Markdown)
			if err != nil {
				return 0, fmt.Errorf("index version %d: %w", version.Number, err)
			}
			payload, err := json.Marshal(map[string]any{
				"artifact_id": document,
				"version":     map[string]any{"number": version.Number},
			})
			if err != nil {
				return 0, err
			}
			event, err := documentEvent(ctx, tx, "artifact.version", payload)
			if err != nil {
				return 0, err
			}
			if err := causeInWritePhase(joined, tx, write, event); err != nil {
				return 0, fmt.Errorf("append what the index stated: %w", err)
			}
			return version.Number, ledger.Commit(ctx)
		})
}

func requireTheTickIsFenced(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	ctx := context.Background()
	const writer = "the reconciliation tick (ReconcileBlockIndex)"
	const own = 1
	fenced := createOwedDocument(t, database, service, "CORE-1", "", "fenced", "- alpha\n- beta\n", "")
	settle(t, database, fenced)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the tick's owner and owed row: %v", err)
	}
	defer holder.Rollback(ctx)
	holdTheOwner(t, ctx, holder)
	var holderPID uint32
	if err := holder.QueryRow(ctx, `
		select pg_backend_pid() from document_block_versions where artifact_id = $1 for no key update
	`, fenced).Scan(&holderPID); err != nil {
		t.Fatalf("hold the tick's owed row: %v", err)
	}

	before := highestTuple(t, database)
	ticked := make(chan BlockIndexTick, 1)
	go func() {
		tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		if err != nil {
			t.Errorf("the fenced tick: %v", err)
		}
		ticked <- tick
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	var tickPID uint32
	if err := database.Pool.QueryRow(ctx, `
		select pid from pg_stat_activity where $1 = any(pg_blocking_pids(pid)) order by query_start limit 1
	`, holderPID).Scan(&tickPID); err != nil {
		t.Fatalf("find the backend the holder of the tick's owner blocks: %v", err)
	}
	requireWaitingAtTheOwner(t, writer, statementOf(t, database, tickPID))
	const newer = 99
	if _, err := holder.Exec(ctx,
		`update document_block_versions set version = $2 where artifact_id = $1`, fenced, newer); err != nil {
		t.Fatalf("raise the owed row from under the tick: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the newer pass's mark: %v", err)
	}
	<-ticked
	requireNothingBelowTheRevision(t, database, writer, fenced, before, own, newer)
}

func requireTheBackfillIsFenced(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	const writer = "the backfill command (graphcensus.Backfill)"
	const own, newer = 1, 2
	var document, refKey string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'fenced-backfill', 'fenced-backfill.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`).Scan(&document, &refKey); err != nil {
		t.Fatalf("create the backfill's document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, 'Written before the store existed.', '[{"kind":"user","id":"alice"}]')
	`, document, own); err != nil {
		t.Fatalf("write version %d of the backfill's document: %v", own, err)
	}
	for _, blockID := range []string{"deleted", "kept"} {
		if _, err := database.Pool.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', '', $4, $5, now())
		`, document, blockID, refKey+"#"+blockID, "Block "+blockID+".", own); err != nil {
			t.Fatalf("write block %s of the backfill's document: %v", blockID, err)
		}
	}
	deleted, kept := refKey+"#deleted", refKey+"#kept"

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version write the backfill races: %v", err)
	}
	defer holder.Rollback(ctx)
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"take the owed row", `select 1 from document_block_versions where artifact_id = $1 for no key update`, []any{document}},
		{"write version 2", `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'Version 2 drops a block.', '[{"kind":"user","id":"alice"}]')`, []any{document, newer}},
		{"store version 2 as the revision", `update document_block_versions set version = $2 where artifact_id = $1`, []any{document, newer}},
		{"delete the block version 2 drops", `delete from document_blocks where artifact_id = $1 and block_id = 'deleted'`, []any{document}},
	} {
		if _, err := holder.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the version write could not %s: %v", statement.what, err)
		}
	}

	backfiller := storetest.SingleConnection(t, database)
	var pid uint32
	if err := backfiller.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backfill's backend: %v", err)
	}
	type backfillAnswer struct {
		report graphcensus.BackfillReport
		err    error
	}
	answered := make(chan backfillAnswer, 1)
	go func() {
		report, err := graphcensus.Backfill(ctx, backfiller, io.Discard)
		answered <- backfillAnswer{report, err}
	}()
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("%s answered (report %#v, err %v) without waiting on the owed row", writer, early.report, early.err)
	}
	requireWaitingAtTheOwedRow(t, writer, statementOf(t, database, pid))
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the version write the backfill races: %v", err)
	}
	answer := testwait.Receive(t, writer+" to finish once the owed row was released", answered)
	if answer.err != nil {
		t.Fatalf("%s: %v", writer, answer.err)
	}

	var nodes, tuples int64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples where from_kind = $1 and from_id = $2)
	`, refs.BlockNodeKind, deleted).Scan(&nodes, &tuples); err != nil {
		t.Fatalf("read what the store holds of %s: %v", deleted, err)
	}
	if nodes != 0 || tuples != 0 {
		t.Errorf("%s committed %d node(s) and %d tuple(s) for block %s at version %d, below the stored revision %d, which deleted it while the backfill waited",
			writer, nodes, tuples, deleted, own, newer)
	}
	held, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, kept, []string{refs.TupleInDocument})
	if err != nil {
		t.Fatalf("read the document %s is in: %v", kept, err)
	}
	if len(held) != 1 || held[0].ToID != refKey {
		t.Errorf("%s left block %s, which version %d kept, in %+v, want one in_document tuple to %s: the race proves nothing if the backfill wrote no block",
			writer, kept, newer, held, refKey)
	}
}
