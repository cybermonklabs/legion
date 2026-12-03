package docs

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blockTextsRuleOff is TestTheBlockTextRuleHoldsTheStatedBytesPerItem's negative control: the
// writer writes the later version as main's build did and the copy stores every row as its own
// text, so document_block_spans holds the history whole and the test must fail, naming
// document_block_texts and the item whose bound it passes.
var blockTextsRuleOff = flag.Bool("block-texts-rule-off", false,
	"store every block text as its own text, in the writer and in the copy, which TestTheBlockTextRuleHoldsTheStatedBytesPerItem must then fail")

// The bounds of the rule's bytes per item (check c-block-texts-rule): document_block_spans' bytes,
// heap, TOAST and indexes (pg_total_relation_size), over each item of the block-text fixture of
// production's shape, after the copy to its end and the contract migrations. Each is the figure
// TestTheBlockTextRuleHoldsTheStatedBytesPerItem measured on 2026-12-03 in the issue pod
// (Postgres 18.7: 3,678,208 bytes over 11,398 rows, 504 indexed versions, 8,953 pairs and 7,104
// current blocks, against main's document_block_texts' 6,062,080 bytes, 60.7 %), rounded up by
// about 5 %.
const (
	blockTextsBytesPerRowBound          = 338
	blockTextsBytesPerVersionBound      = 7_660
	blockTextsBytesPerPairBound         = 430
	blockTextsBytesPerCurrentBlockBound = 543
)

// The fixture's history in main's shape against the rule's: the oracle holds the block-text
// fixture (blocktexttest.History) in main's shape (refstest.AsMainLeavesThem) and one later version
// this build's writer wrote; the subject holds the same, then runs the copy to its end and gets
// the contract migrations, C1 and C2, so document_block_spans alone holds its history. The texts
// read the same on both. Each side's table of the history is measured after a VACUUM FULL of it
// on both sides, so neither carries the dead rows its writes left, and divided by four counts of
// items, equal on both sides: its rows, the indexed versions, the (document, block) pairs and the
// blocks of the documents' latest versions. Each of the rule's figures over the whole table
// (pg_total_relation_size) must be within its bound and within 75 % of main's shape's, and is
// recorded as a table-size: line (storetest.TableSizes). A second measure, each table's heap and
// TOAST alone (pg_table_size), the storage the rule changes, is logged beside it
// (table-heap-and-toast:), since the primary key is the same index on both sides.
func TestTheBlockTextRuleHoldsTheStatedBytesPerItem(t *testing.T) {
	t.Parallel()
	oracle, subject := storetest.Open(t), storetest.Open(t)
	for _, database := range []*store.Store{oracle, subject} {
		fixture := blocktexttest.History(t, database)
		refstest.AsMainLeavesThem(t, database.Pool)
		design := fixture.Documents[0]
		markdown := design.Versions[len(design.Versions)-1].Markdown + "\nOne more paragraph, written by this build after the history took main's shape.\n"
		if *blockTextsRuleOff {
			indexTimed(refs.WriteBlockTextsAsMain(context.Background()), t, database, design, design.WriteUnindexed(t, markdown))
		} else {
			design.Write(t, markdown)
		}
	}
	service, _ := copyService(t, subject)
	if *blockTextsRuleOff {
		service.blockTextsCopy.hold = ownTexts
	}
	(&copyLoop{service: service}).toTheEnd(t, subject)
	if !*blockTextsRuleOff {
		// The control stores no row by the rule, so the stored form it checks does not hold.
		requireConsistent(t, subject)
	}
	refstest.RequireEverySpanReadsAsTheOldTable(t, subject.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, subject.Pool)
	want := textsOf(t, oracle, oldTextsQuery)
	requireSameTexts(t, "the subject's document_block_texts against the oracle's", textsOf(t, subject, oldTextsQuery), want)
	refstest.ApplyContract(t, subject.Pool)
	requireSameTexts(t, "the subject's history after the contract migrations against the oracle's", textsOf(t, subject, historyTextsQuery), want)

	vacuumFull(t, oracle, "document_block_texts")
	vacuumFull(t, subject, "document_block_spans")
	oracleRows, oracleBytes := storetest.MeasureTable(t, oracle, "document_block_texts")
	subjectRows, subjectBytes := storetest.MeasureTable(t, subject, "document_block_spans")
	if oracleRows != subjectRows {
		t.Fatalf("document_block_spans holds %d rows after the copy, and main's document_block_texts %d: the copy left a key out or added one", subjectRows, oracleRows)
	}
	oracleStored := copyCount(t, oracle, `select pg_table_size('public.document_block_texts')`)
	subjectStored := copyCount(t, subject, `select pg_table_size('public.document_block_spans')`)
	recorder := storetest.TableSizes(t, storetest.FixtureBlockTexts)
	for _, item := range []struct {
		name  string
		bound int64
		query string
	}{
		{storetest.ItemRow, blockTextsBytesPerRowBound, `select count(*) from document_block_history`},
		{storetest.ItemIndexedVersion, blockTextsBytesPerVersionBound, `select count(*) from document_indexed_versions`},
		{storetest.ItemDocumentBlockPair, blockTextsBytesPerPairBound, `select count(*) from (select distinct artifact_id, block_id from document_block_history) pairs`},
		{storetest.ItemCurrentBlock, blockTextsBytesPerCurrentBlockBound, `
			select count(*) from (
				select distinct on (artifact_id, block_id) present from document_block_history
				order by artifact_id, block_id, version desc
			) latest where present`},
	} {
		oracleItems, subjectItems := copyCount(t, oracle, item.query), copyCount(t, subject, item.query)
		if oracleItems != subjectItems {
			t.Fatalf("the oracle holds %d items %s and the subject %d: the two histories differ", oracleItems, item.name, subjectItems)
		}
		recorder.Record("document_block_texts", item.name, oracleRows, oracleItems, oracleBytes)
		recorder.Record("document_block_spans", item.name, subjectRows, subjectItems, subjectBytes)
		for _, side := range []struct {
			table        string
			bytes, items int64
		}{{"document_block_texts", oracleStored, oracleItems}, {"document_block_spans", subjectStored, subjectItems}} {
			t.Logf("table-heap-and-toast: fixture=%s table=%s item=%s items=%d bytes=%d bytes_per_item=%d",
				storetest.FixtureBlockTexts, side.table, item.name, side.items, side.bytes, side.bytes/side.items)
		}
		rule, stored, main, mainStored := subjectBytes/subjectItems, subjectStored/subjectItems, oracleBytes/oracleItems, oracleStored/oracleItems
		if rule > item.bound || 4*rule > 3*main {
			t.Errorf("the rule bounds document_block_texts to %d bytes a %s, and to 75 %% of main's shape, over the whole table: "+
				"document_block_spans holds %d bytes a %s over the whole table (%d bytes over %d items) and %d over its heap and TOAST alone (%d bytes), "+
				"and main's document_block_texts %d over the whole table (%d bytes over %d items) and %d over its heap and TOAST alone (%d bytes)",
				item.bound, item.name, rule, item.name, subjectBytes, subjectItems, stored, subjectStored,
				main, oracleBytes, oracleItems, mainStored, oracleStored)
		}
	}
}

// After a completed sweep, the copy copies again what a build of an earlier release writes to
// document_block_texts, as during a rollback with no overlap, and the old row wins: a key the
// spans lack is copied, a holder the earlier build rewrote is replaced and each row held in it
// keeps the text it held, and a version over the cap rewritten between two of its batches leaves
// its entry for the next tick, which copies the newer text. Then the census owes nothing, and the
// history after the contract migrations is the old table's, the rewritten texts included.
func TestTheCopyCopiesAgainWhatAnEarlierBuildWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := blocktexttest.History(t, database)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, _ := copyService(t, database)
	loop := &copyLoop{service: service}
	loop.toTheEnd(t, database)
	requireConsistent(t, database)

	typed := fixture.Documents[2]
	var version int
	var holder string
	if err := database.Pool.QueryRow(ctx, `
		select version, held_in from document_block_spans where artifact_id = $1 and held_in is not null
		order by version desc, held_in limit 1
	`, typed.ID).Scan(&version, &holder); err != nil {
		t.Fatalf("find a holder of %s: %v", typed.Slug, err)
	}
	held := textsOf(t, database, `
		select s.artifact_id::text, s.block_id, s.version, `+spansReadText+`
		from document_block_spans s where s.artifact_id = $1 and s.version = $2 and s.held_in = $3
	`, typed.ID, version, holder)
	if len(held) == 0 {
		t.Fatalf("%s of %s at version %d holds no row", holder, typed.Slug, version)
	}
	const added, rewritten = "A block an earlier build wrote after the copy.", "An earlier build rewrote this holder."
	over := newCopyDocument(t, database, "over-the-cap")

	t.Run("an earlier build's writes owe the document", func(t *testing.T) {
		if live := copyCount(t, database, `select count(*) from server_processes where block_spans`); live != 0 {
			t.Fatalf("%d processes of this build are registered, want none, as in a rollback with no overlap", live)
		}
		legacyWrite(t, database, typed.ID, version, []string{"rollback-new"}, []string{added})
		legacyWrite(t, database, typed.ID, version, []string{holder}, []string{rewritten})
		if found, _, _, _ := owedEntry(t, database, typed.ID); !found {
			t.Fatalf("the earlier build's writes left %s owed nothing", typed.Slug)
		}
	})
	t.Run("the next tick copies the key the spans lack and replaces the holder", func(t *testing.T) {
		loop.untilCopied(t, database, typed.ID)
		requireSpan(t, database, typed.ID, "rollback-new", version, spanAs{text: added})
		requireSpan(t, database, typed.ID, holder, version, spanAs{text: rewritten})
		reads := textsOf(t, database, `
			select s.artifact_id::text, s.block_id, s.version, `+spansReadText+`
			from document_block_spans s where s.artifact_id = $1 and s.version = $2 and s.block_id = any($3)
		`, typed.ID, version, keyBlocks(held))
		requireSameTexts(t, "the rows held in the replaced holder", reads, held)
		requireConsistent(t, database)
	})
	t.Run("a version over the cap rewritten between two of its batches", func(t *testing.T) {
		ids, texts := make([]string, 250), make([]string, 250)
		for index := range ids {
			ids[index], texts[index] = fmt.Sprintf("c%04d", index+1), fmt.Sprintf("Row %04d of a version over the cap.", index+1)
		}
		legacyWrite(t, database, over.ID, 1, ids, texts)
		const newer = "Row 0001, which an earlier build rewrote between two batches."
		service.blockTextsCopy.limits.batchRows = 100
		defer func() { service.blockTextsCopy.limits.batchRows = 0 }()
		var once sync.Once
		service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
			if event.Artifact == over.ID && event.Step == copyStepSubBatch && event.Stage == copyStageCommitted {
				once.Do(func() { legacyWrite(t, database, over.ID, 1, []string{"c0001"}, []string{newer}) })
			}
			return nil
		}
		defer func() { service.blockTextsCopy.duringCopyBatch = nil }()
		loop.tick(t)
		if found, _, _, _ := owedEntry(t, database, over.ID); !found {
			t.Fatal("the tick deleted the entry of a document an earlier build rewrote between two of its batches")
		}
		requireSpan(t, database, over.ID, "c0001", 1, spanAs{text: texts[0]})
		loop.untilCopied(t, database, over.ID)
		requireSpan(t, database, over.ID, "c0001", 1, spanAs{text: newer})
		requireConsistent(t, database)
	})
	t.Run("the census counts nothing and the history after the contract is the old table's", func(t *testing.T) {
		if owed := contractCensus(t, database); owed != 0 {
			t.Fatalf("the contract census counts %d, want 0", owed)
		}
		want := textsOf(t, database, oldTextsQuery)
		refstest.ApplyContract(t, database.Pool)
		requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
	})
}

// After the copy sweep has ended, a spans row of one document is deleted and a spans row of
// another has its text changed, as a copy that skipped a key would leave them. The verification
// sweep counts both, names their keys and marks both documents owed, so C1 fails on
// document_block_spans_owed_drained. Once the copy copies the first again, its entry goes and C1
// still fails; once it copies the second, C1 and C2 commit and both texts read as before.
func TestAKeyTheSpansLackFailsThePreDropCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := blocktexttest.History(t, database)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, logs := copyService(t, database)
	loop := &copyLoop{service: service}
	loop.toTheEnd(t, database)
	want := textsOf(t, database, oldTextsQuery)
	verifyAgain(t, database)
	documents := slices.SortedFunc(slices.Values(fixture.Documents), func(a, b *blocktexttest.Document) int { return strings.Compare(a.ID, b.ID) })
	first, second := documents[0], documents[1]
	var lacked, changed copyKeyRef
	if err := database.Pool.QueryRow(ctx, `
		delete from document_block_spans s using (
			select x.block_id, x.version from document_block_spans x
			where x.artifact_id = $1 and x.text is not null and not exists (
				select from document_block_spans d where d.artifact_id = x.artifact_id and d.version = x.version and d.held_in = x.block_id)
			order by x.version, x.block_id limit 1
		) k
		where s.artifact_id = $1 and s.block_id = k.block_id and s.version = k.version
		returning s.block_id, s.version
	`, first.ID).Scan(&lacked.id, &lacked.version); err != nil {
		t.Fatalf("delete a spans row of %s: %v", first.Slug, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		update document_block_spans s set text = s.text || ' (as a copy that skipped it left it)' from (
			select x.block_id, x.version from document_block_spans x
			where x.artifact_id = $1 and x.text is not null and not exists (
				select from document_block_spans d where d.artifact_id = x.artifact_id and d.version = x.version and d.held_in = x.block_id)
			order by x.version, x.block_id limit 1
		) k
		where s.artifact_id = $1 and s.block_id = k.block_id and s.version = k.version
		returning s.block_id, s.version
	`, second.ID).Scan(&changed.id, &changed.version); err != nil {
		t.Fatalf("change a spans row of %s: %v", second.Slug, err)
	}
	mismatchesBefore := copyCount(t, database, `select mismatches from document_block_spans_copy`)
	verifyToTheEnd(t, service, database)
	if counted := copyCount(t, database, `select mismatches from document_block_spans_copy`) - mismatchesBefore; counted != 2 {
		t.Errorf("the verification sweep counted %d mismatches, want the 2 keys", counted)
	}
	for _, key := range []struct {
		document *blocktexttest.Document
		key      copyKeyRef
	}{{first, lacked}, {second, changed}} {
		named := fmt.Sprintf("artifact=%s block=%s version=%d", key.document.ID, key.key.id, key.key.version)
		if !strings.Contains(linesHolding(logs.String(), "verification found a key"), named) {
			t.Errorf("the verification sweep's log names no %s:\n%s", named, linesHolding(logs.String(), "block texts"))
		}
		if found, _, _, _ := owedEntry(t, database, key.document.ID); !found {
			t.Errorf("the verification sweep left %s owed nothing", key.document.Slug)
		}
	}
	requireRefusedBy(t, applyContractFile(t, database, contractDrained), "document_block_spans_owed_drained")

	service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
		return event.Step == copyStepOwedDelete && event.Artifact == first.ID && event.Rows == 1
	}
	for range copyTicksBound {
		if loop.tick(t); !owedOf(t, database, first.ID) {
			break
		}
	}
	service.blockTextsCopy.stopCopy = nil
	if owedOf(t, database, first.ID) || !owedOf(t, database, second.ID) {
		t.Fatalf("after the copy of %s, %s is owed %v and %s %v, want only the second", first.Slug, first.Slug,
			owedOf(t, database, first.ID), second.Slug, owedOf(t, database, second.ID))
	}
	requireRefusedBy(t, applyContractFile(t, database, contractDrained), "document_block_spans_owed_drained")
	loop.untilCopied(t, database, second.ID)
	requireConsistent(t, database)
	refstest.ApplyContract(t, database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
}

// A spans write made wrong on purpose fails the batch's read-back: the batch rolls back, the copy
// row's mismatches rises, the document stays owed, the log line names the block and the version,
// and the census counts the owed document. The next tick, with nothing made wrong, copies it.
func TestACopyThatReadsBackAnotherTextStops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "read-back")
	legacyWrite(t, database, document.ID, 1, []string{"child", "holder"}, []string{"beta", "alpha beta gamma"})
	service, logs := copyService(t, database)
	var once sync.Once
	service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
		var err error
		if event.Step == copyStepCopy && event.Stage == copyStageWritten {
			once.Do(func() {
				_, err = event.Tx.Exec(ctx, `update document_block_spans set start = start + 1 where artifact_id = $1 and held_in is not null`, document.ID)
			})
		}
		return err
	}
	loop := &copyLoop{service: service, whole: true}
	copied := loop.tick(t)
	if copied.Mismatches != 1 || copied.Documents != 0 {
		t.Errorf("the tick copied %d documents and found %d mismatches, want none copied and 1 mismatch", copied.Documents, copied.Mismatches)
	}
	if rows := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1`, document.ID); rows != 0 {
		t.Errorf("the batch that read back another text left %d spans rows, want it rolled back", rows)
	}
	if mismatches := copyCount(t, database, `select mismatches from document_block_spans_copy`); mismatches != 1 {
		t.Errorf("the copy row counts %d mismatches, want 1", mismatches)
	}
	if !owedOf(t, database, document.ID) {
		t.Error("the document is no longer owed after a read-back that found another text")
	}
	if line := linesHolding(logs.String(), "read back another text"); !strings.Contains(line, "block=child version=1") {
		t.Errorf("the copy's log names no block child at version 1:\n%s", linesHolding(logs.String(), "block texts"))
	}
	if owed := contractCensus(t, database); owed != 1 {
		t.Errorf("the contract census counts %d, want the owed document", owed)
	}
	loop.untilCopied(t, database, document.ID)
	requireConsistent(t, database)
	if owed := contractCensus(t, database); owed != 0 {
		t.Errorf("the contract census counts %d once the document is copied, want 0", owed)
	}
	want := textsOf(t, database, oldTextsQuery)
	refstest.ApplyContract(t, database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
}

// Once the contract migrations have dropped document_block_texts, a tick of the block-index
// reconciliation runs the copy, which finds the table gone and does nothing: it writes no row,
// logs no line of its own and no error.
func TestTheCopyDoesNothingOnceTheContractDropsTheTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	blocktexttest.History(t, database)
	refstest.ApplyContract(t, database.Pool)
	spans := textsOf(t, database, `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans`)
	service, logs := copyService(t, database)
	copied := (&copyLoop{service: service, whole: true}).tick(t)
	if copied != (BlockTextsCopied{Absent: true}) {
		t.Errorf("the copy's tick after the contract migrations did %+v, want nothing", copied)
	}
	requireSameTexts(t, "document_block_spans after the tick", textsOf(t, database, `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans`), spans)
	if lines := linesHolding(logs.String(), "block texts"); lines != "" {
		t.Errorf("the copy logged after the contract migrations:\n%s", lines)
	}
	if lines := linesHolding(logs.String(), "level=ERROR"); lines != "" {
		t.Errorf("the tick logged an error:\n%s", lines)
	}
}

