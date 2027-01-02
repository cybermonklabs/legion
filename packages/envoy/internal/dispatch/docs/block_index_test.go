package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func blockIndexService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database := storetest.Open(t)
	return database, blockIndexServiceOn(t, database)
}

func blockIndexServiceOn(t *testing.T, database *store.Store) *Service {
	t.Helper()
	seedBlockIndexProject(t, database)
	return blockIndexProcess(t, database, "")
}

func seedBlockIndexProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
}

func blockIndexProcess(t *testing.T, database *store.Store, commit string) *Service {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, BuildCommit: commit})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(testwait.Context(t))
	})
	return service
}

func createOwedDocument(t *testing.T, database *store.Store, service *Service, issue, id, slug, markdown, stored string) string {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values (coalesce(nullif($1, '')::uuid, gen_random_uuid()), $3, 'CORE', $2, $2 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, id, slug, issue).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	seedServiceText(t, service, id, markdown)
	if stored == "" {
		live, _, err := service.TextWithBlocks(ctx, id)
		if err != nil {
			t.Fatalf("read document %s: %v", slug, err)
		}
		stored = live
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, id, stored); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	return id
}

func settle(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("settle %s: %v", artifactID, err)
	}
}

func blockIndexAt(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	return version
}

func derefOrNil[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

func reconcileBlockIndex(t *testing.T, service *Service, cursor string) BlockIndexTick {
	t.Helper()
	tick, err := service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{Documents: cursor}, liveAheadDocuments{})
	if err != nil {
		t.Fatalf("block index tick: %v", err)
	}
	return tick
}

// indexOwed runs the pass over the forms queue, which owes the comments and the questions their index, and then a
// tick of the block index. It says how many items the two indexed.
func indexOwed(t *testing.T, service *Service) (tick BlockIndexTick, items int) {
	t.Helper()
	forms, _, err := service.reconcileRefsForms(context.Background(), refs.RefsFormsOwed, refs.Owed{}, newFormsLiveAhead(), 0, clock.Real())
	if err != nil {
		t.Fatalf("forms pass: %v", err)
	}
	tick = reconcileBlockIndex(t, service, "")
	tick.Documents += forms.Documents
	return tick, forms.Texts + tick.Texts
}

func holderOf(t *testing.T, service *Service, artifactID, reference string) string {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	offset := strings.Index(markdown, reference)
	holder := -1
	for index, block := range blocks {
		if block.From <= offset && offset < block.To && (holder < 0 || block.To-block.From <= blocks[holder].To-blocks[holder].From) {
			holder = index
		}
	}
	if offset < 0 || holder < 0 {
		t.Fatalf("no block of %s holds %s: %q %#v", artifactID, reference, markdown, blocks)
	}
	return blocks[holder].ID
}

func blockOffsetsOf(blocks []model.ArtifactBlock) []pmdoc.BlockOffset {
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index, block := range blocks {
		offsets[index] = pmdoc.BlockOffset{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return offsets
}

type blockPair struct {
	BlockID, ToKind, ToID string
	CreatedVersion        int
	CreatedAt             time.Time
	SourceSeq             *int64
}

func blockPairsOf(t *testing.T, database *store.Store, artifactID string) []blockPair {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, to_kind, to_id, created_version, created_at, source_seq
		from block_refs where artifact_id = $1 order by block_id, to_kind, to_id
	`, artifactID)
	if err != nil {
		t.Fatalf("read block_refs: %v", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (blockPair, error) {
		var pair blockPair
		err := row.Scan(&pair.BlockID, &pair.ToKind, &pair.ToID, &pair.CreatedVersion, &pair.CreatedAt, &pair.SourceSeq)
		return pair, err
	})
	if err != nil {
		t.Fatalf("scan block_refs: %v", err)
	}
	return pairs
}

type refRow struct {
	ToKind, ToID string
	CreatedAt    time.Time
	SourceSeq    *int64
}

func refsFrom(t *testing.T, database *store.Store, fromKind, fromID string) []refRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, created_at, source_seq from refs
		where from_kind = $1 and from_id = $2 order by to_kind, to_id
	`, fromKind, fromID)
	if err != nil {
		t.Fatalf("read refs: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (refRow, error) {
		var ref refRow
		err := row.Scan(&ref.ToKind, &ref.ToID, &ref.CreatedAt, &ref.SourceSeq)
		return ref, err
	})
	if err != nil {
		t.Fatalf("scan refs: %v", err)
	}
	return found
}

const shipItSpec = ":::callout{#ship_it kind=\"note\" title=\"\"}\nShip it after dispatch://CORE-2.\n:::\n\nOther paragraph.\n"

func TestBlockIndexIndexesAnOwedDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", shipItSpec, "")
	settle(t, database, spec)
	written := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set created_at = $2 where artifact_id = $1`, spec, written.Add(-time.Hour)); err != nil {
		t.Fatalf("date the version before its reference: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq) values ('artifact', $1, 'issue', 'CORE-2', $2, 7)
	`, spec, written); err != nil {
		t.Fatalf("write the document's reference: %v", err)
	}
	markdown, blocks, err := service.TextWithBlocks(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Documents != 1 || tick.LiveAhead != 0 || tick.OwedDocuments != 0 || tick.Full || tick.Cursor.Documents != "" {
		t.Fatalf("tick = %#v, want the one document indexed and nothing owed", tick)
	}
	if version := blockIndexAt(t, database, spec); version == nil || *version != 1 {
		t.Fatalf("blocks indexed at %v, want version 1", version)
	}
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, spec).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("version 1 recorded indexed = %v (%v)", recorded, err)
	}
	if len(blocks) < 2 {
		t.Fatalf("the spec has blocks %#v, want the callout and its paragraphs", blocks)
	}
	for _, block := range blocks {
		var changed int
		var text string
		if err := database.Pool.QueryRow(ctx, `
			select d.changed_version, t.text from document_blocks d
			join document_block_texts t on t.artifact_id = d.artifact_id and t.block_id = d.block_id and t.version = 1
			where d.artifact_id = $1 and d.block_id = $2
		`, spec, block.ID).Scan(&changed, &text); err != nil {
			t.Fatalf("block %s is not indexed: %v", block.ID, err)
		}
		if changed != 1 || text != markdown[block.From:block.To] {
			t.Fatalf("block %s changed at %d with text %q, want version 1 and %q", block.ID, changed, text, markdown[block.From:block.To])
		}
	}
	holder := holderOf(t, service, spec, "dispatch://CORE-2")
	seq := int64(7)
	want := []blockPair{{BlockID: holder, ToKind: "issue", ToID: "CORE-2", CreatedVersion: 1, CreatedAt: written, SourceSeq: &seq}}
	if pairs := blockPairsOf(t, database, spec); len(pairs) != 1 || pairs[0].BlockID != holder || pairs[0].ToID != "CORE-2" ||
		!pairs[0].CreatedAt.Equal(written) || pairs[0].SourceSeq == nil || *pairs[0].SourceSeq != seq {
		t.Fatalf("block_refs = %#v, want %#v", pairs, want)
	}
	var excerptVersion *int
	var excerptBlock *string
	if err := database.Pool.QueryRow(ctx, `
		select excerpt_version, excerpt_block_id from refs where from_kind = 'artifact' and from_id = $1
	`, spec).Scan(&excerptVersion, &excerptBlock); err != nil {
		t.Fatalf("read the mention's excerpt: %v", err)
	}
	if excerptVersion == nil || *excerptVersion != 1 || excerptBlock == nil || *excerptBlock != holder {
		t.Fatalf("the mention's excerpt is block %v at version %v, want block %s at version 1", excerptBlock, excerptVersion, holder)
	}
}

