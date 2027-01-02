package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// batchedVersion is a stored version of a document that passes index in batches.
type batchedVersion struct {
	document parentDocument
	number   int
	parts    []part
	pointers []Pointer
	record   versionRecord
}

func (d parentDocument) inTransaction(t *testing.T, what string, run func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, d.database.Pool, func(tx pgx.Tx) error { return run(ctx, tx) }); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// writeBatched stores a version as the server stores one whose blocks a later pass indexes: with the
// references of its text, at the event of the version.
func (d parentDocument) writeBatched(t *testing.T, number int, parts ...part) batchedVersion {
	t.Helper()
	markdown, _ := documentOf(parts)
	record := d.writeVersion(t, number, markdown, model.Actor{Kind: "user", ID: "alice"})
	d.inTransaction(t, fmt.Sprintf("write the references of version %d", number), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := replaceRefs(ctx, tx, "artifact", d.artifact, text.Refs(text.ExtractAt(markdown, testOrigins)), &record.at, false); err != nil {
			return err
		}
		return Stamp(ctx, tx, "artifact", d.artifact, record.event)
	})
	return batchedVersion{document: d, number: number, parts: parts, record: record}
}

// prepare reads what a pass over the version reads before it takes the owner's lock.
func (v batchedVersion) prepare(t *testing.T) VersionBlocks {
	t.Helper()
	ctx, pool, artifact := context.Background(), v.document.database.Pool, v.document.artifact
	record, err := ReadIndexedVersion(ctx, pool, artifact, v.number)
	if err != nil {
		t.Fatal(err)
	}
	before, err := LatestIndexedBelow(ctx, pool, artifact, v.number)
	if err != nil {
		t.Fatal(err)
	}
	ages, err := ReadTextAges(ctx, pool, versions.HeadForm, artifact, before, v.number, TextAges{})
	if err != nil {
		t.Fatal(err)
	}
	markdown, blocks := documentOf(v.parts)
	return VersionBlocks{
		ArtifactID: artifact, Record: record, Number: v.number, At: v.record.at,
		Markdown: markdown, Blocks: blocks, Located: text.ExtractAt(markdown, testOrigins), Pointers: v.pointers, Origins: testOrigins, Ages: &ages,
	}
}

// batchState is what a batch reads under the owner's lock before it plans.
func batchState(ctx context.Context, tx pgx.Tx, artifact string) (index BlockIndex, now time.Time, newest int, err error) {
	if err := tx.QueryRow(ctx, `select now(), (select max(number) from artifact_versions where artifact_id = $1::uuid)`,
		artifact).Scan(&now, &newest); err != nil {
		return BlockIndex{}, time.Time{}, 0, err
	}
	index, err = ReadBlockIndex(ctx, tx, artifact)
	return index, now, newest, err
}

func queueBatchEvent(b *store.WriteBatch, event *int64) {
	b.Queue("append the event of a batch", `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'references.published', '{"kind":"system","id":"block-index"}', '{}', false) returning id
	`).QueryRow(func(row pgx.Row) error { return row.Scan(event) })
}

// earlyBatch commits the next early batch of a pass that prepared the version, of at most size
// writes. It answers the event that the batch appended, 0 for none, and false where none was due.
func (v batchedVersion) earlyBatch(t *testing.T, prepared VersionBlocks, size int) (event int64, due bool) {
	t.Helper()
	position := graphstore.LatestEvent
	prepared.PublicationSeq = &position
	v.document.inTransaction(t, fmt.Sprintf("write an early batch of version %d", v.number), func(ctx context.Context, tx pgx.Tx) error {
		index, now, newest, err := batchState(ctx, tx, v.document.artifact)
		if err != nil {
			return err
		}
		indexing, next, err := PlanBlockBatch(ctx, tx, versions.HeadForm, index, BlockIndexMarkingRule, now, prepared,
			BlockBatch{Size: size, Most: size, Newest: newest})
		if err != nil || next != EarlyBatch {
			return err
		}
		due = true
		if err := indexing.KeepRespelled(ctx, tx); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			if indexing.Unpositioned() {
				queueBatchEvent(b, &event)
				indexing.QueueStampPlanned(b)
			}
			graphstore.QueueCaused(b, indexing.Stated(), v.record.event)
			return nil
		})
	})
	return event, due
}

// lastBatch commits the rest of the pass, and answers the event that it appended, 0 for none.
func (v batchedVersion) lastBatch(t *testing.T, prepared VersionBlocks) (event int64) {
	t.Helper()
	position := graphstore.LatestEvent
	prepared.PublicationSeq = &position
	artifact := v.document.artifact
	v.document.inTransaction(t, fmt.Sprintf("write the last batch of version %d", v.number), func(ctx context.Context, tx pgx.Tx) error {
		index, now, _, err := batchState(ctx, tx, artifact)
		if err != nil {
			return err
		}
		indexing, err := PlanBlocks(ctx, tx, versions.HeadForm, index, BlockIndexMarkingRule, now, prepared)
		if err != nil {
			return err
		}
		if !indexing.Won() {
			return fmt.Errorf("the pass lost the revision fence, though no pass finished a version since: %+v", index.stand)
		}
		if err := indexing.KeepRespelled(ctx, tx); err != nil {
			return err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}); err != nil {
			return err
		}
		if _, err := replaceRefs(ctx, tx, "artifact", artifact, text.Refs(prepared.Located), &prepared.At, false); err != nil {
			return err
		}
		publishes, err := Unstamped(ctx, tx, "artifact", artifact)
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if publishes {
				queueBatchEvent(b, &event)
				QueueStamp(b, "artifact", artifact)
			}
			graphstore.QueueCaused(b, indexing.Stated(), v.record.event)
			return nil
		})
	})
	return event
}

// earlyBatches commits early batches of at most size writes until none is due, and calls committed
// after each. Every batch prepares the pass anew, as the first one after a kill does.
func (v batchedVersion) earlyBatches(t *testing.T, size int, committed func(batch int, event int64)) int {
	t.Helper()
	for batches := 0; ; batches++ {
		if batches == 40 {
			t.Fatalf("version %d still owes an early batch after %d of %d writes: the batches come to no end", v.number, batches, size)
		}
		event, due := v.earlyBatch(t, v.prepare(t), size)
		if !due {
			return batches
		}
		committed(batches+1, event)
	}
}

// index runs the whole pass over the version, and wants the given number of early batches of it: with
// another number the test does not put its writes in the batches that it means.
func (v batchedVersion) index(t *testing.T, size, early int) {
	t.Helper()
	if batches := v.earlyBatches(t, size, func(int, int64) {}); batches != early {
		t.Fatalf("the pass over version %d wrote %d early batches of %d, want %d: this test proves nothing", v.number, batches, size, early)
	}
	v.lastBatch(t, v.prepare(t))
}

// newestText is the row that a reader of the block's text takes, its text "(none)" for a deletion.
func (d parentDocument) newestText(t *testing.T, blockID string) (version int, body string) {
	t.Helper()
	if err := d.database.Pool.QueryRow(context.Background(), `
		select version, coalesce(text, '(none)') from document_block_history
		where artifact_id = $1::uuid and block_id = $2 order by version desc limit 1
	`, d.artifact, blockID).Scan(&version, &body); err != nil {
		t.Fatalf("read the newest text of block %s: %v", blockID, err)
	}
	return version, body
}