// A dump of the subject taken while its copy is half done restores into a new database, on which
// C1 fails on document_block_spans_copy_done and C2 does not run. The copy then runs to its end on
// the restore, C1 and C2 commit, and every text reads as the source's old table holds it, a block
// whose only past text was not yet copied at the dump among them.
func TestARestoreFromBeforeTheCopyEndsKeepsEveryText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := storetest.Open(t)
	blocktexttest.History(t, source)
	refstest.AsMainLeavesThem(t, source.Pool)
	want := textsOf(t, source, oldTextsQuery)
	service, _ := copyService(t, source)
	stopped := false
	service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
		stopped = stopped || event.Step == copyStepOwedDelete && event.Rows == 1 &&
			copyCount(t, source, `select count(*) from document_block_spans_owed`) == 0
		return stopped
	}
	loop := &copyLoop{service: service}
	for range copyTicksBound {
		if loop.tick(t); stopped {
			break
		}
	}
	if !stopped {
		t.Fatalf("the copy finished no document with nothing left owed: %s", copyState(t, source))
	}
	requireConsistent(t, source)
	uncopied := textsOf(t, source, `
		select t.artifact_id::text, t.block_id, t.version, t.text from document_block_texts t
		where not exists (select from document_block_spans s where s.artifact_id = t.artifact_id and s.block_id = t.block_id and s.version = t.version)
	`)
	if len(uncopied) == 0 {
		t.Fatal("the copy had copied every key at the dump, want it half done")
	}

	restored := storetest.Restore(t, source)
	requireRefusedBy(t, applyContractFile(t, restored, contractDrained), "document_block_spans_copy_done")
	var present bool
	if err := restored.Pool.QueryRow(ctx, `select to_regclass('public.document_block_texts') is not null`).Scan(&present); err != nil || !present {
		t.Fatalf("document_block_texts is gone from the restore after C1 failed (%v)", err)
	}
	again, _ := copyService(t, restored)
	(&copyLoop{service: again}).toTheEnd(t, restored)
	requireConsistent(t, restored)
	refstest.ApplyContract(t, restored.Pool)
	history := textsOf(t, restored, historyTextsQuery)
	requireSameTexts(t, "the restore's history after the contract migrations", history, want)
	for key := range uncopied {
		if got := history[key]; quotedOf(got) != quotedOf(want[key]) {
			t.Errorf("%s@v%d, not copied at the dump, reads %s on the restore, want %s", key.block, key.version, quotedOf(got), quotedOf(want[key]))
		}
	}
}

// An owed document of 6,000 keys, three ranges of verifyBatchKeys, is checked by its copy in
// ranges, each a transaction of at most verifyBatchKeys keys (read from duringVerifyRange). A
// write of an earlier build into a key of the first range, after that range has committed, raises
// the generation, so the tick ends with the entry still there; the next tick copies the new row
// and checks the document again in three ranges, the last of which commits and leaves the entry,
// which goes only once the guarded delete commits. A range over its deadline is retried at half
// the keys, and the document still finishes.
func TestAVerificationOfALargeDocumentRunsInRangesAndKeepsItsEntryAfterALegacyWrite(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) (*store.Store, *Service, *blocktexttest.Document) {
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "six-thousand-keys")
		ids, texts := make([]string, 3*verifyBatchKeys), make([]string, 3*verifyBatchKeys)
		for index := range ids {
			ids[index], texts[index] = fmt.Sprintf("k%05d", index+1), fmt.Sprintf("Key %05d of a large document.", index+1)
		}
		legacyWrite(t, database, document.ID, 1, ids, texts)
		service, _ := copyService(t, database)
		return database, service, document
	}
	t.Run("a legacy write after the first range", func(t *testing.T) {
		t.Parallel()
		database, service, document := seed(t)
		const newer = "Key 00001, which an earlier build rewrote after its range was checked."
		var ranges []int
		var entryAfterRange []bool
		var once sync.Once
		service.blockTextsCopy.duringVerifyRange = func(_ context.Context, event copyEvent) error {
			if event.Step != copyStepCheck || event.Stage != copyStageCommitted {
				return nil
			}
			ranges = append(ranges, event.Rows)
			entryAfterRange = append(entryAfterRange, owedOf(t, database, document.ID))
			once.Do(func() { legacyWrite(t, database, document.ID, 1, []string{"k00001"}, []string{newer}) })
			return nil
		}
		loop := &copyLoop{service: service, whole: true}
		loop.tick(t)
		if !owedOf(t, database, document.ID) {
			t.Fatal("the tick deleted the entry of a document an earlier build wrote during its check")
		}
		if len(ranges) != 3 {
			t.Errorf("the first tick checked the document in %d ranges %v, want 3", len(ranges), ranges)
		}
		ranges, entryAfterRange = nil, nil
		copied := loop.tick(t)
		if copied.Documents != 1 || owedOf(t, database, document.ID) {
			t.Fatalf("the second tick copied %d documents and left the entry %v, want it copied and gone", copied.Documents, owedOf(t, database, document.ID))
		}
		if !slices.Equal(ranges, []int{verifyBatchKeys, verifyBatchKeys, verifyBatchKeys}) {
			t.Errorf("the second tick checked ranges of %v keys, want three of %d", ranges, verifyBatchKeys)
		}
		if len(entryAfterRange) == 0 || !entryAfterRange[len(entryAfterRange)-1] {
			t.Errorf("the entry was gone %v after the commit of the last range, want it there until the guarded delete", entryAfterRange)
		}
		requireSpan(t, database, document.ID, "k00001", 1, spanAs{text: newer})
		requireConsistent(t, database)
	})
	t.Run("a range over its deadline", func(t *testing.T) {
		t.Parallel()
		database, service, document := seed(t)
		var ranges []int
		service.blockTextsCopy.duringVerifyRange = func(_ context.Context, event copyEvent) error {
			if event.Step == copyStepCheck && event.Stage == copyStageCommitted {
				ranges = append(ranges, event.Rows)
			}
			return nil
		}
		service.blockTextsCopy.limits.rangeDeadline = time.Nanosecond
		loop := &copyLoop{service: service, whole: true}
		loop.tick(t)
		if !owedOf(t, database, document.ID) {
			t.Fatal("a tick whose check passed its deadline deleted the document's entry")
		}
		service.blockTextsCopy.limits.rangeDeadline = 0
		loop.untilCopied(t, database, document.ID)
		if len(ranges) != 6 || slices.Max(ranges) > verifyBatchKeys/2 {
			t.Errorf("after the missed deadline the document was checked in ranges of %v keys, want six of at most %d", ranges, verifyBatchKeys/2)
		}
		requireConsistent(t, database)
	})
}

// The copy's counterpart of the re-index test's row "a new holder over an unchanged whole row":
// this build stores beta whole at a version, and main's statement then inserts alpha beta gamma
// at the same version without changing beta. The copy inserts the holder, names the version in
// rehold, and sets its stored form: before the owed entry goes, beta is held in the new holder.
func TestACopiedHolderBesideAWholeRowHoldsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "whole-row")
	writeHandVersion(t, database, document.ID, 1, "beta", false, handBlock{"beta", 0, 4})
	requireSpan(t, database, document.ID, "beta", 1, spanAs{text: "beta"})
	legacyWrite(t, database, document.ID, 1, []string{"holder"}, []string{"alpha beta gamma"})
	service, _ := copyService(t, database)
	var named []int
	service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
		if event.Artifact == document.ID && event.Step == copyStepRepair && event.Stage == copyStageWritten {
			var rehold *int
			if err := event.Tx.QueryRow(ctx, `select rehold from document_block_spans_owed where artifact_id = $1`, document.ID).Scan(&rehold); err != nil {
				return err
			}
			named = append(named, derefInt(rehold))
		}
		return nil
	}
	var before spanAs
	service.blockTextsCopy.duringOwedEntry = func(_ context.Context, event copyEvent) error {
		if event.Artifact == document.ID && event.Stage == copyStageChecked {
			before = readSpan(t, database, document.ID, "beta", 1)
		}
		return nil
	}
	(&copyLoop{service: service}).untilCopied(t, database, document.ID)
	if !slices.Equal(named, []int{1}) {
		t.Errorf("the batches that inserted the holder named %v in rehold, want version 1", named)
	}
	if want := (spanAs{heldIn: "holder", start: 6, length: 4}); before != want {
		t.Errorf("before the owed entry went, beta was stored %s, want %s", before, want)
	}
	requireConsistent(t, database)
	refstest.ApplyContract(t, database.Pool)
	requireReads(t, database, document.ID, 1, map[string]string{"beta": "beta", "holder": "alpha beta gamma"})
}

// A repaired version of 20,000 rows named in rehold gets its stored form across batches: the plan
// of the form runs outside the lock, which a writer of the document takes while the plan reads,
// and each locked batch writes at most the cap's rows (read from duringCopyBatch). A same-version
// write between two batches raises the generation, so the next batch writes nothing and the
// version stays named with its rehold_since; the next tick plans again, and the version reaches
// its stored form, with rehold and rehold_since null.
func TestTheStoredFormOfALargeVersionIsSetInBoundedBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "twenty-thousand-rows")
	var ids, texts []string
	for holder := 1; holder <= 2000; holder++ {
		items := make([]string, 9)
		for item := range items {
			items[item] = fmt.Sprintf("[%04d.%d]", holder, item+1)
			ids, texts = append(ids, fmt.Sprintf("i%04d.%d", holder, item+1)), append(texts, items[item])
		}
		ids, texts = append(ids, fmt.Sprintf("h%04d", holder)), append(texts, fmt.Sprintf("[h%04d] %s", holder, strings.Join(items, " ")))
	}
	if _, err := database.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, 1, $2::text[], $3::text[])`, document.ID, ids, texts); err != nil {
		t.Fatalf("write the version's old rows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into document_block_spans (artifact_id, block_id, version, text) select $1, r.id, 1, r.text from unnest($2::text[], $3::text[]) as r (id, text);
	`, document.ID, ids, texts); err != nil {
		t.Fatalf("store the version's rows whole, as a repair leaves them: %v", err)
	}
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(ctx, `insert into document_block_spans_owed (artifact_id, rehold, rehold_since) values ($1, 1, $2)`, document.ID, since); err != nil {
		t.Fatalf("name the version in rehold: %v", err)
	}
	service, _ := copyService(t, database)
	var plans int
	service.blockTextsCopy.duringCopyPlan = func(ctx context.Context, event copyEvent) {
		if event.Step != copyStepForm {
			return
		}
		plans++
		if err := takeOwnerLock(ctx, database, document.ID); err != nil {
			t.Errorf("a writer could not take the document's owner lock while the plan of its stored form read it: %v", err)
		}
	}
	var batches []int
	var once sync.Once
	service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Step != copyStepForm || event.Stage != copyStageCommitted {
			return nil
		}
		batches = append(batches, event.Rows)
		once.Do(func() { legacyWrite(t, database, document.ID, 1, []string{"i0001.1"}, []string{"[0001.1]"}) })
		return nil
	}
	loop := &copyLoop{service: service}
	loop.tick(t)
	found, _, rehold, reholdSince := owedEntry(t, database, document.ID)
	if !found || derefInt(rehold) != 1 || reholdSince == nil || !reholdSince.Equal(since) {
		t.Fatalf("after a write between two batches the entry is found %v, rehold %v since %v, want version 1 still named since %s", found, rehold, reholdSince, since)
	}
	if len(batches) != 1 {
		t.Errorf("the tick committed %d batches of the stored form, want 1 before the write", len(batches))
	}
	loop.untilCopied(t, database, document.ID)
	if plans < 2 {
		t.Errorf("the stored form was planned %d times, want again after the write", plans)
	}
	if slices.Max(batches) > copyBatchRows || len(batches) < 18000/copyBatchRows {
		t.Errorf("the stored form was set in batches of %v rows, want each at most %d", batches, copyBatchRows)
	}
	requireSpan(t, database, document.ID, "i0001.1", 1, spanAs{heldIn: "h0001", start: 8, length: 8})
	requireConsistent(t, database)
}