func TestAFirstIndexOfATargetAnotherBlockHeldPublishesItsTupleAtItsOwnEvent(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "held",
		"First cites dispatch://CORE-2.\n\nSecond cites dispatch://CORE-2.\n", "")
	settle(t, database, spec)
	held := holderOf(t, service, spec, "First cites")
	linked := holderOf(t, service, spec, "Second cites")
	if held == linked {
		t.Fatalf("both mentions of CORE-2 are in block %s, so this test proves nothing", held)
	}
	written := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	position := appendIssueEvent(t, database)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq) values ('artifact', $1, 'issue', 'CORE-2', $2, $3)
	`, spec, written, position); err != nil {
		t.Fatalf("write the document's reference: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at, source_seq)
		select $1::uuid, $2, a.ref_key || '#' || $2, 'issue', 'CORE-2', 'mentions', 1, $3, $4 from artifacts a where a.id = $1::uuid
	`, spec, held, written, position); err != nil {
		t.Fatalf("write the first paragraph's mention: %v", err)
	}
	if blocks := countRows(t, database, "document_blocks", spec); blocks != 0 {
		t.Fatalf("the document holds %d document_blocks row(s) before the pass, want none: this test proves nothing", blocks)
	}
	if version := blockIndexAt(t, database, spec); version != nil {
		t.Fatalf("the document's blocks stand at %d before the pass, want it owed: this test proves nothing", *version)
	}
	var versionAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select created_at from artifact_versions where artifact_id = $1 and number = 1
	`, spec).Scan(&versionAt); err != nil {
		t.Fatalf("read version 1 of %s: %v", spec, err)
	}
	if versionAt.Equal(written) {
		t.Fatalf("version 1 of %s is dated %s, as the document's reference is: this test proves nothing", spec, versionAt)
	}
	heldRow := func() string {
		t.Helper()
		var row string
		if err := database.Pool.QueryRow(ctx, `
			select to_jsonb(r)::text from block_refs r
			where r.artifact_id = $1 and r.block_id = $2 and r.kind = 'mentions' and r.to_kind = 'issue' and r.to_id = 'CORE-2'
		`, spec, held).Scan(&row); err != nil {
			t.Fatalf("read the first paragraph's mention: %v", err)
		}
		return row
	}
	before := heldRow()

	tick := reconcileBlockIndex(t, service, "")
	rows, err := database.Pool.Query(ctx, `
		select id from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id
	`, spec)
	if err != nil {
		t.Fatalf("read the publications of %s: %v", spec, err)
	}
	published, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("scan the publications of %s: %v", spec, err)
	}
	var created *time.Time
	var seq, legacy *int64
	if err := database.Pool.QueryRow(ctx, `
		select b.created_at, b.source_seq, newest.legacy_source_seq
		from (select $1::uuid as artifact_id, $2::text as block_id) wanted
		left join block_refs b on b.artifact_id = wanted.artifact_id and b.block_id = wanted.block_id
		                      and b.kind = 'mentions' and b.to_kind = 'issue' and b.to_id = 'CORE-2'
		left join lateral (
			select t.legacy_source_seq from graph_tuples t
			where t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind and t.to_kind = b.to_kind and t.to_id = b.to_id
			order by t.seq desc limit 1
		) newest on true
	`, spec, linked).Scan(&created, &seq, &legacy); err != nil {
		t.Fatalf("read block %s's mention and its tuple: %v", linked, err)
	}
	positionText := func(position *int64) string {
		if position == nil {
			return "null"
		}
		return fmt.Sprint(*position)
	}
	if created == nil || !created.Equal(versionAt) {
		got := "null"
		if created != nil {
			got = created.String()
		}
		t.Fatalf("the late pass wrote block %s's mention with created_at %s, want version 1's %s, the date its plan gives a link whose target another block held (tick %#v)",
			linked, got, versionAt, tick)
	}
	if len(published) != 1 {
		t.Fatalf("the late pass appended %d references.published event(s) %v for %s, want one, which block %s's mention names (tick %#v)",
			len(published), published, spec, linked, tick)
	}
	if seq == nil || *seq != published[0] {
		t.Fatalf("the late pass wrote block %s's mention with source_seq %s, want the pass's references.published %d",
			linked, positionText(seq), published[0])
	}
	if legacy == nil || *legacy != published[0] {
		t.Fatalf("the tuple of block %s's mention has legacy_source_seq %s, want the pass's references.published %d",
			linked, positionText(legacy), published[0])
	}
	if after := heldRow(); after != before {
		t.Fatalf("the late pass changed the first paragraph's mention from %s to %s, want it unchanged", before, after)
	}
}

func TestBlockIndexSkipsADocumentWhoseLiveTextIsAheadOfItsVersion(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", shipItSpec, "Ship it.\n")

	tick := reconcileBlockIndex(t, service, "")
	if tick.Documents != 0 || tick.LiveAhead != 1 || tick.OwedDocuments != 1 {
		t.Fatalf("tick = %#v, want the document skipped as live ahead and still owed", tick)
	}
	if version := blockIndexAt(t, database, spec); version != nil {
		t.Fatalf("blocks indexed at %d, want the document still owed", *version)
	}
	var blocks, indexed int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_blocks where artifact_id = $1),
		       (select count(*) from document_indexed_versions where artifact_id = $1)
	`, spec).Scan(&blocks, &indexed); err != nil {
		t.Fatal(err)
	}
	if blocks != 0 || indexed != 0 {
		t.Fatalf("a skipped document has %d blocks and %d indexed versions, want none", blocks, indexed)
	}
}

func TestBlockIndexIndexesAClosedDocumentWhoseLiveTextEqualsItsVersion(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", shipItSpec, "")
	var pending bool
	if err := database.Pool.QueryRow(context.Background(), `
		update issues set closed_at = now() where key = 'CORE-1'
		returning exists (select 1 from doc_settlements_pending where artifact_id = $1)
	`, spec).Scan(&pending); err != nil || !pending {
		t.Fatalf("close CORE-1 with its document owing a settlement: pending %v (%v)", pending, err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Documents != 1 || tick.LiveAhead != 0 || tick.OwedDocuments != 0 {
		t.Fatalf("tick = %#v, want the closed document indexed", tick)
	}
	if version := blockIndexAt(t, database, spec); version == nil || *version != 1 {
		t.Fatalf("blocks indexed at %v, want version 1", version)
	}
	holder := holderOf(t, service, spec, "dispatch://CORE-2")
	if pairs := blockPairsOf(t, database, spec); len(pairs) != 1 || pairs[0].BlockID != holder {
		t.Fatalf("block_refs = %#v, want the mention from block %s", pairs, holder)
	}
}

func TestAClosedIssuesDocumentIsLeftOwedLikeAnOpenOneUntilItSettles(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	const stored = "The paragraph version 1 holds.\n"
	const edit = "The line no version holds yet."
	type twin struct{ issue, id string }
	twins := []twin{{issue: "CORE-1"}, {issue: "CORE-2"}}
	for index := range twins {
		twins[index].id = createOwedDocument(t, database, service, twins[index].issue, "", "spec", stored+"\n"+edit+"\n", stored)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'CORE-1'`); err != nil {
		t.Fatalf("close CORE-1: %v", err)
	}
	for _, document := range twins {
		closeDocumentRoom(t, service, document.id)
		live, _, err := service.TextWithBlocks(ctx, document.id)
		if err != nil {
			t.Fatalf("read the live document of %s: %v", document.issue, err)
		}
		var pending bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, document.id).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(live, edit) || !pending {
			t.Fatalf("%s's document reads %q (settlement pending %v), want the edit ahead of version 1 %q and a settlement owed", document.issue, live, pending, stored)
		}
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.LiveAhead != 2 || tick.Documents != 0 || tick.OwedDocuments != 2 {
		t.Fatalf("tick = %#v, want both documents counted live ahead, neither indexed and both owed", tick)
	}
	for _, document := range twins {
		if version := blockIndexAt(t, database, document.id); version != nil {
			t.Fatalf("%s's document is indexed at version %d before its settlement, want it owed", document.issue, *version)
		}
	}

	for _, document := range twins {
		if err := service.SettleIssueDocuments(ctx, document.issue); err != nil {
			t.Fatalf("settle the documents of %s: %v", document.issue, err)
		}
	}
	var closed bool
	if err := database.Pool.QueryRow(ctx, `select closed_at is not null from issues where key = 'CORE-1'`).Scan(&closed); err != nil || !closed {
		t.Fatalf("CORE-1 reads closed %v (%v) after its settlement, want it still closed", closed, err)
	}
	for _, document := range twins {
		var latest int
		var markdown string
		if err := database.Pool.QueryRow(ctx, `
			select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
		`, document.id).Scan(&latest, &markdown); err != nil {
			t.Fatalf("read the latest version of %s's document: %v", document.issue, err)
		}
		if latest != 2 || !strings.Contains(markdown, edit) {
			t.Fatalf("%s's latest version is %d %q, want version 2 holding the edit", document.issue, latest, markdown)
		}
		if version := blockIndexAt(t, database, document.id); version == nil || *version != 2 {
			t.Fatalf("%s's document is indexed at %v, want version 2", document.issue, version)
		}
		typed := holderOf(t, service, document.id, edit)
		var changed int
		var blockText string
		if err := database.Pool.QueryRow(ctx, `
			select d.changed_version, coalesce(t.text, '') from document_blocks d
			join document_block_texts t on t.artifact_id = d.artifact_id and t.block_id = d.block_id and t.version = 2
			where d.artifact_id = $1 and d.block_id = $2
		`, document.id, typed).Scan(&changed, &blockText); err != nil {
			t.Fatalf("read block %s, which the edit made in %s's document: %v", typed, document.issue, err)
		}
		if changed != 2 || !strings.Contains(blockText, edit) {
			t.Fatalf("block %s, which the edit made in %s's document, is dated version %d with text %q at version 2, want version 2 with the edit", typed, document.issue, changed, blockText)
		}
	}
}

func TestSettlementLeavesAnOversizedOrdinaryBlockIndexForTheDrain(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	service.blockIndexBound = 2
	const before = "First.\n"
	const after = before + "\nSecond.\n\nThird.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "large", after, before)

	settleCurrentGeneration(t, service, document)
	if version := latestVersionNumber(t, service, document); version != 2 {
		t.Fatalf("settlement saved version %d, want 2", version)
	}
	if version := blockIndexAt(t, database, document); version != nil {
		t.Fatalf("settlement indexed version %d inline, want it owed to the drain", *version)
	}
	if count := countBlockNodes(t, database, document); count != 0 {
		t.Fatalf("settlement wrote %d ordinary block nodes inline, want none", count)
	}

	reconcileBlockIndex(t, service, "")
	if version := blockIndexAt(t, database, document); version == nil || *version != 2 {
		t.Fatalf("the drain indexed version %v, want 2", version)
	}
	if count := countBlockNodes(t, database, document); count != 3 {
		t.Fatalf("the drain wrote %d ordinary block nodes, want 3", count)
	}
}

func TestBlockIndexIsNotHeldByDocumentsItSkips(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	skipped := make([]string, 25)
	for index := range skipped {
		id := fmt.Sprintf("00000000-0000-0000-0000-0000000000%02d", index+1)
		skipped[index] = createOwedDocument(t, database, service, "CORE-1", id, fmt.Sprintf("draft-%02d", index+1),
			fmt.Sprintf("Live text %d.\n", index+1), fmt.Sprintf("Earlier text %d.\n", index+1))
	}
	last := createOwedDocument(t, database, service, "CORE-1", "ffffffff-ffff-ffff-ffff-ffffffffffff", "spec", shipItSpec, "")
	settle(t, database, last)

	first := reconcileBlockIndex(t, service, "")
	if first.Documents != 0 || first.LiveAhead != blockIndexDocumentBatch || !first.Full || first.Cursor.Documents != skipped[blockIndexDocumentBatch-1] {
		t.Fatalf("first tick = %#v, want a full batch of skipped documents and the cursor past them", first)
	}
	second := reconcileBlockIndex(t, service, first.Cursor.Documents)
	if second.Documents != 1 || second.LiveAhead != len(skipped)-blockIndexDocumentBatch || second.Full || second.Cursor.Documents != "" || second.OwedDocuments != len(skipped) {
		t.Fatalf("second tick = %#v, want the last document indexed past the skipped ones, which stay owed", second)
	}
	if version := blockIndexAt(t, database, last); version == nil || *version != 1 {
		t.Fatalf("the last document's blocks are indexed at %v, want version 1", version)
	}
	for _, id := range skipped {
		if version := blockIndexAt(t, database, id); version != nil {
			t.Fatalf("skipped document %s indexed at %d, want it owed", id, *version)
		}
	}
	if again := reconcileBlockIndex(t, service, second.Cursor.Documents); again.LiveAhead != blockIndexDocumentBatch || again.Documents != 0 {
		t.Fatalf("third tick = %#v, want the batch to start over at the skipped documents", again)
	}
}

// If this test fails because it is brittle, delete it.
func TestBlockIndexDoesNotRereadALiveAheadDocumentUntilItMoves(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	edited := createOwedDocument(t, database, service, "CORE-1", "", "edited", "Live text one.\n", "Earlier text one.\n")
	versioned := createOwedDocument(t, database, service, "CORE-1", "", "versioned", "Live text two.\n", "Earlier text two.\n")
	opened := createOwedDocument(t, database, service, "CORE-1", "", "opened", "Live text three.\n", "Earlier text three.\n")
	indexedElsewhere := createOwedDocument(t, database, service, "CORE-1", "", "indexed", "Live text four.\n", "Earlier text four.\n")
	documents := []string{edited, versioned, opened, indexedElsewhere}
	for _, id := range documents {
		closeDocumentRoom(t, service, id)
	}
	liveAhead := liveAheadDocuments{}
	tick := func() BlockIndexTick {
		t.Helper()
		tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAhead)
		if err != nil {
			t.Fatalf("block index tick: %v", err)
		}
		return tick
	}
	live := func(id string) string {
		t.Helper()
		markdown, _, err := service.TextWithBlocks(ctx, id)
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return markdown
	}
	storeAsVersion1 := func(id string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, id, live(id)); err != nil {
			t.Fatalf("store the live text of %s as version 1: %v", id, err)
		}
	}
	settlementMark := func(id string) time.Time {
		t.Helper()
		var markedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select marked_at from doc_settlements_pending where artifact_id = $1`, id).Scan(&markedAt); err != nil {
			t.Fatalf("read the pending settlement of %s: %v", id, err)
		}
		return markedAt
	}

	if first := tick(); first.LiveAhead != 4 || first.Documents != 0 {
		t.Fatalf("first tick = %#v, want the four documents live ahead", first)
	}
	for _, id := range documents {
		storeAsVersion1(id)
	}
	if second := tick(); second.LiveAhead != 4 || second.Documents != 0 || second.OwedDocuments != 4 {
		t.Fatalf("second tick = %#v, want the four documents counted live ahead unread", second)
	}

	later, err := pmdoc.Parse("Later text one.\n")
	if err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, edited, func(*pmdoc.Node) *pmdoc.Node { return later })
	waitForLandedAppends(t, service, edited)
	closeDocumentRoom(t, service, edited)
	storeAsVersion1(edited)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
	`, versioned, live(versioned)); err != nil {
		t.Fatalf("write version 2 of %s: %v", versioned, err)
	}
	mark := settlementMark(opened)
	if err := service.warmLiveDocument(ctx, opened); err != nil {
		t.Fatalf("open the room of %s: %v", opened, err)
	}
	if service.srv.GetDoc(opened) == nil || !settlementMark(opened).Equal(mark) {
		t.Fatalf("opening the room of %s left none resident or moved its settlement mark", opened)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 1, store_owed_at = null where artifact_id = $1`, indexedElsewhere); err != nil {
		t.Fatalf("index %s elsewhere: %v", indexedElsewhere, err)
	}

	if third := tick(); third.Documents != 3 || third.LiveAhead != 0 || third.OwedDocuments != 0 {
		t.Fatalf("third tick = %#v, want the three documents read again and indexed", third)
	}
	if len(liveAhead) != 0 {
		t.Fatalf("the loop still remembers %v, want nothing", liveAhead)
	}
}