// batchedBlock is a stored block. xmin is the transaction that wrote its row.
type batchedBlock struct {
	sum                  string
	changed, position    int
	changedAt, createdAt time.Time
	xmin                 string
}

func (d parentDocument) storedRows(t *testing.T) map[string]batchedBlock {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select block_id, text_sha256, changed_version, coalesce(position, -1), changed_at, created_at, xmin::text
		from document_blocks where artifact_id = $1::uuid
	`, d.artifact)
	if err != nil {
		t.Fatalf("read the stored blocks: %v", err)
	}
	defer rows.Close()
	stored := map[string]batchedBlock{}
	for rows.Next() {
		var id string
		var row batchedBlock
		if err := rows.Scan(&id, &row.sum, &row.changed, &row.position, &row.changedAt, &row.createdAt, &row.xmin); err != nil {
			t.Fatalf("scan a stored block: %v", err)
		}
		row.changedAt, row.createdAt = row.changedAt.UTC(), row.createdAt.UTC()
		stored[id] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored blocks: %v", err)
	}
	return stored
}

// batchedLink is a stored link with its position and date, 0 for no position, and those of its newest
// tuple. xmin is the transaction that wrote its row.
type batchedLink struct {
	position, tuplePosition int64
	at, tupleAt             time.Time
	asserted                bool
	xmin, xmax              string
	values, toTypes         string
}

// storedLinks is the document's links by the block that holds each and the id of its target.
func (d parentDocument) storedLinks(t *testing.T) map[string]batchedLink {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select r.block_id || ' -> ' || r.to_id, coalesce(r.source_seq, 0), r.created_at, r.xmin::text,
		       r.xmax::text, to_jsonb(r)::text, coalesce(to_jsonb(r.to_types)::text, 'null'),
		       coalesce(newest.legacy_source_seq, 0), coalesce(newest.at, 'epoch'::timestamptz), coalesce(newest.asserted, false)
		from block_refs r
		left join lateral (
			select t.legacy_source_seq, t.at, t.asserted from graph_tuples t
			where t.from_kind = r.node_kind and t.from_id = r.node_address and t.kind = r.kind
			  and t.to_kind = r.to_kind and t.to_id = r.to_id
			order by t.seq desc limit 1
		) newest on true
		where r.artifact_id = $1::uuid
	`, d.artifact)
	if err != nil {
		t.Fatalf("read the stored links: %v", err)
	}
	defer rows.Close()
	stored := map[string]batchedLink{}
	for rows.Next() {
		var key string
		var link batchedLink
		if err := rows.Scan(&key, &link.position, &link.at, &link.xmin, &link.xmax, &link.values, &link.toTypes,
			&link.tuplePosition, &link.tupleAt, &link.asserted); err != nil {
			t.Fatalf("scan a stored link: %v", err)
		}
		link.at, link.tupleAt = link.at.UTC(), link.tupleAt.UTC()
		stored[key] = link
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored links: %v", err)
	}
	return stored
}

// referenceTo is the date and the position, 0 for none, of the document's own reference to a target.
func (d parentDocument) referenceTo(t *testing.T, targetID string) (at time.Time, position int64) {
	t.Helper()
	if err := d.database.Pool.QueryRow(context.Background(), `
		select created_at, coalesce(source_seq, 0) from refs
		where from_kind = 'artifact' and from_id = $1::uuid::text and to_id = $2
	`, d.artifact, targetID).Scan(&at, &position); err != nil {
		t.Fatalf("read the document's reference to %s: %v", targetID, err)
	}
	return at.UTC(), position
}

// storeQuestionLinks stores the links of the blocks that cite ask, as the settlement does that wrote
// the version and opened the ask, before any pass.
func (v batchedVersion) storeQuestionLinks(t *testing.T, ask string) {
	t.Helper()
	prepared, artifact := v.prepare(t), v.document.artifact
	v.document.inTransaction(t, "store the links to a question", func(ctx context.Context, tx pgx.Tx) error {
		index, now, _, err := batchState(ctx, tx, artifact)
		if err != nil {
			return err
		}
		plan, err := PlanQuestionCitations(ctx, tx, index, artifact, prepared.Record, v.number, v.record.at, now,
			prepared.Markdown, testOrigins, prepared.Blocks, prepared.Located, TypedFacts{}, []string{ask})
		if err != nil {
			return err
		}
		if err := store.RunWrite(ctx, tx, plan.Queue); err != nil {
			return err
		}
		if err := Stamp(ctx, tx, "artifact", artifact, v.record.event); err != nil {
			return err
		}
		return graphstore.Caused(ctx, tx, plan.Stated(), v.record.event)
	})
}

func batchedParagraph(id, body string) part { return part{id, "paragraph", body} }

func citingPart(id, typ, target string) part {
	return part{id, typ, "Block " + id + " cites dispatch://" + target + "."}
}

func TestATextIsDatedAfterTheLastOneOfItsBlock(t *testing.T) {
	t.Parallel()
	const shared = "Another block has held these words for longer."
	const rule = "a text that is not dated after the last one recorded of its block takes the pass's own version"
	database := parentDatabase(t)
	stands, holder := batchedParagraph("stands", "It stands in each version."), batchedParagraph("holder", shared)
	first, second := batchedParagraph("new-1", "One new block."), batchedParagraph("new-2", "Another new block.")

	// checkDates runs the pass over version 4, whose one early batch writes the block early and whose
	// last batch writes the block late, and reads both.
	checkDates := func(t *testing.T, version batchedVersion) {
		t.Helper()
		document := version.document
		version.index(t, 2, 1)
		if at, body := document.newestText(t, "holder"); at != 2 || body != shared {
			t.Fatalf("the words that stand since version 2 are recorded at version %d as %q: this test proves nothing", at, body)
		}
		rows := document.storedRows(t)
		for _, id := range []string{"early", "late"} {
			if at, body := document.newestText(t, id); at != 4 || body != shared {
				t.Errorf("block %s: the newest recorded text is %q, of version %d; want %q, of version 4: %s", id, body, at, shared, rule)
			}
			if row := rows[id]; row.changed != 4 || !row.changedAt.Equal(version.record.at) || row.sum != BlockTextSum(shared) {
				t.Errorf("block %s: its row changed at version %d, %s, with the text's sum %s; want version 4, %s, and %s: %s",
					id, row.changed, row.changedAt, row.sum, version.record.at, BlockTextSum(shared), rule)
			}
		}
	}

	t.Run("a block that a batch deleted comes back", func(t *testing.T) {
		document := newParentDocument(t, database, "GONE", "spec")
		spared := batchedParagraph("spared", "The pass is killed before it deletes this one.")
		document.writeBatched(t, 1, stands, batchedParagraph("early", "First words."), batchedParagraph("late", "Other first words."),
			batchedParagraph("other", "It goes for good."), spared).index(t, 100, 0)
		document.writeBatched(t, 2, stands, holder, batchedParagraph("early", "First words."), batchedParagraph("late", "Other first words."),
			batchedParagraph("other", "It goes for good."), spared)
		document.writeBatched(t, 3, stands, holder).earlyBatches(t, 2, func(int, int64) {})
		for _, id := range []string{"early", "late"} {
			if at, body := document.newestText(t, id); at != 3 || body != "(none)" {
				t.Fatalf("block %s: the newest recorded text is %q, of version %d, want its deletion by an early batch of version 3: this test proves nothing", id, body, at)
			}
		}
		checkDates(t, document.writeBatched(t, 4, stands, batchedParagraph("early", shared), holder, first, second, batchedParagraph("late", shared), spared))
	})

	t.Run("a block that an older batch wrote changes", func(t *testing.T) {
		document := newParentDocument(t, database, "OLDER", "spec")
		document.writeBatched(t, 1, stands).index(t, 100, 0)
		document.writeBatched(t, 2, stands, holder)
		older := document.writeBatched(t, 3, stands, holder, batchedParagraph("early", "Words of version 3."), batchedParagraph("late", "Other words of version 3."))
		prepared := older.prepare(t)
		newest := document.writeBatched(t, 4, stands, batchedParagraph("early", shared), holder, first, second, batchedParagraph("late", shared))
		if _, due := older.earlyBatch(t, prepared, 10); !due {
			t.Fatal("no batch of version 3 is due beside version 4, though the index lacks three of its blocks")
		}
		for _, id := range []string{"early", "late"} {
			if at, body := document.newestText(t, id); at != 3 {
				t.Fatalf("block %s: the newest recorded text is %q, of version %d, want the older batch's, of version 3: this test proves nothing", id, body, at)
			}
		}
		checkDates(t, newest)
	})
}