// The copy plans a repaired version's stored form with beta held in holder A, and a write then
// adds a longer holder B that also holds beta, before the plan's first batch: a write of this
// build, which moves beta into B; main's statement; and a write of this build that commits during
// the plan's own read, which its REPEATABLE READ snapshot does not see. Each time the batch finds
// the generation raised and writes nothing, the next tick plans again, and once rehold is null,
// beta is held in B.
func TestAStalePlanOfAStoredFormIsNotApplied(t *testing.T) {
	t.Parallel()
	thisBuild := func(t *testing.T, database *store.Store, document string) {
		writeHandVersion(t, database, document, 1, "alpha beta\n\nalpha beta gamma", true,
			handBlock{"A", 0, 10}, handBlock{"beta", 6, 10}, handBlock{"B", 12, 28})
	}
	for _, c := range []struct {
		name        string
		write       func(t *testing.T, database *store.Store, document string)
		duringPlan  bool
		movesBetaTo string
	}{
		{"a same-version write of this build", thisBuild, false, "B"},
		{"main's statement as the write", func(t *testing.T, database *store.Store, document string) {
			legacyWrite(t, database, document, 1, []string{"B"}, []string{"alpha beta gamma"})
		}, false, ""},
		{"a write during the plan's read", thisBuild, true, "B"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			document := newCopyDocument(t, database, "stale-plan")
			writeHandVersion(t, database, document.ID, 1, "alpha beta", false, handBlock{"A", 0, 10}, handBlock{"beta", 6, 10})
			requireSpan(t, database, document.ID, "beta", 1, spanAs{heldIn: "A", start: 6, length: 4})
			if _, err := database.Pool.Exec(ctx, `
				update document_block_spans set text = 'beta', held_in = null, start = null, length = null
				where artifact_id = $1 and block_id = 'beta';
			`, document.ID); err != nil {
				t.Fatalf("store beta whole, as a repair leaves it: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into document_block_spans_owed (artifact_id, rehold, rehold_since) values ($1, 1, now())`, document.ID); err != nil {
				t.Fatalf("name the version in rehold: %v", err)
			}
			service, _ := copyService(t, database)
			var once sync.Once
			write := func() { once.Do(func() { c.write(t, database, document.ID) }) }
			if c.duringPlan {
				service.blockTextsCopy.duringCopyPlan = func(_ context.Context, event copyEvent) {
					if event.Step == copyStepForm && event.Stage == copyStageRowsRead {
						write()
					}
				}
			} else {
				service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
					if event.Step == copyStepForm && event.Stage == copyStagePlanned {
						write()
					}
					return false
				}
			}
			var formBatches []copyEvent
			service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
				if event.Step == copyStepForm && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack) {
					formBatches = append(formBatches, event)
				}
				return nil
			}
			loop := &copyLoop{service: service}
			loop.tick(t)
			if len(formBatches) == 0 || formBatches[0].Stage != copyStageRolledBack || formBatches[0].Rows != 0 {
				t.Fatalf("the first batch of the stale plan ended %+v, want it rolled back having written nothing", formBatches)
			}
			if c.movesBetaTo != "" {
				requireSpan(t, database, document.ID, "beta", 1, spanAs{heldIn: c.movesBetaTo, start: 6, length: 4})
			} else {
				requireSpan(t, database, document.ID, "beta", 1, spanAs{text: "beta"})
			}
			loop.untilCopied(t, database, document.ID)
			requireSpan(t, database, document.ID, "beta", 1, spanAs{heldIn: "B", start: 6, length: 4})
			requireConsistent(t, database)
		})
	}
}

// The sweep reaches a document with no owed entry whose one version is over the cap. It gives the
// document its entry and plans the version's order, and a same-version write of this build then
// changes the version's texts before the first sub-batch. The entry's generation rose with the
// write, so the first sub-batch writes nothing, the next tick plans again, and the version's texts
// and stored form are the old table's when the entry goes.
func TestAnUnmarkedDocumentsStalePlanDoesNoWork(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "unmarked")
	markdown, blocks := listOfItems(120, numberedItem("item %04d"))
	writeHandVersion(t, database, document.ID, 1, markdown, false, blocks...)
	refstest.AsMainLeavesThem(t, database.Pool)
	if owedOf(t, database, document.ID) {
		t.Fatal("the document in main's shape is owed")
	}
	service, _ := copyService(t, database)
	service.blockTextsCopy.limits.batchRows = 50
	var once sync.Once
	service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
		if event.Step == copyStepSubBatch && event.Stage == copyStagePlanned {
			once.Do(func() {
				edited, editedBlocks := listOfItems(120, func(item int) string {
					if item == 7 {
						return "item 0007, edited"
					}
					return fmt.Sprintf("item %04d", item)
				})
				writeHandVersion(t, database, document.ID, 1, edited, true, editedBlocks...)
			})
		}
		return false
	}
	var subBatches []copyEvent
	service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Step == copyStepSubBatch && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack) {
			subBatches = append(subBatches, event)
		}
		return nil
	}
	loop := &copyLoop{service: service}
	loop.tick(t)
	if !owedOf(t, database, document.ID) {
		t.Fatal("the sweep gave the document no entry, or the tick deleted it after the write")
	}
	if len(subBatches) == 0 || subBatches[0].Stage != copyStageRolledBack || subBatches[0].Rows != 0 {
		t.Fatalf("the first sub-batch of the stale plan ended %+v, want it rolled back having written nothing", subBatches)
	}
	loop.toTheEnd(t, database)
	requireConsistent(t, database)
	want := textsOf(t, database, oldTextsQuery)
	refstest.ApplyContract(t, database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
}

// A version over the cap with no spans row holds two texts of one length, of which only the second
// in HoldTexts' order contains beta, in an earlier sub-batch, and beta in a later one. After the
// copy, beta is held in the text that contains it, at beta's offset there, and the version has its
// stored form.
func TestAnInitialCopyOfALargeVersionChoosesTheHolderByText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "holder-by-text")
	legacyWrite(t, database, document.ID, 1, []string{"a-other", "b-holder", "beta"}, []string{"one gamma tw", "one beta two", "beta"})
	service, _ := copyService(t, database)
	service.blockTextsCopy.limits.batchRows = 2
	var subBatches [][2]int
	service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Step == copyStepSubBatch && event.Stage == copyStageCommitted {
			subBatches = append(subBatches, [2]int{event.Rows, event.Held})
		}
		return nil
	}
	(&copyLoop{service: service, whole: true}).untilCopied(t, database, document.ID)
	if !slices.Equal(subBatches, [][2]int{{2, 0}, {1, 1}}) {
		t.Errorf("the version was copied in sub-batches of %v rows and spans, want the two holders and then beta", subBatches)
	}
	requireSpan(t, database, document.ID, "beta", 1, spanAs{heldIn: "b-holder", start: 4, length: 4})
	requireConsistent(t, database)
}

// On the copy's clock: version A of a document is named in rehold at hour 0, and while it is, the
// copy stores no row of version B otherwise; at hour 23 the copy finishes A, and names B; at hour
// 25 the tick's line reads rehold_oldest_age_s of 2 hours, B's age, not 25.
func TestTheOldestReholdAgeIsTheVersionThatWaitedLongest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "two-repairs")
	writeHandVersion(t, database, document.ID, 1, "alpha one", false, handBlock{"a", 0, 9})
	writeHandVersion(t, database, document.ID, 2, "beta two", false, handBlock{"b", 0, 8})
	legacyWrite(t, database, document.ID, 1, []string{"a"}, []string{"alpha one, rewritten"})
	legacyWrite(t, database, document.ID, 2, []string{"b"}, []string{"beta two, rewritten"})
	service, logs := copyService(t, database)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := start
	service.blockTextsCopy.now = func() time.Time { return now }
	loop := &copyLoop{service: service}
	stopAt := func(stop func(event copyEvent) bool) { service.blockTextsCopy.stopCopy = stop }
	versionB := func() map[textKey]*string {
		return textsOf(t, database, `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans where artifact_id = $1 and version = 2`, document.ID)
	}

	t.Run("hour 0: version A is named", func(t *testing.T) {
		before := versionB()
		stopAt(func(event copyEvent) bool { return event.Step == copyStepRepair && event.Version == 1 })
		loop.tick(t)
		requireRehold(t, database, document.ID, 1, start)
		requireSameTexts(t, "version B's rows while version A is named", versionB(), before)
	})
	t.Run("hour 23: version A has its stored form and version B is named", func(t *testing.T) {
		now = start.Add(23 * time.Hour)
		stopAt(func(event copyEvent) bool { return event.Step == copyStepRepair && event.Version == 2 })
		loop.tick(t)
		requireRehold(t, database, document.ID, 2, now)
	})
	t.Run("hour 25: the oldest rehold is version B's, 2 hours old", func(t *testing.T) {
		now = start.Add(25 * time.Hour)
		mark := len(logs.String())
		stopAt(func(event copyEvent) bool { return event.Stage == copyStagePlanned })
		copied := loop.tick(t)
		if copied.ReholdVersions != 1 || copied.ReholdOldestAge != 2*time.Hour {
			t.Errorf("the tick reads %d versions named, the oldest %s old, want 1 of 2h0m0s", copied.ReholdVersions, copied.ReholdOldestAge)
		}
		if line := linesHolding(logs.String()[mark:], "block texts copied"); !strings.Contains(line, "rehold_versions=1 rehold_oldest_age_s=7200") {
			t.Errorf("the tick's line gives no rehold_oldest_age_s of 7200:\n%s", line)
		}
	})
	stopAt(nil)
	loop.untilCopied(t, database, document.ID)
	requireConsistent(t, database)
}

// A copy batch that passes its deadline rolls back, and the next tick retries its document at half
// the cap: a version of 150 rows over a cap of 100 is first tried in a sub-batch of 100 rows,
// whose deadline the test sets too low, and then copied in sub-batches of at most 50.
func TestACopyBatchOverItsDeadlineRetriesWithAHalfCap(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "half-cap")
	ids, texts := make([]string, 150), make([]string, 150)
	for index := range ids {
		ids[index], texts[index] = fmt.Sprintf("r%03d", index+1), fmt.Sprintf("Row %03d, which a batch over its deadline copies.", index+1)
	}
	legacyWrite(t, database, document.ID, 1, ids, texts)
	service, logs := copyService(t, database)
	service.blockTextsCopy.limits.batchRows = 100
	var tried, copied []int
	service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Step == copyStepSubBatch && event.Stage == copyStageCommitted {
			copied = append(copied, event.Rows)
		}
		return nil
	}
	service.blockTextsCopy.limits.deadline = time.Nanosecond
	loop := &copyLoop{service: service, whole: true}
	first := loop.tick(t)
	tried = append(tried, service.blockTextsCopy.capOf(document.ID))
	if first.RolledBack == 0 || len(copied) != 0 || !owedOf(t, database, document.ID) {
		t.Fatalf("the tick over its deadline rolled back %d batches, committed %v and left the document owed %v, want it rolled back and owed",
			first.RolledBack, copied, owedOf(t, database, document.ID))
	}
	if !strings.Contains(linesHolding(logs.String(), "left a document owed"), "passed its deadline") {
		t.Errorf("the copy logged no missed deadline:\n%s", linesHolding(logs.String(), "block texts"))
	}
	service.blockTextsCopy.limits.deadline = 0
	loop.untilCopied(t, database, document.ID)
	if tried[0] != 50 || len(copied) < 3 || slices.Max(copied) > 50 {
		t.Errorf("after the missed deadline the cap was %d and the version was copied in sub-batches of %v, want a cap of 50 and none larger", tried[0], copied)
	}
	requireConsistent(t, database)
}