func writeAsAnOlderBuild(t *testing.T, database *store.Store, service *Service, artifactID, from, to string) (model.Version, int64) {
	t.Helper()
	ctx := context.Background()
	replaced := false
	var replace func(node *pmdoc.Node)
	replace = func(node *pmdoc.Node) {
		if node.Type == "text" && strings.Contains(node.Text, from) {
			node.Text, replaced = strings.Replace(node.Text, from, to, 1), true
		}
		for _, child := range node.Children {
			replace(child)
		}
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		replace(tree)
		return tree
	})
	if !replaced {
		t.Fatalf("no text of %s holds %q", artifactID, from)
	}
	waitForLandedAppends(t, service, artifactID)
	live, _, err := service.TextWithBlocks(ctx, artifactID)
	if err != nil || !strings.Contains(live, to) {
		t.Fatalf("live text after the edit = %q (%v), want it to hold %q", live, err, to)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var version model.Version
	if err := tx.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
		returning number, created_at
	`, artifactID, live).Scan(&version.Number, &version.CreatedAt); err != nil {
		t.Fatalf("write the version: %v", err)
	}
	eventID := appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, artifactID, "spec.md", version.Number))
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('artifact', $1, 'issue', 'CORE-2', $2)
		on conflict do nothing
	`, artifactID, eventID); err != nil {
		t.Fatalf("index the version's references: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return version, eventID
}

const citedSpec = ":::callout{#ship_it kind=\"note\" title=\"\"}\nShip it.\n:::\n\nOther paragraph.\n"

func indexedSpec(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", citedSpec, "")
	settle(t, database, spec)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("indexing version 1: tick = %#v", tick)
	}
	return spec
}