func TestAnOlderBatchBringsNoDeletedBlockBack(t *testing.T) {
	t.Parallel()
	const words = "Versions 2 and 4 hold the same words."
	const rule = "a batch of an older version leaves out each block whose newest recorded text is of a later version"
	document := newParentDocument(t, parentDatabase(t), "REVIVE", "spec")
	stands, back := batchedParagraph("stands", "It stands in each version."), batchedParagraph("back", words)
	other, only := batchedParagraph("other", "It goes with version 3."), batchedParagraph("only", "Version 2 alone holds it.")
	document.writeBatched(t, 1, stands, back, other).index(t, 100, 0)
	older := document.writeBatched(t, 2, stands, back, other, only)
	prepared := older.prepare(t)
	later := document.writeBatched(t, 3, stands)
	if _, due := later.earlyBatch(t, later.prepare(t), 1); !due {
		t.Fatal("no early batch of version 3 is due, though it dropped two blocks and a batch writes one")
	}
	if at, body := document.newestText(t, "back"); at != 3 || body != "(none)" {
		t.Fatalf("block back: the newest recorded text is %q, of version %d, want its deletion by the batch of version 3: this test proves nothing", body, at)
	}
	newest := document.writeBatched(t, 4, stands, back)

	// The block that no later version recorded shows that the older pass still writes.
	_, due := older.earlyBatch(t, prepared, 10)
	rows := document.storedRows(t)
	if _, written := rows["only"]; !due || !written {
		t.Errorf("the next batch of version 2 is due: %t, and leaves the blocks %v; want one that writes the block only, which no later version recorded",
			due, slices.Sorted(maps.Keys(rows)))
	}
	if row, brought := rows["back"]; brought {
		at, body := document.newestText(t, "back")
		t.Errorf("the batch of version 2 brought back the block that version 3 deleted, changed at version %d, while its newest recorded text is %q, of version %d: %s",
			row.changed, body, at, rule)
	}
	if _, due := older.earlyBatch(t, prepared, 10); due {
		t.Errorf("another batch of version 2 is due, though the index lacks only the block that version 3 deleted: %s", rule)
	}

	newest.earlyBatches(t, 2, func(int, int64) {})
	newest.lastBatch(t, newest.prepare(t))
	if at, body := document.newestText(t, "back"); at != 4 || body != words {
		t.Errorf("once version 4 is indexed, the newest recorded text of the block that came back is %q, of version %d; want %q, of version 4: %s", body, at, words, rule)
	}
}

func TestALinkTakesTheEventOfItsOwnBatch(t *testing.T) {
	t.Parallel()
	const own = "a new link to a target that a stored link holds takes the event of the batch that writes it"
	const repaired = "an early batch stamps only the links that it wrote, so a stored link with no position gets that of its tuple"
	const ask = "a5c00000-0000-4000-8000-000000000001"
	document := newParentDocument(t, parentDatabase(t), "EVENT", "spec")
	first := citingPart("first", "paragraph", "CORE-2")
	question := citingPart("question", "paragraph", document.issue+"/ask/"+ask)
	bare, listed := citingPart("bare", "paragraph", "CORE-3"), citingPart("listed", "requirement", "CORE-4")
	one := document.writeBatched(t, 1, first, bare, listed)
	one.index(t, 100, 0)
	two := document.writeBatched(t, 2, first, question, bare, listed)
	two.storeQuestionLinks(t, ask)
	three := document.writeBatched(t, 3, first, question,
		citingPart("n1", "paragraph", "CORE-2"), citingPart("n2", "paragraph", document.issue+"/ask/"+ask), citingPart("n3", "paragraph", "CORE-3"),
		bare, listed, citingPart("n4", "paragraph", "CORE-2"), citingPart("n5", "paragraph", "CORE-5"), citingPart("n6", "paragraph", "CORE-9"))
	for _, statement := range []string{
		`update block_refs set source_seq = null where artifact_id = $1::uuid and block_id in ('bare', 'listed')`,
		// CORE-9 is an issue that somebody makes after the version is written.
		`delete from refs where from_kind = 'artifact' and from_id = $1::uuid::text and to_id = 'CORE-9'`,
	} {
		if tag, err := document.database.Pool.Exec(context.Background(), statement, document.artifact); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s changed %d rows: %v", statement, tag.RowsAffected(), err)
		}
	}

	stood := document.storedLinks(t)
	wroteAt := map[string]int64{}
	events := map[int64]bool{}
	committed := func(batch string, event int64) {
		t.Helper()
		links, needed, wrote := document.storedLinks(t), false, []string{}
		for _, key := range slices.Sorted(maps.Keys(links)) {
			needed = needed || links[key].position == event
			if _, before := stood[key]; !before {
				wroteAt[key] = event
				wrote = append(wrote, fmt.Sprintf("%s at %d", key, links[key].position))
			}
		}
		t.Logf("the %s batch appended the event %d and wrote %v", batch, event, wrote)
		if event != 0 && !needed {
			t.Errorf("the %s batch appended the event %d, which no link took", batch, event)
		}
		if event != 0 {
			events[event] = true
		}
		stood = links
	}
	early := three.earlyBatches(t, 3, func(batch int, event int64) { committed(fmt.Sprintf("%d. early", batch), event) })
	last := three.lastBatch(t, three.prepare(t))
	committed("last", last)
	if early != 4 || len(events) != 4 {
		t.Errorf("the pass wrote %d early batches and appended %d events; want 4 batches, of which the first three need an event, as the last one does", early, len(events))
	}

	target := " -> " + ask
	links := document.storedLinks(t)
	for key, want := range map[string]struct {
		position int64
		rule     string
	}{
		"first -> CORE-2":   {one.record.event, "a link that stands keeps its position"},
		"question" + target: {two.record.event, "a link that a version write stored keeps the event of that write"},
		"bare -> CORE-3":    {one.record.event, repaired},
		"listed -> CORE-4":  {one.record.event, repaired},
		"n1 -> CORE-2":      {wroteAt["n1 -> CORE-2"], own},
		"n2" + target:       {wroteAt["n2"+target], own},
		"n3 -> CORE-3":      {wroteAt["n3 -> CORE-3"], own},
		"n4 -> CORE-2":      {wroteAt["n4 -> CORE-2"], own},
		"n5 -> CORE-5":      {three.record.event, "a link to a target that no stored link holds takes the target's position in refs"},
		"n6 -> CORE-9":      {last, "a link to a target that refs does not hold waits for the last batch, whose event both take"},
	} {
		link, held := links[key]
		if !held || want.position == 0 {
			t.Errorf("%s: the link is stored: %t, at %d, and its batch appended the event %d; want a link, and an event: %s",
				key, held, link.position, want.position, want.rule)
			continue
		}
		if link.position != want.position || link.tuplePosition != want.position || !link.asserted {
			t.Errorf("%s: the link stands at %d and its newest tuple at %d (asserted: %t), want both at %d: %s",
				key, link.position, link.tuplePosition, link.asserted, want.position, want.rule)
		}
	}
	if len(links) != 10 {
		t.Errorf("the pass leaves the links %v, want 10", slices.Sorted(maps.Keys(links)))
	}
	if _, position := document.referenceTo(t, "CORE-9"); position != last {
		t.Errorf("refs holds CORE-9 at %d, want the last batch's event %d, which its link has", position, last)
	}
}