// This build writes a version of a list, each item held in the list, and main's statement, as a
// build of an earlier release runs it, then rewrites rows of that version. The copy repairs it:
// the items take their own text across transactions, then the list is replaced, then the items
// are held in it again, each transaction writing at most the cap's rows (read from
// duringCopyBatch), and every item is a span of the list before the document's entry goes. Every
// text of the version reads as the old table holds it after the contract migrations. A write of
// the document and a read of one of its block texts during a dependents batch each finish within
// a second (the row a write within the second).
func TestARepairOfAHolderWithMoreDependentsThanABatchRunsAcrossTransactions(t *testing.T) {
	t.Parallel()
	const heading = "# A heading an earlier build added\n"
	seed := func(t *testing.T, items int) (*store.Store, string, string) {
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "repaired-list")
		markdown, blocks := listOfItems(items, numberedItem("item %04d"))
		writeHandVersion(t, database, document.ID, 1, markdown, false, blocks...)
		if held := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and held_in = 'list'`, document.ID); held != int64(items) {
			t.Fatalf("this build stored %d items held in the list, want %d", held, items)
		}
		return database, document.ID, markdown
	}
	// watch records each committed batch of the repair and fails t for one over cap rows, and
	// checks, before the entry goes, that every item of version 1 is a span of the list.
	watch := func(t *testing.T, database *store.Store, service *Service, document string, items, cap int) *[]copyEvent {
		var batches []copyEvent
		service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
			if event.Artifact == document && event.Stage == copyStageCommitted && event.Rows > 0 {
				batches = append(batches, event)
				if event.Rows > cap {
					t.Errorf("a %s batch wrote %d rows, over the cap of %d", event.Step, event.Rows, cap)
				}
			}
			return nil
		}
		service.blockTextsCopy.duringOwedEntry = func(_ context.Context, event copyEvent) error {
			if event.Artifact == document && event.Stage == copyStageChecked {
				if held := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and version = 1 and held_in = 'list'`, document); held != int64(items) {
					t.Errorf("before the entry went, %d of the %d items of version 1 were spans of the list", held, items)
				}
			}
			return nil
		}
		return &batches
	}
	// requireOrder fails t unless batches detached the items in at least detaches transactions,
	// then replaced the list, then held the items again.
	requireOrder := func(t *testing.T, batches []copyEvent, detaches int) {
		steps := make([]string, len(batches))
		for index, batch := range batches {
			steps[index] = batch.Step
		}
		replaced := slices.Index(steps, copyStepReplace)
		detached := 0
		for _, step := range steps[:max(replaced, 0)] {
			if step == copyStepDetach {
				detached++
			}
		}
		if replaced < 0 || detached < detaches || slices.Contains(steps[replaced+1:], copyStepDetach) ||
			!slices.Contains(steps[replaced+1:], copyStepForm) || slices.Contains(steps[:replaced], copyStepForm) {
			t.Errorf("the repair ran %v, want at least %d detach batches, then the list's replacement, then the stored form", steps, detaches)
		}
	}
	finish := func(t *testing.T, database *store.Store) {
		requireConsistent(t, database)
		want := textsOf(t, database, oldTextsQuery)
		refstest.ApplyContract(t, database.Pool)
		requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
	}

	t.Run("a holder rewritten", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 300)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = 100
		batches := watch(t, database, service, document, 300, 100)
		(&copyLoop{service: service}).untilCopied(t, database, document)
		requireOrder(t, *batches, 3)
		finish(t, database)
	})
	t.Run("holder and children changed", func(t *testing.T) {
		t.Parallel()
		database, document, _ := seed(t, 5000)
		edited, blocks := listOfItems(5000, numberedItem("item %04d, edited"))
		ids, texts := []string{"list"}, []string{heading + edited}
		for _, block := range blocks[1:] {
			ids, texts = append(ids, block.id), append(texts, edited[block.from:block.to])
		}
		legacyWrite(t, database, document, 1, ids, texts)
		service, logs := copyService(t, database)
		batches := watch(t, database, service, document, 5000, copyBatchRows)
		(&copyLoop{service: service}).untilCopied(t, database, document)
		requireOrder(t, *batches, 3)
		if lines := linesHolding(logs.String(), "read back another text"); lines != "" {
			t.Errorf("a batch of the repair rolled back on its read-back:\n%s", lines)
		}
		requireSpan(t, database, document, "i0001", 1, spanAs{heldIn: "list", start: len([]rune(heading)), length: len([]rune("item 0001, edited"))})
		finish(t, database)
	})
	t.Run("a stop after the holder is replaced", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 300)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = 100
		service.blockTextsCopy.stopCopy = func(event copyEvent) bool { return event.Step == copyStepReplace }
		loop := &copyLoop{service: service}
		for range copyTicksBound {
			if loop.tick(t); copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and block_id = 'list' and text = $2`, document, heading+markdown) == 1 {
				break
			}
		}
		requireRehold(t, database, document, 1, time.Time{})
		again, _ := copyService(t, database)
		again.blockTextsCopy.limits.batchRows = 100
		watch(t, database, again, document, 300, 100)
		(&copyLoop{service: again}).untilCopied(t, database, document)
		finish(t, database)
	})
	t.Run("a stop after a detach batch, and a revert", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 300)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = 100
		detached := false
		service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
			detached = detached || event.Step == copyStepDetach && event.Rows > 0
			return detached
		}
		loop := &copyLoop{service: service}
		for range copyTicksBound {
			if loop.tick(t); detached {
				break
			}
		}
		requireRehold(t, database, document, 1, time.Time{})
		legacyWrite(t, database, document, 1, []string{"list"}, []string{markdown})
		again, _ := copyService(t, database)
		again.blockTextsCopy.limits.batchRows = 100
		watch(t, database, again, document, 300, 100)
		(&copyLoop{service: again}).untilCopied(t, database, document)
		requireSpan(t, database, document, "list", 1, spanAs{text: markdown})
		finish(t, database)
	})
	t.Run("many dependents", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 5000)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		batches := watch(t, database, service, document, 5000, copyBatchRows)
		(&copyLoop{service: service}).untilCopied(t, database, document)
		requireOrder(t, *batches, 3)
		finish(t, database)
	})
	t.Run("many dependents, the first dependents batch over its deadline", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 5000)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		var detaches []int
		service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
			if event.Step == copyStepDetach && event.Stage == copyStageCommitted && event.Rows > 0 {
				detaches = append(detaches, event.Rows)
			}
			return nil
		}
		service.blockTextsCopy.limits.deadline = time.Nanosecond
		loop := &copyLoop{service: service}
		loop.tick(t)
		service.blockTextsCopy.limits.deadline = 0
		if len(detaches) != 0 || service.blockTextsCopy.capOf(document) != copyBatchRows/2 {
			t.Fatalf("over its deadline the repair detached %v and left a cap of %d, want nothing detached and a cap of %d",
				detaches, service.blockTextsCopy.capOf(document), copyBatchRows/2)
		}
		watch(t, database, service, document, 5000, copyBatchRows/2)
		(&copyLoop{service: service}).untilCopied(t, database, document)
		finish(t, database)
	})
	t.Run("a repair larger than one tick", func(t *testing.T) {
		t.Parallel()
		database, document, markdown := seed(t, 300)
		rewritten := heading + markdown
		legacyWrite(t, database, document, 1, []string{"list"}, []string{rewritten})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = 100
		service.blockTextsCopy.limits.rowsPerTick = 100
		loop := &copyLoop{service: service}
		// A child the copy has not yet detached is still held in the list's old text; the copy
		// never holds one there again, so their count never rises.
		heldInOld := func() int64 {
			return copyCount(t, database, `
				select count(*) from document_block_spans s join document_block_spans h
				  on h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version
				where s.artifact_id = $1 and s.held_in = 'list' and h.text is distinct from $2
			`, document, rewritten)
		}
		before := heldInOld()
		for tick := 1; owedOf(t, database, document) && tick <= copyTicksBound; tick++ {
			if tick == 2 || tick == 3 {
				requireRehold(t, database, document, 1, time.Time{})
			}
			loop.tick(t)
			if after := heldInOld(); after > before || tick <= 3 && after >= before {
				t.Fatalf("tick %d left %d items held in the list's old text, %d before it: want fewer during the detach and never more", tick, after, before)
			} else {
				before = after
			}
		}
		requireSpan(t, database, document, "list", 1, spanAs{text: rewritten})
		finish(t, database)
	})
	t.Run("a write within the second", func(t *testing.T) {
		// Not parallel, so the rows beside it wait while it times a write and a read against the
		// copy's lock.
		items := deferBlockIndexBlocks - 100
		database, document, markdown := seed(t, items)
		legacyWrite(t, database, document, 1, []string{"list"}, []string{heading + markdown})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = items / 4
		batches := watch(t, database, service, document, items, items/4)
		calls := newBoundedCalls(t, database, document, items)
		watched := service.blockTextsCopy.duringCopyBatch
		service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
			if event.Artifact == document && event.Step == copyStepDetach && event.Stage == copyStageWritten {
				calls.signal(t, event.Tx)
			}
			return watched(ctx, event)
		}
		(&copyLoop{service: service}).untilCopied(t, database, document)
		calls.requireWithinTheBound(t)
		requireOrder(t, *batches, 4)
		finish(t, database)
	})
}

// The contract census counts the document whose key main's statement rewrites between the copy's
// last check of it and the delete of its entry: the delete matches no row, the entry stays, and
// C1 fails on document_block_spans_owed_drained. The next tick copies the newer text, the entry
// goes, and C1 and C2 commit, after which the key reads the newer text. It is the row of
// store's TestTheContractCensusCountsWhatTheCopyOwes that needs the copy arm, which store's tests
// cannot import.
func TestTheContractCensusCountsWhatTheCopyOwes(t *testing.T) {
	t.Parallel()
	t.Run("a rewrite between the last check and the delete", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "rewrite-before-delete")
		legacyWrite(t, database, document.ID, 1, []string{"a", "b"}, []string{"alpha", "beta"})
		const newer = "alpha, which an earlier build rewrote before the delete"
		service, _ := copyService(t, database)
		var once sync.Once
		service.blockTextsCopy.duringOwedEntry = func(_ context.Context, event copyEvent) error {
			if event.Artifact == document.ID && event.Stage == copyStageChecked {
				once.Do(func() { legacyWrite(t, database, document.ID, 1, []string{"a"}, []string{newer}) })
			}
			return nil
		}
		loop := &copyLoop{service: service, whole: true}
		loop.tick(t)
		if !owedOf(t, database, document.ID) {
			t.Fatal("the delete removed the entry of a document rewritten after its last check")
		}
		if owed := contractCensus(t, database); owed != 1 {
			t.Errorf("the contract census counts %d, want the owed document", owed)
		}
		requireRefusedBy(t, applyContractFile(t, database, contractDrained), "document_block_spans_owed_drained")
		loop.untilCopied(t, database, document.ID)
		requireConsistent(t, database)
		refstest.ApplyContract(t, database.Pool)
		requireReads(t, database, document.ID, 1, map[string]string{"a": newer, "b": "beta"})
	})
}

// A copy batch and a verification range of a document each hold its owner lock, which every write
// of the document takes, and no lock a read takes. Once each holds the lock, and for the batch once
// it has written its spans (duringCopyBatch, duringVerifyRange), this build writes the document's
// next version, which changes one item of its list, and reads one of its block texts, from two
// other connections (boundedCalls): the write waits behind the copy's transaction, whose backend
// storetest.WaitForQueuedBehind names, the read answers while the copy still holds the lock, and
// each finishes within a second of the signal, the write's new history row of the changed item
// committed in both tables and read back within it. The document has deferBlockIndexBlocks - 100
// blocks, read from the constant, so the write indexes its blocks in its own request, as a write of
// a document under that bound does. The copy's transaction commits, and the copy then runs to its
// end with the write's version in the document.
func TestACopyBatchHoldsNoReadOrWriteOfItsDocumentForASecond(t *testing.T) {
	// Not parallel: it times a write and a read against the copy's lock, which the package's
	// parallel tests would load.
	for _, row := range []struct {
		name        string
		step, stage string
	}{
		{"a copy batch", copyStepCopy, copyStageWritten},
		{"a verification range", copyStepVerify, copyStageLocked},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			document := newCopyDocument(t, database, "a-second")
			items := deferBlockIndexBlocks - 101
			markdown, blocks := listOfItems(items, numberedItem("item %04d"))
			writeHandVersion(t, database, document.ID, 1, markdown, false, blocks...)
			refstest.AsMainLeavesThem(t, database.Pool)
			service, _ := copyService(t, database)
			loop := &copyLoop{service: service}
			if row.step == copyStepVerify {
				loop.toTheEnd(t, database)
				verifyAgain(t, database)
			}
			calls := newBoundedCalls(t, database, document.ID, items)
			ended := ""
			hook := func(_ context.Context, event copyEvent) error {
				switch {
				case event.Artifact != document.ID || event.Step != row.step:
				case event.Stage == row.stage:
					calls.signal(t, event.Tx)
				case calls.wrote != nil && ended == "" && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
					ended = event.Stage
				}
				return nil
			}
			if row.step == copyStepVerify {
				service.blockTextsCopy.duringVerifyRange = hook
			} else {
				service.blockTextsCopy.duringCopyBatch = hook
			}
			loop.tick(t)
			calls.requireWithinTheBound(t)
			if ended != copyStageCommitted {
				t.Errorf("the %s the write waited behind ended %q, want it committed", row.name, ended)
			}
			service.blockTextsCopy.duringCopyBatch, service.blockTextsCopy.duringVerifyRange = nil, nil
			loop.toTheEnd(t, database)
			requireConsistent(t, database)
		})
	}
}

// A copy batch that pauses from a test hook (duringCopyBatch), once it holds the document's owner
// lock, holds no write of the document for a second: its bounds end it. Paused 2 s between two
// statements, its session, idle in its transaction, is ended at the
// idle_in_transaction_session_timeout its first statement set (copyBoundsStatement); paused 2 s
// inside one statement (pg_sleep) on a context the Go deadline does not end, the statement is
// cancelled at statement_timeout and the batch rolls back; paused so inside one statement on the
// batch's own context, its Go deadline ends the statement, and pgx cancels it on the server and
// closes the connection; and paused across its Go deadline between two statements, for less than
// the idle bound, it holds the lock until the statement after the pause fails on that deadline and
// the batch rolls back. Each time this build's write of the document's next version, from another
// connection, waits behind the batch and commits within a second of the moment the batch took the
// lock, its new history row read back in both tables; the batch's work is lost, the document stays
// owed, and the next tick copies it. After the ended batch, and after the next tick's committed
// one, every idle connection of the pool reads each of the four settings as the session's default,
// in a transaction of its own: the committed batch's connection among them, and the ended batch's
// where its session outlived it.
func TestACopyBatchThatPausesBetweenStatementsReleasesItsLockWithinTheBound(t *testing.T) {
	// Not parallel: it times a write against the copy's bounds, which the package's parallel
	// tests would load.
	const pause = 2 * time.Second
	for _, row := range []struct {
		name string
		// pause holds the batch, from its hook, as tx, and answers the hook's error, which ended
		// says is the one the row's end gives it.
		pause func(ctx context.Context, tx pgx.Tx) error
		ended func(err error) bool
		// endedBy names that end, and session is whether it ends the batch's session too.
		endedBy string
		session bool
	}{
		{"a pause between two statements", func(context.Context, pgx.Tx) error {
			time.Sleep(pause)
			return nil
		}, func(err error) bool { return err == nil }, "no error: the server ends the session while the hook sleeps", true},
		{"a pause inside one statement", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(context.WithoutCancel(ctx), `select pg_sleep($1)`, pause.Seconds())
			return err
		}, func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr.Code == "57014"
		}, "the server's statement_timeout (57014)", false},
		{"a pause inside one statement past the batch's Go deadline", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_sleep($1)`, pause.Seconds())
			return err
		}, pgconn.Timeout, "the batch's Go deadline", true},
		{"a pause between two statements across the batch's Go deadline, shorter than the idle bound", func(ctx context.Context, tx pgx.Tx) error {
			deadline, _ := ctx.Deadline()
			for time.Until(deadline) > 30*time.Millisecond {
				if _, err := tx.Exec(context.WithoutCancel(ctx), `select 1`); err != nil {
					return err
				}
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(time.Until(deadline) + 60*time.Millisecond)
			return nil
		}, func(err error) bool { return err == nil }, "no error: the statement after the pause fails on the Go deadline", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			document := newCopyDocument(t, database, "paused-batch")
			items := deferBlockIndexBlocks - 101
			markdown, blocks := listOfItems(items, numberedItem("item %04d"))
			writeHandVersion(t, database, document.ID, 1, markdown, false, blocks...)
			refstest.AsMainLeavesThem(t, database.Pool)
			service, _ := copyService(t, database)
			calls := newBoundedCalls(t, database, document.ID, items)
			var batch uint32
			var queued <-chan error
			var paused error
			ended := ""
			service.blockTextsCopy.duringCopyBatch = func(batchCtx context.Context, event copyEvent) error {
				switch {
				case event.Artifact != document.ID:
				case batch == 0 && event.Stage == copyStageLocked:
					batch = event.Tx.Conn().PgConn().PID()
					calls.startWrite(time.Now())
					queued = watchBlocked(database, calls.writeConn.PgConn().PID(), batch, pause)
					paused = row.pause(batchCtx, event.Tx)
					return paused
				case batch != 0 && ended == "" && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
					ended = event.Stage
				}
				return nil
			}
			loop := &copyLoop{service: service}
			copied := loop.tick(t)
			if batch == 0 {
				t.Fatal("no copy batch of the document took its owner lock")
			}
			calls.requireWriteWithinTheBound(t)
			t.Logf("the tick that ran the paused batch logged lock_held_max_ms %d", copied.LockHeldMax.Milliseconds())
			if err := <-queued; err != nil {
				t.Errorf("the write never waited behind the paused batch: %v", err)
			}
			if ended != copyStageRolledBack {
				t.Errorf("the paused batch ended %q, want it rolled back", ended)
			}
			if !row.ended(paused) {
				t.Errorf("the paused batch's hook answered %v, want %s", paused, row.endedBy)
			}
			if row.session {
				testwait.Until(t, fmt.Sprintf("the paused batch's session, backend %d, to end", batch), func() (int64, bool) {
					left := copyCount(t, database, `select count(*) from pg_stat_activity where pid = $1`, int32(batch))
					return left, left == 0
				})
			}
			if rows := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and version = 1`, document.ID); rows != 0 {
				t.Errorf("the paused batch left %d spans rows of version 1, want its work lost", rows)
			}
			if !owedOf(t, database, document.ID) {
				t.Error("the document is owed nothing after its paused batch ended")
			}
			if kept := slices.Contains(requirePoolDefaults(t, database, "the ended batch"), batch); kept == row.session {
				t.Errorf("the ended batch's connection, backend %d, is in the pool %v, want it there only where its session outlived the batch", batch, kept)
			}

			var locked, committed uint32
			service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
				switch {
				case event.Artifact != document.ID || committed != 0:
				case event.Stage == copyStageLocked:
					locked = event.Tx.Conn().PgConn().PID()
				case event.Stage == copyStageCommitted && event.Rows > 0:
					committed = locked
				}
				return nil
			}
			loop.untilCopied(t, database, document.ID)
			if committed == 0 {
				t.Fatal("the next ticks copied the document in no committed batch")
			}
			if !slices.Contains(requirePoolDefaults(t, database, "a committed batch"), committed) {
				t.Errorf("the committed batch's connection, backend %d, is not among the pool's idle connections", committed)
			}
			requireConsistent(t, database)
		})
	}
}

// A copy batch of a document waits on the document owner's row while the fleet read answers that
// an earlier build is in the fleet, which another connection holds as that build's writer holds it
// from its first statement (store's holdRowAsAnEarlierBuild): the batch has taken the owner's
// advisory lock before it, so a writer of this build of the same owner waits behind the batch. The
// batch's bounds end that wait: measured from before the tick that runs it, the batch rolls back
// within 600 ms, and the writer of this build, started once the batch waits on the row, takes the
// advisory lock within a second. With the batch's own bounds, its Go deadline, its statement_timeout
// and its lock_timeout are all 500 ms, and whichever comes first ends the wait; with its Go
// deadline set past the server's bounds, the server's alone end it: the statement_timeout, which
// starts with the statement and so just before the lock_timeout starts on the wait (SQLSTATE
// 57014), or the lock_timeout (55P03). The document stays owed, and the next tick, with the row
// free, copies it.
func TestACopyBatchThatWaitsOnTheOwnerRowReleasesItsLockWithinTheBound(t *testing.T) {
	// Not parallel: it times the copy's bounds, which the package's parallel tests would load.
	for _, row := range []struct {
		name string
		// deadline is the batch's Go deadline, 0 for copyBatchDeadline, and ends what the tick's
		// line must say ended the wait.
		deadline time.Duration
		ends     *regexp.Regexp
	}{
		{"the batch's own bounds", 0, regexp.MustCompile(`context deadline exceeded|SQLSTATE (57014|55P03)`)},
		{"a Go deadline past the server's bounds", 10 * time.Second, regexp.MustCompile(`SQLSTATE (57014|55P03)`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			document := newCopyDocument(t, database, "owner-row")
			legacyWrite(t, database, document.ID, 1, []string{"a", "b"}, []string{"alpha", "alpha beta"})
			registerEarlierBuildProcess(t, database)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the earlier build's writer: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `select 1 from issues where key = $1 for no key update`, blocktexttest.Issue); err != nil {
				t.Fatalf("hold the row of issue %s as an earlier build's writer holds it: %v", blocktexttest.Issue, err)
			}
			service, logs := copyService(t, database)
			service.blockTextsCopy.limits.deadline = row.deadline
			var mu sync.Mutex
			var ended copyEvent
			var endedAt time.Time
			service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
				if event.Artifact == document.ID && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack) {
					mu.Lock()
					defer mu.Unlock()
					if endedAt.IsZero() {
						ended, endedAt = event, time.Now()
					}
				}
				return nil
			}
			writer := testConn(t, database, "owner-row-writer")
			writerPID := writer.PgConn().PID()
			started := time.Now()
			ticked := make(chan error, 1)
			go func() {
				_, _, err := service.copyBlockTexts(ctx, "")
				ticked <- err
			}()
			storetest.WaitForLockWaiters(t, holder, 1)
			locked := callFrom(writer, started, func(ctx context.Context, conn *pgx.Conn) error {
				tx, err := conn.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, _, err := lockArtifactOwner(ctx, tx, document.ID); err != nil {
					return err
				}
				return tx.Commit(ctx)
			})
			took := testwait.Until(t, "this build's writer to take the owner's advisory lock", func() (time.Duration, bool) {
				return time.Since(started), holdsIssueOwnerLock(t, database, writerPID, blocktexttest.Issue)
			})
			t.Logf("this build's writer took the owner's advisory lock %s after the copy's tick began", took)
			if took > copyLockBound {
				t.Errorf("this build's writer took the owner's advisory lock %s after the copy's tick began, past the bound of %s", took, copyLockBound)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the earlier build's writer: %v", err)
			}
			if answer := awaitAnswer(t, "this build's writer", locked, 10*time.Second); answer.err != nil {
				t.Errorf("this build's writer: %v", answer.err)
			}
			if err := <-ticked; err != nil {
				t.Fatalf("the copy's tick: %v", err)
			}
			mu.Lock()
			rolledBack := endedAt.Sub(started)
			mu.Unlock()
			line := strings.TrimSpace(linesHolding(logs.String(), "left a document owed"))
			t.Logf("the batch that waited on the owner's row rolled back %s after its tick began: %s", rolledBack, line)
			if ended.Stage != copyStageRolledBack || rolledBack > 600*time.Millisecond {
				t.Errorf("the batch that waited on the owner's row ended %q %s after its tick began, want it rolled back within 600ms", ended.Stage, rolledBack)
			}
			if !row.ends.MatchString(line) {
				t.Errorf("the tick's line says the wait ended with %q, want %s", line, row.ends)
			}
			if !owedOf(t, database, document.ID) {
				t.Error("the document is owed nothing after its batch rolled back")
			}
			service.blockTextsCopy.limits.deadline = 0
			(&copyLoop{service: service}).untilCopied(t, database, document.ID)
			requireReads(t, database, document.ID, 1, map[string]string{"a": "alpha", "b": "alpha beta"})
			requireConsistent(t, database)
		})
	}
}

// The transactions of the copy that write a document's owed entry hold no write of the document
// for a second. Through a hook, each pauses for 2 s after its write of the entry, before its
// commit: the sweep's transaction that gives a document its entry, after its insert; a
// verification range that found a key the spans read otherwise, after it marked the document owed;
// and the transaction that deletes the entry once the copy has checked the document, after its
// delete. From another connection, main's statement writes an old row of the document meanwhile,
// as a build of an earlier release writes it, and its trigger upserts the same entry; beside the
// delete, this build also writes the document's next version, which waits on the owner lock the
// delete holds. Each write waits behind the paused transaction and commits within a second of the
// pause's start, since the server ends the paused transaction at the
// idle_in_transaction_session_timeout its first statement set. The next tick then gives the
// document its entry again, checks the range again, or copies the new row and deletes the entry
// again.
func TestTheSweepsOwedEntryHoldsNoWriteForASecond(t *testing.T) {
	t.Parallel()
	const pause = 2 * time.Second
	ids, texts := []string{"a", "b", "c"}, []string{"alpha one", "beta two", "gamma three"}
	const rewritten = "gamma three, which an earlier build rewrote while the copy paused"
	// earlierBuildsWrite is main's statement rewriting key of document at version 1 to text, as a
	// build of an earlier release writes it, from a connection of the test's own.
	earlierBuildsWrite := func(t *testing.T, database *store.Store, document, key, text string) *pausedWrite {
		return &pausedWrite{name: "main's statement writing an old row", conn: testConn(t, database, "earlier-build-write"),
			write: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, refstest.MainE4cb76f8BlockTextsUpsert, document, 1, []string{key}, []string{text})
				return err
			}}
	}
	// pauses is what pauseAt's hook saw: whether it paused a transaction, and each transaction of
	// its step and document that ended after it.
	type pauses struct {
		paused bool
		ended  []copyEvent
	}
	// pauseAt is a hook of the copy that pauses the first transaction of step of document at stage
	// for pause while writes run (pauseFor), and records each of those transactions that ended.
	pauseAt := func(database *store.Store, document, step, stage string, writes ...*pausedWrite) (*pauses, func(context.Context, copyEvent) error) {
		p := &pauses{}
		return p, func(_ context.Context, event copyEvent) error {
			switch {
			case event.Artifact != document || event.Step != step:
			case !p.paused && event.Stage == stage:
				p.paused = true
				pauseFor(database, event, pause, writes...)
			case event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack:
				p.ended = append(p.ended, event)
			}
			return nil
		}
	}
	// requireEndedOnce fails t unless pauseAt's hook paused a transaction, what, which then rolled
	// back, and no other of its step ended.
	requireEndedOnce := func(t *testing.T, p *pauses, what string) {
		t.Helper()
		if !p.paused {
			t.Fatalf("no %s paused", what)
		}
		if len(p.ended) != 1 || p.ended[0].Stage != copyStageRolledBack {
			t.Fatalf("the paused %s ended %+v, want it rolled back once", what, p.ended)
		}
	}

	t.Run("a pause after the sweep's insert of the entry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "paused-entry")
		legacyWrite(t, database, document.ID, 1, ids, texts)
		refstest.AsMainLeavesThem(t, database.Pool)
		service, _ := copyService(t, database)
		write := earlierBuildsWrite(t, database, document.ID, "c", rewritten)
		p, hook := pauseAt(database, document.ID, copyStepOwedEntry, copyStageWritten, write)
		service.blockTextsCopy.duringOwedEntry = hook
		loop := &copyLoop{service: service}
		loop.tick(t)
		requireEndedOnce(t, p, "transaction of the sweep's owed entry")
		write.require(t)
		p.ended = nil
		loop.tick(t)
		if !slices.ContainsFunc(p.ended, func(event copyEvent) bool { return event.Stage == copyStageCommitted && event.Rows == 1 }) {
			t.Errorf("the next tick's owed entries of the document ended %+v, want one that gave it its entry again", p.ended)
		}
		loop.toTheEnd(t, database)
		requireConsistent(t, database)
		requireReads(t, database, document.ID, 1, map[string]string{"a": "alpha one", "c": rewritten})
	})
	t.Run("a pause after the verification's mark", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "paused-mark")
		legacyWrite(t, database, document.ID, 1, ids, texts)
		service, _ := copyService(t, database)
		loop := &copyLoop{service: service}
		loop.toTheEnd(t, database)
		if _, err := database.Pool.Exec(ctx, `
			update document_block_spans set text = text || ' (as a copy that skipped it left it)' where artifact_id = $1 and block_id = 'b'
		`, document.ID); err != nil {
			t.Fatalf("change a spans row of the document: %v", err)
		}
		verifyAgain(t, database)
		mismatches := copyCount(t, database, `select mismatches from document_block_spans_copy`)
		write := earlierBuildsWrite(t, database, document.ID, "c", rewritten)
		p, hook := pauseAt(database, document.ID, copyStepVerify, copyStageMarked, write)
		service.blockTextsCopy.duringVerifyRange = hook
		loop.tick(t)
		requireEndedOnce(t, p, "verification range")
		write.require(t)
		if counted := copyCount(t, database, `select mismatches from document_block_spans_copy`); counted != mismatches {
			t.Errorf("the copy row counts %d mismatches after the ended range, %d before it: want the range's count lost with it", counted, mismatches)
		}
		if moved := copyCount(t, database, `select count(*) from document_block_spans_copy where verify_artifact is not null`); moved != 0 {
			t.Error("the verification's cursor moved past the ended range")
		}
		if !owedOf(t, database, document.ID) {
			t.Error("the document is owed nothing after the ended range: the earlier build's write owes it through its trigger")
		}
		p.ended = nil
		loop.tick(t)
		if !slices.ContainsFunc(p.ended, func(event copyEvent) bool { return event.Stage == copyStageCommitted && event.Rows == len(ids) }) {
			t.Errorf("the next tick's verification ranges of the document ended %+v, want one that checked its %d keys again", p.ended, len(ids))
		}
		loop.toTheEnd(t, database)
		requireConsistent(t, database)
		requireReads(t, database, document.ID, 1, map[string]string{"b": "beta two", "c": rewritten})
	})
	t.Run("a pause after the delete", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "paused-delete")
		const items = 20
		markdown, blocks := listOfItems(items, numberedItem("item %04d"))
		writeHandVersion(t, database, document.ID, 1, markdown, false, blocks...)
		refstest.AsMainLeavesThem(t, database.Pool)
		service, _ := copyService(t, database)
		const rewrittenItem = "item 0003, which an earlier build rewrote while the copy paused"
		legacy := earlierBuildsWrite(t, database, document.ID, itemID(3), rewrittenItem)
		calls := newBoundedCalls(t, database, document.ID, items)
		thisBuild := &pausedWrite{name: "this build's write of the next version, read back in both tables", conn: calls.writeConn, write: calls.write}
		p, hook := pauseAt(database, document.ID, copyStepOwedDelete, copyStageWritten, legacy, thisBuild)
		service.blockTextsCopy.duringOwedEntry = hook
		loop := &copyLoop{service: service}
		loop.tick(t)
		requireEndedOnce(t, p, "delete of the owed entry")
		legacy.require(t)
		thisBuild.require(t)
		if !owedOf(t, database, document.ID) {
			t.Fatal("the entry is gone after its paused delete ended")
		}
		loop.untilCopied(t, database, document.ID)
		requireSpan(t, database, document.ID, itemID(3), 1, spanAs{text: rewrittenItem})
		requireConsistent(t, database)
	})
}

// The blocks of the one version of TestEveryCopyStepIsBoundedOnALargeDocument's document, the
// scale of a document that refs' heldDocumentBlocks names: lists of largeListItems items, each a
// block, each list a block whose text holds its items' texts.
const (
	largeCopyBlocks = 150_000
	largeListItems  = 99
)

// largeCopyVersion is the ids and texts of blocks blocks in lists of largeListItems items: list l
// is block l<l>, its text its items' texts a line each, and its item i is block l<l>.<i>.
func largeCopyVersion(blocks int) (ids, texts []string) {
	for list := 1; len(ids) < blocks; list++ {
		var items []string
		for item := 1; item <= largeListItems && len(ids)+len(items)+1 < blocks; item++ {
			items = append(items, fmt.Sprintf("Item %02d of list %05d.", item, list))
		}
		ids, texts = append(ids, fmt.Sprintf("l%05d", list)), append(texts, strings.Join(items, "\n"))
		for item, text := range items {
			ids, texts = append(ids, fmt.Sprintf("l%05d.%02d", list, item+1)), append(texts, text)
		}
	}
	return ids, texts
}

// boundedTx is one transaction of the copy that TestEveryCopyStepIsBoundedOnALargeDocument saw:
// its step, the four bounds it read at its first stage, whether it marked its document owed, the
// rows it wrote or the keys it checked, how it ended, and when it took its lock (for the owed
// entry's, when it began) and when it ended.
type boundedTx struct {
	step, settings, ended string
	marked                bool
	rows                  int
	locked, end           time.Time
}

// Every step of the copy is bounded on a large document: the inventory of the copy's steps, one row
// a step, on a document whose one version holds largeCopyBlocks blocks, in lists that each hold their
// items' texts, as main's statement wrote them, and that later gets a version of this build, a list
// of 5,000 items, whose list main's statement then rewrites. Through the copy's hooks the test
// records every transaction of the copy on the document, and each row holds every transaction of
// its step so far: it read the server bounds (copyBoundsStatement) at its first stage, which its
// first statement set before its lock; it wrote at most copyBatchRows rows, or checked at most
// verifyBatchKeys keys; and it ended within copyTransactionBound of its lock (for the owed entry's,
// of its begin), so before the server would end it. One that its Go deadline rolled back ended so
// too, and is counted and logged: a span's check reads its holder's text from the first character
// to its own (substr), so a batch of the cap's spans in a long holder can pass the deadline, and its
// document is retried at half the cap. Each row also holds that its step committed and the copy
// went on. A plan's read-only transaction leaves the owner lock free: another connection takes it
// while the plan reads (duringCopyPlan). The holder's replacement counts the rows still held in the
// list through document_block_spans_held_in (EXPLAIN), beside the earlier version's rows outside
// it. The sub-batch row holds the first sub-batch past its Go deadline: it rolls back, the next tick
// retries at half the cap and copies keys the failed try did not, and the version finishes and its
// entry goes; and the statements a batch writes and reads its keys with reach each key's rows
// through an index (requireKeyedBatchPlans). The whole-document batch (copyStepCopy) has no row: a
// document over the cap never takes it, and TestACopyBatchHoldsNoReadOrWriteOfItsDocumentForASecond
// holds it to its bound.
func TestEveryCopyStepIsBoundedOnALargeDocument(t *testing.T) {
	// Not parallel: its document is the largest a copy test writes, and it holds each step's
	// transactions to the server's bounds, which the package's parallel tests would load.
	began := time.Now()
	ctx := context.Background()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "large-document")
	ids, texts := largeCopyVersion(largeCopyBlocks)
	legacyWrite(t, database, document.ID, 1, ids, texts)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, _ := copyService(t, database)
	c := &service.blockTextsCopy
	loop := &copyLoop{service: service}
	bounds := strings.Join([]string{milliseconds(copyTransactionBound), "200ms", "500ms", milliseconds(copyStatementBound)}, " ")
	lists := largeCopyBlocks / (largeListItems + 1)

	var txs []boundedTx
	var open *boundedTx
	var countPlan string
	// during is a row's own work at each stage of the copy's transactions, after the record.
	var during func(ctx context.Context, event copyEvent) error
	record := func(ctx context.Context, event copyEvent) error {
		if event.Artifact != document.ID {
			return nil
		}
		switch event.Stage {
		case copyStageLocked:
			open = &boundedTx{step: event.Step, locked: time.Now()}
			if err := event.Tx.QueryRow(ctx, `
				select concat_ws(' ', current_setting('transaction_timeout'), current_setting('idle_in_transaction_session_timeout'),
				                 current_setting('lock_timeout'), current_setting('statement_timeout'))
			`).Scan(&open.settings); err != nil {
				return err
			}
			if event.Step == copyStepReplace {
				plan, err := explainOf(ctx, event.Tx, copyHeldCountStatement, document.ID, event.Version, "list")
				if err != nil {
					return err
				}
				countPlan = plan
			}
		case copyStageMarked:
			open.marked = true
		case copyStageCommitted, copyStageRolledBack:
			ended := boundedTx{step: event.Step}
			if open != nil {
				ended = *open
			}
			ended.ended, ended.rows, ended.end, open = event.Stage, event.Rows, time.Now(), nil
			txs = append(txs, ended)
		}
		if during != nil {
			return during(ctx, event)
		}
		return nil
	}
	c.duringCopyBatch, c.duringVerifyRange, c.duringOwedEntry = record, record, record
	type planRead struct {
		step string
		err  error
	}
	var plans []planRead
	c.duringCopyPlan = func(ctx context.Context, event copyEvent) {
		if event.Artifact == document.ID {
			plans = append(plans, planRead{event.Step, takeOwnerLock(ctx, database, document.ID)})
		}
	}
	// requireStep fails t unless the copy committed a transaction of step, and each transaction of
	// step read the copy's bounds at its first stage, wrote or checked at most limit rows or keys,
	// and ended within copyTransactionBound of its lock; it logs what they did and answers the
	// committed ones.
	requireStep := func(t *testing.T, step string, limit int) []boundedTx {
		t.Helper()
		var ran, committed []boundedTx
		most, longest := 0, time.Duration(0)
		for _, tx := range txs {
			if tx.step != step {
				continue
			}
			ran = append(ran, tx)
			if tx.ended == copyStageCommitted {
				committed = append(committed, tx)
			}
			took := tx.end.Sub(tx.locked)
			most, longest = max(most, tx.rows), max(longest, took)
			switch {
			case tx.settings != bounds:
				t.Errorf("a %s transaction read the bounds %q at its first stage, want %q", step, tx.settings, bounds)
			case tx.rows > limit:
				t.Errorf("a %s transaction wrote or checked %d rows, over its limit of %d", step, tx.rows, limit)
			case took >= copyTransactionBound:
				t.Errorf("a %s transaction ended %s after its lock, at or past the transaction bound of %s", step, took, copyTransactionBound)
			}
		}
		if len(committed) == 0 {
			t.Fatalf("the copy committed no %s transaction of the %d it ran", step, len(ran))
		}
		held := make([]time.Duration, len(committed))
		for index, tx := range committed {
			held[index] = tx.end.Sub(tx.locked)
		}
		slices.Sort(held)
		t.Logf("%s: %d transactions, %d rolled back, at most %d rows or keys each; from its lock to its end the longest took %s, and of the committed the median %s and the longest %s",
			step, len(ran), len(ran)-len(committed), most, longest, held[len(held)/2], held[len(held)-1])
		return committed
	}
	// requirePlans fails t unless the copy made a plan of step, and another connection took the
	// owner lock while each read.
	requirePlans := func(t *testing.T, step string) {
		t.Helper()
		made := 0
		for _, plan := range plans {
			if plan.step != step {
				continue
			}
			made++
			if plan.err != nil {
				t.Errorf("a writer could not take the owner lock while the copy's plan of %s read: %v", step, plan.err)
			}
		}
		if made == 0 {
			t.Fatalf("the copy made no plan of %s", step)
		}
		t.Logf("%d plans of %s, each read with the owner lock free", made, step)
	}
	// untilWritten ticks until a transaction of step committed after the first mark of txs.
	untilWritten := func(t *testing.T, mark int, step string) {
		t.Helper()
		for range copyTicksBound {
			if slices.ContainsFunc(txs[mark:], func(tx boundedTx) bool { return tx.step == step && tx.ended == copyStageCommitted && tx.rows > 0 }) {
				return
			}
			loop.tick(t)
		}
		t.Fatalf("the copy committed no %s transaction in %d ticks: %s", step, copyTicksBound, copyState(t, database))
	}

	var failedKeys map[string]bool
	marked := fmt.Sprintf("l%05d.50", lists/2)
	rewritten := fmt.Sprintf("l%05d.10", lists/3)
	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"the sweep's owed entry", func(t *testing.T) {
			c.stopCopy = func(event copyEvent) bool { return event.Step == copyStepOwedEntry && event.Artifact == document.ID }
			loop.tick(t)
			c.stopCopy = nil
			if entries := requireStep(t, copyStepOwedEntry, 1); len(entries) != 1 || entries[0].rows != 1 {
				t.Errorf("the sweep's owed entries were %+v, want the one that gave the document its entry", entries)
			}
			if !owedOf(t, database, document.ID) {
				t.Error("the sweep gave the document no entry")
			}
		}},
		{"the plan of an oversized version", func(t *testing.T) {
			c.stopCopy = func(event copyEvent) bool { return event.Step == copyStepSubBatch && event.Stage == copyStagePlanned }
			loop.tick(t)
			c.stopCopy = nil
			requirePlans(t, copyStepSubBatch)
		}},
		{"a copy sub-batch", func(t *testing.T) {
			during = func(ctx context.Context, event copyEvent) error {
				if failedKeys != nil || event.Step != copyStepSubBatch || event.Stage != copyStageWritten {
					return nil
				}
				keys, err := spanBlocks(ctx, event.Tx, document.ID)
				if err != nil {
					return err
				}
				failedKeys = keys
				// The batch keeps its lock and its transaction busy past its Go deadline, as one
				// whose statements run long does, so the statement after this one fails on it.
				for ctx.Err() == nil {
					if _, err := event.Tx.Exec(context.WithoutCancel(ctx), `select 1`); err != nil {
						return err
					}
					time.Sleep(5 * time.Millisecond)
				}
				return nil
			}
			loop.tick(t)
			during = nil
			if len(failedKeys) == 0 {
				t.Fatal("no sub-batch of the document wrote before its deadline")
			}
			if halved := c.capOf(document.ID); halved != copyBatchRows/2 {
				t.Errorf("after the sub-batch past its deadline the cap is %d, want %d", halved, copyBatchRows/2)
			}
			if copied := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1`, document.ID); copied != 0 {
				t.Errorf("the sub-batch past its deadline left %d spans rows, want it rolled back", copied)
			}
			mark := len(txs)
			loop.tick(t)
			retried, err := spanBlocks(ctx, database.Pool, document.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(slices.Collect(maps.Keys(retried)), func(key string) bool { return !failedKeys[key] }) {
				t.Errorf("the retry at half the cap copied %d keys, none that the failed try of %d did not", len(retried), len(failedKeys))
			}
			for _, tx := range txs[mark:] {
				if tx.step == copyStepSubBatch && tx.rows > copyBatchRows/2 {
					t.Errorf("a sub-batch of the retry wrote %d rows, over half the cap, %d", tx.rows, copyBatchRows/2)
				}
			}
			loop.untilCopied(t, database, document.ID)
			requireStep(t, copyStepSubBatch, copyBatchRows)
			requireKeyedBatchPlans(t, database, document.ID, copyBatchRows)
		}},
		{"the copy's own check range", func(t *testing.T) {
			requireStep(t, copyStepCheck, verifyBatchKeys)
		}},
		{"a verification range", func(t *testing.T) {
			// The sweep ended, and so began the verification, in the tick that gave the document
			// its entry, so that verification skipped it while it was owed: it starts again now that
			// the document is copied, and checks it in full ranges.
			verifyAgain(t, database)
			mark := len(txs)
			for range copyTicksBound {
				if copyCount(t, database, `select count(*) from document_block_spans_copy where verifying or verified_at is null`) == 0 {
					break
				}
				loop.tick(t)
			}
			checked := 0
			for _, tx := range txs[mark:] {
				if tx.step == copyStepVerify {
					checked += tx.rows
				}
			}
			if checked != largeCopyBlocks {
				t.Errorf("the verification checked %d keys of the copied document, want its %d", checked, largeCopyBlocks)
			}
			requireStep(t, copyStepVerify, verifyBatchKeys)
		}},
		{"a verification range that finds a mismatched key and marks the document owed", func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `
				update document_block_spans set start = start + 1 where artifact_id = $1 and version = 1 and block_id = $2 and held_in is not null
			`, document.ID, marked); err != nil {
				t.Fatalf("move the span of %s: %v", marked, err)
			}
			verifyAgain(t, database)
			mark := len(txs)
			for range copyTicksBound {
				if owedOf(t, database, document.ID) {
					break
				}
				loop.tick(t)
			}
			var marking []boundedTx
			for _, tx := range txs[mark:] {
				if tx.marked {
					marking = append(marking, tx)
				}
			}
			if len(marking) != 1 || marking[0].ended != copyStageCommitted || marking[0].step != copyStepVerify {
				t.Errorf("the verification's transactions that marked the document were %+v, want one range that committed", marking)
			}
			requireStep(t, copyStepVerify, verifyBatchKeys)
		}},
		{"a repair batch", func(t *testing.T) {
			during = func(_ context.Context, event copyEvent) error {
				if event.Step == copyStepForm && event.Stage == copyStageCommitted {
					// Between the version's stored form and the fresh storage decision of it, an
					// earlier build rewrites a key, so the decision names the version in rehold.
					during = nil
					legacyWrite(t, database, document.ID, 1, []string{rewritten}, []string{"An item an earlier build rewrote."})
				}
				return nil
			}
			loop.untilCopied(t, database, document.ID)
			during = nil
			requireStep(t, copyStepRepair, copyBatchRows)
			requireSpan(t, database, document.ID, marked, 1, spanAs{heldIn: marked[:6], start: 49 * len("Item 01 of list 00001.\n"), length: len("Item 50 of list 00001.")})
			requireSpan(t, database, document.ID, rewritten, 1, spanAs{text: "An item an earlier build rewrote."})
		}},
		{"the fresh storage decision's naming of a version in rehold", func(t *testing.T) {
			requireStep(t, copyStepRehold, 0)
		}},
		{"a dependents batch", func(t *testing.T) {
			markdown, blocks := listOfItems(5000, numberedItem("entry %04d of a later version"))
			writeHandVersion(t, database, document.ID, 2, markdown, false, blocks...)
			legacyWrite(t, database, document.ID, 2, []string{"list"}, []string{"# A heading an earlier build added\n" + markdown})
			c.stopCopy = func(event copyEvent) bool { return event.Step == copyStepReplace && event.Artifact == document.ID }
			untilWritten(t, len(txs), copyStepReplace)
			c.stopCopy = nil
			detached := 0
			for _, tx := range requireStep(t, copyStepDetach, copyBatchRows) {
				detached += boolCount(tx.rows > 0)
			}
			if detached < 5000/copyBatchRows+1 {
				t.Errorf("the list's 5,000 items took their own text in %d transactions, want at least %d", detached, 5000/copyBatchRows+1)
			}
		}},
		{"the holder's replacement with its count of the rows still held in it", func(t *testing.T) {
			requireStep(t, copyStepReplace, 1)
			t.Logf("the replacement's count of the rows held in the list runs as:\n%s", countPlan)
			if !strings.Contains(countPlan, "document_block_spans_held_in") {
				t.Errorf("the replacement counts the rows held in the list without document_block_spans_held_in:\n%s", countPlan)
			}
			if earlier := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and version = 1`, document.ID); earlier != largeCopyBlocks {
				t.Errorf("the document holds %d earlier rows outside the list, want %d", earlier, largeCopyBlocks)
			}
			requireRehold(t, database, document.ID, 2, time.Time{})
		}},
		{"the plan of the stored form", func(t *testing.T) {
			loop.untilCopied(t, database, document.ID)
			requirePlans(t, copyStepForm)
		}},
		{"a stored-form batch", func(t *testing.T) {
			held := 0
			for _, tx := range requireStep(t, copyStepForm, copyBatchRows) {
				held += tx.rows
			}
			if held < 5000 {
				t.Errorf("the stored-form batches wrote %d rows, want the list's 5,000 items held again", held)
			}
			requireSpan(t, database, document.ID, "i0001", 2, spanAs{heldIn: "list", start: len([]rune("# A heading an earlier build added\n")), length: len("entry 0001 of a later version")})
		}},
		{"the delete of the owed entry", func(t *testing.T) {
			deleted := 0
			for _, tx := range requireStep(t, copyStepOwedDelete, 1) {
				deleted += tx.rows
			}
			if deleted < 3 || owedOf(t, database, document.ID) {
				t.Errorf("the copy deleted the document's entry %d times and left it owed %v, want it deleted after each of its three copies",
					deleted, owedOf(t, database, document.ID))
			}
			requireConsistent(t, database)
		}},
	}
	for _, row := range rows {
		if !t.Run(row.name, row.run) {
			return
		}
	}
	t.Logf("the copy of a document of %d blocks and its later version ran every step in %s", largeCopyBlocks, time.Since(began).Round(time.Second))
}

// copyTicksBound is the most ticks a test runs the copy for before it fails, naming what is left.
const copyTicksBound = 400

// copyService builds a document service on database, shut down when the test ends, whose lines go
// to the log it answers. When the test ends it logs the longest time any tick of its copy logged
// that a batch held a document's owner lock (lock_held_max_ms), which Task 9's handoff quotes.
func copyService(t *testing.T, database *store.Store) (*Service, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	service := newTestServiceOnTo(t, database, logger)
	testcleanup.Add(t, func() {
		longest := int64(-1)
		for _, match := range lockHeldMax.FindAllStringSubmatch(logs.String(), -1) {
			held, _ := strconv.ParseInt(match[1], 10, 64)
			longest = max(longest, held)
		}
		if longest >= 0 {
			t.Logf("block texts copy: the longest lock_held_max_ms this test's ticks logged is %d", longest)
		}
	})
	return service, logs
}

// lockHeldMax finds the lock_held_max_ms of a tick's line, dispatch: block texts copied.
var lockHeldMax = regexp.MustCompile(`msg="dispatch: block texts copied".* lock_held_max_ms=(\d+)`)

// copyLoop runs the copy's ticks as the block-index loop does, each from the cursors the one before
// it left. Where whole is set, each is the whole tick of the reconciliation (ReconcileBlockIndex),
// for a test whose documents only an earlier build wrote, which no other pass of that tick
// rewrites; else the copy arm's own tick (copyBlockTexts), which ReconcileBlockIndex runs last:
// the tick's re-index queue owes a document written through refs.IndexBlocks alone, as the
// fixture and a hand-made version are, a block index, which the next tick writes with no blocks,
// as for a document the server holds no stored state of.
type copyLoop struct {
	service *Service
	whole   bool
	cursors BlockIndexCursors
}

// tick runs one tick and answers what its copy of the old block texts did.
func (l *copyLoop) tick(t *testing.T) BlockTextsCopied {
	t.Helper()
	ctx := context.Background()
	if !l.whole {
		copied, next, err := l.service.copyBlockTexts(ctx, l.cursors.BlockTexts)
		if err != nil {
			t.Fatalf("the copy's tick: %v", err)
		}
		l.cursors.BlockTexts = next
		return copied
	}
	tick, err := l.service.ReconcileBlockIndex(ctx, l.cursors, liveAheadDocuments{})
	if err != nil {
		t.Fatalf("block index tick: %v", err)
	}
	l.cursors = tick.Cursor
	return tick.BlockTexts
}

// toTheEnd ticks until the copy owes nothing: no document is owed, and both sweeps have ended.
func (l *copyLoop) toTheEnd(t *testing.T, database *store.Store) {
	t.Helper()
	for range copyTicksBound {
		if l.tick(t); copyCount(t, database, `
			select count(*) from document_block_spans_owed
		`)+copyCount(t, database, `
			select count(*) from document_block_spans_copy where sweeping or verifying or copied_at is null or verified_at is null
		`) == 0 {
			return
		}
	}
	t.Fatalf("the copy did not reach its end in %d ticks: %s", copyTicksBound, copyState(t, database))
}

// untilCopied ticks until document is owed nothing.
func (l *copyLoop) untilCopied(t *testing.T, database *store.Store, document string) {
	t.Helper()
	for range copyTicksBound {
		if l.tick(t); !owedOf(t, database, document) {
			return
		}
	}
	t.Fatalf("the copy did not copy %s in %d ticks: %s", document, copyTicksBound, copyState(t, database))
}

// verifyToTheEnd runs the copy's verification sweep alone (copyTick.verify), as a tick runs it
// after its owed documents and its sweep, until it ends: so documents it marks owed stay owed
// until the test runs a tick.
func verifyToTheEnd(t *testing.T, service *Service, database *store.Store) {
	t.Helper()
	for range copyTicksBound {
		tick := &copyTick{s: service, c: &service.blockTextsCopy, budget: service.blockTextsCopy.limits.perTick()}
		if err := tick.verify(context.Background()); err != nil {
			t.Fatalf("the verification sweep: %v", err)
		}
		if copyCount(t, database, `select count(*) from document_block_spans_copy where verifying`) == 0 {
			return
		}
	}
	t.Fatalf("the verification sweep did not end in %d runs: %s", copyTicksBound, copyState(t, database))
}

// copyState says what the copy owes, for a failure.
func copyState(t *testing.T, database *store.Store) string {
	t.Helper()
	var owed, reheld int64
	var sweeping, verifying bool
	var copiedAt, verifiedAt *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_block_spans_owed), (select count(*) from document_block_spans_owed where rehold is not null),
		       c.sweeping, c.verifying, c.copied_at, c.verified_at
		from document_block_spans_copy c
	`).Scan(&owed, &reheld, &sweeping, &verifying, &copiedAt, &verifiedAt); err != nil {
		return fmt.Sprintf("(the copy's state does not read: %v)", err)
	}
	return fmt.Sprintf("%d documents owed, %d of them naming a version in rehold, sweeping %v, verifying %v, copied at %v, verified at %v",
		owed, reheld, sweeping, verifying, copiedAt, verifiedAt)
}