func TestAnOlderBuildsVersionWriteIsIndexedWithNoCommand(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := indexedSpec(t, database, service)
	version, eventID := writeAsAnOlderBuild(t, database, service, spec, "Ship it.", "Ship it after dispatch://CORE-2.")
	if indexed := blockIndexAt(t, database, spec); indexed != nil {
		t.Fatalf("after the older build's version the blocks stand at %d, want the document owed", *indexed)
	}

	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
		t.Fatalf("tick = %#v, want the older build's version indexed", tick)
	}
	if indexed := blockIndexAt(t, database, spec); indexed == nil || *indexed != version.Number {
		t.Fatalf("blocks indexed at %v, want version %d", indexed, version.Number)
	}
	holder := holderOf(t, service, spec, "dispatch://CORE-2")
	pairs := blockPairsOf(t, database, spec)
	if len(pairs) != 1 || pairs[0].BlockID != holder || pairs[0].ToID != "CORE-2" || pairs[0].CreatedVersion != version.Number ||
		!pairs[0].CreatedAt.Equal(version.CreatedAt) || pairs[0].SourceSeq == nil || *pairs[0].SourceSeq != eventID {
		t.Fatalf("block_refs = %#v, want the mention from %s created by version %d at %s, event %d", pairs, holder, version.Number, version.CreatedAt, eventID)
	}
	var changed int
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_version from document_blocks where artifact_id = $1 and block_id = $2
	`, spec, holder).Scan(&changed); err != nil || changed != version.Number {
		t.Fatalf("the edited block changed at %d (%v), want version %d", changed, err, version.Number)
	}
}

func TestAReconciledLinkKeepsItsPlaceInSince(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := indexedSpec(t, database, service)
	_, eventID := writeAsAnOlderBuild(t, database, service, spec, "Ship it.", "Ship it after dispatch://CORE-2.")
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("tick = %#v, want the version indexed", tick)
	}
	holder := holderOf(t, service, spec, "dispatch://CORE-2")

	before := eventID - 1
	edges, err := refs.Edges(ctx, database.Pool, model.ServerReader, refs.Query{Direction: "in", Kind: "issue", ID: "CORE-2", Since: &before})
	if err != nil {
		t.Fatalf("read the references to CORE-2 since %d: %v", before, err)
	}
	if len(edges) != 1 || edges[0].Node.Kind != "block" || edges[0].Node.ID != "CORE-1/spec#"+holder ||
		edges[0].SourceSeq == nil || *edges[0].SourceSeq != eventID {
		t.Fatalf("references to CORE-2 since %d = %#v, want the block %s's mention from event %d", before, edges, holder, eventID)
	}
	edges, err = refs.Edges(ctx, database.Pool, model.ServerReader, refs.Query{Direction: "in", Kind: "issue", ID: "CORE-2", Since: &eventID})
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 0 {
		t.Fatalf("references to CORE-2 since its own event %d = %#v, want none", eventID, edges)
	}
}

func TestOlderItemTextCitingABlockIsReindexed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	commentAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	messageAt := time.Date(2026, 3, 5, 6, 7, 8, 0, time.UTC)
	var comment, message string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'See https://dispatch.example/issues/CORE-1/spec#b-ship%5Fit please.', $1)
		returning id::text
	`, commentAt).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Read dispatch://CORE-1/spec#b-ship%5Fit@v1 first.', $1)
		returning id::text
	`, messageAt).Scan(&message); err != nil {
		t.Fatalf("write the message: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq) values ('comment', $1, 'artifact', 'CORE-1/spec', $2, 3)
	`, comment, commentAt); err != nil {
		t.Fatalf("index the comment with the old grammar: %v", err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Items != 2 || tick.OwedItems != 0 {
		t.Fatalf("tick = %#v, want both items indexed and none owed", tick)
	}
	for _, item := range []struct {
		kind, id string
		at       time.Time
	}{{"comment", comment, commentAt}, {"comment", message, messageAt}} {
		got := refsFrom(t, database, item.kind, item.id)
		if len(got) != 1 || got[0].ToKind != "block" || got[0].ToID != "CORE-1/spec#ship_it" || !got[0].CreatedAt.Equal(item.at) || got[0].SourceSeq != nil {
			t.Fatalf("refs from the %s = %#v, want one edge to block CORE-1/spec#ship_it created at %s by no event", item.kind, got, item.at)
		}
	}
	commentRefs, messageRefs := refsFrom(t, database, "comment", comment), refsFrom(t, database, "comment", message)

	if again := reconcileBlockIndex(t, service, ""); again.Items != 0 || again.OwedItems != 0 {
		t.Fatalf("second tick = %#v, want nothing owed", again)
	}
	if got := refsFrom(t, database, "comment", comment); !reflect.DeepEqual(got, commentRefs) {
		t.Fatalf("the second tick changed the comment's refs: %#v -> %#v", commentRefs, got)
	}
	if got := refsFrom(t, database, "comment", message); !reflect.DeepEqual(got, messageRefs) {
		t.Fatalf("the second tick changed the refs of the message's comment: %#v -> %#v", messageRefs, got)
	}
}

func TestADrainedItemKeepsAConcurrentEdit(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'See https://dispatch.example/issues/CORE-1/spec#b-ship%5Fit.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if err := store.LockOwner(ctx, writer, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("take the comment's owner lock: %v", err)
	}
	if _, err := writer.Exec(ctx, `
		update comments set body = 'Read dispatch://CORE-1/spec#b-other first.', edited_at = now() where id = $1
	`, comment); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}

	ticked := make(chan error, 1)
	var tick BlockIndexTick
	go func() {
		var err error
		tick, err = service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		ticked <- err
	}()
	waitForLockWait(t, ctx, database, "%owner_lock%", ticked)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	select {
	case err := <-ticked:
		if err != nil {
			t.Fatalf("tick beside the edit: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the tick never finished after the edit committed")
	}
	if tick.Items != 0 || tick.OwedItems != 1 {
		t.Fatalf("tick beside the edit = %#v, want nothing written and the comment still owed", tick)
	}
	next, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if next.Items != 1 || next.OwedItems != 0 {
		t.Fatalf("second tick = %#v, want the comment indexed and nothing owed", next)
	}
	if got := refsFrom(t, database, "comment", comment); len(got) != 1 || got[0].ToKind != "block" || got[0].ToID != "CORE-1/spec#other" {
		t.Fatalf("refs from the comment = %#v, want the edited text's one edge to block CORE-1/spec#other", got)
	}
	var stillOwed bool
	err = database.Pool.QueryRow(ctx, `select true from block_grammar_owed where id = $1::uuid`, comment).Scan(&stillOwed)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the comment is still owed (%v), want its owed row gone", err)
	}
}

type itemBlockRow struct {
	ID              string
	Position        *int
	ChangedRevision int
	ChangedAt       time.Time
	MadeAt          *time.Time
	RemovedAt       *time.Time
}