func TestBatchesKeepAFirstIndexFirst(t *testing.T) {
	t.Parallel()
	const rule = "a document that no pass finished stays never indexed for each batch, so the first link to a target takes the target's date and position in refs"
	document := newParentDocument(t, parentDatabase(t), "FIRST", "spec")
	cited := []part{
		citingPart("p1", "paragraph", "CORE-2"), citingPart("p2", "paragraph", "CORE-3"), citingPart("p3", "paragraph", "CORE-4"),
		citingPart("p4", "paragraph", "CORE-5"), citingPart("listed", "requirement", "CORE-6"),
	}
	one := document.writeBatched(t, 1, cited...)
	two := document.writeBatched(t, 2, slices.Concat([]part{batchedParagraph("intro", "Version 2 adds it.")}, cited, []part{citingPart("p5", "paragraph", "CORE-7")})...)
	if one.record.at.Equal(two.record.at) {
		t.Fatalf("versions 1 and 2 are both of %s: this test proves nothing", one.record.at)
	}

	stood, wroteIn := map[string]batchedLink{}, map[string]string{}
	committed := func(batch string, event int64) {
		t.Helper()
		links := document.storedLinks(t)
		for key := range links {
			if _, before := stood[key]; !before {
				wroteIn[key] = batch
			}
		}
		if event != 0 {
			t.Errorf("the %s batch appended the event %d, though refs has the position of each target: %s", batch, event, rule)
		}
		stood = links
	}
	early := two.earlyBatches(t, 3, func(batch int, event int64) {
		committed(fmt.Sprintf("%d. early", batch), event)
		var stand, indexed int
		if err := document.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from document_block_versions where artifact_id = $1::uuid and (version is not null or store_version is not null)),
			       (select count(*) from document_indexed_versions where artifact_id = $1::uuid)
		`, document.artifact).Scan(&stand, &indexed); err != nil {
			t.Fatalf("read what the blocks stand at: %v", err)
		}
		if stand != 0 || indexed != 0 {
			t.Errorf("after early batch %d the blocks stand at a version: %t, and %d versions are recorded as indexed; want neither before the last batch: %s",
				batch, stand != 0, indexed, rule)
		}
	})
	committed("last", two.lastBatch(t, two.prepare(t)))
	if early != 4 {
		t.Errorf("the pass wrote %d early batches, want 4, with the links in more than one", early)
	}

	links := document.storedLinks(t)
	for key, want := range map[string]struct {
		target string
		in     batchedVersion
	}{
		"p1 -> CORE-2": {"CORE-2", one}, "p2 -> CORE-3": {"CORE-3", one}, "p3 -> CORE-4": {"CORE-4", one}, "p4 -> CORE-5": {"CORE-5", one},
		"listed -> CORE-6": {"CORE-6", one}, "p5 -> CORE-7": {"CORE-7", two},
	} {
		at, position := document.referenceTo(t, want.target)
		if !at.Equal(want.in.record.at) || position != want.in.record.event {
			t.Errorf("refs holds %s since %s at %d, want version %d's %s and %d: the test's own references are wrong, or the pass changed them",
				want.target, at, position, want.in.number, want.in.record.at, want.in.record.event)
		}
		link, held := links[key]
		if !held {
			t.Errorf("%s: no link is stored: %s", key, rule)
			continue
		}
		if !link.at.Equal(at) || link.position != position {
			t.Errorf("%s, which the %s batch wrote: the link is of %s at %d, want %s at %d (version 2 is of %s): %s",
				key, wroteIn[key], link.at, link.position, at, position, two.record.at, rule)
		}
		if !link.tupleAt.Equal(at) || link.tuplePosition != position || !link.asserted {
			t.Errorf("%s, which the %s batch wrote: its newest tuple is of %s at %d (asserted: %t), want %s at %d: %s",
				key, wroteIn[key], link.tupleAt, link.tuplePosition, link.asserted, at, position, rule)
		}
	}
}

func TestBatchesKeepBlocksThatOnlyMoved(t *testing.T) {
	t.Parallel()
	const rule = "a block that only moved waits for the last batch, which moves it and changes nothing else of it"
	document := newParentDocument(t, parentDatabase(t), "MOVED", "spec")
	m1, m2, m3 := citingPart("m1", "paragraph", "CORE-2"), citingPart("m2", "paragraph", "CORE-3"), citingPart("m3", "paragraph", "CORE-4")
	m4, m5, listed := citingPart("m4", "paragraph", "CORE-5"), citingPart("m5", "paragraph", "CORE-6"), citingPart("listed", "requirement", "CORE-7")
	document.writeBatched(t, 1, m1, m2, listed, m3, m4, m5,
		batchedParagraph("drop1", "Version 2 drops it."), batchedParagraph("drop2", "Version 2 drops this one."), batchedParagraph("drop3", "And this one.")).index(t, 100, 0)
	two := document.writeBatched(t, 2, batchedParagraph("new1", "One."), batchedParagraph("new2", "Two."), batchedParagraph("new3", "Three."),
		batchedParagraph("new4", "Four."), m5, m4, listed, m3, m2, m1)
	rows, links, tuple := document.storedRows(t), document.storedLinks(t), document.highestTuple(t)
	moved := []string{"m1", "m2", "m3", "m4", "m5", "listed"}
	addresses := map[string]bool{}
	for _, id := range moved {
		addresses[document.address(id)] = true
	}
	if want := []string{"m1", "m2", "listed", "m3", "m4", "m5", "drop1", "drop2", "drop3"}; !slices.Equal(inOrder(t, rows), want) {
		t.Fatalf("version 1 stands in the order %v, want %v: this test proves nothing", inOrder(t, rows), want)
	}
	if len(links) != len(moved) {
		t.Fatalf("version 1 stored the links %v, want one of each block that moves", slices.Sorted(maps.Keys(links)))
	}

	early := two.earlyBatches(t, 2, func(batch int, _ int64) {
		now, linksNow := document.storedRows(t), document.storedLinks(t)
		for _, id := range moved {
			if row, stored := now[id]; !stored || row != rows[id] {
				t.Errorf("early batch %d: the moved block %s is stored: %t, as %+v, want its row untouched, %+v: %s", batch, id, stored, row, rows[id], rule)
			}
		}
		for key, link := range links {
			if after, stored := linksNow[key]; !stored || after != link {
				t.Errorf("early batch %d: the link %s of a moved block is stored: %t, as %+v, want its row untouched, %+v: %s", batch, key, stored, after, link, rule)
			}
		}
	})
	if early != 3 {
		t.Errorf("the pass wrote %d early batches of 2, want 3, for 4 new blocks and 3 that go: %s", early, rule)
	}
	two.lastBatch(t, two.prepare(t))

	now := document.storedRows(t)
	if want := partIDs(two.parts); !slices.Equal(inOrder(t, now), want) {
		t.Errorf("the blocks stand in the order %v, want %v: %s", inOrder(t, now), want, rule)
	}
	for _, block := range two.parts {
		row := now[block.id]
		if !slices.Contains(moved, block.id) {
			continue
		}
		before := rows[block.id]
		row.position, row.xmin, before.position, before.xmin = 0, "", 0, ""
		if row != before {
			t.Errorf("the moved block %s is %+v, want it as before but for its position, %+v: %s", block.id, row, before, rule)
		}
	}
	if len(now) != len(two.parts) {
		t.Errorf("the pass leaves the blocks %v, want the %d of version 2", slices.Sorted(maps.Keys(now)), len(two.parts))
	}
	linksNow := document.storedLinks(t)
	for key, link := range links {
		if after, stored := linksNow[key]; !stored || after != link {
			t.Errorf("the link %s of a moved block is stored: %t, as %+v, want %+v: %s", key, stored, after, link, rule)
		}
	}
	for _, stated := range document.tuplesAfter(t, document.database.Pool, tuple) {
		if stated.FromKind == BlockNodeKind && addresses[stated.FromID] {
			t.Errorf("the pass stated %s %s %s/%s (asserted: %t), want no tuple of a block that only moved: %s",
				stated.FromID, stated.Name(), stated.ToKind, stated.ToID, stated.Asserted, rule)
		}
	}
}

func TestAPassNamesOnlyTheLinksWithoutANode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	document := newParentDocument(t, parentDatabase(t), "UNNAMED", "spec")
	version := document.writeBatched(t, 1, citingPart("first", "paragraph", "CORE-2"),
		citingPart("second", "paragraph", "CORE-3"), citingPart("third", "paragraph", "CORE-4"))
	version.index(t, 100, 0)
	for _, nameless := range [][]string{{"second"}, nil} {
		for _, change := range []struct {
			statement string
			arguments []any
		}{
			{`update block_refs set node_kind = null, node_address = null where artifact_id = $1::uuid and block_id = any($2::text[])`,
				[]any{document.artifact, nameless}},
			{`update document_block_versions set store_owed_at = now() where artifact_id = $1::uuid`, []any{document.artifact}},
		} {
			if _, err := document.database.Pool.Exec(ctx, change.statement, change.arguments...); err != nil {
				t.Fatalf("leave the rows as another release does: %v", err)
			}
		}
		prepared := version.prepare(t)
		var sent []string
		document.inTransaction(t, "plan the pass", func(ctx context.Context, tx pgx.Tx) error {
			index, now, _, err := batchState(ctx, tx, document.artifact)
			if err != nil {
				return err
			}
			indexing, err := PlanBlocks(ctx, tx, versions.HeadForm, index, BlockIndexMarkingRule, now, prepared)
			if err != nil {
				return err
			}
			if !indexing.namesSurvivingRows || len(indexing.pairs) != 3 {
				return fmt.Errorf("the pass names nodes: %t, and holds %d links; want true and 3: this test proves nothing",
					indexing.namesSurvivingRows, len(indexing.pairs))
			}
			for _, statement := range sentBy(t, ctx, indexing.queueBlockRefs) {
				if strings.Contains(statement.SQL, "set node_kind = coalesce(") {
					sent = append(sent, statement.Args[1].([]string)...)
				}
			}
			return nil
		})
		if !slices.Equal(sent, nameless) {
			t.Errorf("with the links of blocks %v naming no node, the pass sends those of %v to be named", nameless, sent)
		}
		version.lastBatch(t, prepared)
		var named int
		if err := document.database.Pool.QueryRow(ctx, `
			select count(*) from block_refs where artifact_id = $1::uuid and node_kind = 'block' and node_address = from_node
		`, document.artifact).Scan(&named); err != nil {
			t.Fatalf("count the links that name their node: %v", err)
		}
		if named != 3 {
			t.Errorf("after the pass over links of which %v named no node, %d name theirs, want 3", nameless, named)
		}
	}
}

func TestBatchesLeaveUnchangedLinksUnlocked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "UNLOCK", "spec")
	kept := citingPart("kept", "paragraph", "CORE-2")
	retyped := citingPart("retyped", "decision", document.refKey+"#b-target")
	target := batchedParagraph("target", "The pointer reaches this block.")
	target.nodeType = "requirement"
	dropped := citingPart("dropped", "paragraph", "CORE-4")
	one := document.writeBatched(t, 1, kept, retyped, target, dropped)
	one.pointers = []Pointer{{
		Block: "retyped", BlockType: "decision", Kind: graphstore.LinkShaped,
		Target:  text.Ref{Kind: "block", IssueKey: document.issue, ID: "spec", Block: "target"},
		Targets: []string{"check"},
	}}
	one.index(t, 100, 0)
	before := document.storedLinks(t)
	keptKey, retypedKey := "kept -> CORE-2", "retyped -> "+document.address("target")
	if link, stored := before[keptKey]; !stored || link.xmin == "" || link.xmax != "0" {
		t.Fatalf("the kept link is stored: %t, with xmin %q and xmax %q; want a fresh row with xmax 0: this test proves nothing",
			stored, link.xmin, link.xmax)
	}
	if len(before) != 3 || before[retypedKey].toTypes != `["check"]` {
		t.Fatalf("version 1 stored the links %+v, want the kept, retyped and dropped links, with the pointer targeting check blocks", before)
	}

	other := newParentDocument(t, database, "OTHER", "spec")
	other.writeBatched(t, 1, kept).index(t, 100, 0)
	otherBefore := other.storedLinks(t)
	otherAt, otherPosition := other.referenceTo(t, "CORE-2")
	added := citingPart("added", "requirement", "CORE-5")
	early := citingPart("early", "paragraph", "CORE-3")
	two := document.writeBatched(t, 2, kept, retyped, early, target, added)
	two.pointers = slices.Clone(one.pointers)
	two.pointers[0].Targets = []string{"requirement"}
	if one.record.at.Equal(two.record.at) || one.record.event == two.record.event {
		t.Fatalf("versions 1 and 2 have the same date or event: %+v, %+v; this test proves nothing", one.record, two.record)
	}
	var eventsBefore int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatalf("count the events before the batches: %v", err)
	}
	tuple := document.highestTuple(t)
	if batches := two.earlyBatches(t, 2, func(batch int, event int64) {
		if event != 0 {
			t.Errorf("early batch %d appended event %d, though every new target has its version's position", batch, event)
		}
		links := document.storedLinks(t)
		if link, stored := links[keptKey]; !stored || link != before[keptKey] {
			t.Errorf("early batch %d left the kept link stored: %t, as %+v; want its row untouched, %+v",
				batch, stored, link, before[keptKey])
		}
		if _, stored := links["added -> CORE-5"]; stored {
			t.Errorf("early batch %d wrote the listed block's link, which belongs to the last batch", batch)
		}
	}); batches != 2 {
		t.Fatalf("version 2 wrote %d early batches, want 2: this test proves nothing", batches)
	}
	if event := two.lastBatch(t, two.prepare(t)); event != 0 {
		t.Errorf("the last batch appended event %d, though the new link has its version's position", event)
	}

	links := document.storedLinks(t)
	if link, stored := links[keptKey]; !stored || link != before[keptKey] || link.xmax != "0" {
		t.Errorf("the kept link is stored: %t, as %+v; want the same values and xmin with xmax still 0, %+v",
			stored, link, before[keptKey])
	}
	if link, stored := links[retypedKey]; !stored || link.toTypes != `["requirement"]` ||
		!link.at.Equal(before[retypedKey].at) || link.position != before[retypedKey].position {
		t.Errorf("the retyped link is stored: %t, as %+v; want to_types [requirement] with its original date and position, %+v",
			stored, link, before[retypedKey])
	}
	for _, key := range []string{"early -> CORE-3", "added -> CORE-5"} {
		link, stored := links[key]
		if !stored || !link.at.Equal(two.record.at) || link.position != two.record.event ||
			!link.tupleAt.Equal(two.record.at) || link.tuplePosition != two.record.event || !link.asserted {
			t.Errorf("%s is stored: %t, as %+v; want the link and its asserted tuple at version 2's date %s and event %d",
				key, stored, link, two.record.at, two.record.event)
		}
	}
	if _, stored := links["dropped -> CORE-4"]; stored || len(links) != 4 {
		t.Errorf("version 2 left the links %v; want kept, retyped, early and added, with dropped absent", slices.Sorted(maps.Keys(links)))
	}
	retracted := false
	for _, stated := range document.tuplesAfter(t, database.Pool, tuple) {
		if stated.FromKind != BlockNodeKind {
			continue
		}
		if stated.FromID == document.address("kept") || stated.FromID == document.address("retyped") {
			t.Errorf("the pass appended a tuple of a kept link or a pointer whose target types alone changed: %+v", stated)
		}
		if stated.FromID == document.address("dropped") && stated.Kind == graphstore.LinkMentions &&
			stated.ToKind == "issue" && stated.ToID == "CORE-4" && !stated.Asserted &&
			stated.SourceEvent == two.record.event && stated.At.Equal(two.record.at) {
			retracted = true
		}
	}
	if !retracted {
		t.Error("the dropped link has no retraction at version 2's date and event")
	}
	if version, body := document.newestText(t, "kept"); version != 1 || body != kept.text {
		t.Errorf("the kept block's newest text is %q at version %d; want its original %q at version 1", body, version, kept.text)
	}
	for _, want := range []struct {
		target string
		record versionRecord
	}{
		{"CORE-2", one.record}, {"CORE-3", two.record}, {"CORE-5", two.record},
	} {
		if at, position := document.referenceTo(t, want.target); !at.Equal(want.record.at) || position != want.record.event {
			t.Errorf("the document's reference to %s is of %s at %d; want %s at %d",
				want.target, at, position, want.record.at, want.record.event)
		}
	}
	var droppedReferences, eventsAfter int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from refs where from_kind = 'artifact' and from_id = $1::uuid::text and to_id = 'CORE-4'),
		       (select count(*) from events)
	`, document.artifact).Scan(&droppedReferences, &eventsAfter); err != nil {
		t.Fatalf("read the dropped reference and event count: %v", err)
	}
	if droppedReferences != 0 || eventsAfter != eventsBefore {
		t.Errorf("the pass left %d references to the dropped target and changed the event count from %d to %d; want no reference and no new event",
			droppedReferences, eventsBefore, eventsAfter)
	}
	if after := other.storedLinks(t); !maps.Equal(after, otherBefore) {
		t.Errorf("the pass changed another document's links from %+v to %+v", otherBefore, after)
	}
	if at, position := other.referenceTo(t, "CORE-2"); !at.Equal(otherAt) || position != otherPosition {
		t.Errorf("the pass changed another document's reference from %s at %d to %s at %d", otherAt, otherPosition, at, position)
	}
}