// ownTexts is the copy's hold under -block-texts-rule-off: every row its own text.
func ownTexts(ids []string, _ []*string) []refs.BlockSpan { return make([]refs.BlockSpan, len(ids)) }

// requireConsistent fails t for each row of document_block_spans that breaks the rule
// (refstest.RequireSpansConsistent).
func requireConsistent(t *testing.T, database *store.Store) {
	t.Helper()
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
}

// textKey is one key of the block-text history.
type textKey struct {
	artifact, block string
	version         int
}

// The history's rows in the old table, and as document_block_history reads them.
const (
	oldTextsQuery     = `select artifact_id::text, block_id, version, text from document_block_texts`
	historyTextsQuery = `select artifact_id::text, block_id, version, text from document_block_history`
)

// textsOf is the rows query reads, (artifact, block, version, text), by key.
func textsOf(t *testing.T, database *store.Store, query string, args ...any) map[textKey]*string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	defer rows.Close()
	texts := map[textKey]*string{}
	for rows.Next() {
		var key textKey
		var text *string
		if err := rows.Scan(&key.artifact, &key.block, &key.version, &text); err != nil {
			t.Fatalf("read the block texts: %v", err)
		}
		texts[key] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	return texts
}

// requireSameTexts fails t, naming what, for each key got and want do not hold alike.
func requireSameTexts(t *testing.T, what string, got, want map[textKey]*string) {
	t.Helper()
	var differ []string
	for _, key := range slices.SortedFunc(maps.Keys(want), compareTextKeys) {
		if text, found := got[key]; !found || quotedOf(text) != quotedOf(want[key]) {
			differ = append(differ, fmt.Sprintf("%s %s@v%d reads %s, want %s", key.artifact, key.block, key.version, quotedOf(text), quotedOf(want[key])))
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			differ = append(differ, fmt.Sprintf("%s %s@v%d is there, want no such key", key.artifact, key.block, key.version))
		}
	}
	if len(differ) > 0 {
		t.Errorf("%s: %d keys differ:\n%s", what, len(differ), strings.Join(differ[:min(len(differ), 10)], "\n"))
	}
}