func itemBlocksOf(t *testing.T, database *store.Store, kind, id string) map[string]itemBlockRow {
	t.Helper()
	query := `select block_id, position, changed_revision, changed_at, made_at, removed_at
		from comment_blocks where comment_id = $1::uuid`
	if kind == "message" {
		query = `select block_id, position, 0, changed_at, made_at, removed_at
			from message_blocks where message_id = $1::uuid`
	}
	rows, err := database.Pool.Query(context.Background(), query, id)
	if err != nil {
		t.Fatalf("read the blocks of %s %s: %v", kind, id, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (itemBlockRow, error) {
		var block itemBlockRow
		err := row.Scan(&block.ID, &block.Position, &block.ChangedRevision, &block.ChangedAt, &block.MadeAt, &block.RemovedAt)
		return block, err
	})
	if err != nil {
		t.Fatalf("scan the blocks of %s %s: %v", kind, id, err)
	}
	blocks := make(map[string]itemBlockRow, len(found))
	for _, block := range found {
		blocks[block.ID] = block
	}
	return blocks
}

func itemBlockRefsOf(t *testing.T, database *store.Store, kind, id string) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id || ' ' || to_kind || ' ' || to_id, created_at from `+kind+`_block_refs where `+kind+`_id = $1::uuid
	`, id)
	if err != nil {
		t.Fatalf("read the block links of %s %s: %v", kind, id, err)
	}
	defer rows.Close()
	links := map[string]time.Time{}
	for rows.Next() {
		var link string
		var at time.Time
		if err := rows.Scan(&link, &at); err != nil {
			t.Fatalf("scan a block link of %s %s: %v", kind, id, err)
		}
		links[link] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block links of %s %s: %v", kind, id, err)
	}
	return links
}

func checkItemBlock(t *testing.T, label string, blocks map[string]itemBlockRow, id string, position, revision int, at, madeAt time.Time) {
	t.Helper()
	block, ok := blocks[id]
	if !ok || block.Position == nil || *block.Position != position || block.ChangedRevision != revision ||
		!block.ChangedAt.Equal(at) || block.MadeAt == nil || !block.MadeAt.Equal(madeAt) || block.RemovedAt != nil {
		t.Fatalf("%s block %s = %#v (found %v), want current at position %d, changed at revision %d at %s, made at %s",
			label, id, block, ok, position, revision, at, madeAt)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBlockIndexIndexesItemsAnOlderBuildWrote(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	commentAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	messageAt := time.Date(2026, 3, 5, 6, 7, 8, 0, time.UTC)
	directAt := time.Date(2026, 3, 6, 7, 8, 9, 0, time.UTC)
	editedFirstAt := time.Date(2026, 3, 7, 8, 9, 10, 0, time.UTC)
	editedAt := time.Date(2026, 3, 8, 9, 10, 11, 0, time.UTC)
	insert := func(label, query string, args ...any) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&id); err != nil {
			t.Fatalf("write the %s: %v", label, err)
		}
		return id
	}
	comment := insert("comment", `
		insert into comments (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', E'First paragraph.\n\nSecond cites dispatch://CORE-2.', $1)
		returning id::text`, commentAt)
	message := insert("issue message", `
		insert into messages (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Read dispatch://CORE-2 now.', $1)
		returning id::text`, messageAt)
	direct := insert("direct message", `
		insert into messages (author, body, target, created_at)
		values ('{"kind":"user","id":"alice"}', E'Hello there.\n\nSee dispatch://CORE-2.', 'session:s1', $1)
		returning id::text`, directAt)
	edited := insert("comment to edit", `
		insert into comments (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', E'Alpha.\n\nBeta.\n\nGamma.', $1)
		returning id::text`, editedFirstAt)

	if tick, items := indexOwed(t, service); items != 4 || tick.Items != 0 {
		t.Fatalf("first tick = %#v, want the four items' blocks indexed and none owed", tick)
	}
	blocks := itemBlocksOf(t, database, "comment", comment)
	if len(blocks) != 2 {
		t.Fatalf("comment blocks = %#v, want two", blocks)
	}
	checkItemBlock(t, "comment", blocks, "b1", 0, 1, commentAt, commentAt)
	checkItemBlock(t, "comment", blocks, "b2", 1, 1, commentAt, commentAt)
	if links := itemBlockRefsOf(t, database, "comment", comment); len(links) != 1 || !links["b2 issue CORE-2"].Equal(commentAt) {
		t.Fatalf("comment block links = %#v, want b2's link to CORE-2 at %s", links, commentAt)
	}
	if got := refsFrom(t, database, "comment", comment); len(got) != 1 || got[0].ToID != "CORE-2" || !got[0].CreatedAt.Equal(commentAt) || got[0].SourceSeq != nil {
		t.Fatalf("refs from the comment = %#v, want one edge to CORE-2 at %s by no event", got, commentAt)
	}
	blocks = itemBlocksOf(t, database, "comment", message)
	if len(blocks) != 1 {
		t.Fatalf("blocks of the issue message's comment = %#v, want one", blocks)
	}
	checkItemBlock(t, "the issue message's comment", blocks, "b1", 0, 1, messageAt, messageAt)
	if links := itemBlockRefsOf(t, database, "comment", message); len(links) != 1 || !links["b1 issue CORE-2"].Equal(messageAt) {
		t.Fatalf("block links of the issue message's comment = %#v, want b1's link to CORE-2 at %s", links, messageAt)
	}
	if got := refsFrom(t, database, "comment", message); len(got) != 1 || got[0].ToID != "CORE-2" || !got[0].CreatedAt.Equal(messageAt) {
		t.Fatalf("refs from the issue message's comment = %#v, want one edge to CORE-2 at %s", got, messageAt)
	}
	blocks = itemBlocksOf(t, database, "comment", direct)
	if len(blocks) != 2 {
		t.Fatalf("blocks of the direct message's comment = %#v, want two", blocks)
	}
	checkItemBlock(t, "the direct message's comment", blocks, "b1", 0, 1, directAt, directAt)
	checkItemBlock(t, "the direct message's comment", blocks, "b2", 1, 1, directAt, directAt)
	if links := itemBlockRefsOf(t, database, "comment", direct); len(links) != 1 || !links["b2 issue CORE-2"].Equal(directAt) {
		t.Fatalf("block links of the direct message's comment = %#v, want b2's link to CORE-2 at %s", links, directAt)
	}
	if got := refsFrom(t, database, "comment", direct); len(got) != 1 || got[0].ToID != "CORE-2" || !got[0].CreatedAt.Equal(directAt) {
		t.Fatalf("refs from the direct message's comment = %#v, want one edge to CORE-2 at %s", got, directAt)
	}
	for _, id := range []string{message, direct} {
		if indexed := itemBlocksOf(t, database, "message", id); len(indexed) != 0 {
			t.Fatalf("the tick indexed the message %s itself: %#v, want its comment alone", id, indexed)
		}
	}
	blocks = itemBlocksOf(t, database, "comment", edited)
	if len(blocks) != 3 {
		t.Fatalf("blocks of the comment to edit = %#v, want three", blocks)
	}
	for position, id := range []string{"b1", "b2", "b3"} {
		checkItemBlock(t, "comment to edit", blocks, id, position, 1, editedFirstAt, editedFirstAt)
	}

	if _, err := database.Pool.Exec(ctx, `
		with kept as (
			insert into post_body_history (comment_id, body, edited_by, edited_at) select id, body, author, $2 from comments where id = $1::uuid
		)
		update comments set body = E'Gamma.\n\nAlpha.\n\nBeta, reworded, cites dispatch://CORE-2.\n\nDelta.', edited_at = $2
		where id = $1::uuid
	`, edited, editedAt); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if tick, items := indexOwed(t, service); items != 1 {
		t.Fatalf("tick after the edit = %#v, want the edited comment's blocks indexed and none owed", tick)
	}
	blocks = itemBlocksOf(t, database, "comment", edited)
	if len(blocks) != 4 {
		t.Fatalf("blocks of the edited comment = %#v, want four", blocks)
	}
	checkItemBlock(t, "edited comment", blocks, "b3", 0, 1, editedFirstAt, editedFirstAt)
	checkItemBlock(t, "edited comment", blocks, "b1", 1, 1, editedFirstAt, editedFirstAt)
	checkItemBlock(t, "edited comment", blocks, "b2", 2, 2, editedAt, editedFirstAt)
	checkItemBlock(t, "edited comment", blocks, "b4", 3, 2, editedAt, editedAt)
	var revision, next int
	var owedAt *time.Time
	if err := database.Pool.QueryRow(ctx, `
		select revision, next_block, owed_at from comment_block_state where comment_id = $1::uuid
	`, edited).Scan(&revision, &next, &owedAt); err != nil {
		t.Fatalf("read the edited comment's block state: %v", err)
	}
	if revision != 2 || next != 5 || owedAt != nil {
		t.Fatalf("edited comment's state = revision %d, next block %d, owed at %v; want revision 2, next block 5, not owed", revision, next, owedAt)
	}
	if links := itemBlockRefsOf(t, database, "comment", edited); len(links) != 1 || !links["b2 issue CORE-2"].Equal(editedAt) {
		t.Fatalf("edited comment block links = %#v, want b2's link to CORE-2 at %s", links, editedAt)
	}
	if got := refsFrom(t, database, "comment", edited); len(got) != 1 || got[0].ToID != "CORE-2" || !got[0].CreatedAt.Equal(editedAt) {
		t.Fatalf("refs from the edited comment = %#v, want one edge to CORE-2 at %s", got, editedAt)
	}

	if again, items := indexOwed(t, service); items != 0 {
		t.Fatalf("third tick = %#v, want nothing owed", again)
	}
}

func TestTheBlockIndexReindexesItemsRebuildRefsOwed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', E'One.\n\nTwo cites dispatch://CORE-2.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if tick, items := indexOwed(t, service); items != 1 {
		t.Fatalf("first tick = %#v, want the comment indexed", tick)
	}
	before := itemBlocksOf(t, database, "comment", comment)
	report, err := refs.RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild refs: %v", err)
	}
	if report.ItemsOwed != 1 {
		t.Fatalf("rebuild report = %#v, want the one comment owed", report)
	}
	if tick, items := indexOwed(t, service); items != 1 {
		t.Fatalf("tick after rebuild-refs = %#v, want the comment indexed and none owed", tick)
	}
	if after := itemBlocksOf(t, database, "comment", comment); !reflect.DeepEqual(after, before) {
		t.Fatalf("re-indexing changed the comment's blocks: %#v -> %#v", before, after)
	}
	var revision int
	if err := database.Pool.QueryRow(ctx, `select revision from comment_block_state where comment_id = $1::uuid`, comment).Scan(&revision); err != nil || revision != 1 {
		t.Fatalf("revision after the re-index = %d (%v), want 1", revision, err)
	}
}

func windowsOf(t *testing.T, database *store.Store, kind, ownerKey string) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, case when q.id is null then e.covers else q.covers end
		from embeddings e full join embedding_queue q using (kind, id)
		where kind = $1 and split_part(id, '#', 1) = $2
	`, kind, ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	defer rows.Close()
	windows := map[string][]string{}
	for rows.Next() {
		var id string
		var covers []string
		if err := rows.Scan(&id, &covers); err != nil {
			t.Fatalf("scan a window of %s %s: %v", kind, ownerKey, err)
		}
		windows[id] = covers
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	return windows
}

func windowTextsOf(t *testing.T, database *store.Store, kind, ownerKey string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, coalesce(q.text_snapshot, e.text_snapshot)
		from embeddings e full join embedding_queue q using (kind, id)
		where kind = $1 and split_part(id, '#', 1) = $2
	`, kind, ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	defer rows.Close()
	windows := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatalf("scan a window of %s %s: %v", kind, ownerKey, err)
		}
		windows[id] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	return windows
}

func seedItemsWithBlocks(t *testing.T, database *store.Store) (comment, message, ask string) {
	t.Helper()
	ctx := context.Background()
	for _, item := range []struct {
		into *string
		sql  string
	}{
		{&comment, `insert into comments (issue_key, author, body)
			values ('CORE-1', '{"kind":"user","id":"alice"}', E'The first paragraph.\n\nThe second paragraph.') returning id::text`},
		{&message, `insert into messages (issue_key, author, body)
			values ('CORE-1', '{"kind":"user","id":"alice"}', 'A message of one block.') returning id::text`},
		{&ask, `insert into asks (issue_key, author, question, options)
			values ('CORE-1', '{"kind":"session","id":"asker"}', 'Which region?', '[{"label":"eu"}]') returning id::text`},
	} {
		if err := database.Pool.QueryRow(ctx, item.sql).Scan(item.into); err != nil {
			t.Fatalf("seed an item: %v", err)
		}
	}
	return comment, message, ask
}

func TestAnItemWrittenBeforeThisChangeGetsWindowsFromOnePass(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", "# Notes\n\nA paragraph of the document.\n", "")
	settle(t, database, document)
	comment, message, ask := seedItemsWithBlocks(t, database)
	if tick, items := indexOwed(t, service); tick.Documents != 1 || items < 3 {
		t.Fatalf("first tick = %#v, and %d items are indexed, want the document and the three items", tick, items)
	}
	owners := map[string]string{
		document:             refs.DocumentWindowKind,
		"comment/" + comment: "comment_block",
		"comment/" + message: "comment_block",
		"ask/" + ask:         "ask_part",
	}
	for owner, kind := range owners {
		if windows := windowsOf(t, database, kind, owner); len(windows) == 0 {
			t.Fatalf("%s %s holds no window after the tick that indexed its blocks", kind, owner)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		delete from embeddings where kind in ('document_block', 'comment_block', 'ask_part');
		update document_block_versions set windows_owed_at = now();
		update comment_block_state set windows_owed_at = now();
		update ask_block_state set windows_owed_at = now();
	`); err != nil {
		t.Fatalf("delete the windows: %v", err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Windows != 4 {
		t.Fatalf("the window arm gave windows to %d owners (%#v), want the document, the comment, the message's comment and the ask", tick.Windows, tick)
	}
	windows := map[string]map[string][]string{}
	for owner, kind := range owners {
		windows[owner] = windowsOf(t, database, kind, owner)
		if len(windows[owner]) == 0 {
			t.Errorf("%s %s holds no window after one drift pass", kind, owner)
		}
		for id, covers := range windows[owner] {
			if len(covers) == 0 {
				t.Errorf("window %s covers no block", id)
			}
		}
	}
	if next := reconcileBlockIndex(t, service, ""); next.Windows != 0 {
		t.Fatalf("the next tick windowed %d owners (%#v), want none left", next.Windows, next)
	}
	for owner, kind := range owners {
		if got := windowsOf(t, database, kind, owner); !reflect.DeepEqual(got, windows[owner]) {
			t.Errorf("the windows of %s %s moved: %v -> %v", kind, owner, windows[owner], got)
		}
	}
}

func TestWindowArmWindowsTheStoredVersionOfADocumentWhoseLiveTextIsAhead(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	const stored = "# Notes\n\nThe stored paragraph.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", stored, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("first tick = %#v, want the document's blocks indexed", tick)
	}

	if _, err := joinedReplaceText(service, document, stored+"\nThe live paragraph.\n",
		model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("edit the document past its latest version: %v", err)
	}
	live, _, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read the live text of the document: %v", err)
	}
	if !strings.Contains(live, "The live paragraph.") {
		t.Fatalf("the live text holds no edit: %q", live)
	}
	var pending bool
	if err := database.Pool.QueryRow(ctx,
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, document,
	).Scan(&pending); err != nil || !pending {
		t.Fatalf("the document owes a settlement = %v (%v), want it owing one: this test is for that case", pending, err)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from embeddings where kind = $1 and split_part(id, '#', 1) = $2`,
		refs.DocumentWindowKind, document); err != nil {
		t.Fatalf("delete the document's windows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())
		 where artifact_id = $1::uuid`, document); err != nil {
		t.Fatalf("mark the document owed its windows: %v", err)
	}
	owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 10)
	if err != nil {
		t.Fatalf("list the documents owed their windows: %v", err)
	}
	if !slices.Contains(owed, document) {
		t.Fatalf("the window arm is not owed document %s, which holds no window: %v", document, owed)
	}

	if tick := reconcileBlockIndex(t, service, ""); tick.Windows != 1 {
		t.Fatalf("the window arm gave windows to %d owners (%#v), want the document", tick.Windows, tick)
	}
	windows := windowTextsOf(t, database, refs.DocumentWindowKind, document)
	if len(windows) == 0 {
		t.Fatalf("one pass left document %s unwindowed", document)
	}
	held := false
	for id, text := range windows {
		if strings.Contains(text, "The live paragraph.") {
			t.Fatalf("window %s holds the unsettled edit's text, which no version holds: %q", id, text)
		}
		held = held || strings.Contains(text, "The stored paragraph.")
	}
	if !held {
		t.Fatalf("no window of document %s holds its stored version's text: %v", document, windows)
	}
	if owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 10); err != nil {
		t.Fatalf("list the documents owed their windows: %v", err)
	} else if slices.Contains(owed, document) {
		t.Fatalf("the windowed document %s is still owed its windows: %v", document, owed)
	}
}

func TestAWindowWriteMatchesBeforeItTakesTheLock(t *testing.T) {
	t.Parallel()
	const stored = "# Notes\n\nThe stored paragraph.\n"
	for _, test := range []struct {
		name      string
		meanwhile string
		windowed  bool
	}{{
		name:     "nothing moved while it waited",
		windowed: true,
	}, {
		name: "a version was stored while it waited",
		meanwhile: `insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, number + 1, 'The next version.', authors from artifact_versions
			where artifact_id = $1 order by number desc limit 1`,
	}, {
		name:      "the block index moved while it waited",
		meanwhile: `update document_block_versions set version = null where artifact_id = $1`,
	}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			recorder := &storetest.StatementRecorder{}
			service := blockIndexServiceOn(t, storetest.TracedStore(t, database, recorder))
			document := createOwedDocument(t, database, service, "CORE-1", "", "notes", stored, "")
			settle(t, database, document)
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("first tick = %#v, want the document's blocks indexed", tick)
			}
			if _, err := joinedReplaceText(service, document, stored+"\nThe live paragraph.\n",
				model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("edit the document past its latest version: %v", err)
			}
			for _, table := range []string{"embeddings", "embedding_queue"} {
				if _, err := database.Pool.Exec(ctx, `delete from `+table+` where kind = $1`, refs.DocumentWindowKind); err != nil {
					t.Fatalf("delete the document's windows from %s: %v", table, err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_versions set windows_owed_at = now() where artifact_id = $1`, document); err != nil {
				t.Fatalf("mark the document owed its windows: %v", err)
			}

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer holder.Rollback(ctx)
			issue := "CORE-1"
			if err := store.LockOwner(ctx, holder, *store.OwnerOf(&issue, &document)); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}
			before := len(recorder.Statements())
			matchReads := func() int {
				reads := 0
				for _, statement := range recorder.Statements()[before:] {
					if strings.Contains(statement, "select block_id, type, text_sha256 from document_blocks") {
						reads++
					}
				}
				return reads
			}
			type answer struct {
				windowed bool
				err      error
			}
			answered := make(chan answer, 1)
			go func() {
				windowed, err := service.windowDocument(ctx, document)
				answered <- answer{windowed: windowed, err: err}
			}()
			if early, ended, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the window write", answered); ended {
				t.Fatalf("the window write answered (%t, %v) while this test held the document's owner lock", early.windowed, early.err)
			} else if holdingXid != 0 {
				t.Fatalf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
			}
			if reads := matchReads(); reads != 1 {
				t.Errorf("the window write waits for the owner lock after %d reads of the rows its match takes, want the match done before the lock", reads)
			}
			if test.meanwhile != "" {
				if _, err := holder.Exec(ctx, test.meanwhile, document); err != nil {
					t.Fatalf("write under the owner lock: %v", err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			got := testwait.Receive(t, "the window write to end once the lock is free", answered)
			if got.err != nil || got.windowed != test.windowed {
				t.Fatalf("the window write answered windowed=%t (%v), want %t", got.windowed, got.err, test.windowed)
			}
			if reads := matchReads(); reads != 1 {
				t.Errorf("the window write read the rows its match takes %d times, want once, before the lock", reads)
			}

			windows := windowTextsOf(t, database, refs.DocumentWindowKind, document)
			var marked bool
			if err := database.Pool.QueryRow(ctx,
				`select windows_owed_at is not null from document_block_versions where artifact_id = $1`, document).Scan(&marked); err != nil {
				t.Fatalf("read the document's window marker: %v", err)
			}
			if !test.windowed {
				if len(windows) != 0 || !marked {
					t.Fatalf("the document holds the windows %v and is marked %t, want none written and the marker kept for the next pass", windows, marked)
				}
				return
			}
			held := false
			for id, text := range windows {
				if strings.Contains(text, "The live paragraph.") {
					t.Errorf("window %s holds the text of no version: %q", id, text)
				}
				held = held || strings.Contains(text, "The stored paragraph.")
			}
			if !held || marked {
				t.Errorf("the document holds the windows %v and is marked %t, want the stored version's text and no marker", windows, marked)
			}
		})
	}
}

func TestTheBlockIndexArmsWaitForTheDocumentsOwnerLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name      string
		ready     func(t *testing.T, service *Service)
		meanwhile func(t *testing.T, holder pgx.Tx, document string)
		wrote     func(t *testing.T, tick BlockIndexTick)
	}{
		{
			name:  "the owed arm meeting an index written while it waited",
			ready: func(*testing.T, *Service) {},
			meanwhile: func(t *testing.T, holder pgx.Tx, document string) {
				if _, err := holder.Exec(context.Background(), `
					update document_block_versions set version = (
						select max(number) from artifact_versions where artifact_id = $1 and markdown is not null
					) where artifact_id = $1
				`, document); err != nil {
					t.Fatalf("record the document's version indexed: %v", err)
				}
			},
			wrote: func(t *testing.T, tick BlockIndexTick) {
				if tick.Documents != 0 {
					t.Fatalf("the tick indexed %d documents (%#v) after another writer indexed the held one while it "+
						"waited, want none: it read what the document owed before the document's owner lock",
						tick.Documents, tick)
				}
			},
		},
		{
			name: "the window arm",
			ready: func(t *testing.T, service *Service) {
				if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
					t.Fatalf("first tick = %#v, want the document's blocks indexed", tick)
				}
				if _, err := service.store.Pool.Exec(context.Background(),
					`delete from embeddings where kind = $1`, refs.DocumentWindowKind); err != nil {
					t.Fatalf("delete the document's windows: %v", err)
				}
				if _, err := service.store.Pool.Exec(context.Background(),
					`update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())`); err != nil {
					t.Fatalf("mark the document owed its windows: %v", err)
				}
			},
			wrote: func(t *testing.T, tick BlockIndexTick) {
				if tick.Windows != 1 {
					t.Fatalf("the tick windowed %d owners (%#v), want the held document", tick.Windows, tick)
				}
			},
		},
	} {
		t.Run(arm.name, func(t *testing.T) {
			database, service := blockIndexService(t)
			ctx := context.Background()
			document := createOwedDocument(t, database, service, "CORE-1", "", "notes", "# Notes\n\nA paragraph.\n", "")
			settle(t, database, document)
			arm.ready(t, service)
			var issueKey *string
			if err := database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, document).Scan(&issueKey); err != nil {
				t.Fatalf("read the document's owner: %v", err)
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, *store.OwnerOf(issueKey, &document)); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}
			type answer struct {
				tick BlockIndexTick
				err  error
			}
			ticked := make(chan answer, 1)
			go func() {
				tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
				ticked <- answer{tick: tick, err: err}
			}()
			if early, answered, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the block-index tick", ticked); answered {
				t.Fatalf("the tick answered (%#v, %v) while this test held the document's owner lock: %s wrote under no owner lock",
					early.tick, early.err, arm.name)
			} else if holdingXid != 0 {
				t.Fatalf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
			}
			if arm.meanwhile != nil {
				arm.meanwhile(t, holder, document)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			got := testwait.Receive(t, "the tick to finish once the owner lock was released", ticked)
			if got.err != nil {
				t.Fatalf("the tick: %v", got.err)
			}
			arm.wrote(t, got.tick)
		})
	}
}

func TestABuildThatWritesNoWindowLeavesWindowsTheTickRewrites(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	comment, _, _ := seedItemsWithBlocks(t, database)
	if tick, items := indexOwed(t, service); items != 3 {
		t.Fatalf("first tick = %#v, want the three items indexed", tick)
	}
	owner := "comment/" + comment
	before := windowsOf(t, database, "comment_block", owner)
	if len(before) == 0 {
		t.Fatalf("the comment holds no window after its own index")
	}
	var stamped string
	if err := database.Pool.QueryRow(ctx, `
		select block_state from embedding_window_states where kind = 'comment_block' and owner_key = $1
	`, owner).Scan(&stamped); err != nil {
		t.Fatalf("read the block state the comment's windows were written from: %v", err)
	}

	if _, err := database.Pool.Exec(ctx, `
		update comments set body = E'One paragraph only, rewritten.', edited_at = now() where id = $1::uuid
	`, comment); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if tick, items := indexOwed(t, service); items != 1 {
		t.Fatalf("the tick that indexed the edit = %#v, want the comment's blocks indexed", tick)
	}
	if _, err := database.Pool.Exec(ctx, `
		update embedding_window_states set block_state = $2 where kind = 'comment_block' and owner_key = $1
	`, owner, stamped); err != nil {
		t.Fatalf("put the comment's window stamp back as the older build leaves it: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update comment_block_state set windows_owed_at = now() where comment_id = $1::uuid
	`, comment); err != nil {
		t.Fatalf("leave the comment owed its windows as the older build leaves it: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update embeddings set text_snapshot = $2, content_hash = encode(sha256(convert_to($2, 'UTF8')), 'hex')
		where kind = 'comment_block' and split_part(id, '#', 1) = $1
	`, owner, "The first paragraph.\n\nThe second paragraph."); err != nil {
		t.Fatalf("leave the comment's windows holding its old text: %v", err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Windows != 1 {
		t.Fatalf("the window arm gave windows to %d owners (%#v), want the comment whose blocks moved on", tick.Windows, tick)
	}
	var text string
	if err := database.Pool.QueryRow(ctx, `
		select string_agg(text_snapshot, '\n' order by id) from embeddings
		where kind = 'comment_block' and split_part(id, '#', 1) = $1
	`, owner).Scan(&text); err != nil {
		t.Fatalf("read the comment's windows: %v", err)
	}
	if !strings.Contains(text, "One paragraph only, rewritten.") || strings.Contains(text, "The second paragraph.") {
		t.Fatalf("the comment's windows hold %q, want the text the edit left", text)
	}
	if next := reconcileBlockIndex(t, service, ""); next.Windows != 0 {
		t.Fatalf("the next tick windowed %d owners (%#v), want none left", next.Windows, next)
	}
}

func TestRetirementWaitsForACurrentWindow(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	comment, _, _ := seedItemsWithBlocks(t, database)
	if tick, items := indexOwed(t, service); items != 3 {
		t.Fatalf("first tick = %#v, want the three items indexed", tick)
	}
	if _, err := database.Pool.Exec(ctx, `select embeddings_enqueue('comment', $1, 'The first paragraph.')`, comment); err != nil {
		t.Fatalf("write the whole-text row of the comment: %v", err)
	}
	countWholeText := func(stage string, want int) {
		t.Helper()
		var left int
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'comment'`).Scan(&left); err != nil || left != want {
			t.Fatalf("%s: whole-text comment rows = %d (%v), want %d", stage, left, err, want)
		}
	}

	if tick := reconcileBlockIndex(t, service, ""); tick.Retired != 0 {
		t.Fatalf("tick with no embedded window retired %d rows (%#v), want none", tick.Retired, tick)
	}
	countWholeText("no embedded window", 1)

	if _, err := database.Pool.Exec(ctx, `
		update embeddings set embedding = null, embedded_hash = content_hash, model = 'dev:words-v1', embedded_at = now()
		where kind = 'comment_block'
	`); err != nil {
		t.Fatalf("settle the comment's windows with no vector: %v", err)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Retired != 0 {
		t.Fatalf("tick behind a window settled with no vector retired %d rows (%#v), want none", tick.Retired, tick)
	}
	countWholeText("a window settled with no vector", 1)

	if _, err := database.Pool.Exec(ctx, `
		update embeddings set embedding = array_fill(0.1::real, array[1536])::vector,
		       embedded_hash = content_hash, model = 'dev:words-v1', embedded_at = now()
		where kind = 'comment_block'
	`); err != nil {
		t.Fatalf("embed the comment's windows: %v", err)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Retired != 1 {
		t.Fatalf("tick after the window was embedded retired %d rows (%#v), want the comment's one", tick.Retired, tick)
	}
	countWholeText("a window embedded at its text", 0)
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'issue'`).Scan(&issues); err != nil || issues != 2 {
		t.Fatalf("issue rows = %d (%v), want CORE-1's and CORE-2's, which no window replaces", issues, err)
	}
}

const retireVector = "array_fill(0.1::real, array[1536])::vector"

// If this test fails because it is brittle, delete it.
func TestRetirementReachesEachWholeTextRowThroughItsPrimaryKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	type retireGroup struct {
		name         string
		rows         int
		blocks       []string
		embeddedHash string
		embedding    string
		ownerPrefix  string
		retires      bool
	}
	for _, owner := range wholeTextOwners {
		t.Run(owner.kind, func(t *testing.T) {
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("seed the embeddings: %v", err)
				}
			}
			groups := []retireGroup{
				{"ready", 30, []string{"b1"}, "md5(e.id)", retireVector, owner.ownerPrefix, true},
				{"twice", 10, []string{"b1", "b2"}, "md5(e.id)", retireVector, owner.ownerPrefix, true},
				{"pending", 7, []string{"b1"}, "null", "null", owner.ownerPrefix, false},
				{"stale", 5, []string{"b1"}, "md5('an older text')", retireVector, owner.ownerPrefix, false},
				{"novector", 3, []string{"b1"}, "md5(e.id)", "null", owner.ownerPrefix, false},
				{"naked", 11, nil, "", "", owner.ownerPrefix, false},
			}
			if owner.ownerPrefix != "" {
				groups = append(groups, retireGroup{
					"otherprefix", 4, []string{"b1"}, "md5(e.id)", retireVector, "elsewhere/", false,
				})
			}
			owed, windowed := 0, 0
			want := map[string]int{}
			for _, group := range groups {
				exec(`
					insert into embeddings (kind, id, text_snapshot, content_hash)
					select $1, $2 || '-' || to_char(n, 'FM000'), 'the whole text', md5($2 || n::text)
					from generate_series(1, $3) n
				`, owner.kind, group.name, group.rows)
				for _, block := range group.blocks {
					exec(fmt.Sprintf(`
						insert into embeddings (kind, id, text_snapshot, content_hash,
						                        embedded_hash, model, embedding, embedded_at, covers)
						select $1, $2 || e.id || '#' || $3, 'a window of ' || e.id, md5(e.id),
						       %s, 'dev:words-v1', %s, now(), array[$3]
						from embeddings e where e.kind = $4 and e.id like $5
					`, group.embeddedHash, group.embedding),
						owner.windowKind, group.ownerPrefix, block, owner.kind, group.name+"-%")
				}
				if len(group.blocks) > 0 {
					windowed += group.rows
				}
				if group.retires {
					owed += group.rows
					continue
				}
				want[group.name] = group.rows
			}
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze embeddings`); err != nil {
				t.Fatalf("seed the embeddings: %v", err)
			}

			keys := ownerKeys(t, database, owner, windowed+1)
			if len(keys) != windowed {
				t.Fatalf("the walk reads %d owner keys of the %s windows, want %d: an owner's windows cost it one place in the walk however many it holds",
					len(keys), owner.windowKind, windowed)
			}
			ids := make([]string, 0, len(keys))
			for _, key := range keys {
				if id, ok := strings.CutPrefix(key, owner.ownerPrefix); ok {
					ids = append(ids, id)
				}
			}
			requireRetireByPrimaryKey(t, database, owner, ids)
			requireOwnersReadTheWindowIndex(t, database, owner)

			const small = 10
			if len(keys) < 2*small {
				t.Fatalf("the fixture holds %d owner keys of the %s windows, too few for two passes of %d",
					len(keys), owner.windowKind, small)
			}
			firstRetired, firstNext, err := owner.pass(ctx, database.Pool, "", small)
			if err != nil {
				t.Fatalf("the first pass of %d over the whole-text %s rows: %v", small, owner.kind, err)
			}
			if firstRetired > small || firstNext != keys[small-1] {
				t.Fatalf("a pass of %d from the start retired %d whole-text %s rows and left the cursor %q, want at most %d rows and the cursor %q, its %dth owner key",
					small, firstRetired, owner.kind, firstNext, small, keys[small-1], small)
			}
			secondRetired, secondNext, err := owner.pass(ctx, database.Pool, firstNext, small)
			if err != nil {
				t.Fatalf("the pass of %d after the cursor %q: %v", small, firstNext, err)
			}
			if secondRetired > small || secondNext != keys[2*small-1] {
				t.Fatalf("a pass of %d from the cursor %q retired %d whole-text %s rows and left the cursor %q, want at most %d rows and the cursor %q, the %dth owner key past the one it started after",
					small, firstNext, secondRetired, owner.kind, secondNext, small, keys[2*small-1], small)
			}

			const turns = 8
			retired, after, rested := firstRetired+secondRetired, "", false
			passes := 0
			for ; passes < turns; passes++ {
				gone, next, err := owner.pass(ctx, database.Pool, after, blockIndexRetireBatch)
				if err != nil {
					t.Fatalf("pass %d of %d over the whole-text %s rows: %v", passes+1, blockIndexRetireBatch, owner.kind, err)
				}
				if passes == 0 && next != "" {
					t.Fatalf("the first pass of %d over the %s owners left the cursor %q, want the empty string: the fixture holds %d owner keys, fewer than the %d this pass asked for, and a slice that comes back short is the end of this kind's owners, which sends the next pass back to the first of them",
						blockIndexRetireBatch, owner.windowKind, next, len(keys), blockIndexRetireBatch)
				}
				retired += gone
				after = next
				if gone == 0 && next == "" {
					rested = true
					break
				}
			}
			if !rested {
				t.Fatalf("%d passes of %d retired %d whole-text %s rows and never came to rest, the last leaving the cursor %q",
					passes, blockIndexRetireBatch, retired, owner.kind, after)
			}
			if retired != owed {
				t.Fatalf("the walk retired %d whole-text %s rows, want the %d the fixture owes: every owner holding a window embedded at its current text, and only those",
					retired, owner.kind, owed)
			}

			left := map[string]int{}
			rows, err := database.Pool.Query(ctx, `
				select split_part(id, '-', 1), count(*) from embeddings where kind = $1 group by 1
			`, owner.kind)
			if err != nil {
				t.Fatalf("read the whole-text %s rows left: %v", owner.kind, err)
			}
			defer rows.Close()
			for rows.Next() {
				var group string
				var count int
				if err := rows.Scan(&group, &count); err != nil {
					t.Fatalf("scan the whole-text %s rows left: %v", owner.kind, err)
				}
				left[group] = count
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the whole-text %s rows left: %v", owner.kind, err)
			}
			if !reflect.DeepEqual(left, want) {
				t.Fatalf("the whole-text %s rows left are %v, want %v: every owner holding a window embedded at its current text, and only those, retires", owner.kind, left, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRetirementSpendsOneBudgetAcrossTheKindsAndKeepsEveryKindsCursor(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	documents, comments := wholeTextOwners[0], wholeTextOwners[1]
	if documents.kind != "document" || comments.kind != "comment" {
		t.Fatalf("the retirement walks %q then %q, want the documents then the comments: this test spends the budget on the first kind and reads the second kind's cursor back",
			documents.kind, comments.kind)
	}

	const (
		documentTail  = 30
		documentStale = 10
		commentReady  = 24
		commentStale  = 6
		commentAhead  = 10
	)
	documentReady := blockIndexRetireBatch + documentTail
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the embeddings: %v", err)
		}
	}
	seed := func(owner wholeTextOwner, group string, rows int, embeddedHash string) {
		t.Helper()
		exec(`
			insert into embeddings (kind, id, text_snapshot, content_hash)
			select $1, $2 || '-' || to_char(n, 'FM0000'), 'the whole text', md5($2 || n::text)
			from generate_series(1, $3) n
		`, owner.kind, group, rows)
		exec(fmt.Sprintf(`
			insert into embeddings (kind, id, text_snapshot, content_hash,
			                        embedded_hash, model, embedding, embedded_at, covers)
			select $1, $2 || e.id || '#b1', 'a window of ' || e.id, md5(e.id),
			       %s, 'dev:words-v1', %s, now(), array['b1']
			from embeddings e where e.kind = $3 and e.id like $4
		`, embeddedHash, retireVector), owner.windowKind, owner.ownerPrefix, owner.kind, group+"-%")
	}
	seed(documents, "ready", documentReady, "md5(e.id)")
	seed(documents, "stale", documentStale, "md5('an older text')")
	seed(comments, "ready", commentReady, "md5(e.id)")
	seed(comments, "stale", commentStale, "md5('an older text')")
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze embeddings`); err != nil {
		t.Fatalf("seed the embeddings: %v", err)
	}

	left := func(owner wholeTextOwner) map[string]int {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select split_part(id, '-', 1), count(*) from embeddings where kind = $1 group by 1
		`, owner.kind)
		if err != nil {
			t.Fatalf("read the whole-text %s rows left: %v", owner.kind, err)
		}
		defer rows.Close()
		counts := map[string]int{}
		for rows.Next() {
			var group string
			var count int
			if err := rows.Scan(&group, &count); err != nil {
				t.Fatalf("scan the whole-text %s rows left: %v", owner.kind, err)
			}
			counts[group] = count
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the whole-text %s rows left: %v", owner.kind, err)
		}
		return counts
	}

	ahead := ownerKeys(t, database, comments, commentAhead)
	if len(ahead) != commentAhead {
		t.Fatalf("the fixture holds %d owner keys of the %s windows, want at least %d to take a cursor from",
			len(ahead), comments.windowKind, commentAhead)
	}
	commentCursor := ahead[commentAhead-1]

	first := BlockIndexTick{}
	if err := service.retireWholeText(ctx, map[string]string{comments.kind: commentCursor}, &first); err != nil {
		t.Fatalf("the first tick of the retirement: %v", err)
	}
	if first.Retired != blockIndexRetireBatch {
		t.Fatalf("the first tick retired %d whole-text rows, want the %d of the budget: the documents alone owe more than one tick may delete",
			first.Retired, blockIndexRetireBatch)
	}
	if got := first.Cursor.Retire[comments.kind]; got != commentCursor {
		t.Fatalf("the first tick left the %s cursor %q, want the %q it was handed: the documents spent the budget, so this kind read nothing and keeps where its walk had reached. An empty cursor sends it back to the first of its window owners, a whole lap over owners that owe no delete.",
			comments.kind, got, commentCursor)
	}
	read := ownerKeys(t, database, documents, blockIndexRetireBatch)
	if got, want := first.Cursor.Retire[documents.kind], read[len(read)-1]; got != want {
		t.Fatalf("the first tick left the %s cursor %q, want %q, the last of the %d owner keys its pass read",
			documents.kind, got, want, blockIndexRetireBatch)
	}
	if got, want := left(documents), (map[string]int{"ready": documentTail, "stale": documentStale}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the whole-text document rows left after the first tick are %v, want %v: the budget bounds what a tick deletes", got, want)
	}
	if got, want := left(comments), (map[string]int{"ready": commentReady, "stale": commentStale}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the whole-text comment rows left after the first tick are %v, want %v: the documents spent the budget, so this kind read nothing", got, want)
	}

	second := BlockIndexTick{}
	if err := service.retireWholeText(ctx, first.Cursor.Retire, &second); err != nil {
		t.Fatalf("the second tick of the retirement: %v", err)
	}
	if want := documentTail + commentReady - commentAhead; second.Retired != want {
		t.Fatalf("the second tick retired %d whole-text rows, want %d: the %d document rows past the cursor the first tick left, and the %d comment rows past the cursor that kind kept",
			second.Retired, want, documentTail, commentReady-commentAhead)
	}
	if got, want := left(documents), (map[string]int{"stale": documentStale}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the whole-text document rows left after the second tick are %v, want %v: the tick read on from the cursor the first left and drained the rest", got, want)
	}
	if got, want := left(comments), (map[string]int{"ready": commentAhead, "stale": commentStale}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the whole-text comment rows left after the second tick are %v, want %v: the %d rows the kept cursor is past are the ones this walk has not reached again",
			got, want, commentAhead)
	}
}

func ownerKeys(t *testing.T, database *store.Store, owner wholeTextOwner, limit int) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), owner.owners(), "", limit)
	if err != nil {
		t.Fatalf("read the owners of the %s windows: %v", owner.windowKind, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owners of the %s windows: %v", owner.windowKind, err)
	}
	return keys
}