func TestAnEmptyStoredLinkTypeArrayIsWrittenAsNull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	document := newParentDocument(t, parentDatabase(t), "NULLTYP", "spec")
	kept := citingPart("kept", "paragraph", "CORE-2")
	document.writeBatched(t, 1, kept).index(t, 100, 0)
	if tag, err := document.database.Pool.Exec(ctx, `
		update block_refs set to_types = '{}'::text[] where artifact_id = $1::uuid and block_id = 'kept'
	`, document.artifact); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store an empty target-type array on %d links, want 1: %v", tag.RowsAffected(), err)
	}
	before := document.storedLinks(t)["kept -> CORE-2"]
	if before.toTypes != "[]" {
		t.Fatalf("the stored target types are %s, want an empty array: this test proves nothing", before.toTypes)
	}
	document.writeBatched(t, 2, kept).index(t, 100, 0)
	after := document.storedLinks(t)["kept -> CORE-2"]
	if after.toTypes != "null" || after.xmin == before.xmin || !after.at.Equal(before.at) || after.position != before.position {
		t.Errorf("the link is %+v; want SQL NULL target types, a new row version, and the original date and position, %+v", after, before)
	}
}

func TestNamedLinkWritesBoundWorkUnderMisleadingTargetStatistics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "LOCATOR", "spec")
	other := newParentDocument(t, database, "OTHER", "spec")
	// With ids this long and this few distinct targets, the target index is one level lower than the
	// primary key, which is what makes it the cheaper of the two where each promises one row.
	const suffix = "-0f8fad5b-d9cd-469f-a165-70867728950e"
	const noise, hot, dense, chosen = 4000, 12000, 4096, 1000
	if _, err := database.Pool.Exec(ctx, `
		with node as (
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $2 || '#noise', 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
			returning kind, id
		)
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq, node_kind, node_address)
		select $1::uuid, 'noise-' || n || '`+suffix+`', $2 || '#noise-' || n, 'issue', 'NOISE-' || n, 'mentions', 1, -7, node.kind, node.id
		from generate_series(1, $3::int) n cross join node
	`, document.artifact, document.refKey, noise); err != nil {
		t.Fatalf("store distinct targets for the statistics: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze block_refs`); err != nil {
		t.Fatalf("analyze the distinct targets: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{`
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select case when block_id = 'destination' then 'ask' else 'block' end,
		       $2 || '#' || block_id, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
		from (select 'hot-' || n || '` + suffix + `' as block_id from generate_series(1, $3::int) n
		      union all select 'dense` + suffix + `' union all select 'destination') blocks
		where $1::uuid is not null and $4::int > 0
	`, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select $1::uuid, 'hot-' || n || '` + suffix + `', $2 || '#hot-' || n || '` + suffix + `', 'issue', 'HOT', 'mentions', 1
		from generate_series(1, $3::int) n
		union all
		select $1::uuid, 'dense` + suffix + `', $2 || '#dense` + suffix + `', 'issue', 'DENSE-' || n, 'mentions', 1
		from generate_series(1, $4::int) n
	`} {
		if _, err := tx.Exec(ctx, statement, document.artifact, document.refKey, hot, dense); err != nil {
			t.Fatalf("store links the target statistics have not seen: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'hot-1`+suffix+`', $2 || '#hot-1', 'block', 'HOT', 'mentions', 1),
		       ($1::uuid, 'hot-1`+suffix+`', $2 || '#hot-1', 'issue', 'HOT', 'shaped', 1),
		       ($3::uuid, 'hot-1`+suffix+`', $4 || '#hot-1', 'issue', 'HOT', 'mentions', 1)
	`, document.artifact, document.refKey, other.artifact, other.refKey); err != nil {
		t.Fatalf("store links that differ in one key column: %v", err)
	}
	var event int64
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueBatchEvent(b, &event)
		return nil
	}); err != nil || event == 0 {
		t.Fatalf("append the batch event %d: %v", event, err)
	}
	if _, err := tx.Exec(ctx, store.SavePlanCacheMode); err != nil {
		t.Fatalf("keep the plan_cache_mode that a statement sets again: %v", err)
	}
	position := int64(37)
	controls := map[string]struct{ mode, name, locator string }{
		"many blocks to one target/stamp": {"force_generic_plan", "the locator of five plain equalities", `r.artifact_id = p.owner_id and r.block_id = p.block_id
			and r.kind = p.kind and r.to_kind = p.to_kind and r.to_id = p.to_id`},
		"many targets in one block/name": {"force_custom_plan", "the locator with no equality on the target", `r.artifact_id = p.owner_id and r.block_id = p.block_id
			and (r.to_kind, r.to_id, r.kind) >= (p.to_kind, p.to_id, p.kind)
			and (r.to_kind, r.to_id, r.kind) <= (p.to_kind, p.to_id, p.kind)`},
	}
	for _, shape := range []struct {
		name  string
		count int
		pair  func(int) blockPair
	}{
		{"many blocks to one target", chosen, func(n int) blockPair {
			return blockPair{blockID: fmt.Sprintf("hot-%d%s", n, suffix), kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: "HOT"}}
		}},
		{"many targets in one block", dense, func(n int) blockPair {
			return blockPair{blockID: "dense" + suffix, kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: fmt.Sprintf("DENSE-%d", n)}}
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			indexing := BlockIndexing{artifactID: document.artifact, refKey: document.refKey, version: 2}
			for n := 1; n <= shape.count; n++ {
				indexing.pairs = append(indexing.pairs, shape.pair(n))
			}
			indexing.pairs = append(indexing.pairs, shape.pair(1),
				blockPair{blockID: "absent", kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: "HOT"}}, shape.pair(1))
			for _, pair := range indexing.pairs {
				link := indexedLink{blockPair: pair}
				indexing.planned = append(indexing.planned, link)
				link.sourceSeq = &position
				indexing.copied = append(indexing.copied, link)
				link.named, link.nodeKind, link.nodeAddress = true, graphstore.KindAsk, document.address("destination")
				indexing.rehomed = append(indexing.rehomed, link)
				indexing.unchanged = append(indexing.unchanged, true)
			}
			dropped := BlockIndexing{artifactID: document.artifact, version: 2, dropped: indexing.pairs}
			naming := indexing
			naming.nameless, naming.copied, naming.rehomed = indexing.pairs, nil, nil
			check := func(tb testing.TB, plan []byte) {
				tb.Helper()
				nodes := explaintest.Nodes(tb, plan)
				handled := explaintest.RowsHandled(nodes)
				rowBound := 2*(noise+hot+dense+3) + 16*len(indexing.pairs)
				buffers := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
				var lookupBuffers float64
				for _, node := range nodes {
					if node.Relation == "block_refs" && node.Type != "ModifyTable" && node.Type != "Bitmap Index Scan" {
						lookupBuffers += node.SharedHitBlocks + node.SharedReadBlocks
					}
				}
				if handled > float64(rowBound) {
					tb.Errorf("handled %.0f rows for %d named links, want at most %d:\n%s",
						handled, len(indexing.pairs), rowBound, explaintest.Outline(tb, plan))
				}
				if lookupBuffers > float64(16*len(indexing.pairs)+512) {
					tb.Errorf("lookup accessed %.0f shared buffers for %d named links, want at most %d:\n%s",
						lookupBuffers, len(indexing.pairs), 16*len(indexing.pairs)+512, explaintest.Outline(tb, plan))
				}
				tb.Logf("%d named links: %.0f rows handled, %.0f lookup buffers, %.0f total shared buffers",
					len(indexing.pairs), handled, lookupBuffers, buffers)
			}
			for _, operation := range []struct {
				name      string
				queue     func(*store.WriteBatch)
				predicate string
				want      int
			}{
				{"stamp", indexing.QueueStampPlanned, fmt.Sprintf("source_seq = %d", event), shape.count},
				{"delete", dropped.queueBlockRefs, "true", noise + hot + dense + 3 - shape.count},
				{"name", naming.queueBlockRefs, "node_kind = 'block' and node_address = from_node", shape.count},
				{"copy", indexing.queueCopied, "source_seq = 37", shape.count},
				{"rehome", indexing.queueRehomed, "node_kind = 'ask' and node_address = $1::text", shape.count},
			} {
				t.Run(operation.name, func(t *testing.T) {
					statements := explaintest.BatchedBy(t, func(recorded pgx.Tx) error {
						return store.RunWrite(ctx, recorded, func(b *store.WriteBatch) error {
							operation.queue(b)
							return nil
						})
					})
					statements = slices.DeleteFunc(statements, func(statement explaintest.Statement) bool {
						return slices.Contains([]string{store.SavePlanCacheMode, store.LocalSettingSQL, store.RestorePlanCacheMode}, statement.SQL)
					})
					if len(statements) != 1 {
						t.Fatalf("queued %d statements beside those that set how it is planned, want one", len(statements))
					}
					statement := statements[0]
					// unnest pads the shorter array, so the last link named has a null target.
					targets := statement.Args[4].([]string)
					statement.Args[4] = targets[:len(targets)-1]
					for _, mode := range explaintest.PlanCacheModes {
						plan := explaintest.ExplainBuffered(t, ctx, tx, statement, mode, "json")
						t.Log(mode)
						check(t, plan)
					}
					if control, held := controls[shape.name+"/"+operation.name]; held {
						if !strings.Contains(statement.SQL, isNamedLink) {
							t.Fatalf("the %s holds no locator to replace:\n%s", operation.name, statement.SQL)
						}
						replaced := explaintest.Statement{SQL: strings.Replace(statement.SQL, isNamedLink, control.locator, 1), Args: statement.Args}
						plan := explaintest.ExplainBuffered(t, ctx, tx, replaced, control.mode, "json")
						explaintest.RequireControlFails(t, control.name, "in the "+operation.name+" of "+shape.name,
							"work for each named link from work for each pair of links", plan,
							func(tb testing.TB) { check(tb, plan) })
					}
					use, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer use.Rollback(ctx)
					rows, err := use.Query(ctx, statement.SQL+`
						returning r.artifact_id::text, r.block_id, r.to_kind, r.to_id, r.kind
					`, statement.Args...)
					if err != nil {
						t.Fatalf("write %s: %v", operation.name, err)
					}
					written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([5]string, error) {
						var key [5]string
						err := row.Scan(&key[0], &key[1], &key[2], &key[3], &key[4])
						return key, err
					})
					if err != nil {
						t.Fatalf("read the keys %s wrote: %v", operation.name, err)
					}
					want, got := map[[5]string]bool{}, map[[5]string]bool{}
					for n := 1; n <= shape.count; n++ {
						pair := shape.pair(n)
						want[[5]string{document.artifact, pair.blockID, pair.target.Kind, pair.target.ID, pair.kind.String()}] = true
					}
					for _, key := range written {
						got[key] = true
					}
					if len(written) != shape.count || !maps.Equal(got, want) {
						t.Errorf("%s changed %d rows and %d distinct keys, want exactly the %d named existing links",
							operation.name, len(written), len(got), shape.count)
					}
					var changed int
					var arguments []any
					if operation.name == "rehome" {
						arguments = []any{document.address("destination")}
					}
					if err := use.QueryRow(ctx, `select count(*) from block_refs where `+operation.predicate,
						arguments...).Scan(&changed); err != nil || changed != operation.want {
						t.Errorf("%s left %d matching rows, want %d: %v", operation.name, changed, operation.want, err)
					}
					var untouched int
					if err := use.QueryRow(ctx, `
						select count(*) from block_refs
						where (artifact_id = $1::uuid or to_kind = 'block' or kind = 'shaped')
						  and source_seq is null and node_kind is null and node_address is null
					`, other.artifact).Scan(&untouched); err != nil || untouched != 3 {
						t.Errorf("%s left %d identity neighbors untouched, want 3: %v", operation.name, untouched, err)
					}
				})
			}
		})
	}
}

// TestADocumentsStatementsPassNoRowsOfOthersWithoutStatistics holds the statements that name a value which rows of
// every document share. Postgres has no statistics of a table that was just filled or restored, and then expects one
// row of any value.
func TestADocumentsStatementsPassNoRowsOfOthersWithoutStatistics(t *testing.T) {
	t.Parallel()
	// The two indexes of refs cost the same without statistics until the table is of some size.
	const others, sources, most = 400, 5000, 50
	ctx := context.Background()
	database := parentDatabase(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	decisions := func(document parentDocument, count int) {
		var markdown strings.Builder
		for index := range count {
			fmt.Fprintf(&markdown, ":::decision{#d%d}\nWe chose it.\n:::\n\nParagraph %d cites dispatch://%s/artifact/notes#b-d0.\n\n", index, index, document.issue)
		}
		version := renderTypedVersion(t, markdown.String())
		indexWhole(t, database, document, 1, version, document.writeVersion(t, 1, version.markdown, alice))
	}
	document := newParentDocument(t, database, "OWN", "notes")
	decisions(document, 2)
	decisions(newParentDocument(t, database, "OTHER", "notes"), others)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'issue', 'SOURCE-' || n, 'issue', 'HOT-1' from generate_series(1, $2::int) n
		union all
		select 'artifact', $1::text, 'issue', target from unnest('{HOT-1,COLD-1,COLD-2}'::text[]) target
	`, document.artifact, sources); err != nil {
		t.Fatalf("store the references: %v", err)
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	defer connection.Release()

	// A table this small is cheaper to read whole than by any index.
	settings := []string{"set local enable_seqscan = off"}
	for _, table := range []string{"asks", "block_refs", "document_blocks", "graph_nodes", "graph_tuples", "refs"} {
		settings = append(settings,
			"select pg_clear_relation_stats('public', '"+table+"')",
			"select pg_clear_attribute_stats('public', '"+table+"', attname::text, false) from pg_attribute "+
				"where attrelid = 'public."+table+"'::regclass and attnum > 0 and not attisdropped")
	}
	replacement := PlanReplaceFrom([]Target{{Kind: "issue", ID: "HOT-1"}}, "artifact", document.artifact, nil, nil)
	dropped := sentBy(t, ctx, replacement.queueDropped)
	if len(dropped) != 1 {
		t.Fatalf("the delete of one dropped reference sent %d statements, want one", len(dropped))
	}
	artifact := "'" + document.artifact + "'"
	targetAlone := [2]string{isNamedTarget, "r.to_kind = p.to_kind and r.to_id = p.to_id"}
	for _, statement := range []struct {
		name, sql            string
		parameters, literals []string
		equalities           [][2]string
	}{
		{
			"the excerpts", queueRecordExcerptsStatement,
			[]string{"text", "int", "text[]", "text[]", "text[]", "text[]"},
			[]string{artifact, "2", "'{issue,issue,issue}'", "'{HOT-1,COLD-1,COLD-2}'", "'{b1,b2,b3}'", "'{one,two,three}'"},
			[][2]string{targetAlone},
		},
		{
			"the differing excerpts", recordDifferingExcerptsStatement,
			[]string{"text", "int", "text[]", "text[]", "text[]", "text[]", "bool[]"},
			[]string{artifact, "2", "'{issue,issue,issue}'", "'{HOT-1,COLD-1,COLD-2}'", "'{b1,b2,b3}'", "'{one,two,three}'", "'{f,f,f}'"},
			[][2]string{targetAlone},
		},
		{
			"the dropped references", dropped[0].SQL,
			[]string{"text", "text", "text[]", "text[]"},
			[]string{"'artifact'", artifact, "'{issue}'", "'{HOT-1}'"},
			[][2]string{targetAlone},
		},
	} {
		t.Run(statement.name, func(t *testing.T) {
			planned := func(sql string) json.RawMessage {
				return explaintest.AnalyzedGenericPlan(t, ctx, connection, "own_rows", sql, statement.parameters, statement.literals, settings...)
			}
			check := func(plan json.RawMessage) func(testing.TB) {
				return func(t testing.TB) {
					t.Helper()
					for _, node := range explaintest.Nodes(t, plan) {
						if node.Relation == "" && node.Index == "" {
							continue
						}
						if read := (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops; read > most {
							t.Errorf("%s reads %g rows, want at most %d:\n%s", node, read, most, explaintest.Outline(t, plan))
						}
					}
				}
			}
			check(planned(statement.sql))(t)
			for _, equality := range statement.equalities {
				if strings.Count(statement.sql, equality[0]) != 1 {
					t.Fatalf("the statement does not hold %q once", equality[0])
				}
				control := planned(strings.Replace(statement.sql, equality[0], equality[1], 1))
				explaintest.RequireControlFails(t, "the statement of "+statement.name, "with "+equality[1],
					"the rows of the document from those of others", control, check(control))
			}
		})
	}
}