func compareTextKeys(a, b textKey) int {
	if c := strings.Compare(a.artifact, b.artifact); c != 0 {
		return c
	}
	if c := strings.Compare(a.block, b.block); c != 0 {
		return c
	}
	return a.version - b.version
}

// quotedOf is text quoted, or "a deletion" for none.
func quotedOf(text *string) string {
	if text == nil {
		return "a deletion"
	}
	if len(*text) > 80 {
		return fmt.Sprintf("%q… (%d bytes)", (*text)[:80], len(*text))
	}
	return fmt.Sprintf("%q", *text)
}

// keyBlocks is the blocks of texts' keys.
func keyBlocks(texts map[textKey]*string) []string {
	blocks := make([]string, 0, len(texts))
	for key := range texts {
		blocks = append(blocks, key.block)
	}
	return blocks
}

// copyCount is query's one integer.
func copyCount(t *testing.T, database *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", strings.Join(strings.Fields(query), " "), err)
	}
	return count
}

// owedEntry is document's owed entry: whether it has one, its generation, and its rehold and
// rehold_since.
func owedEntry(t *testing.T, database *store.Store, document string) (bool, int64, *int, *time.Time) {
	t.Helper()
	var generation int64
	var rehold *int
	var since *time.Time
	err := database.Pool.QueryRow(context.Background(), `
		select generation, rehold, rehold_since from document_block_spans_owed where artifact_id = $1
	`, document).Scan(&generation, &rehold, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil, nil
	}
	if err != nil {
		t.Fatalf("read the owed entry of %s: %v", document, err)
	}
	return true, generation, rehold, since
}