func explainPlan(t *testing.T, database *store.Store, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"enable_seqscan", "enable_sort"} {
		if _, err := tx.Exec(ctx, "set local "+setting+" = off"); err != nil {
			t.Fatalf("set local %s = off: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

func requireRetireByPrimaryKey(t *testing.T, database *store.Store, owner wholeTextOwner, ids []string) {
	t.Helper()
	plan := explainPlan(t, database, owner.retire(), ids)
	kept := 0
	for _, scan := range explaintest.IndexScans(t, plan) {
		if !strings.Contains(scan.Cond, "'"+owner.kind+"'") {
			continue
		}
		kept++
		if scan.Index != "embeddings_pkey" || !indexCondOnID.MatchString(scan.Cond) {
			t.Fatalf("the delete reads the whole-text %s rows by a %s under %q, want a read of embeddings_pkey keyed on the row's own id:\n%s",
				owner.kind, scan, scan.Cond, plan)
		}
	}
	if kept == 0 {
		t.Fatalf("the plan reads the whole-text %s rows through no index; the delete picks them:\n%s", owner.kind, plan)
	}
}

func requireOwnersReadTheWindowIndex(t *testing.T, database *store.Store, owner wholeTextOwner) {
	t.Helper()
	plan := explainPlan(t, database, owner.owners(), "", blockIndexRetireBatch)
	subject := "the walk over the " + owner.windowKind + " owners"
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan,
		"embeddings_window_owner", subject, explaintest.CondRequired)
	if explaintest.SeqScansRelation(t, plan, "embeddings") {
		t.Errorf("%s reads embeddings whole:\n%s", subject, plan)
	}
}

func TestNoDocumentKeepsItsWindowMarkerForEver(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	empty := createOwedDocument(t, database, service, "CORE-1", "", "spec", "", "")
	withBlocks := createOwedDocument(t, database, service, "CORE-1", "", "notes", "# Notes\n\nA paragraph.\n", "")

	reconcileBlockIndex(t, service, "")
	reconcileBlockIndex(t, service, "")

	var marked []string
	rows, err := database.Pool.Query(ctx, `
		select v.artifact_id::text || ' (version ' || v.version || ', ' ||
		       (select count(*) from document_blocks b where b.artifact_id = v.artifact_id) || ' blocks)'
		from document_block_versions v where v.windows_owed_at is not null order by v.artifact_id
	`)
	if err != nil {
		t.Fatalf("read the documents left marked: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read the documents left marked: %v", err)
		}
		marked = append(marked, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents left marked: %v", err)
	}
	if len(marked) > 0 {
		t.Fatalf("the window arm left %d document(s) marked that it will never list: %v\n"+
			"(the document with no block is %s; the one with blocks is %s)",
			len(marked), marked, empty, withBlocks)
	}
}

var indexCondOnID = regexp.MustCompile(`(^|[^.\w])id =`)