// owedOf reports whether document has an owed entry.
func owedOf(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	found, _, _, _ := owedEntry(t, database, document)
	return found
}

// requireRehold fails t unless document's entry names version in rehold, since since where since
// is not zero.
func requireRehold(t *testing.T, database *store.Store, document string, version int, since time.Time) {
	t.Helper()
	found, _, rehold, reholdSince := owedEntry(t, database, document)
	switch {
	case !found || derefInt(rehold) != version:
		t.Fatalf("the entry of %s is found %v and names %v in rehold, want version %d", document, found, rehold, version)
	case !since.IsZero() && (reholdSince == nil || !reholdSince.Equal(since)):
		t.Errorf("the entry of %s names version %d since %v, want since %s", document, version, reholdSince, since)
	}
}

func derefInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// spanAs is how one row of document_block_spans stores its text: its own, or length characters of
// heldIn's text from start.
type spanAs struct {
	text          string
	heldIn        string
	start, length int
}

func (s spanAs) String() string {
	if s.heldIn == "" {
		return fmt.Sprintf("its own text %q", s.text)
	}
	return fmt.Sprintf("a span of %s at %d+%d", s.heldIn, s.start, s.length)
}

// readSpan is how document_block_spans stores block at version of document.
func readSpan(t *testing.T, database *store.Store, document, block string, version int) spanAs {
	t.Helper()
	var text *string
	var span spanAs
	if err := database.Pool.QueryRow(context.Background(), `
		select text, coalesce(held_in, ''), coalesce(start, 0), coalesce(length, 0) from document_block_spans
		where artifact_id = $1 and block_id = $2 and version = $3
	`, document, block, version).Scan(&text, &span.heldIn, &span.start, &span.length); err != nil {
		t.Fatalf("read %s@v%d of %s in document_block_spans: %v", block, version, document, err)
	}
	if text != nil {
		span.text = *text
	}
	return span
}

// requireSpan fails t unless document_block_spans stores block at version of document as want.
func requireSpan(t *testing.T, database *store.Store, document, block string, version int, want spanAs) {
	t.Helper()
	if got := readSpan(t, database, document, block, version); got != want {
		t.Errorf("%s@v%d is stored as %s, want %s", block, version, got, want)
	}
}

// requireReads fails t unless each block of want reads its text at version of document through
// document_block_history.
func requireReads(t *testing.T, database *store.Store, document string, version int, want map[string]string) {
	t.Helper()
	got := textsOf(t, database, `select artifact_id::text, block_id, version, text from document_block_history where artifact_id = $1 and version = $2`, document, version)
	for block, text := range want {
		if read := got[textKey{document, block, version}]; read == nil || *read != text {
			t.Errorf("%s@v%d reads %s, want %q", block, version, quotedOf(read), text)
		}
	}
}

// newCopyDocument creates an empty document of the block-text fixture's issue.
func newCopyDocument(t *testing.T, database *store.Store, slug string) *blocktexttest.Document {
	t.Helper()
	return blocktexttest.NewDocument(t, database, slug, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC))
}

// legacyWrite writes ids' texts at version of document as a build of an earlier release writes
// them: main's statement, run against document_block_texts directly, whose trigger owes the
// document a copy.
func legacyWrite(t *testing.T, database *store.Store, document string, version int, ids, texts []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), refstest.MainE4cb76f8BlockTextsUpsert, document, version, ids, texts); err != nil {
		t.Errorf("write %d block texts at version %d of %s as an earlier build writes them: %v", len(ids), version, document, err)
	}
}

// handBlock is one block of a hand-made version: its id and its offsets into the markdown.
type handBlock struct {
	id       string
	from, to int
}

// listOfItems is a list of items lines, each item's text (item gives it from its number) a block
// of its own, i0001 on, inside the list's block, list.
func listOfItems(items int, item func(int) string) (string, []handBlock) {
	var markdown strings.Builder
	blocks := []handBlock{{id: "list"}}
	for number := 1; number <= items; number++ {
		from := markdown.Len()
		markdown.WriteString(item(number))
		blocks = append(blocks, handBlock{fmt.Sprintf("i%04d", number), from, markdown.Len()})
		markdown.WriteString("\n")
	}
	blocks[0].to = markdown.Len()
	return markdown.String(), blocks
}

// numberedItem is an item's text, format with its number.
func numberedItem(format string) func(int) string {
	return func(number int) string { return fmt.Sprintf(format, number) }
}

// writeHandVersion indexes the hand-made version number of document through refs.IndexBlocks in a
// transaction of its own, as a pass of this build does: after recording the version, or, where
// reindex says so, after owing the document a re-index of its blocks at that version.
func writeHandVersion(t *testing.T, database *store.Store, document string, number int, markdown string, reindex bool, blocks ...handBlock) {
	t.Helper()
	ctx := context.Background()
	if reindex {
		if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1`, document); err != nil {
			t.Fatalf("owe %s a re-index of version %d: %v", document, number, err)
		}
	} else if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, document, number, markdown); err != nil {
		t.Fatalf("record version %d of %s: %v", number, document, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version %d of %s: %v", number, document, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := indexHandVersion(ctx, tx, document, number, markdown, blocks); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version %d of %s: %v", number, document, err)
	}
}

// indexHandVersion indexes the hand-made version number of document, markdown with blocks,
// through refs.IndexBlocks in tx, the writer of both tables, and appends what it stated under no
// event. It answers its error rather than failing a test, so a goroutine other than the test's can
// write a version too.
func indexHandVersion(ctx context.Context, tx pgx.Tx, document string, number int, markdown string, blocks []handBlock) error {
	rendered := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		rendered[index] = model.ArtifactBlock{ID: block.id, Type: "paragraph", From: block.from, To: block.to}
	}
	_, won, stated, err := refs.IndexBlocks(ctx, tx, document, number, time.Now(), markdown, rendered, nil, nil, text.Origins{})
	if err != nil {
		return fmt.Errorf("index version %d of %s: %w", number, document, err)
	}
	if !won {
		return fmt.Errorf("the index of version %d of %s lost the revision fence", number, document)
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		return fmt.Errorf("append what version %d of %s stated: %w", number, document, err)
	}
	return nil
}

// The contract migrations' files, which dispatch://INFRA-7288's pull request carries.
const (
	contractDrained       = "block_texts_contract_1_drained.sql"
	contractDrainedCensus = "block_texts_contract_1_drained.census.sql"
)

// contractFile is the contract migration file name of store's testdata.
func contractFile(t *testing.T, name string) string {
	t.Helper()
	contract, err := os.ReadFile(filepath.Join("..", "store", "testdata", name))
	if err != nil {
		t.Fatalf("read the contract migration %s: %v", name, err)
	}
	return string(contract)
}

// contractCensus is C1's census count on database: what the copy still owes the contract.
func contractCensus(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return copyCount(t, database, contractFile(t, contractDrainedCensus))
}

// applyContractFile runs the contract migration name on database in a transaction of its own, as
// a migration runs, and answers its error.
func applyContractFile(t *testing.T, database *store.Store, name string) error {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, contractFile(t, name)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// requireRefusedBy fails t unless err is Postgres refusing a write on constraint.
func requireRefusedBy(t *testing.T, err error, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
		t.Fatalf("the contract migration answered %v, want it refused by %s", err, constraint)
	}
}

// vacuumFull rewrites table on database whole, so its size holds no dead row.
func vacuumFull(t *testing.T, database *store.Store, table string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "vacuum full "+pgx.Identifier{table}.Sanitize()); err != nil {
		t.Fatalf("vacuum %s: %v", table, err)
	}
}

// verifyAgain starts the copy's verification sweep again from its start, as the end of the copy
// sweep starts it.
func verifyAgain(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update document_block_spans_copy set verifying = true, verified_at = null, verify_artifact = null, verify_block = null, verify_version = null
	`); err != nil {
		t.Fatalf("start the verification sweep again: %v", err)
	}
}

// copyLockBound is the longest a transaction of the copy may hold a write or a read of its
// document: no lock of the copy stops either for more than a second (spec v7's R2).
const copyLockBound = time.Second

// changedItem is the item of a list that a write during the copy changes (boundedCalls), to
// changedText, and readItem the item a read of the list reads at version 1.
const (
	changedItem = 7
	changedText = "item 0007, which a write changed while the copy held its document's lock"
	readItem    = 3
)

// itemID is the block id of item number of a list (listOfItems).
func itemID(number int) string { return fmt.Sprintf("i%04d", number) }

// testConn is a connection of database of the test's own, named name in pg_stat_activity, opened
// before the copy's signal so that a time from it holds no dial, and closed when the test ends.
func testConn(t *testing.T, database *store.Store, name string) *pgx.Conn {
	t.Helper()
	conn, err := database.Pool.Dedicated(context.Background(), name)
	if err != nil {
		t.Fatalf("open the connection %s: %v", name, err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

// timedAnswer is what a call from a connection of the test's own answered, and how long after the
// copy's signal it did.
type timedAnswer struct {
	err  error
	took time.Duration
}

// callFrom runs call on conn on a goroutine of its own, and answers on the channel it returns, once
// call has returned, its error and the time since from. The send is the goroutine's last step.
func callFrom(conn *pgx.Conn, from time.Time, call func(ctx context.Context, conn *pgx.Conn) error) <-chan timedAnswer {
	answered := make(chan timedAnswer, 1)
	go func() {
		err := call(context.Background(), conn)
		answered <- timedAnswer{err: err, took: time.Since(from)}
	}()
	return answered
}

// awaitAnswer is answered's answer, and fails t, naming what, where none comes within wait.
func awaitAnswer(t *testing.T, what string, answered <-chan timedAnswer, wait time.Duration) timedAnswer {
	t.Helper()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(wait):
		t.Fatalf("%s did not answer within %s", what, wait)
		return timedAnswer{}
	}
}

// requireWithinTheBound fails t, naming what, unless answer is no error within copyLockBound of the
// copy's signal, and logs the time it took.
func requireWithinTheBound(t *testing.T, what string, answer timedAnswer) {
	t.Helper()
	t.Logf("%s answered %s after the copy's signal", what, answer.took)
	if answer.err != nil {
		t.Errorf("%s: %v", what, answer.err)
	}
	if answer.took > copyLockBound {
		t.Errorf("%s answered %s after the copy's signal, past the bound of %s", what, answer.took, copyLockBound)
	}
}

// boundedCalls is the write and the read a test runs, from connections of its own, at a signal of
// the copy while a transaction of the copy holds document's owner lock: this build's write of
// version 2 of the document, a list of items items (listOfItems) whose changedItem it changes to
// changedText, its new history row then read back in both tables; and a read of readItem's text at
// version 1 (refs.BlockTextAt). Each is timed from the signal.
type boundedCalls struct {
	document            string
	markdown            string
	blocks              []handBlock
	writeConn, readConn *pgx.Conn
	wrote               <-chan timedAnswer
	read                *timedAnswer
}

func newBoundedCalls(t *testing.T, database *store.Store, document string, items int) *boundedCalls {
	t.Helper()
	markdown, blocks := listOfItems(items, func(number int) string {
		if number == changedItem {
			return changedText
		}
		return fmt.Sprintf("item %04d", number)
	})
	return &boundedCalls{document: document, markdown: markdown, blocks: blocks,
		writeConn: testConn(t, database, "copy-bound-write"), readConn: testConn(t, database, "copy-bound-read")}
}

// write writes version 2 on conn as a write of this build writes it (writeVersionAsThisBuild), and
// reads the changed item's new history row back from both tables.
func (c *boundedCalls) write(ctx context.Context, conn *pgx.Conn) error {
	if err := writeVersionAsThisBuild(ctx, conn, c.document, 2, c.markdown, c.blocks); err != nil {
		return err
	}
	return inBothTables(ctx, conn, c.document, itemID(changedItem), 2, changedText)
}

// startWrite starts the write, timed from from.
func (c *boundedCalls) startWrite(from time.Time) { c.wrote = callFrom(c.writeConn, from, c.write) }

// signal starts the write and the read, at its first call only, and waits for the write's backend
// to queue behind holder, the copy's transaction (storetest.WaitForQueuedBehind, which polls
// through holder's connection), and for the read to answer while holder still holds the lock. It
// runs in the copy's hook, on the test's goroutine.
func (c *boundedCalls) signal(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if c.wrote != nil {
		return
	}
	from := time.Now()
	c.startWrite(from)
	reading := callFrom(c.readConn, from, func(ctx context.Context, conn *pgx.Conn) error {
		read, err := refs.BlockTextAt(ctx, conn, c.document, itemID(readItem), 1)
		if err != nil {
			return err
		}
		if want := fmt.Sprintf("item %04d", readItem); read.Text == nil || *read.Text != want {
			return fmt.Errorf("%s@v1 reads %s, want %q", itemID(readItem), quotedOf(read.Text), want)
		}
		return nil
	})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, c.writeConn.PgConn().PID(), c.wrote); early {
		t.Fatalf("the write answered %v %s after the copy's signal without waiting behind the copy's transaction", answer.err, answer.took)
	}
	read := awaitAnswer(t, "the read while the copy held the lock", reading, copyLockBound)
	c.read = &read
}

// requireWithinTheBound fails t unless the read answered, and the write committed and read its new
// history row back from both tables, each within copyLockBound of the signal.
func (c *boundedCalls) requireWithinTheBound(t *testing.T) {
	t.Helper()
	if c.read == nil {
		t.Fatal("no transaction of the copy signalled")
	}
	requireWithinTheBound(t, "the read of a block text", *c.read)
	c.requireWriteWithinTheBound(t)
}

// requireWriteWithinTheBound fails t unless the write committed and read its new history row back
// from both tables within copyLockBound of the signal.
func (c *boundedCalls) requireWriteWithinTheBound(t *testing.T) {
	t.Helper()
	if c.wrote == nil {
		t.Fatal("the write never started: no transaction of the copy signalled")
	}
	const what = "this build's write of the next version, its new history row read back in both tables"
	requireWithinTheBound(t, what, awaitAnswer(t, what, c.wrote, 10*time.Second))
}

// writeVersionAsThisBuild writes version number of document, markdown with blocks, on conn as a
// write of this build writes a document's next version, in one transaction: the document owner's
// lock first (lockArtifactOwner), which a route takes before its reads and the document service's
// write takes again, then the version and its block index in the same request
// (indexHandVersion), then the commit. It answers its error rather than failing a test, so a
// goroutine other than the test's runs it, and it has rolled back by the time it answers one.
func writeVersionAsThisBuild(ctx context.Context, conn *pgx.Conn, document string, number int, markdown string, blocks []handBlock) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin version %d of %s: %w", number, document, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := lockArtifactOwner(ctx, tx, document); err != nil {
		return fmt.Errorf("take the owner lock of %s: %w", document, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, document, number, markdown); err != nil {
		return fmt.Errorf("record version %d of %s: %w", number, document, err)
	}
	if err := indexHandVersion(ctx, tx, document, number, markdown, blocks); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// inBothTables answers an error unless document_block_texts and document_block_spans each hold
// block at version of document as want, the spans read through the contract view's text
// expression (spansReadText).
func inBothTables(ctx context.Context, q refs.Queryer, document, block string, version int, want string) error {
	var old, spans *string
	if err := q.QueryRow(ctx, `
		select (select text from document_block_texts where artifact_id = $1 and block_id = $2 and version = $3),
		       (select `+spansReadText+` from document_block_spans s where s.artifact_id = $1 and s.block_id = $2 and s.version = $3)
	`, document, block, version).Scan(&old, &spans); err != nil {
		return fmt.Errorf("read %s@v%d of %s back from both tables: %w", block, version, document, err)
	}
	if old == nil || *old != want || spans == nil || *spans != want {
		return fmt.Errorf("%s@v%d of %s reads %s in document_block_texts and %s in document_block_spans, want %q in both",
			block, version, document, quotedOf(old), quotedOf(spans), want)
	}
	return nil
}

// pausedWrite is a write a test runs from a connection of its own while a transaction of the copy
// pauses in its hook (pauseFor): its name, its connection and the write, and once the pause has
// begun, its answer, timed from the pause's start, and whether it waited behind the paused
// transaction (watchBlocked).
type pausedWrite struct {
	name     string
	conn     *pgx.Conn
	write    func(ctx context.Context, conn *pgx.Conn) error
	answered <-chan timedAnswer
	queued   <-chan error
}

// pauseFor pauses the transaction of the copy whose hook was handed event, for pause from now, and
// runs each of writes meanwhile, each timed from the pause's start. It sends no statement on the
// copy's connection, so the transaction is idle in it, as a batch whose process stalls between two
// statements is.
func pauseFor(database *store.Store, event copyEvent, pause time.Duration, writes ...*pausedWrite) {
	from := time.Now()
	holder := event.Tx.Conn().PgConn().PID()
	for _, write := range writes {
		write.answered = callFrom(write.conn, from, write.write)
		write.queued = watchBlocked(database, write.conn.PgConn().PID(), holder, pause)
	}
	time.Sleep(pause - time.Since(from))
}

// require fails t unless the write waited behind the paused transaction and committed within
// copyLockBound of the pause's start.
func (w *pausedWrite) require(t *testing.T) {
	t.Helper()
	if w.answered == nil {
		t.Fatalf("%s never ran: no transaction of the copy paused", w.name)
	}
	requireWithinTheBound(t, w.name, awaitAnswer(t, w.name, w.answered, 10*time.Second))
	if err := <-w.queued; err != nil {
		t.Errorf("%s did not wait behind the paused transaction: %v", w.name, err)
	}
}

// watchBlocked reads through database's pool, every 5 ms for at most within, whether backend
// waiter waits behind backend holder (pg_blocking_pids), and answers nil on the channel it returns
// once it does, or why the watch ended. It reads through the pool and never through the holder's
// connection, so a holder paused between two statements stays idle in its transaction, and it
// fails no test, so it runs off the test's goroutine.
func watchBlocked(database *store.Store, waiter, holder uint32, within time.Duration) <-chan error {
	seen := make(chan error, 1)
	go func() {
		ctx := context.Background()
		end := time.Now().Add(within)
		for {
			var blocked bool
			if err := database.Pool.QueryRow(ctx, `select $2::integer = any(pg_blocking_pids($1::integer))`,
				int32(waiter), int32(holder)).Scan(&blocked); err != nil {
				seen <- fmt.Errorf("read whether backend %d waits behind backend %d: %w", waiter, holder, err)
				return
			}
			if blocked {
				seen <- nil
				return
			}
			if time.Now().After(end) {
				seen <- fmt.Errorf("backend %d did not wait behind backend %d within %s", waiter, holder, within)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return seen
}

// copyBoundSettings are the settings copyBoundsStatement sets, each local to its transaction.
var copyBoundSettings = []string{"idle_in_transaction_session_timeout", "lock_timeout", "statement_timeout", "transaction_timeout"}

// requirePoolDefaults fails t, naming after, unless each idle connection of database's pool reads
// each of copyBoundSettings, in a transaction of its own, as the session's default
// (pg_settings.reset_val, what the server gives a session of the pool's configuration), and
// answers the backends it read on.
func requirePoolDefaults(t *testing.T, database *store.Store, after string) []uint32 {
	t.Helper()
	ctx := context.Background()
	conns := database.Pool.AcquireAllIdle(ctx)
	defer func() {
		for _, conn := range conns {
			conn.Release()
		}
	}()
	if len(conns) == 0 {
		t.Fatalf("after %s the pool holds no idle connection to read the settings on", after)
	}
	pids := make([]uint32, 0, len(conns))
	for _, conn := range conns {
		pid := conn.Conn().PgConn().PID()
		pids = append(pids, pid)
		settings, err := func() ([][3]string, error) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			rows, err := tx.Query(ctx, `select name, setting, reset_val from pg_settings where name = any($1) order by name`, copyBoundSettings)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) ([3]string, error) {
				var setting [3]string
				err := row.Scan(&setting[0], &setting[1], &setting[2])
				return setting, err
			})
		}()
		if err != nil {
			t.Fatalf("after %s, read the settings on backend %d: %v", after, pid, err)
		}
		if len(settings) != len(copyBoundSettings) {
			t.Fatalf("after %s, backend %d reads %v, want each of %v", after, pid, settings, copyBoundSettings)
		}
		for _, setting := range settings {
			if setting[1] != setting[2] {
				t.Errorf("after %s, a transaction on backend %d reads %s = %s, want the session's default %s: a bound of the copy outlived its transaction",
					after, pid, setting[0], setting[1], setting[2])
			}
		}
	}
	t.Logf("after %s, the %d idle connections of the pool read %v at the session's defaults", after, len(conns), copyBoundSettings)
	return pids
}

// holdsIssueOwnerLock reports, read through database's pool, whether backend pid holds the owner
// lock of issue (store.IssueOwner), by the two keys store takes it with (store.OwnerLockNamespace,
// store.Owner.LockKey), as api's files_test.go reads an owner lock out of pg_locks.
func holdsIssueOwnerLock(t *testing.T, database *store.Store, pid uint32, issue string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select from pg_locks l where l.pid = $3 and l.granted and l.locktype = 'advisory' and l.objsubid = 2
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.classid = ($2::bigint & 4294967295)::oid
			  and l.objid = (hashtext($1)::bigint & 4294967295)::oid
		)
	`, store.IssueOwner(issue).LockKey(), int64(store.OwnerLockNamespace), int32(pid)).Scan(&held); err != nil {
		t.Fatalf("read whether backend %d holds the owner lock of %s: %v", pid, issue, err)
	}
	return held
}

// takeOwnerLock takes document's owner lock (lockArtifactOwner) on a connection of database's
// pool, in a transaction of its own whose lock_timeout is 200 ms, as a writer of the document
// takes it, and answers why it could not.
func takeOwnerLock(ctx context.Context, database *store.Store, document string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a writer's lock: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		return fmt.Errorf("bound the writer's lock: %w", err)
	}
	_, _, err = lockArtifactOwner(ctx, tx, document)
	return err
}

// explainOf is the plan Postgres gives statement with args in tx (EXPLAIN), a line a node.
func explainOf(ctx context.Context, tx pgx.Tx, statement string, args ...any) (string, error) {
	rows, err := tx.Query(ctx, "explain "+statement, args...)
	if err != nil {
		return "", fmt.Errorf("explain %s: %w", strings.Join(strings.Fields(statement), " "), err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return strings.Join(lines, "\n"), err
}

// spanBlocks is the block ids of document's rows in document_block_spans, as q reads them.
func spanBlocks(ctx context.Context, q refs.Queryer, document string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `select block_id from document_block_spans where artifact_id = $1`, document)
	if err != nil {
		return nil, fmt.Errorf("read the spans rows of %s: %w", document, err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the spans rows of %s: %w", document, err)
	}
	held := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		held[block] = true
	}
	return held, nil
}

// boolCount is 1 for true and 0 for false.
func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

// requireKeyedBatchPlans fails t unless the statements a batch of the copy writes and reads its
// keys with (copyOwnStatement, copySpanStatement, copyReadBackStatement), for keys items of
// TestEveryCopyStepIsBoundedOnALargeDocument's first lists, read no table whole (a Seq Scan) and
// join no table's rows by a hash or a merge, which reads every row of the document that the
// join's index condition names: each statement reaches its keys' rows by a nested loop through an
// index, so its work is its keys and not the document. Before the copy's statements reached each
// key's rows behind an offset 0, the span statement hashed every row of the document that holds
// others, and the own statement merged every row held in one, in each batch. It reads each plan
// (EXPLAIN) in a transaction of its own that it rolls back.
func requireKeyedBatchPlans(t *testing.T, database *store.Store, document string, keys int) {
	t.Helper()
	ctx := context.Background()
	var ids, holders []string
	var versions, starts, lengths []int
	for list := 1; len(ids) < keys; list++ {
		for item := 1; item <= largeListItems && len(ids) < keys; item++ {
			ids, holders = append(ids, fmt.Sprintf("l%05d.%02d", list, item)), append(holders, fmt.Sprintf("l%05d", list))
			versions = append(versions, 1)
			starts, lengths = append(starts, (item-1)*len("Item 01 of list 00001.\n")), append(lengths, len("Item 01 of list 00001."))
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the batch statements' plans: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []struct {
		name string
		sql  string
		args []any
	}{
		{"copyOwnStatement", copyOwnStatement, []any{document, ids, versions}},
		{"copySpanStatement", copySpanStatement, []any{document, ids, versions, holders, starts, lengths}},
		{"copyReadBackStatement", copyReadBackStatement, []any{document, ids, versions}},
	} {
		plan, err := explainOf(ctx, tx, statement.sql, statement.args...)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(plan, "Seq Scan") || strings.Contains(plan, "Hash") || strings.Contains(plan, "Merge") {
			t.Errorf("%s over %d keys reads a table whole or joins by a hash or a merge, work that grows with the document:\n%s", statement.name, keys, plan)
		}
	}
}
