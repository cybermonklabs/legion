package docs

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var blockTextsRuleOff = flag.Bool("block-texts-rule-off", false,
	"store every block text as its own text, in the writer and in the copy, which TestTheBlockTextRuleHoldsTheStatedBytesPerItem must then fail")

var oversizedFixedDeadline = flag.Bool("oversized-fixed-deadline", false,
	"give a large key's transaction the fixed copyBatchDeadline as its Go deadline, which TestAnOversizedTextIsCopiedInATransactionOfItsOwnForACopyLongerThanTheBatchsGoDeadline must then fail")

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
	oracle, oracleFixture := openHistory(t)
	subject, subjectFixture := openHistory(t)
	for _, side := range []struct {
		database *store.Store
		fixture  *blocktexttest.Fixture
	}{{oracle, oracleFixture}, {subject, subjectFixture}} {
		database := side.database
		refstest.AsMainLeavesThem(t, database.Pool)
		design := side.fixture.Documents[0]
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
// its entry for later ticks, which copy the newer text. Then the census owes nothing, and the
// history after the contract migrations is the old table's, the rewritten texts included.
func TestTheCopyCopiesAgainWhatAnEarlierBuildWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, fixture := openHistoryWithoutReplays(t)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, _ := historyCopyService(t, database)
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
		if live := copyCount(t, database, `
			select count(*) from server_processes p
			where exists (select from server_process_block_spans b where b.instance = p.instance)
		`); live != 0 {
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
		defer func() { service.blockTextsCopy.limits.batchRows = historyBatch }()
		rewrote := false
		service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
			if !rewrote && event.Artifact == over.ID && event.Step == copyStepSubBatch && event.Stage == copyStageCommitted {
				legacyWrite(t, database, over.ID, 1, []string{"c0001"}, []string{newer})
				rewrote = true
			}
			return nil
		}
		defer func() { service.blockTextsCopy.duringCopyBatch = nil }()
		for range copyTicksBound {
			if loop.tick(t); rewrote {
				break
			}
		}
		if !rewrote {
			t.Fatalf("no sub-batch committed before the legacy write in %d ticks: %s", copyTicksBound, copyState(t, database))
		}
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
	database, fixture := openHistoryWithoutReplays(t)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, logs := historyCopyService(t, database)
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
	requireRefusedBy(t, refstest.ApplyContractFile(t, database.Pool, contractDrained), "document_block_spans_owed_drained")

	service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
		return event.Artifact == second.ID || event.Step == copyStepOwedDelete && event.Artifact == first.ID && event.Rows == 1
	}
	for range copyTicksBound {
		loop.cursors.BlockTexts = ""
		if loop.tick(t); !owedOf(t, database, first.ID) {
			break
		}
	}
	service.blockTextsCopy.stopCopy = nil
	if owedOf(t, database, first.ID) || !owedOf(t, database, second.ID) {
		t.Fatalf("after the copy of %s, %s is owed %v and %s %v, want only the second", first.Slug, first.Slug,
			owedOf(t, database, first.ID), second.Slug, owedOf(t, database, second.ID))
	}
	requireRefusedBy(t, refstest.ApplyContractFile(t, database.Pool, contractDrained), "document_block_spans_owed_drained")
	loop.untilCopied(t, database, second.ID)
	requireConsistent(t, database)
	refstest.ApplyContract(t, database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
}

// A spans write made wrong on purpose fails the batch's read-back: the batch rolls back, the copy
// row's mismatches rises, the document stays owed, the log line names the block and the version,
// and the census counts the owed document. Later ticks, with nothing made wrong, copy it.
func TestACopyThatReadsBackAnotherTextStops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "read-back")
	legacyWrite(t, database, document.ID, 1, []string{"child", "holder"}, []string{"beta", "alpha beta gamma"})
	service, logs := copyService(t, database)
	var before map[textKey]*string
	service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
		if event.Step != copyStepCopy && event.Step != copyStepSubBatch {
			return nil
		}
		switch event.Stage {
		case copyStageLocked:
			before = textsOf(t, database, spansQuery)
		case copyStageWritten:
			_, err := event.Tx.Exec(ctx, `update document_block_spans set start = start + 1 where artifact_id = $1 and held_in is not null`, document.ID)
			return err
		}
		return nil
	}
	loop := &copyLoop{service: service, whole: true}
	var copied BlockTextsCopied
	for range copyTicksBound {
		if copied = loop.tick(t); copied.Mismatches > 0 {
			break
		}
	}
	service.blockTextsCopy.duringCopyBatch = nil
	if copied.Mismatches != 1 || copied.Documents != 0 {
		t.Errorf("the tick copied %d documents and found %d mismatches, want none copied and 1 mismatch", copied.Documents, copied.Mismatches)
	}
	requireSameTexts(t, "the spans after the batch that read back another text rolled back",
		textsOf(t, database, spansQuery), before)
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
	database, _ := openHistoryWithoutReplays(t)
	refstest.ApplyContract(t, database.Pool)
	spans := textsOf(t, database, spansQuery)
	service, logs := copyService(t, database)
	copied := (&copyLoop{service: service, whole: true}).tick(t)
	if copied != (BlockTextsCopied{Absent: true}) {
		t.Errorf("the copy's tick after the contract migrations did %+v, want nothing", copied)
	}
	requireSameTexts(t, "document_block_spans after the tick", textsOf(t, database, spansQuery), spans)
	if lines := linesHolding(logs.String(), "block texts"); lines != "" {
		t.Errorf("the copy logged after the contract migrations:\n%s", lines)
	}
	if lines := linesHolding(logs.String(), "level=ERROR"); lines != "" {
		t.Errorf("the tick logged an error:\n%s", lines)
	}
}

// On a server below PostgreSQL 17, which lacks the transaction_timeout that every transaction of
// the copy sets first, a tick copies nothing. With the copy's read of server_version_num answering
// 160000 (serverVersion), each of two ticks does nothing and logs one line, which names the
// server's version, the missing transaction_timeout, and that the copy and C1 wait for PostgreSQL
// 17 or later, and no other line of the copy; no hook of a transaction or a plan of the copy fires,
// and the owed entry, the spans and the copy row are as they were. Given the server's own version
// again, the next ticks copy the document.
func TestTheCopyCopiesNothingOnAServerBelowPostgreSQL17(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "below-17")
	legacyWrite(t, database, document.ID, 1, []string{"child", "holder"}, []string{"beta", "alpha beta gamma"})
	spans, copyRow := textsOf(t, database, spansQuery), copyState(t, database)
	found, generation, rehold, _ := owedEntry(t, database, document.ID)
	if !found {
		t.Fatal("main's statement left the document owed nothing, so this test proves nothing")
	}
	service, logs := copyService(t, database)
	c := &service.blockTextsCopy
	var fired []string
	record := func(_ context.Context, event copyEvent) error {
		fired = append(fired, event.Step+" "+event.Stage)
		return nil
	}
	c.duringCopyBatch, c.duringVerifyRange, c.duringOversizedCopy, c.duringOwedEntry = record, record, record, record
	c.duringCopyPlan = func(ctx context.Context, event copyEvent) { _ = record(ctx, event) }
	c.stopCopy = func(event copyEvent) bool {
		_ = record(context.Background(), event)
		return false
	}
	read := 0
	c.serverVersion = func(version int) int {
		read = version
		return 160000
	}
	loop := &copyLoop{service: service}
	for tick := 1; tick <= 2; tick++ {
		if copied := loop.tick(t); copied != (BlockTextsCopied{}) || loop.cursors.BlockTexts != "" {
			t.Errorf("tick %d on a server below PostgreSQL 17 did %+v and left the owed documents' cursor at %q, want nothing done and the cursor where it was",
				tick, copied, loop.cursors.BlockTexts)
		}
	}
	if read == 0 {
		t.Error("the ticks handed serverVersion no server_version_num: the copy did not read the server's version")
	}
	lines := linesHolding(logs.String(), "block texts")
	if count := strings.Count(lines, "\n"); count != 2 {
		t.Errorf("the two ticks logged %d lines of the copy, want one each:\n%s", count, lines)
	}
	for line := range strings.Lines(lines) {
		for _, want := range []string{"level=WARN", "server_version_num=160000", "transaction_timeout", "C1", "PostgreSQL 17 or later"} {
			if !strings.Contains(line, want) {
				t.Errorf("the copy's line on a server below PostgreSQL 17 does not say %q:\n%s", want, line)
			}
		}
	}
	if len(fired) != 0 {
		t.Errorf("the ticks on a server below PostgreSQL 17 ran transactions or plans of the copy, whose hooks saw %v", fired)
	}
	if after, generationAfter, reholdAfter, _ := owedEntry(t, database, document.ID); !after || generationAfter != generation || derefInt(reholdAfter) != derefInt(rehold) {
		t.Errorf("after the ticks the owed entry is found %v with generation %d and rehold %v, want it as it was: generation %d, rehold %v",
			after, generationAfter, reholdAfter, generation, rehold)
	}
	requireSameTexts(t, "document_block_spans after the ticks", textsOf(t, database, spansQuery), spans)
	if state := copyState(t, database); state != copyRow {
		t.Errorf("after the ticks the copy reads %s, want it as it was: %s", state, copyRow)
	}

	c.serverVersion, c.duringCopyBatch, c.duringVerifyRange, c.duringOversizedCopy, c.duringOwedEntry, c.duringCopyPlan, c.stopCopy =
		nil, nil, nil, nil, nil, nil, nil
	loop.untilCopied(t, database, document.ID)
	requireConsistent(t, database)
}

// A tick of the reconciliation that an arm before the windows, the retirement and the copy ends
// with an error hands back each of their cursors as it was given, so the next tick goes on past
// the owner or the owed document each had reached rather than from the first one again. The
// items' arm fails here, its queue's table taken out of the way.
func TestATickThatAnEarlierArmEndsKeepsTheLaterArmsCursors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, _ := copyService(t, database)
	if _, err := database.Pool.Exec(ctx, `alter table block_grammar_owed rename to block_grammar_owed_away`); err != nil {
		t.Fatalf("take block_grammar_owed out of the way: %v", err)
	}
	const cursor = "00000000-0000-0000-0000-0000000000c0"
	given := BlockIndexCursors{
		BlockTexts: cursor,
		Windows:    map[string]string{"document": cursor},
		Retire:     map[string]string{"document": cursor},
	}
	tick, err := service.ReconcileBlockIndex(ctx, given, liveAheadDocuments{})
	if err == nil {
		t.Fatal("the tick with block_grammar_owed gone answered no error, so this test proves nothing")
	}
	if tick.Cursor.BlockTexts != cursor {
		t.Errorf("the tick the items' arm ended (%v) handed back the copy's cursor %q, want the %q it was given",
			err, tick.Cursor.BlockTexts, cursor)
	}
	if !maps.Equal(tick.Cursor.Windows, given.Windows) || !maps.Equal(tick.Cursor.Retire, given.Retire) {
		t.Errorf("the tick the items' arm ended (%v) handed back the windows' cursors %v and the retirement's %v, want the %v and %v it was given",
			err, tick.Cursor.Windows, tick.Cursor.Retire, given.Windows, given.Retire)
	}
}

// A tick whose rows run out at a batch of a planned version ends there, as one whose rows run out
// at a locked batch does: it copies no document after that one, and it leaves the owed documents'
// cursor where it started, so the next tick starts at that document rather than past it, which
// would leave it owed until the list of owed documents next comes round. Each tick has at most
// 100 rows here, the owed documents fill a list (copyListBatch), and the first holds a version of
// 30 rows and one of 150, planned in sub-batches of at most 100.
func TestATickThatRunsOutOfRowsInAPlannedBatchEndsThere(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := make([]string, copyListBatch+1)
	for index := range documents {
		documents[index] = newCopyDocument(t, database, fmt.Sprintf("owed-%02d", index)).ID
	}
	slices.Sort(documents)
	first := documents[0]
	rows := func(count int, format string) (ids, texts []string) {
		for number := range count {
			ids, texts = append(ids, fmt.Sprintf("b%03d", number)), append(texts, fmt.Sprintf(format, number))
		}
		return ids, texts
	}
	ids, texts := rows(30, "the first version's row %03d")
	legacyWrite(t, database, first, 1, ids, texts)
	ids, texts = rows(150, "the second version's row %03d")
	legacyWrite(t, database, first, 2, ids, texts)
	for _, document := range documents[1:] {
		legacyWrite(t, database, document, 1, []string{"b000"}, []string{"a row of its own"})
	}
	service, _ := copyService(t, database)
	service.blockTextsCopy.limits.batchRows = 100
	service.blockTextsCopy.limits.rowsPerTick = 100
	c := &service.blockTextsCopy
	planned := false
	c.stopCopy = func(event copyEvent) bool {
		planned = planned || event.Artifact == first && event.Step == copyStepSubBatch && event.Stage == copyStagePlanned
		return false
	}
	reached := false
	for range copyTicksBound {
		planned = false
		cap := c.capOf(first)
		copied, next, err := service.copyBlockTexts(context.Background(), "")
		if err != nil {
			t.Fatalf("the copy's tick: %v", err)
		}
		if copied.Rows > 100 {
			t.Fatalf("the tick copied %d rows, over its budget of 100", copied.Rows)
		}
		if copied.RolledBack == 0 {
			want := 30 + 70/cap*cap
			if !planned || copied.Rows != want || !copied.Full || next != "" || !owedOf(t, database, first) {
				t.Fatalf("the planned-batch boundary copied %d rows, full %v, planned %v, cursor %q and first owed %v, want %d rows at cap %d, full and planned, cursor at the start and %s still owed",
					copied.Rows, copied.Full, planned, next, owedOf(t, database, first), want, cap, first)
			}
			if spans := copyCount(t, database, `select count(*) from document_block_spans where artifact_id <> $1`, first); spans != 0 {
				t.Errorf("the tick copied %d rows of the documents after %s, whose next batch did not fit the tick's rows, want none", spans, first)
			}
			reached = true
			break
		}
		if _, err := database.Pool.Exec(context.Background(), `
			with cleared as (delete from document_block_spans)
			insert into document_block_spans_owed (artifact_id)
			select unnest($1::uuid[]) on conflict (artifact_id) do nothing
		`, documents); err != nil {
			t.Fatalf("restore the owed documents after a missed batch: %v", err)
		}
	}
	if !reached {
		t.Fatalf("no tick reached the planned-batch row-budget boundary in %d ticks: %s", copyTicksBound, copyState(t, database))
	}
}

// A dump of the subject taken while its copy is half done restores into a new database, on which
// C1 fails on document_block_spans_copy_done and C2 does not run. The copy then runs to its end on
// the restore, C1 and C2 commit, and every text reads as the source's old table holds it, a block
// whose only past text was not yet copied at the dump among them. The copy on the source stops
// once it deletes an owed entry and leaves nothing owed, so that C1 fails on
// document_block_spans_copy_done and not on document_block_spans_owed_drained. The test holds the
// sweep at its first document: its hook refuses the owed entry of every other document, so the
// sweep ends each tick there with its cursor unmoved, and each tick copies the first document
// again until its entry goes. A batch that misses its deadline leaves that document owed, and
// without the hold the sweep would copy every other document before nothing was owed, so the dump
// would hold no text the copy had not copied.
func TestARestoreFromBeforeTheCopyEndsKeepsEveryText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, _ := openHistoryWithoutReplays(t)
	refstest.AsMainLeavesThem(t, source.Pool)
	want := textsOf(t, source, oldTextsQuery)
	service, _ := historyCopyService(t, source)
	held := ""
	service.blockTextsCopy.duringOwedEntry = func(_ context.Context, event copyEvent) error {
		switch {
		case event.Step != copyStepOwedEntry:
		case held == "":
			held = event.Artifact
		case event.Stage == copyStageLocked && event.Artifact != held:
			return fmt.Errorf("the test holds the sweep at its first document, %s", held)
		}
		return nil
	}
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
	requireRefusedBy(t, refstest.ApplyContractFile(t, restored.Pool, contractDrained), "document_block_spans_copy_done")
	var present bool
	if err := restored.Pool.QueryRow(ctx, `select to_regclass('public.document_block_texts') is not null`).Scan(&present); err != nil || !present {
		t.Fatalf("document_block_texts is gone from the restore after C1 failed (%v)", err)
	}
	again, _ := historyCopyService(t, restored)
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
// the generation, so the tick ends with the entry still there; a later tick copies the new row
// and checks the document again in ranges, the last of which commits and leaves the entry, which
// goes only once the guarded delete commits. Each range is verifyBatchKeys keys until one passes
// its deadline, and at most that after. A range over its deadline is retried at half the keys, and
// the document still finishes. On a loaded machine a batch or a range can pass its deadline on its
// own, and the copy then retries it at half its cap, so each row ticks until it reaches the state
// it reads, rather than requiring it of a given tick.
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
		missed := false
		var once sync.Once
		service.blockTextsCopy.duringVerifyRange = func(_ context.Context, event copyEvent) error {
			switch {
			case event.Step != copyStepCheck:
			case event.Stage == copyStageRolledBack:
				missed = true
			case event.Stage == copyStageCommitted:
				ranges = append(ranges, event.Rows)
				entryAfterRange = append(entryAfterRange, owedOf(t, database, document.ID))
				once.Do(func() { legacyWrite(t, database, document.ID, 1, []string{"k00001"}, []string{newer}) })
			}
			return nil
		}
		rangesKept := func() bool {
			if !missed {
				return slices.Equal(ranges, []int{verifyBatchKeys, verifyBatchKeys, verifyBatchKeys})
			}
			return len(ranges) > 0 && slices.Max(ranges) <= verifyBatchKeys
		}
		loop := &copyLoop{service: service, whole: true}
		for range copyTicksBound {
			if loop.tick(t); len(ranges) > 0 {
				break
			}
		}
		if len(ranges) == 0 {
			t.Fatalf("no range of the document's check committed in %d ticks: %s", copyTicksBound, copyState(t, database))
		}
		if !owedOf(t, database, document.ID) {
			t.Fatal("the tick deleted the entry of a document an earlier build wrote during its check")
		}
		if !rangesKept() {
			t.Errorf("the tick of the write checked the document in ranges of %v keys, want three of %d, or each of at most %[2]d once a range missed its deadline (missed %v)", ranges, verifyBatchKeys, missed)
		}
		var copied BlockTextsCopied
		for range copyTicksBound {
			ranges, entryAfterRange = nil, nil
			if copied = loop.tick(t); !owedOf(t, database, document.ID) {
				break
			}
		}
		if owed := owedOf(t, database, document.ID); copied.Documents != 1 || owed {
			t.Fatalf("the last tick after the write's copied %d documents and left the entry %v, want it copied and gone: %s", copied.Documents, owed, copyState(t, database))
		}
		if !rangesKept() {
			t.Errorf("the tick that copied the document checked ranges of %v keys, want three of %d, or each of at most %[2]d once a range missed its deadline (missed %v)", ranges, verifyBatchKeys, missed)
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
		missed := false
		service.blockTextsCopy.duringVerifyRange = func(_ context.Context, event copyEvent) error {
			switch {
			case event.Step != copyStepCheck:
			case event.Stage == copyStageCommitted:
				ranges = append(ranges, event.Rows)
			case event.Stage == copyStageRolledBack:
				missed = true
			}
			return nil
		}
		service.blockTextsCopy.limits.rangeDeadline = time.Nanosecond
		loop := &copyLoop{service: service, whole: true}
		for range copyTicksBound {
			if loop.tick(t); missed || !owedOf(t, database, document.ID) {
				break
			}
		}
		if missed && !owedOf(t, database, document.ID) {
			t.Fatal("a tick whose check passed its deadline deleted the document's entry")
		}
		service.blockTextsCopy.limits.rangeDeadline = 0
		loop.untilCopied(t, database, document.ID)
		checked := 0
		for _, keys := range ranges {
			checked += keys
		}
		if checked < 3*verifyBatchKeys || slices.Max(ranges) > verifyBatchKeys/2 {
			t.Errorf("after the missed deadline the document was checked in ranges of %v keys, want each of at most %d, and %d in all at least", ranges, verifyBatchKeys/2, 3*verifyBatchKeys)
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
	pending := 0
	service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
		if event.Artifact != document.ID || event.Step != copyStepRepair {
			return nil
		}
		switch event.Stage {
		case copyStageLocked:
			pending = 0
		case copyStageWritten:
			var rehold *int
			if err := event.Tx.QueryRow(ctx, `select rehold from document_block_spans_owed where artifact_id = $1`, document.ID).Scan(&rehold); err != nil {
				return err
			}
			pending = derefInt(rehold)
		case copyStageCommitted:
			named = append(named, pending)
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
	for range copyTicksBound {
		if loop.tick(t); len(batches) > 0 {
			break
		}
	}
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

// The copy plans the repair of a version main's statement rewrote, and a write of this build that
// commits during the plan's own read, which its REPEATABLE READ snapshot does not see, changes the
// version again before the repair's first locked batch: in one row main's statement rewrote a
// holder, whose dependent the repair detaches first, and in the other a dependent, which it stores
// as its own text. Each time that first batch finds the generation raised and writes nothing, the
// tick counts and logs no mismatch, logs no failure and leaves the document owed as this build's
// write left it, and the next tick plans again and gives the version its stored form.
func TestAStalePlanOfARepairIsNotApplied(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		step     string
		rewrite  [2]string
		markdown string
		blocks   []handBlock
		want     map[string]spanAs
	}{
		{"a rewritten holder", copyStepDetach, [2]string{"A", "alpha beta, rewritten"},
			"alpha beta, rewritten twice", []handBlock{{"A", 0, 27}, {"beta", 6, 10}},
			map[string]spanAs{"A": {text: "alpha beta, rewritten twice"}, "beta": {heldIn: "A", start: 6, length: 4}}},
		{"a rewritten dependent", copyStepRepair, [2]string{"beta", "beta, rewritten"},
			"alpha beta\n\nbeta, rewritten twice", []handBlock{{"A", 0, 10}, {"beta", 12, 33}},
			map[string]spanAs{"A": {text: "alpha beta"}, "beta": {text: "beta, rewritten twice"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document := newCopyDocument(t, database, "stale-repair")
			writeHandVersion(t, database, document.ID, 1, "alpha beta", false, handBlock{"A", 0, 10}, handBlock{"beta", 6, 10})
			requireSpan(t, database, document.ID, "beta", 1, spanAs{heldIn: "A", start: 6, length: 4})
			legacyWrite(t, database, document.ID, 1, []string{c.rewrite[0]}, []string{c.rewrite[1]})
			service, logs := copyService(t, database)
			rewrote := false
			service.blockTextsCopy.duringCopyPlan = func(_ context.Context, event copyEvent) {
				if !rewrote && event.Artifact == document.ID && event.Step == copyStepForm && event.Stage == copyStageRowsRead {
					writeHandVersion(t, database, document.ID, 1, c.markdown, true, c.blocks...)
					rewrote = true
				}
			}
			var repairBatches []copyEvent
			service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
				switch event.Step {
				case copyStepDetach, copyStepReplace, copyStepRepair:
					if event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack {
						repairBatches = append(repairBatches, event)
					}
				}
				return nil
			}
			requireStored := func(when string) {
				t.Helper()
				for block, want := range c.want {
					if got := readSpan(t, database, document.ID, block, 1); got != want {
						t.Errorf("%s, %s@v1 is stored as %s, want %s", when, block, got, want)
					}
				}
			}
			loop := &copyLoop{service: service}
			var copied BlockTextsCopied
			reached := false
			for range copyTicksBound {
				repairBatches = nil
				mark := len(logs.String())
				copied = loop.tick(t)
				failed := linesHolding(logs.String()[mark:], "left a document owed")
				requireOnlyMissedDeadlines(t, "a stale-plan attempt", failed)
				if rewrote && len(repairBatches) > 0 && failed == "" {
					reached = true
					break
				}
				if rewrote {
					writeHandVersion(t, database, document.ID, 1, "alpha beta", true, handBlock{"A", 0, 10}, handBlock{"beta", 6, 10})
					legacyWrite(t, database, document.ID, 1, []string{c.rewrite[0]}, []string{c.rewrite[1]})
					rewrote = false
				}
			}
			if !reached {
				t.Fatalf("no repair batch tested the stale generation in %d ticks: %s", copyTicksBound, copyState(t, database))
			}
			if len(repairBatches) == 0 || repairBatches[0].Step != c.step || repairBatches[0].Stage != copyStageRolledBack || repairBatches[0].Rows != 0 {
				t.Fatalf("the repair's batches of the stale plan ended %+v, want the first, its %s, rolled back having written nothing", repairBatches, c.step)
			}
			if counted := copyCount(t, database, `select mismatches from document_block_spans_copy`); copied.Mismatches != 0 || counted != 0 {
				t.Errorf("the tick counted %d mismatches and the copy row %d, want none", copied.Mismatches, counted)
			}
			if lines := linesHolding(logs.String(), "read back another text"); lines != "" {
				t.Errorf("the stale plan logged a mismatch:\n%s", lines)
			}
			if !owedOf(t, database, document.ID) {
				t.Fatal("the tick of the stale plan left the document owed nothing")
			}
			requireStored("after the tick of the stale plan")
			loop.untilCopied(t, database, document.ID)
			requireStored("once the copy is done")
			requireConsistent(t, database)
			want := textsOf(t, database, oldTextsQuery)
			refstest.ApplyContract(t, database.Pool)
			requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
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
	service, logs := copyService(t, database)
	service.blockTextsCopy.limits.batchRows = 50
	rewrote := false
	service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
		if !rewrote && event.Step == copyStepSubBatch && event.Stage == copyStagePlanned {
			edited, editedBlocks := listOfItems(120, func(item int) string {
				if item == 7 {
					return "item 0007, edited"
				}
				return fmt.Sprintf("item %04d", item)
			})
			writeHandVersion(t, database, document.ID, 1, edited, true, editedBlocks...)
			rewrote = true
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
	reached := false
	for range copyTicksBound {
		subBatches = nil
		mark := len(logs.String())
		loop.tick(t)
		failed := linesHolding(logs.String()[mark:], "left a document owed")
		requireOnlyMissedDeadlines(t, "a stale-plan attempt", failed)
		if rewrote && len(subBatches) > 0 && failed == "" {
			reached = true
			break
		}
		if rewrote {
			writeHandVersion(t, database, document.ID, 1, markdown, true, blocks...)
			refstest.AsMainLeavesThem(t, database.Pool)
			rewrote = false
		}
	}
	if !reached {
		t.Fatalf("no sub-batch tested the unmarked document's stale generation in %d ticks: %s", copyTicksBound, copyState(t, database))
	}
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
	service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
		if event.Step != copyStepSubBatch {
			return nil
		}
		if event.Stage == copyStageWritten && event.Held > 0 {
			var holder string
			var holders int
			if err := event.Tx.QueryRow(ctx, `
				select held_in, (
					select count(*) from document_block_spans
					where artifact_id = $1 and version = 1 and block_id in ('a-other', 'b-holder')
					  and text is not null and held_in is null and xmin <> pg_current_xact_id()::xid
				) from document_block_spans where artifact_id = $1 and version = 1 and block_id = 'beta'
			`, document.ID).Scan(&holder, &holders); err != nil {
				return err
			}
			if holder != "b-holder" {
				t.Errorf("the sub-batch held beta in %q, want b-holder, whose text contains it", holder)
			}
			if holders != 2 {
				t.Errorf("beta's sub-batch found %d whole texts committed before it, want both holders", holders)
			}
		}
		if event.Stage == copyStageCommitted {
			subBatches = append(subBatches, [2]int{event.Rows, event.Held})
		}
		return nil
	}
	(&copyLoop{service: service, whole: true}).untilCopied(t, database, document.ID)
	rows, held := 0, 0
	for _, batch := range subBatches {
		if batch[0] > 2 || batch[1] > batch[0] {
			t.Errorf("the version's sub-batch wrote %v rows and spans, want at most 2 rows", batch)
		}
		rows, held = rows+batch[0], held+batch[1]
	}
	if rows != 3 || held != 1 || len(subBatches) < 2 {
		t.Errorf("the version was copied in sub-batches of %v rows and spans, want the two holders and then beta, in at least two bounded batches", subBatches)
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
		for range copyTicksBound {
			loop.tick(t)
			if _, _, rehold, _ := owedEntry(t, database, document.ID); derefInt(rehold) == 1 {
				break
			}
		}
		requireRehold(t, database, document.ID, 1, start)
		requireSameTexts(t, "version B's rows while version A is named", versionB(), before)
	})
	t.Run("hour 23: version A has its stored form and version B is named", func(t *testing.T) {
		now = start.Add(23 * time.Hour)
		stopAt(func(event copyEvent) bool { return event.Step == copyStepRepair && event.Version == 2 })
		for range copyTicksBound {
			loop.tick(t)
			if _, _, rehold, _ := owedEntry(t, database, document.ID); derefInt(rehold) == 2 {
				break
			}
		}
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
	type repairBatch struct {
		step     string
		replaced bool
	}
	watch := func(t *testing.T, database *store.Store, service *Service, document string, items, cap int) *[]repairBatch {
		var batches []repairBatch
		replaced := false
		service.blockTextsCopy.duringCopyBatch = func(ctx context.Context, event copyEvent) error {
			if event.Artifact != document {
				return nil
			}
			if event.Stage == copyStageWritten && event.Rows > 0 {
				if err := event.Tx.QueryRow(ctx, `
					select exists (select from document_block_spans where artifact_id = $1
					  and version = 1 and block_id = 'list' and xmin = pg_current_xact_id()::xid)
				`, document).Scan(&replaced); err != nil {
					return err
				}
				if replaced {
					var held int
					if err := event.Tx.QueryRow(ctx, copyHeldCountStatement, document, 1, "list").Scan(&held); err != nil {
						return err
					}
					if held != 0 {
						t.Errorf("the list's replacement still held %d dependents, want none", held)
					}
				}
			}
			if event.Stage == copyStageCommitted && event.Rows > 0 {
				batches = append(batches, repairBatch{event.Step, replaced})
				if event.Rows > cap {
					t.Errorf("a %s batch wrote %d rows, over the cap of %d", event.Step, event.Rows, cap)
				}
			}
			if event.Stage == copyStageLocked || event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack {
				replaced = false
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
	requireOrder := func(t *testing.T, batches []repairBatch, detaches int) {
		steps := make([]string, len(batches))
		for index, batch := range batches {
			steps[index] = batch.step
		}
		replaced := slices.IndexFunc(batches, func(batch repairBatch) bool { return batch.replaced })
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
		rewritten := heading + markdown
		legacyWrite(t, database, document, 1, []string{"list"}, []string{rewritten})
		service, _ := copyService(t, database)
		service.blockTextsCopy.limits.batchRows = 100
		service.blockTextsCopy.stopCopy = func(event copyEvent) bool {
			return event.Step == copyStepForm && event.Stage == copyStagePlanned
		}
		loop := &copyLoop{service: service}
		for range copyTicksBound {
			if loop.tick(t); copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and block_id = 'list' and text = $2`, document, rewritten) == 1 {
				break
			}
		}
		requireSpan(t, database, document, "list", 1, spanAs{text: rewritten})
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
		heldInOld := func() int64 {
			return copyCount(t, database, `
				select count(*) from document_block_spans s join document_block_spans h
				  on h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version
				where s.artifact_id = $1 and s.held_in = 'list' and h.text is distinct from $2
			`, document, rewritten)
		}
		before := heldInOld()
		progressed := 0
		for tick := 1; owedOf(t, database, document) && tick <= copyTicksBound; tick++ {
			loop.tick(t)
			after := heldInOld()
			if after > before {
				t.Fatalf("tick %d left %d items held in the list's old text, %d before it: want never more", tick, after, before)
			}
			if detached := before - after; detached > 100 {
				t.Fatalf("tick %d detached %d items from the list's old text, over its budget of 100", tick, detached)
			} else if detached > 0 {
				progressed++
				if progressed <= 2 && owedOf(t, database, document) {
					requireRehold(t, database, document, 1, time.Time{})
				}
			}
			before = after
		}
		if owedOf(t, database, document) || before != 0 {
			t.Fatalf("the repair did not finish in %d ticks: %d items still held in the list's old text; %s", copyTicksBound, before, copyState(t, database))
		}
		if progressed < 3 {
			t.Fatalf("the repair detached items in %d ticks, want at least 3", progressed)
		}
		requireSpan(t, database, document, "list", 1, spanAs{text: rewritten})
		finish(t, database)
	})
	t.Run("a write within the second", func(t *testing.T) {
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

// This build writes a version of a list of four groups of ten items, the list's text holding each
// group's and each item's, so HoldTexts holds every group and every item in the list, and main's
// statement then rewrites the list. The repair detaches the list's 44 dependents, whose old texts
// together are about twice the list's, under a byte cap of the rewritten list's bytes, so the
// holder is within it. Each detach batch writes at most the byte cap's bytes of text, read in its
// own transaction from the rows it wrote (their xmin is its id); the batches together write every
// dependent's old text, in at least two batches; and the version reaches its stored form.
func TestARepairDetachesDependentsOverTheByteCapInBatchesWithinIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "nested-list")
	const heading = "# A heading an earlier build added\n"
	var markdown strings.Builder
	blocks := []handBlock{{id: "list"}}
	for group := 1; group <= 4; group++ {
		from := markdown.Len()
		for item := 1; item <= 10; item++ {
			start := markdown.Len()
			fmt.Fprintf(&markdown, "item %d.%02d of a nested list", group, item)
			blocks = append(blocks, handBlock{fmt.Sprintf("i%d.%02d", group, item), start, markdown.Len()})
			markdown.WriteString("\n")
		}
		blocks = append(blocks, handBlock{fmt.Sprintf("g%d", group), from, markdown.Len() - 1})
	}
	blocks[0].to = markdown.Len()
	writeHandVersion(t, database, document.ID, 1, markdown.String(), false, blocks...)
	if held := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and held_in = 'list'`, document.ID); held != 44 {
		t.Fatalf("this build stored %d groups and items held in the list, want 44", held)
	}
	rewritten := heading + markdown.String()
	legacyWrite(t, database, document.ID, 1, []string{"list"}, []string{rewritten})
	byteCap := int64(len(rewritten))
	dependents := int64(0)
	for _, block := range blocks[1:] {
		dependents += int64(block.to - block.from)
	}
	if dependents <= byteCap {
		t.Fatalf("the dependents' old texts are %d bytes, within the byte cap of %d", dependents, byteCap)
	}
	service, _ := copyService(t, database)
	service.blockTextsCopy.limits.byteCap = byteCap
	var detaches []int64
	var pending int64
	measure := func(ctx context.Context, event copyEvent) error {
		if event.Artifact != document.ID || event.Step != copyStepDetach {
			return nil
		}
		switch event.Stage {
		case copyStageLocked:
			pending = 0
			return nil
		case copyStageCommitted:
			detaches = append(detaches, pending)
			return nil
		case copyStageWritten:
		default:
			return nil
		}
		var bytes int64
		if err := event.Tx.QueryRow(ctx, `
			select coalesce(sum(octet_length(text)), 0)::bigint from document_block_spans
			where artifact_id = $1 and xmin = pg_current_xact_id()::xid
		`, document.ID).Scan(&bytes); err != nil {
			return err
		}
		if bytes > byteCap {
			t.Errorf("a detach batch wrote %d rows and %d bytes of text, over the byte cap of %d", event.Rows, bytes, byteCap)
		}
		pending = bytes
		return nil
	}
	service.blockTextsCopy.duringCopyBatch, service.blockTextsCopy.duringOversizedCopy = measure, measure
	(&copyLoop{service: service}).untilCopied(t, database, document.ID)
	written := int64(0)
	for _, bytes := range detaches {
		written += bytes
	}
	if len(detaches) < 2 || written != dependents {
		t.Errorf("the detach batches wrote %v bytes of text, want at least two batches that together write the dependents' %d", detaches, dependents)
	}
	at := len([]rune(heading))
	for _, block := range []handBlock{blocks[1], blocks[11]} {
		requireSpan(t, database, document.ID, block.id, 1, spanAs{heldIn: "list", start: at + block.from, length: block.to - block.from})
	}
	requireConsistent(t, database)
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
		requireRefusedBy(t, refstest.ApplyContractFile(t, database.Pool, contractDrained), "document_block_spans_owed_drained")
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
// a document under that bound does. The copy's transaction then ends: it commits, or, where the
// wait took it past its deadline, as it can on a loaded machine, it rolls back and halves the
// document's cap, of a batch's rows or of a range's keys, for the next ticks. On such a machine a
// transaction can also pass its deadline before the stage the row signals at, and roll back
// unsignalled; the copy then retries it at half the cap, a document past the cap in sub-batches,
// so the row ticks until a transaction of the copy has signalled. A third row, a copy batch past
// its deadline first, takes that branch on every machine: its hook holds the document's first
// copy batch idle, once it holds the lock and before it writes, until the server has ended the
// batch's session at the idle bound, within its Go deadline (pastTheIdleBound), and the copy
// rolls the batch back and halves the document's cap itself. The row requires the batch rolled back, the
// cap that batch held when it took the lock halved right after the tick that rolled it back, and
// the signal at a sub-batch of the retry, the document's rows being past the halved cap. The copy
// then runs to its end with the write's version in the document.
func TestACopyBatchHoldsNoReadOrWriteOfItsDocumentForASecond(t *testing.T) {
	// Not parallel: it times a write and a read against the copy's lock, which the package's parallel tests would load.
	for _, row := range []struct {
		name      string
		steps     []string
		stage     string
		capOf     func(c *blockTextsCopy, document string) int
		full      int
		missFirst bool
	}{
		{"a copy batch", []string{copyStepCopy, copyStepSubBatch}, copyStageWritten, (*blockTextsCopy).capOf, copyBatchRows, false},
		{"a verification range", []string{copyStepVerify}, copyStageLocked, (*blockTextsCopy).keysOf, verifyBatchKeys, false},
		{"a copy batch past its deadline first", []string{copyStepCopy, copyStepSubBatch}, copyStageWritten, (*blockTextsCopy).capOf, copyBatchRows, true},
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
			verify := row.steps[0] == copyStepVerify
			if verify {
				loop.toTheEnd(t, database)
				verifyAgain(t, database)
			}
			calls := newBoundedCalls(t, database, document.ID, items)
			ended, signalled := "", ""
			paused, first := false, ""
			firstCap := 0
			hook := func(ctx context.Context, event copyEvent) error {
				switch {
				case event.Artifact != document.ID || !slices.Contains(row.steps, event.Step):
				case row.missFirst && !paused && event.Stage == copyStageLocked:
					firstCap = row.capOf(&service.blockTextsCopy, document.ID)
					paused = true
					return pastTheIdleBound(ctx, t, database, event.Tx)
				case paused && first == "" && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
					first = event.Stage
				case event.Stage == row.stage:
					if calls.wrote == nil {
						signalled = event.Step
					}
					calls.signal(t, event.Tx)
				case calls.wrote != nil && ended == "" && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
					ended = event.Stage
				}
				return nil
			}
			if verify {
				service.blockTextsCopy.duringVerifyRange = hook
			} else {
				service.blockTextsCopy.duringCopyBatch = hook
			}
			if row.missFirst {
				var copied BlockTextsCopied
				for range copyTicksBound {
					if copied = loop.tick(t); first != "" {
						break
					}
				}
				halved := row.capOf(&service.blockTextsCopy, document.ID)
				t.Logf("the first copy batch, held idle past the idle bound once it held the lock, ended %q; its tick rolled back %d of the copy's transactions and left the document's cap at %d",
					first, copied.RolledBack, halved)
				if first != copyStageRolledBack {
					t.Fatalf("the first copy batch, held idle past the idle bound once it held the lock, ended %q, want it rolled back", first)
				}
				if halved != max(1, firstCap/2) {
					t.Errorf("right after the tick of the rolled-back paused batch the document's cap is %d, want its cap of %d halved", halved, firstCap)
				}
			}
			for range copyTicksBound {
				if loop.tick(t); calls.wrote != nil {
					break
				}
			}
			t.Logf("a transaction of the copy signalled at its %q step", signalled)
			if row.missFirst && signalled != copyStepSubBatch {
				t.Errorf("after the rolled-back first batch the copy signalled at its %q step, want a %s at the halved cap", signalled, copyStepSubBatch)
			}
			capped := row.capOf(&service.blockTextsCopy, document.ID)
			calls.requireWithinTheBound(t)
			if ended != copyStageCommitted && (ended != copyStageRolledBack || capped >= row.full) {
				t.Errorf("the %s the write waited behind ended %q with the document's cap at %d, want it committed, or rolled back with the cap of %d halved", row.name, ended, capped, row.full)
			}
			service.blockTextsCopy.duringCopyBatch, service.blockTextsCopy.duringVerifyRange = nil, nil
			loop.toTheEnd(t, database)
			requireConsistent(t, database)
		})
	}
}

func pastTheIdleBound(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error {
	t.Helper()
	untilSessionEnded(t, database, tx.Conn().PgConn().PID())
	if ctx.Err() != nil {
		return fmt.Errorf("the batch's Go deadline passed before the server ended its session at the idle bound of %s", copyIdleBound)
	}
	return nil
}

// A copy batch that pauses from a test hook (duringCopyBatch), once it holds the document's owner
// lock, holds no write of the document for a second: its bounds end it. Paused between two
// statements past the idle bound and past its Go deadline, its session, idle in its transaction,
// is ended at the idle_in_transaction_session_timeout its first statement set
// (copyBoundsStatement), which the hook waits for before it waits for that deadline; paused 2 s
// inside one statement (pg_sleep) on a context the Go deadline does not end, the statement is
// cancelled at statement_timeout and the batch rolls back; paused so inside one statement on the
// batch's own context, its Go deadline ends the statement, and pgx cancels it on the server and
// closes the connection; paused across its Go deadline between two statements, for less than the
// idle bound, it holds the lock until the statement after the pause fails on that deadline and
// the batch rolls back; and paused between two statements past the idle bound but within its Go
// deadline, as Go work between two statements under the lock can take, its session is ended at the
// idle bound, and the statement after the pause fails on the ended session, which the copy counts
// as a missed bound though no deadline of its own has passed, whether the client reads the
// server's error (25P03) or, its socket closed first, as a reset can reach it first, finds the
// connection lost. Each time this build's write of the document's next version, from another
// connection, waits behind the batch and commits within a second of the moment the batch took the
// lock, its new history row read back in both tables; the batch's work is lost, the document's
// batch cap halves for the next ticks, the document stays owed, and the next tick copies it. After
// the ended batch, and after the next tick's committed one, every idle connection of the pool
// reads each of the four settings as the session's default, in a transaction of its own: the
// committed batch's connection among them, and the ended batch's where its session outlived it.
func TestACopyBatchThatPausesBetweenStatementsReleasesItsLockWithinTheBound(t *testing.T) {
	// Not parallel: it times a write against the copy's bounds, which the package's parallel tests would load.
	const pause = 2 * time.Second
	for _, row := range []struct {
		name    string
		pause   func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error
		ended   func(err error) bool
		endedBy string
		session bool
	}{
		{"a pause between two statements", func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error {
			untilSessionEnded(t, database, tx.Conn().PgConn().PID())
			testwait.Receive(t, "the paused batch's Go deadline", ctx.Done())
			return nil
		}, func(err error) bool { return err == nil }, "no error: the server ends the session while the hook waits, and the hook waits on past the batch's Go deadline", true},
		{"a pause inside one statement", func(ctx context.Context, _ *testing.T, _ *store.Store, tx pgx.Tx) error {
			_, err := tx.Exec(context.WithoutCancel(ctx), `select pg_sleep($1)`, pause.Seconds())
			return err
		}, func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr.Code == "57014"
		}, "the server's statement_timeout (57014)", false},
		{"a pause inside one statement past the batch's Go deadline", func(ctx context.Context, _ *testing.T, _ *store.Store, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_sleep($1)`, pause.Seconds())
			return err
		}, pgconn.Timeout, "the batch's Go deadline", true},
		{"a pause between two statements across the batch's Go deadline, shorter than the idle bound", func(ctx context.Context, t *testing.T, _ *store.Store, tx pgx.Tx) error {
			deadline, _ := ctx.Deadline()
			var busy error
			testwait.Until(t, "the batch's Go deadline to come within 30 ms, a statement on its connection at each read", func() (time.Duration, bool) {
				left := time.Until(deadline)
				if left <= 30*time.Millisecond {
					return left, true
				}
				_, busy = tx.Exec(context.WithoutCancel(ctx), `select 1`)
				return left, busy != nil
			})
			if busy != nil {
				return busy
			}
			testwait.Receive(t, "the batch's Go deadline", ctx.Done())
			return nil
		}, func(err error) bool { return err == nil }, "no error: the statement after the pause fails on the Go deadline", false},
		{"a pause between two statements past the idle bound, within the batch's Go deadline", func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error {
			return pastTheIdleBound(ctx, t, database, tx)
		}, func(err error) bool { return err == nil }, "no error: the server ends the session at the idle bound while the hook waits, within the batch's Go deadline", true},
		{"a pause between two statements past the idle bound, the server's error never read", func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error {
			if err := pastTheIdleBound(ctx, t, database, tx); err != nil {
				return err
			}
			return tx.Conn().PgConn().Conn().Close()
		}, func(err error) bool { return err == nil }, "no error: the hook closes the batch's socket once the server has ended its session", true},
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
			capBefore := 0
			service.blockTextsCopy.duringCopyBatch = func(batchCtx context.Context, event copyEvent) error {
				switch {
				case event.Artifact != document.ID:
				case batch == 0 && event.Stage == copyStageLocked:
					capBefore = service.blockTextsCopy.capOf(document.ID)
					batch = event.Tx.Conn().PgConn().PID()
					calls.startWrite(time.Now())
					queued = watchBlocked(database, calls.writeConn.PgConn().PID(), batch)
					paused = row.pause(batchCtx, t, database, event.Tx)
					return paused
				case batch != 0 && ended == "" && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
					ended = event.Stage
				}
				return nil
			}
			loop := &copyLoop{service: service}
			var copied BlockTextsCopied
			for range copyTicksBound {
				if copied = loop.tick(t); batch != 0 {
					break
				}
			}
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
			if halved := service.blockTextsCopy.capOf(document.ID); halved != max(1, capBefore/2) {
				t.Errorf("after the ended batch the document's batches take %d rows, want its cap of %d halved", halved, capBefore)
			}
			if row.session {
				if slices.Contains(requirePoolDefaults(t, database, "the ended batch", 0), batch) {
					t.Errorf("the ended batch's connection, backend %d, whose session the server ended, is among the pool's idle connections", batch)
				}
			} else {
				requirePoolDefaults(t, database, "the ended batch", batch)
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
			requirePoolDefaults(t, database, "a committed batch", committed)
			requireConsistent(t, database)
		})
	}
}

// The transactions of the copy that write a document's owed entry hold no write of the document
// for a second. Through a hook, each pauses after its write of the entry, before its commit, until
// the server has ended its session (pauseFor): the sweep's transaction that gives a document its
// entry, after its insert; a
// verification range that found a key the spans read otherwise, after it marked the document owed;
// and the transaction that deletes the entry once the copy has checked the document, after its
// delete. From another connection, main's statement writes an old row of the document meanwhile,
// as a build of an earlier release writes it, and its trigger upserts the same entry; beside the
// delete, this build also writes the document's next version, which waits on the owner lock the
// delete holds. Each write waits behind the paused transaction and commits within a second of the
// pause's start, since the server ends the paused transaction at the
// idle_in_transaction_session_timeout its first statement set. Later ticks give the
// document its entry again, check the range again, or copy the new row and delete the entry
// again.
func TestTheSweepsOwedEntryHoldsNoWriteForASecond(t *testing.T) {
	// Not parallel: it times writes against copyLockBound's one second, which the package's parallel tests load past that bound under the race detector, and its rows run one at a time.
	ids, texts := []string{"a", "b", "c"}, []string{"alpha one", "beta two", "gamma three"}
	const rewritten = "gamma three, which an earlier build rewrote while the copy paused"
	earlierBuildsWrite := func(t *testing.T, database *store.Store, document, key, text string) *pausedWrite {
		return &pausedWrite{name: "main's statement writing an old row", conn: testConn(t, database, "earlier-build-write"),
			write: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, refstest.MainE4cb76f8BlockTextsUpsert, document, 1, []string{key}, []string{text})
				return err
			}}
	}
	type pauses struct {
		paused bool
		ended  []copyEvent
	}
	pauseAt := func(t *testing.T, database *store.Store, document, step, stage string, writes ...*pausedWrite) (*pauses, func(context.Context, copyEvent) error) {
		p := &pauses{}
		return p, func(_ context.Context, event copyEvent) error {
			switch {
			case event.Artifact != document || event.Step != step:
			case !p.paused && event.Stage == stage:
				p.paused = true
				pauseFor(t, database, event, writes...)
			case p.paused && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
				p.ended = append(p.ended, event)
			}
			return nil
		}
	}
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
		database := storetest.Open(t)
		document := newCopyDocument(t, database, "paused-entry")
		legacyWrite(t, database, document.ID, 1, ids, texts)
		refstest.AsMainLeavesThem(t, database.Pool)
		service, _ := copyService(t, database)
		write := earlierBuildsWrite(t, database, document.ID, "c", rewritten)
		p, hook := pauseAt(t, database, document.ID, copyStepOwedEntry, copyStageWritten, write)
		service.blockTextsCopy.duringOwedEntry = hook
		loop := &copyLoop{service: service}
		for range copyTicksBound {
			if loop.tick(t); p.paused {
				break
			}
		}
		requireEndedOnce(t, p, "transaction of the sweep's owed entry")
		write.require(t)
		p.ended = nil
		for range copyTicksBound {
			loop.tick(t)
			if slices.ContainsFunc(p.ended, func(event copyEvent) bool { return event.Stage == copyStageCommitted }) {
				break
			}
		}
		if !slices.ContainsFunc(p.ended, func(event copyEvent) bool { return event.Stage == copyStageCommitted }) {
			t.Errorf("the owed-entry transactions of the document ended %+v in %d ticks, want a committed transaction", p.ended, copyTicksBound)
		}
		loop.toTheEnd(t, database)
		requireConsistent(t, database)
		requireReads(t, database, document.ID, 1, map[string]string{"a": "alpha one", "c": rewritten})
	})
	t.Run("a pause after the verification's mark", func(t *testing.T) {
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
		p, hook := pauseAt(t, database, document.ID, copyStepVerify, copyStageMarked, write)
		service.blockTextsCopy.duringVerifyRange = hook
		for range copyTicksBound {
			if loop.tick(t); p.paused {
				break
			}
		}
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
		service.blockTextsCopy.duringVerifyRange = func(ctx context.Context, event copyEvent) error {
			if event.Step == copyStepVerify && event.Stage == copyStageLocked && owedOf(t, database, document.ID) {
				return errors.New("the test holds the interrupted verification until its owed repair ends")
			}
			return hook(ctx, event)
		}
		p.ended = nil
		loop.untilCopied(t, database, document.ID)
		verifyToTheEnd(t, service, database)
		checked := 0
		for _, event := range p.ended {
			if event.Stage == copyStageCommitted {
				checked += event.Rows
			}
		}
		if checked != len(ids) {
			t.Errorf("the verification's committed ranges checked %d keys in %d ticks, want its %d keys again: %+v", checked, copyTicksBound, len(ids), p.ended)
		}
		loop.toTheEnd(t, database)
		requireConsistent(t, database)
		requireReads(t, database, document.ID, 1, map[string]string{"b": "beta two", "c": rewritten})
	})
	t.Run("a pause after the delete", func(t *testing.T) {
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
		p, hook := pauseAt(t, database, document.ID, copyStepOwedDelete, copyStageWritten, legacy, thisBuild)
		service.blockTextsCopy.duringOwedEntry = hook
		loop := &copyLoop{service: service}
		for range copyTicksBound {
			if loop.tick(t); p.paused {
				break
			}
		}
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

const largeListItems = 99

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

type boundedTx struct {
	step, settings, ended string
	marked, owed          bool
	rows                  int
	locked, end           time.Time
	owedErr               error
}

// Every step of the copy is bounded on a large document: the inventory of the copy's steps, one row
// a step, on a document whose one version holds 21,000 blocks, in lists that each hold their items'
// texts, as main's statement wrote them, and that later gets a version of this build, a list of
// 5,000 items, whose list main's statement then rewrites. Through the copy's hooks the test records
// every transaction of the copy on the document, and each row holds every transaction of its step
// so far: it read the server bounds (copyBoundsStatement) at its first stage, which its first
// statement set before its lock; it wrote at most copyBatchRows rows, or checked at most
// verifyBatchKeys keys; and it ended within copyTransactionBound of its lock (for the owed entry's,
// of its begin), so before the server would end it. One that its Go deadline rolled back ended so
// too, and is counted and logged: a span's check reads its holder's text from the first character
// to its own (substr), so a batch of the cap's spans in a long holder can pass the deadline, and its
// document is retried at half the cap. Each row also holds that its step committed and the copy
// went on. A plan's read-only transaction leaves the owner lock free: another connection takes it
// while the plan reads (duringCopyPlan). A detach batch reaches the items it names through the
// primary key (EXPLAIN), and the holder's replacement counts the rows still held in the list
// through document_block_spans_held_in (EXPLAIN), beside the earlier version's rows outside it.
// The sub-batch row holds the first sub-batch past its Go deadline: it rolls back, the next tick
// retries at half the cap and copies keys the failed try did not, and the version finishes and its
// entry goes; and the statements a batch writes and reads its keys with reach each key's rows
// through an index (requireKeyedBatchPlans). The whole-document batch (copyStepCopy) has no row: a
// document over the cap never takes it, and TestACopyBatchHoldsNoReadOrWriteOfItsDocumentForASecond
// holds it to its bound.
//
// The document is over copyRowsPerTick (20,000), and so copied across ticks, and over ten times
// copyBatchRows and verifyBatchKeys (2,000). A larger one would prove no more: every bound is a
// bound of one transaction, and the statements' plans are held by EXPLAIN, not by time.
func TestEveryCopyStepIsBoundedOnALargeDocumentOf21000Blocks(t *testing.T) {
	const blocks = 21_000
	// Not parallel: its document is the largest a copy test writes, and it holds each step's transactions to the server's bounds, which the package's parallel tests would load.
	began := time.Now()
	ctx := context.Background()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "large-document")
	ids, texts := largeCopyVersion(blocks)
	legacyWrite(t, database, document.ID, 1, ids, texts)
	refstest.AsMainLeavesThem(t, database.Pool)
	service, logs := copyService(t, database)
	c := &service.blockTextsCopy
	loop := &copyLoop{service: service}
	bounds := strings.Join([]string{milliseconds(copyTransactionBound), "200ms", "500ms", milliseconds(copyStatementBound)}, " ")
	lists := blocks / (largeListItems + 1)

	var txs []boundedTx
	var open *boundedTx
	var countPlan, detachPlan string
	var during func(ctx context.Context, event copyEvent) error
	type reholdRead struct {
		stage   string
		version int
		found   bool
		rehold  *int
		err     error
	}
	var reholds []reholdRead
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
			switch {
			case event.Step == copyStepReplace:
				plan, err := explainOf(ctx, event.Tx, copyHeldCountStatement, document.ID, event.Version, "list")
				if err != nil {
					return err
				}
				countPlan = plan
			case event.Step == copyStepDetach && detachPlan == "":
				ids := make([]string, copyBatchRows)
				for index := range ids {
					ids[index] = fmt.Sprintf("i%04d", index+1)
				}
				plan, err := explainOf(ctx, event.Tx, copyDetachStatement, document.ID, event.Version, "list", ids)
				if err != nil {
					return err
				}
				detachPlan = plan
			}
		case copyStageMarked:
			open.marked = true
		case copyStageCommitted, copyStageRolledBack:
			ended := boundedTx{step: event.Step}
			if open != nil {
				ended = *open
			}
			ended.ended, ended.rows, ended.end, open = event.Stage, event.Rows, time.Now(), nil
			if event.Step == copyStepOwedEntry {
				entry, err := readEntry(ctx, database.Pool, document.ID)
				ended.owed, ended.owedErr = entry.found && err == nil, err
			}
			txs = append(txs, ended)
			if event.Step == copyStepRehold {
				entry, err := readEntry(ctx, database.Pool, document.ID)
				reholds = append(reholds, reholdRead{stage: event.Stage, version: event.Version, found: entry.found && err == nil, rehold: entry.rehold, err: err})
			}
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
	requireStep := func(t *testing.T, step string, limit int) []boundedTx {
		t.Helper()
		var ran, committed []boundedTx
		most, longest := 0, time.Duration(0)
		for _, tx := range txs {
			if tx.step != step {
				continue
			}
			ran = append(ran, tx)
			if tx.settings == "" {
				if tx.ended != copyStageRolledBack || tx.rows != 0 || tx.marked {
					t.Errorf("a %s transaction without a settings observation did work: %+v", step, tx)
				}
				if !tx.locked.IsZero() && tx.end.Sub(tx.locked) >= copyTransactionBound {
					t.Errorf("a %s transaction ended %s after its lock, at or past the transaction bound of %s", step, tx.end.Sub(tx.locked), copyTransactionBound)
				}
				continue
			}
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
	untilWritten := func(t *testing.T, mark int, step string) {
		t.Helper()
		for range copyTicksBound {
			if slices.ContainsFunc(txs[mark:], func(tx boundedTx) bool {
				return tx.step == step && tx.ended == copyStageCommitted && (tx.rows > 0 || step == copyStepOwedEntry)
			}) {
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
			mark := len(txs)
			untilWritten(t, mark, copyStepOwedEntry)
			c.stopCopy = nil
			entries := requireStep(t, copyStepOwedEntry, 1)
			retried := slices.ContainsFunc(txs[mark:], func(tx boundedTx) bool { return tx.step == copyStepOwedEntry && tx.ended == copyStageRolledBack })
			switch {
			case len(entries) != 1:
				t.Errorf("the sweep's owed entries were %+v, want the one that gave the document its entry", entries)
			case entries[0].owedErr != nil:
				t.Errorf("read the document's owed entry once the sweep's insert committed: %v", entries[0].owedErr)
			case !entries[0].owed:
				t.Errorf("the sweep's insert committed %d rows and left the document owed nothing, want its entry there", entries[0].rows)
			case entries[0].rows == 0 && !retried:
				t.Errorf("the sweep's insert committed no row with no earlier try that could have written it: %+v", txs[mark:])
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
			failedCap := 0
			during = func(ctx context.Context, event copyEvent) error {
				if failedKeys == nil && event.Step == copyStepSubBatch && event.Stage == copyStageLocked {
					failedCap = c.capOf(document.ID)
				}
				if failedKeys != nil || event.Step != copyStepSubBatch || event.Stage != copyStageWritten {
					return nil
				}
				keys, err := spanBlocks(ctx, event.Tx, document.ID)
				if err != nil {
					return err
				}
				failedKeys = keys
				var busy error
				testwait.Until(t, "the sub-batch's Go deadline to pass, a statement on its connection at each read", func() (error, bool) {
					if ctx.Err() != nil {
						return ctx.Err(), true
					}
					_, busy = event.Tx.Exec(context.WithoutCancel(ctx), `select 1`)
					return busy, busy != nil
				})
				return busy
			}
			for range copyTicksBound {
				capBefore, mark := c.capOf(document.ID), len(txs)
				loop.tick(t)
				want := capBefore
				for _, tx := range txs[mark:] {
					if tx.step == copyStepSubBatch && tx.ended == copyStageRolledBack {
						want = max(1, want/2)
					}
				}
				if cap := c.capOf(document.ID); cap != want {
					t.Fatalf("the attempted sub-batches left a cap of %d, want %d after halving their starting cap of %d for each rollback", cap, want, capBefore)
				}
				if failedKeys != nil {
					break
				}
			}
			during = nil
			if len(failedKeys) == 0 {
				t.Fatal("no sub-batch of the document wrote before its deadline")
			}
			if halved := c.capOf(document.ID); halved != max(1, failedCap/2) {
				t.Errorf("after the sub-batch past its deadline the cap is %d, want its cap of %d halved", halved, failedCap)
			}
			if copied := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1`, document.ID); copied != 0 {
				t.Errorf("the sub-batch past its deadline left %d spans rows, want it rolled back", copied)
			}
			mark := len(txs)
			var retried map[string]bool
			progressed := false
			for range copyTicksBound {
				loop.tick(t)
				var err error
				retried, err = spanBlocks(ctx, database.Pool, document.ID)
				if err != nil {
					t.Fatal(err)
				}
				for key := range retried {
					if !failedKeys[key] {
						progressed = true
						break
					}
				}
				if progressed {
					break
				}
			}
			if !progressed {
				t.Fatalf("the retry at half the cap copied %d keys in %d ticks, none that the failed try of %d did not", len(retried), copyTicksBound, len(failedKeys))
			}
			for _, tx := range txs[mark:] {
				if tx.step == copyStepSubBatch && tx.rows > max(1, failedCap/2) {
					t.Errorf("a sub-batch of the retry wrote %d rows, over half the failed attempt's cap, %d", tx.rows, failedCap)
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
				if tx.step == copyStepVerify && tx.ended == copyStageCommitted {
					checked += tx.rows
				}
			}
			if checked != blocks {
				t.Errorf("the verification checked %d keys of the copied document, want its %d", checked, blocks)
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
			mismatchesBefore := copyCount(t, database, `select mismatches from document_block_spans_copy`)
			for range copyTicksBound {
				if owedOf(t, database, document.ID) {
					break
				}
				loop.tick(t)
			}
			var marking []boundedTx
			for _, tx := range txs[mark:] {
				if tx.marked && tx.ended == copyStageCommitted {
					marking = append(marking, tx)
				}
			}
			if len(marking) != 1 || marking[0].step != copyStepVerify {
				t.Errorf("the verification's transactions that marked the document were %+v, want one range that committed", marking)
			}
			if !owedOf(t, database, document.ID) || copyCount(t, database, `select mismatches from document_block_spans_copy`)-mismatchesBefore != 1 {
				t.Error("the committed verification mark did not retain the document and count exactly its one mismatched key")
			}
			requireStep(t, copyStepVerify, verifyBatchKeys)
		}},
		{"a repair batch", func(t *testing.T) {
			during = func(_ context.Context, event copyEvent) error {
				if event.Step == copyStepForm && event.Stage == copyStageCommitted {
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
			decisions, committed := 0, false
			for _, tx := range txs {
				if tx.step == copyStepRehold {
					decisions++
					committed = committed || tx.ended == copyStageCommitted
					if tx.rows != 0 || tx.settings != "" && tx.settings != bounds ||
						!tx.locked.IsZero() && tx.end.Sub(tx.locked) >= copyTransactionBound {
						t.Errorf("the fresh storage decision ran outside its bounds: %+v", tx)
					}
				}
			}
			if decisions == 0 {
				t.Fatal("no fresh storage decision attempted to name the version in rehold")
			}
			for _, read := range reholds {
				switch {
				case read.err != nil:
					t.Errorf("read the owed entry at the end of a fresh storage decision of version %d: %v", read.version, read.err)
				case read.stage == copyStageCommitted && (!read.found || derefInt(read.rehold) != read.version):
					t.Errorf("after the committed fresh storage decision the entry of %s is found %v and names %d in rehold, want version %d",
						document.ID, read.found, derefInt(read.rehold), read.version)
				case read.stage == copyStageRolledBack && !read.found:
					t.Errorf("after the rolled-back fresh storage decision of version %d the document is owed nothing, want its entry kept", read.version)
				}
			}
			if committed {
				requireStep(t, copyStepRehold, 0)
			} else {
				deadline := false
				for line := range strings.Lines(linesHolding(logs.String(), "left a document owed")) {
					if strings.Contains(line, "step=rehold") {
						if !strings.Contains(line, "passed its deadline") {
							t.Fatalf("the fresh storage decision logged an unexpected error:\n%s", line)
						}
						deadline = true
					}
				}
				if !deadline {
					t.Fatal("the fresh storage decision neither committed nor rolled back on a deadline with its owed entry retained")
				}
			}
		}},
		{"a dependents batch", func(t *testing.T) {
			markdown, blocks := listOfItems(5000, numberedItem("entry %04d of a later version"))
			writeHandVersion(t, database, document.ID, 2, markdown, false, blocks...)
			if _, err := database.Pool.Exec(ctx, `
				create table copy_repair_start as
				select block_id, text, held_in, start, length from document_block_spans
				where artifact_id = $1 and version = 2
			`, document.ID); err != nil {
				t.Fatalf("save the replacement fixture's stored form: %v", err)
			}
			defer func() {
				if _, err := database.Pool.Exec(ctx, `drop table copy_repair_start`); err != nil {
					t.Errorf("drop the replacement fixture's saved stored form: %v", err)
				}
			}()
			legacyWrite(t, database, document.ID, 2, []string{"list"}, []string{"# A heading an earlier build added\n" + markdown})
			c.stopCopy = func(event copyEvent) bool { return event.Step == copyStepReplace && event.Artifact == document.ID }
			replaced := false
			for range copyTicksBound {
				mark, logMark := len(txs), len(logs.String())
				loop.tick(t)
				if slices.ContainsFunc(txs[mark:], func(tx boundedTx) bool {
					return tx.step == copyStepReplace && tx.ended == copyStageCommitted && tx.rows > 0
				}) {
					replaced = true
					break
				}
				if slices.ContainsFunc(txs[mark:], func(tx boundedTx) bool { return tx.step == copyStepReplace && tx.ended == copyStageRolledBack }) {
					failed := linesHolding(logs.String()[logMark:], "left a document owed")
					if !strings.Contains(failed, "passed its deadline: replace of "+document.ID) {
						t.Fatalf("the replacement rolled back without a deadline:\n%s", failed)
					}
					requireOnlyMissedDeadlines(t, "the replacement attempt", failed)
					if _, err := database.Pool.Exec(ctx, `
						update document_block_spans s
						set text = saved.text, held_in = saved.held_in, start = saved.start, length = saved.length
						from copy_repair_start saved
						where s.artifact_id = $1 and s.version = 2 and s.block_id = saved.block_id
					`, document.ID); err != nil {
						t.Fatalf("restore the replacement fixture after its deadline: %v", err)
					}
				}
			}
			if !replaced {
				t.Fatalf("no holder replacement committed in %d ticks: %s", copyTicksBound, copyState(t, database))
			}
			c.stopCopy = nil
			detached := 0
			for _, tx := range requireStep(t, copyStepDetach, copyBatchRows) {
				detached += boolCount(tx.rows > 0)
			}
			if detached < 5000/copyBatchRows+1 {
				t.Errorf("the list's 5,000 items took their own text in %d transactions, want at least %d", detached, 5000/copyBatchRows+1)
			}
			t.Logf("a detach batch's update of the %d items it names runs as:\n%s", copyBatchRows, detachPlan)
			if !strings.Contains(detachPlan, "using document_block_spans_pkey on document_block_spans s") ||
				strings.Contains(detachPlan, "document_block_spans_held_in") || strings.Contains(detachPlan, "Seq Scan") {
				t.Errorf("a detach batch reaches the items it names otherwise than by the primary key:\n%s", detachPlan)
			}
		}},
		{"the holder's replacement with its count of the rows still held in it", func(t *testing.T) {
			requireStep(t, copyStepReplace, 1)
			t.Logf("the replacement's count of the rows held in the list runs as:\n%s", countPlan)
			if !strings.Contains(countPlan, "document_block_spans_held_in") {
				t.Errorf("the replacement counts the rows held in the list without document_block_spans_held_in:\n%s", countPlan)
			}
			if earlier := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and version = 1`, document.ID); earlier != int64(blocks) {
				t.Errorf("the document holds %d earlier rows outside the list, want %d", earlier, blocks)
			}
			requireRehold(t, database, document.ID, 2, time.Time{})
		}},
		{"the plan of the stored form", func(t *testing.T) {
			loop.untilCopied(t, database, document.ID)
			requirePlans(t, copyStepForm)
		}},
		{"a stored-form batch", func(t *testing.T) {
			requireStep(t, copyStepForm, copyBatchRows)
			if held := copyCount(t, database, `select count(*) from document_block_spans where artifact_id = $1 and version = 2 and held_in = 'list'`, document.ID); held != 5000 {
				t.Errorf("version 2 holds %d of the list's 5,000 items in the list after its stored-form batches, want all of them", held)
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
	t.Logf("the copy of a document of %d blocks and its later version ran every step in %s", blocks, time.Since(began).Round(time.Second))
}

const (
	oversizedBytes       = 20_000_000
	oversizedChildBytes  = 9_000_000
	oversizedABytes      = 9_000_000
	oversizedBBytes      = 8_999_000
	oversizedTestRate    = 4_000_000
	oversizedTestLimit   = 10 * time.Second
	oversizedPause       = 1500 * time.Millisecond
	oversizedLongerPause = 700 * time.Millisecond
)

func oversizedCase(t *testing.T, run func(t *testing.T, r *oversizedRow)) {
	// Not parallel: each case times writes against copyLockBound's one second and each large key's transaction against its lock time, and holds texts of 20 MB, which the package's parallel tests would load.
	t.Helper()
	r := newOversizedRow(t)
	run(t, r)
	slowest := r.finish(t)
	if slowest.step != "" {
		t.Logf("measured: the slowest transaction of a large key, the %s of %s, worked %s for %d bytes: %.0f bytes a second, against oversizedCopyBytesPerSecond of %d, which gives it limits of %s",
			slowest.step, slowest.block, slowest.work().Round(time.Microsecond), slowest.bytes, slowest.rate(), oversizedCopyBytesPerSecond, copyLimits{}.scaled(slowest.bytes))
	}
}

// Every step of the copy that reads or writes a large key, a key whose own text or whose holder's
// text is over the byte cap, does so for that key alone, in a transaction of its own under the
// document's owner lock, whose statement_timeout, transaction_timeout and Go deadline are scaled to
// the larger of the two texts at oversizedCopyBytesPerSecond with a margin of two. This test and
// the eleven TestAnOversizedTextIsCopiedInATransactionOfItsOwnFor… tests after it are one case
// each, in a database of its own, its texts generated here (largeText). In every case, the hook
// duringOversizedCopy records each such transaction from its lock to its end (largeKeyTxs): each
// held the owner lock and ran under the server bounds of a locked batch, its statement_timeout,
// transaction_timeout and Go deadline scaled to its bytes, and each logged a line of its own naming
// its key and its step, with the bytes of a text over the cap the case wrote and its lock time
// within 10 % of the time the hook recorded. In every case too, the copy then runs to its end, the
// document leaves the owed table, the rule holds (refstest.RequireSpansConsistent), and after the
// contract migrations each text reads back byte for byte. This case, a missing key, measures the
// bytes a second of the copy of a 20 MB text, and gives its lock time. Each case measures the bytes
// a second of each of its large keys' transactions, its bytes over the time it worked, its lock to
// its end without a pause its hook made, and logs the slowest, a span checked and read back through
// its holder's text: oversizedCopyBytesPerSecond is set at or below the slowest of them, since
// every step's limits are scaled at that one rate.
func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForAMissingKey(t *testing.T) {
	oversizedCase(t, oversizedMissingKey)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForACopyLongerThanTheBatchsGoDeadline(t *testing.T) {
	oversizedCase(t, oversizedCopyPastTheBatchDeadline)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForA9MBChildInA20MBHolder(t *testing.T) {
	oversizedCase(t, oversizedChildInAHolder)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForARepairOfThatHolder(t *testing.T) {
	oversizedCase(t, oversizedRepairOfTheHolder)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForARepairedHolderWithinTheCapWhoseDependentsOldTextIsOverIt(t *testing.T) {
	oversizedCase(t, oversizedLargeDependentOfARepairedHolder)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForAShortChildNearTheEndOfALargeHolder(t *testing.T) {
	oversizedCase(t, oversizedShortChildNearTheEnd)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForALegacyRewriteIntoASubstringBeforeBsWrite(t *testing.T) {
	oversizedCase(t, oversizedSubstringBeforeTheWrite)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForALegacyRewriteIntoASubstringAfterBsWrite(t *testing.T) {
	oversizedCase(t, oversizedSubstringAfterTheWrite)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForATextOverTheCapInTheVerificationSweep(t *testing.T) {
	oversizedCase(t, oversizedVerification)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForATextOverTheCapInTheVerificationSweepItsSpansRowChangedFirst(t *testing.T) {
	oversizedCase(t, oversizedVerificationOfAChangedKey)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForALegacyRewriteOfAKeyTheSpansHold(t *testing.T) {
	oversizedCase(t, oversizedLegacyRewrite)
}

func TestAnOversizedTextIsCopiedInATransactionOfItsOwnForALegacyRewriteOfAKeyTheSpansHoldBetweenTwoOfTheCopysTransactions(t *testing.T) {
	oversizedCase(t, oversizedLegacyRewriteBetweenTransactions)
}

func oversizedMissingKey(t *testing.T, r *oversizedRow) {
	big := largeText(1, oversizedBytes)
	r.legacyWrite(t, []string{"big"}, []string{big})
	r.service.blockTextsCopy.limits.oversizedBytesPerSecond = oversizedTestRate
	other := newOtherIssueDocument(t, r.database, "another-owner")
	sibling := newCopyDocument(t, r.database, "sibling")
	otherConn := testConn(t, r.database, "oversized-other-write")
	readConn := testConn(t, r.database, "oversized-read")
	siblingConn := testConn(t, r.database, "oversized-sibling-write")
	const written = "A version this build wrote while the copy held a large key."
	write := func(document string) func(ctx context.Context, conn *pgx.Conn) error {
		return func(ctx context.Context, conn *pgx.Conn) error {
			return writeVersionAsThisBuild(ctx, conn, document, 1, written, []handBlock{{"w", 0, len(written)}})
		}
	}
	var otherWrote, read, siblingWrote <-chan timedAnswer
	var queued <-chan error
	var signal time.Time
	r.large.during = func(ctx context.Context, event copyEvent) error {
		if event.Step != copyStepSubBatch || event.Block != "big" || event.Stage != copyStageWritten {
			return nil
		}
		signal = time.Now()
		otherWrote = callFrom(otherConn, signal, write(other))
		read = callFrom(readConn, signal, func(ctx context.Context, conn *pgx.Conn) error {
			text, err := refs.CurrentBlockText(ctx, conn, r.document.ID, "big")
			if err == nil && text != big {
				err = fmt.Errorf("big reads %s, want its text of %d bytes", quotedOf(&text), len(big))
			}
			return err
		})
		siblingWrote = callFrom(siblingConn, signal, write(sibling.ID))
		queued = watchBlocked(r.database, siblingConn.PgConn().PID(), event.Tx.Conn().PgConn().PID())
		return r.large.pause(ctx, event.Tx, oversizedPause)
	}
	mark := len(r.logs.String())
	copied := r.loop.tick(t)
	r.large.during = nil
	if signal.IsZero() {
		t.Fatal("no transaction of the large key's copy reached its insert")
	}
	requireWithinTheBound(t, "this build's write of a document of another issue", awaitAnswer(t, "the write of another issue's document", otherWrote, 10*time.Second))
	requireWithinTheBound(t, "a read of the copied text", awaitAnswer(t, "the read of the copied text", read, 10*time.Second))
	const what = "this build's write of a sibling document of the same issue"
	answer := awaitAnswer(t, what, siblingWrote, 30*time.Second)
	t.Logf("%s answered %s after the copy's insert", what, answer.took)
	if answer.err != nil {
		t.Errorf("%s: %v", what, answer.err)
	}
	copies := r.large.of(copyStepSubBatch, "big")
	if len(copies) != 1 || copies[0].ended != copyStageCommitted {
		t.Fatalf("the copy of the large key ran %d transactions of its own, ended %v, want one committed", len(copies), endings(copies))
	}
	if answer.took < copies[0].paused {
		t.Errorf("%s answered %s after the copy's insert, before the copy's pause of %s ended, so it did not wait for the copy's commit", what, answer.took, copies[0].paused)
	}
	if err := <-queued; err != nil {
		t.Errorf("%s did not wait behind the copy's transaction: %v", what, err)
	}
	t.Logf("measured: the copy of a text of %d bytes worked %s under the owner lock, its lock to its commit without the hook's pause: %.0f bytes a second, against oversizedCopyBytesPerSecond of %d",
		oversizedBytes, copies[0].work().Round(time.Microsecond), copies[0].rate(), oversizedCopyBytesPerSecond)
	line := linesHolding(r.logs.String()[mark:], "dispatch: block texts copied")
	match := oversizedTickLine.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("the tick logged no line with its large keys:\n%s", line)
	}
	texts, _ := strconv.Atoi(match[1])
	largest, _ := strconv.ParseInt(match[2], 10, 64)
	heldMS, _ := strconv.ParseInt(match[3], 10, 64)
	if texts != 1 || largest != oversizedBytes || copied.OversizedTexts != 1 {
		t.Errorf("the tick's line gives oversized_texts %d and oversized_largest_bytes %d, its stats %d texts, want 1 text of %d bytes:\n%s",
			texts, largest, copied.OversizedTexts, oversizedBytes, line)
	}
	held := time.Duration(heldMS) * time.Millisecond
	if diff := (held - copies[0].held).Abs(); diff > copies[0].held/10 {
		t.Errorf("the tick's line gives oversized_lock_held_max_ms %d, not within 10 %% of the %s the copy's transaction held the lock as the hook recorded it", heldMS, copies[0].held)
	}
	t.Logf("the 20 MB text's lock time: oversized_lock_held_max_ms=%d, the hook's %s, of which the hook's pause %s", heldMS, copies[0].held.Round(time.Millisecond), copies[0].paused.Round(time.Millisecond))
}

var oversizedTickLine = regexp.MustCompile(`oversized_texts=(\d+) oversized_largest_bytes=(\d+) oversized_lock_held_max_ms=(\d+)`)

func oversizedCopyPastTheBatchDeadline(t *testing.T, r *oversizedRow) {
	big := largeText(2, oversizedBytes)
	r.legacyWrite(t, []string{"big"}, []string{big})
	c := &r.service.blockTextsCopy
	c.limits.oversizedBytesPerSecond = oversizedTestRate
	if *oversizedFixedDeadline {
		c.oversizedGoDeadline = func(time.Duration) time.Duration { return copyBatchDeadline }
	}
	r.large.during = func(ctx context.Context, event copyEvent) error {
		if event.Step == copyStepSubBatch && event.Stage == copyStageWritten {
			return r.large.pause(ctx, event.Tx, oversizedLongerPause)
		}
		return nil
	}
	mark := len(r.logs.String())
	for range copyTicksBound {
		logMark := len(r.logs.String())
		copied := r.loop.tick(t)
		if owedOf(t, r.database, r.document.ID) {
			failed := linesHolding(r.logs.String()[logMark:], "left a document owed")
			if copied.RolledBack == 0 || !strings.Contains(failed, "passed its deadline") {
				t.Fatalf("the scaled copy left its document owed without a deadline rollback:\n%s", failed)
			}
			requireOnlyMissedDeadlines(t, "the scaled copy", failed)
		}
		if slices.ContainsFunc(r.large.txs, func(tx largeKeyTx) bool {
			return tx.step == copyStepSubBatch && tx.block == "big"
		}) {
			break
		}
	}
	r.large.during = nil
	copies := r.large.of(copyStepSubBatch, "big")
	if len(copies) != 1 || copies[0].ended != copyStageCommitted {
		t.Fatalf("the copy of the %d-byte text, which slept %s past its insert inside its scaled limits of %s, ended %v, want its large transaction committed: the tick's line reads %s and the key is owed %v after the tick",
			oversizedBytes, oversizedLongerPause, oversizedTestLimit, endings(copies),
			strings.TrimSpace(linesHolding(r.logs.String()[mark:], "dispatch: block texts copied")), owedOf(t, r.database, r.document.ID))
	}
	if copies[0].paused < oversizedLongerPause {
		t.Fatalf("the large copy committed without its intended pause of %s: %s", oversizedLongerPause, copies[0].paused)
	}
	if copies[0].held <= copyBatchDeadline {
		t.Errorf("the copy held the owner lock %s, not past copyBatchDeadline of %s", copies[0].held, copyBatchDeadline)
	}
	for range copyTicksBound {
		if !owedOf(t, r.database, r.document.ID) {
			break
		}
		logMark := len(r.logs.String())
		copied := r.loop.tick(t)
		if owedOf(t, r.database, r.document.ID) {
			failed := linesHolding(r.logs.String()[logMark:], "left a document owed")
			if copied.RolledBack == 0 || !strings.Contains(failed, "passed its deadline") {
				t.Fatalf("the ordinary work after the scaled copy left its document owed without a deadline rollback:\n%s", failed)
			}
			requireOnlyMissedDeadlines(t, "the ordinary retry", failed)
		}
	}
	if owedOf(t, r.database, r.document.ID) {
		t.Fatalf("the ordinary work after the scaled copy did not finish in %d ticks", copyTicksBound)
	}
}

func oversizedChildInAHolder(t *testing.T, r *oversizedRow) {
	holder, child, at := childInHolder(3)
	r.legacyWrite(t, []string{"child", "holder"}, []string{child, holder})
	r.loop.untilCopied(t, r.database, r.document.ID)
	requireLargeSpan(t, r.database, r.document.ID, "child", spanIn("holder", holder, at, child))
	for _, step := range [][2]string{{copyStepSubBatch, "holder"}, {copyStepSubBatch, "child"}, {copyStepCheck, "child"}, {copyStepCheck, "holder"}} {
		if !r.large.committed(step[0], step[1]) {
			t.Errorf("no transaction of its own committed the %s of %s", step[0], step[1])
		}
	}
}

func oversizedRepairOfTheHolder(t *testing.T, r *oversizedRow) {
	holder, child, at := childInHolder(4)
	r.legacyWrite(t, []string{"child", "holder"}, []string{child, holder})
	r.loop.untilCopied(t, r.database, r.document.ID)
	head, _ := runeAligned(holder, 0, len(holder)-1_000_000)
	rewritten := head + largeText(5, len(holder)-len(head))
	r.legacyWrite(t, []string{"holder"}, []string{rewritten})
	mark := len(r.large.txs)
	r.loop.untilCopied(t, r.database, r.document.ID)
	var steps []string
	for _, tx := range r.large.txs[mark:] {
		if tx.step != copyStepCheck {
			steps = append(steps, fmt.Sprintf("%s of %s %s", tx.step, tx.block, tx.ended))
		}
	}
	if want := []string{"detach of child committed", "replace of holder committed", "stored form of child committed"}; !slices.Equal(steps, want) {
		t.Errorf("the repair ran the transactions of its own %q, want %q", steps, want)
	}
	requireLargeSpan(t, r.database, r.document.ID, "child", spanIn("holder", rewritten, at, child))
}

func oversizedLargeDependentOfARepairedHolder(t *testing.T, r *oversizedRow) {
	writeHandVersion(t, r.database, r.document.ID, 1, "alpha beta", false, handBlock{"holder", 0, 10}, handBlock{"dependent", 6, 10})
	requireSpan(t, r.database, r.document.ID, "dependent", 1, spanAs{heldIn: "holder", start: 6, length: 4})
	const holder = "alpha beta, rewritten"
	dependent := largeText(17, oversizedChildBytes)
	r.legacyWrite(t, []string{"dependent", "holder"}, []string{dependent, holder})
	var ordinary []copyEvent
	r.service.blockTextsCopy.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Artifact == r.document.ID && event.Step == copyStepDetach && event.Stage == copyStageCommitted && event.Rows > 0 {
			ordinary = append(ordinary, event)
		}
		return nil
	}
	r.loop.untilCopied(t, r.database, r.document.ID)
	detaches := r.large.of(copyStepDetach, "dependent")
	if len(detaches) != 1 || detaches[0].ended != copyStageCommitted || detaches[0].bytes != int64(len(dependent)) {
		t.Errorf("the dependent of %d bytes was detached in %d transactions of its own, ended %v, want one committed, scaled to its bytes", len(dependent), len(detaches), endings(detaches))
	}
	if len(ordinary) != 0 {
		t.Errorf("ordinary detach batches wrote rows: %+v, want the dependent detached only in its own transaction", ordinary)
	}
	requireLargeSpan(t, r.database, r.document.ID, "dependent", spanAs{text: dependent})
	requireSpan(t, r.database, r.document.ID, "holder", 1, spanAs{text: holder})
}

func oversizedShortChildNearTheEnd(t *testing.T, r *oversizedRow) {
	const child = "A short child, near its holder's end: 40"
	if len(child) != 40 {
		t.Fatalf("the short child is %d bytes, want 40", len(child))
	}
	tail := largeText(6, 1000)
	body := largeText(7, oversizedBytes-len(child)-len(tail))
	holder := body + child + tail
	r.legacyWrite(t, []string{"child", "holder"}, []string{child, holder})
	r.loop.untilCopied(t, r.database, r.document.ID)
	verifyAgain(t, r.database)
	r.loop.toTheEnd(t, r.database)
	requireLargeSpan(t, r.database, r.document.ID, "child", spanIn("holder", holder, len(body), child))
	for _, step := range []string{copyStepCheck, copyStepVerify} {
		compared := r.large.of(step, "child")
		if len(compared) == 0 || compared[0].ended != copyStageCommitted || compared[0].bytes != oversizedBytes {
			t.Errorf("the child's %s ran in no committed transaction of its own scaled to its holder's %d bytes: %d ran", step, oversizedBytes, len(compared))
		}
	}
}

func oversizedSubstringBeforeTheWrite(t *testing.T, r *oversizedRow) {
	a, b, part, at := substringTexts()
	r.legacyWrite(t, []string{"a", "b"}, []string{a, b})
	rewrote := false
	r.large.during = func(_ context.Context, event copyEvent) error {
		if !rewrote && event.Step == copyStepSubBatch && event.Block == "a" && event.Stage == copyStageCommitted {
			r.legacyWrite(t, []string{"b"}, []string{part})
			rewrote = true
		}
		return nil
	}
	mark, txMark := 0, 0
	reached := false
	for range copyTicksBound {
		mark, txMark = len(r.logs.String()), len(r.large.txs)
		r.loop.tick(t)
		failed := linesHolding(r.logs.String()[mark:], "left a document owed")
		requireOnlyMissedDeadlines(t, "the initial-copy attempt", failed)
		if copies := largeKeyTxsOf(r.large.txs[txMark:], copyStepSubBatch, "b"); len(copies) > 0 && failed == "" {
			reached = true
			break
		}
		if rewrote {
			r.legacyWrite(t, []string{"b"}, []string{b})
			if _, err := r.database.Pool.Exec(context.Background(), `delete from document_block_spans where artifact_id = $1`, r.document.ID); err != nil {
				t.Fatal(err)
			}
			rewrote = false
		}
	}
	if !reached || !rewrote || !r.large.committed(copyStepSubBatch, "a") {
		t.Fatalf("no initial copy reached A's rewrite and B's stale-generation transaction in %d ticks", copyTicksBound)
	}
	r.large.during = nil
	written := copyCount(t, r.database, `select count(*) from document_block_spans where artifact_id = $1 and block_id = 'b'`, r.document.ID)
	if copies := largeKeyTxsOf(r.large.txs[txMark:], copyStepSubBatch, "b"); len(copies) != 1 || copies[0].ended != copyStageRolledBack || written != 0 {
		t.Fatalf("B's own transaction after the rewrite ended %v and the spans hold %d rows of B, want it rolled back writing nothing", endings(copies), written)
	}
	if failed := linesHolding(r.logs.String()[mark:], "left a document owed"); failed != "" {
		t.Errorf("B's own transaction rolled back on an error, not on the raised generation, which logs none:\n%s", failed)
	}
	if !owedOf(t, r.database, r.document.ID) {
		t.Fatal("the tick whose plan the rewrite made stale left the document owed nothing")
	}
	r.loop.untilCopied(t, r.database, r.document.ID)
	requireLargeSpan(t, r.database, r.document.ID, "b", spanIn("a", a, at, part))
}

func oversizedSubstringAfterTheWrite(t *testing.T, r *oversizedRow) {
	a, b, part, at := substringTexts()
	r.legacyWrite(t, []string{"a", "b"}, []string{a, b})
	c := &r.service.blockTextsCopy
	var once sync.Once
	r.large.during = func(_ context.Context, event copyEvent) error {
		if event.Step == copyStepSubBatch && event.Block == "b" && event.Stage == copyStageCommitted {
			once.Do(func() { r.legacyWrite(t, []string{"b"}, []string{part}) })
		}
		return nil
	}
	decisionEnded := ""
	c.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Artifact == r.document.ID && event.Step == copyStepRehold &&
			(event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack) {
			decisionEnded = event.Stage
		}
		return nil
	}
	logMark := 0
	for range copyTicksBound {
		logMark = len(r.logs.String())
		if r.loop.tick(t); slices.ContainsFunc(r.large.txs, func(tx largeKeyTx) bool {
			return tx.step == copyStepSubBatch && tx.block == "b" && tx.ended == copyStageCommitted
		}) {
			break
		}
	}
	r.large.during = nil
	if !r.large.committed(copyStepSubBatch, "b") {
		t.Fatal("B was not written in a transaction of its own before the rewrite")
	}
	switch decisionEnded {
	case copyStageCommitted:
		requireRehold(t, r.database, r.document.ID, 1, time.Time{})
	case copyStageRolledBack:
		failed := linesHolding(r.logs.String()[logMark:], "left a document owed")
		if !strings.Contains(failed, "passed its deadline") || !owedOf(t, r.database, r.document.ID) {
			t.Fatalf("the fresh storage decision rolled back without a missed deadline and retained entry:\n%s", failed)
		}
	default:
		t.Fatal("no fresh storage decision named the version in rehold or rolled back on its deadline")
	}
	var atDelete *spanAs
	c.duringOwedEntry = func(_ context.Context, event copyEvent) error {
		if event.Artifact == r.document.ID && event.Stage == copyStageChecked {
			atDelete = new(readSpan(t, r.database, r.document.ID, "b", 1))
		}
		return nil
	}
	r.loop.untilCopied(t, r.database, r.document.ID)
	switch want := spanIn("a", a, at, part); {
	case atDelete == nil:
		t.Error("the copy never reached the delete of the entry")
	case *atDelete != want:
		t.Errorf("before the entry's delete, B is stored as %s, want %s", sizedSpan(*atDelete), sizedSpan(want))
	}
}

func oversizedVerification(t *testing.T, r *oversizedRow) {
	big := largeText(8, oversizedBytes)
	r.legacyWrite(t, []string{"big"}, []string{big})
	r.loop.untilCopied(t, r.database, r.document.ID)
	verifyAgain(t, r.database)
	mark := len(r.large.txs)
	verifyToTheEnd(t, r.service, r.database)
	verified := largeKeyTxsOf(r.large.txs[mark:], copyStepVerify, "big")
	if len(verified) != 1 || verified[0].ended != copyStageCommitted || verified[0].marked {
		t.Errorf("the verification compared the large key in %d transactions of its own, ended %v, want one committed that marks nothing", len(verified), endings(verified))
	}
	if ended := copyCount(t, r.database, `select count(*) from document_block_spans_copy where verified_at is not null and not verifying`); ended != 1 {
		t.Error("the verification sweep did not end")
	}
	if owedOf(t, r.database, r.document.ID) {
		t.Error("the verification of a key the spans hold alike marked its document owed")
	}
}

func oversizedVerificationOfAChangedKey(t *testing.T, r *oversizedRow) {
	big := largeText(9, oversizedBytes)
	r.legacyWrite(t, []string{"big"}, []string{big})
	r.loop.untilCopied(t, r.database, r.document.ID)
	if _, err := r.database.Pool.Exec(context.Background(), `
		update document_block_spans set text = text || ' (changed after its copy)' where artifact_id = $1 and block_id = 'big' and version = 1
	`, r.document.ID); err != nil {
		t.Fatalf("change the spans row of the large key: %v", err)
	}
	verifyAgain(t, r.database)
	before := copyCount(t, r.database, `select mismatches from document_block_spans_copy`)
	mark, logMark := len(r.large.txs), len(r.logs.String())
	verifyToTheEnd(t, r.service, r.database)
	verified := largeKeyTxsOf(r.large.txs[mark:], copyStepVerify, "big")
	if len(verified) != 1 || verified[0].ended != copyStageCommitted || !verified[0].marked {
		t.Errorf("the verification compared the changed key in %d transactions of its own, ended %v, want one committed that marks its document owed", len(verified), endings(verified))
	}
	if !owedOf(t, r.database, r.document.ID) {
		t.Error("the verification of a changed large key left its document owed nothing")
	}
	if counted := copyCount(t, r.database, `select mismatches from document_block_spans_copy`) - before; counted != 1 {
		t.Errorf("the verification counted %d mismatches, want the changed key", counted)
	}
	named := fmt.Sprintf("artifact=%s block=big version=1", r.document.ID)
	if !strings.Contains(linesHolding(r.logs.String()[logMark:], "verification found a key"), named) {
		t.Errorf("the verification's log names no %s", named)
	}
}

func oversizedLegacyRewrite(t *testing.T, r *oversizedRow) {
	big, newer := largeText(10, oversizedBytes), largeText(11, oversizedBytes)
	r.thisBuildWrites(t, big)
	r.legacyWrite(t, []string{"big"}, []string{newer})
	r.loop.untilCopied(t, r.database, r.document.ID)
	if repairs := r.large.of(copyStepRepair, "big"); len(repairs) != 1 || repairs[0].ended != copyStageCommitted {
		t.Errorf("the copy replaced the rewritten key in %d transactions of its own, ended %v, want one committed", len(repairs), endings(repairs))
	}
	requireLargeSpan(t, r.database, r.document.ID, "big", spanAs{text: newer})
}

func oversizedLegacyRewriteBetweenTransactions(t *testing.T, r *oversizedRow) {
	big, newer, newest := largeText(12, oversizedBytes), largeText(13, oversizedBytes), largeText(14, oversizedBytes)
	r.thisBuildWrites(t, big)
	r.legacyWrite(t, []string{"big"}, []string{newer})
	c := &r.service.blockTextsCopy
	checked, ended := false, ""
	deleted := -1
	c.duringOwedEntry = func(_ context.Context, event copyEvent) error {
		switch {
		case event.Artifact != r.document.ID:
		case event.Stage == copyStageChecked:
			checked = true
			requireLargeSpan(t, r.database, r.document.ID, "big", spanAs{text: newer})
			r.legacyWrite(t, []string{"big"}, []string{newest})
		case event.Step == copyStepOwedDelete && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack):
			deleted = event.Rows
			ended = event.Stage
		}
		return nil
	}
	for range copyTicksBound {
		checked, ended, deleted = false, "", -1
		mark := len(r.logs.String())
		r.loop.tick(t)
		if ended == copyStageCommitted {
			break
		}
		failed := linesHolding(r.logs.String()[mark:], "left a document owed")
		if !strings.Contains(failed, "passed its deadline") {
			t.Fatalf("the guarded delete was not reached or rolled back without a deadline:\n%s", failed)
		}
		requireOnlyMissedDeadlines(t, "the guarded-delete attempt", failed)
		if checked {
			if !owedOf(t, r.database, r.document.ID) {
				t.Fatal("the rolled-back guarded delete lost the owed entry")
			}
			r.legacyWrite(t, []string{"big"}, []string{newer})
		}
	}
	c.duringOwedEntry = nil
	if !r.large.committed(copyStepCheck, "big") {
		t.Fatal("the tick compared the large key in no transaction of its own before the delete")
	}
	if ended != copyStageCommitted || deleted != 0 || !owedOf(t, r.database, r.document.ID) {
		t.Fatalf("the delete after the rewrite ended %q, deleted %d entries and left the document owed %v, want a committed zero-row delete and the entry kept", ended, deleted, owedOf(t, r.database, r.document.ID))
	}
	requireLargeSpan(t, r.database, r.document.ID, "big", spanAs{text: newer})
	r.loop.untilCopied(t, r.database, r.document.ID)
	requireLargeSpan(t, r.database, r.document.ID, "big", spanAs{text: newest})
}

type oversizedRow struct {
	database *store.Store
	document *blocktexttest.Document
	service  *Service
	logs     *storetest.LockedLog
	loop     *copyLoop
	large    *largeKeyTxs
	overCap  []int64
}

func newOversizedRow(t *testing.T) *oversizedRow {
	t.Helper()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "oversized")
	service, logs := copyService(t, database)
	large := &largeKeyTxs{t: t, database: database, document: document.ID}
	service.blockTextsCopy.duringOversizedCopy = large.hook
	return &oversizedRow{database: database, document: document, service: service, logs: logs, loop: &copyLoop{service: service}, large: large}
}

func (r *oversizedRow) legacyWrite(t *testing.T, ids, texts []string) {
	t.Helper()
	r.keepOverCap(texts...)
	legacyWrite(t, r.database, r.document.ID, 1, ids, texts)
}

func (r *oversizedRow) thisBuildWrites(t *testing.T, text string) {
	t.Helper()
	r.keepOverCap(text)
	writeHandVersion(t, r.database, r.document.ID, 1, text, false, handBlock{"big", 0, len(text)})
}

func (r *oversizedRow) keepOverCap(texts ...string) {
	for _, text := range texts {
		if bytes := int64(len(text)); bytes > r.service.blockTextsCopy.limits.cap() && !slices.Contains(r.overCap, bytes) {
			r.overCap = append(r.overCap, bytes)
		}
	}
}

func (r *oversizedRow) finish(t *testing.T) largeKeyTx {
	t.Helper()
	c := &r.service.blockTextsCopy
	r.large.during, c.duringCopyBatch, c.duringOwedEntry = nil, nil, nil
	r.loop.toTheEnd(t, r.database)
	requireConsistent(t, r.database)
	want := textsOf(t, r.database, oldTextsQuery)
	refstest.ApplyContract(t, r.database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, r.database, historyTextsQuery), want)
	return r.large.require(t, r.logs.String(), c.limits, r.overCap)
}

type largeKeyTx struct {
	step, block, ended string
	version            int
	bytes              int64
	read, owner        bool
	bounds             [4]int64
	deadline           time.Duration
	marked             bool
	held, paused       time.Duration
}

func (tx largeKeyTx) work() time.Duration { return tx.held - tx.paused }

func (tx largeKeyTx) rate() float64 { return float64(tx.bytes) / tx.work().Seconds() }

type largeKeyTxs struct {
	t        *testing.T
	database *store.Store
	document string
	txs      []largeKeyTx
	open     *largeKeyTx
	lockedAt time.Time
	during   func(ctx context.Context, event copyEvent) error
}

func (r *largeKeyTxs) hook(ctx context.Context, event copyEvent) error {
	if event.Artifact == r.document {
		switch event.Stage {
		case copyStageLocked:
			r.lockedAt = time.Now()
			r.open = &largeKeyTx{owner: holdsIssueOwnerLock(r.t, r.database, event.Tx.Conn().PgConn().PID(), blocktexttest.Issue)}
			if deadline, ok := ctx.Deadline(); ok {
				r.open.deadline = time.Until(deadline)
			}
			if err := event.Tx.QueryRow(ctx, `
				select (select setting::bigint from pg_settings where name = 'statement_timeout'),
				       (select setting::bigint from pg_settings where name = 'transaction_timeout'),
				       (select setting::bigint from pg_settings where name = 'idle_in_transaction_session_timeout'),
				       (select setting::bigint from pg_settings where name = 'lock_timeout')
			`).Scan(&r.open.bounds[0], &r.open.bounds[1], &r.open.bounds[2], &r.open.bounds[3]); err != nil {
				return err
			}
			r.open.read = true
		case copyStageMarked:
			if r.open != nil {
				r.open.marked = true
			}
		case copyStageCommitted, copyStageRolledBack:
			var tx largeKeyTx
			if r.open != nil {
				tx, tx.held = *r.open, time.Since(r.lockedAt)
			}
			tx.step, tx.block, tx.ended, tx.version, tx.bytes = event.Step, event.Block, event.Stage, event.Version, event.Bytes
			r.txs, r.open = append(r.txs, tx), nil
		}
	}
	if r.during != nil {
		return r.during(ctx, event)
	}
	return nil
}

func (r *largeKeyTxs) pause(ctx context.Context, tx pgx.Tx, d time.Duration) error {
	from := time.Now()
	_, err := tx.Exec(ctx, `select pg_sleep($1::float8)`, d.Seconds())
	if r.open != nil {
		r.open.paused += time.Since(from)
	}
	return err
}

func (r *largeKeyTxs) of(step, block string) []largeKeyTx { return largeKeyTxsOf(r.txs, step, block) }

func (r *largeKeyTxs) committed(step, block string) bool {
	return slices.ContainsFunc(r.of(step, block), func(tx largeKeyTx) bool { return tx.ended == copyStageCommitted })
}

func largeKeyTxsOf(txs []largeKeyTx, step, block string) []largeKeyTx {
	var of []largeKeyTx
	for _, tx := range txs {
		if tx.step == step && tx.block == block {
			of = append(of, tx)
		}
	}
	return of
}

func endings(txs []largeKeyTx) []string {
	ended := make([]string, len(txs))
	for index, tx := range txs {
		ended[index] = tx.ended
	}
	return ended
}

var largeKeyLine = regexp.MustCompile(`msg="` + regexp.QuoteMeta(oversizedLine) +
	`" artifact=(\S+) block=(\S+) version=(\d+) step=("[^"]*"|\S+) bytes=(\d+) lock_held_ms=(\S+) outcome=("[^"]*"|\S+)`)

func (r *largeKeyTxs) require(t *testing.T, logged string, limits copyLimits, overCap []int64) largeKeyTx {
	t.Helper()
	type line struct {
		block, step, outcome string
		version              int
		bytes                int64
		held                 time.Duration
	}
	var lines []line
	for _, match := range largeKeyLine.FindAllStringSubmatch(logged, -1) {
		if match[1] != r.document {
			continue
		}
		version, _ := strconv.Atoi(match[3])
		bytes, _ := strconv.ParseInt(match[5], 10, 64)
		ms, err := strconv.ParseFloat(match[6], 64)
		if err != nil {
			t.Fatalf("a large key's line gives lock_held_ms %q: %v", match[6], err)
		}
		lines = append(lines, line{match[2], unquotedValue(match[4]), unquotedValue(match[7]), version, bytes, time.Duration(ms * float64(time.Millisecond))})
	}
	if len(r.txs) == 0 {
		t.Fatal("the copy ran no transaction of a large key")
	}
	if len(lines) != len(r.txs) {
		t.Fatalf("the copy logged %d lines of a large key's transaction for the %d transactions the hook recorded:\n%s", len(lines), len(r.txs), linesHolding(logged, oversizedLine))
	}
	var slowest largeKeyTx
	for index, tx := range r.txs {
		got := lines[index]
		t.Logf("the %s of %s@v%d %s in a transaction of its own: %d bytes, the owner lock held %s by the hook, %s of it paused, and %s by its line; %.1f MB a second of work",
			tx.step, tx.block, tx.version, tx.ended, tx.bytes, tx.held.Round(time.Microsecond), tx.paused.Round(time.Microsecond), got.held, tx.rate()/1e6)
		if tx.ended == copyStageCommitted && (slowest.step == "" || tx.rate() < slowest.rate()) {
			slowest = tx
		}
		if got.block != tx.block || got.step != tx.step || got.version != tx.version || got.outcome != tx.ended || got.bytes != tx.bytes {
			t.Errorf("the %s of %s@v%d that %s, %d bytes, logged the line of the %s of %s@v%d that %s, %d bytes",
				tx.step, tx.block, tx.version, tx.ended, tx.bytes, got.step, got.block, got.version, got.outcome, got.bytes)
		}
		if !slices.Contains(overCap, tx.bytes) {
			t.Errorf("the %s of %s gives %d bytes, the bytes of no text over the byte cap the row wrote, %v", tx.step, tx.block, tx.bytes, overCap)
		}
		if diff := (got.held - tx.held).Abs(); diff > max(tx.held/10, time.Millisecond) {
			t.Errorf("the %s of %s logged the owner lock held %s, not within 10 %% of the %s the hook recorded", tx.step, tx.block, got.held, tx.held)
		}
		if !tx.read {
			if tx.ended == copyStageCommitted {
				t.Errorf("the %s of %s committed, and the hook read no bounds of it", tx.step, tx.block)
			}
			continue
		}
		scaled := limits.scaled(tx.bytes)
		deadline := limits.batchDeadline()
		if tx.step == copyStepCheck || tx.step == copyStepVerify {
			deadline = limits.checkDeadline()
		}
		deadline = max(deadline, scaled)
		if want := [4]int64{max(copyStatementBound, scaled).Milliseconds(), max(copyTransactionBound, scaled).Milliseconds(), 200, 500}; tx.bounds != want {
			t.Errorf("the %s of %s ran under the statement, transaction, idle and lock bounds %v ms, want %v ms", tx.step, tx.block, tx.bounds, want)
		}
		if tx.deadline > deadline || tx.deadline < deadline-time.Second {
			t.Errorf("the %s of %s had %s left to its Go deadline at its lock, want at most %s and within a second of it", tx.step, tx.block, tx.deadline, deadline)
		}
		if !tx.owner {
			t.Errorf("the %s of %s did not hold the owner lock of %s", tx.step, tx.block, blocktexttest.Issue)
		}
	}
	return slowest
}

func unquotedValue(value string) string {
	if unquoted, err := strconv.Unquote(value); err == nil {
		return unquoted
	}
	return value
}

var largeWords = strings.Fields(`block text copy holder span version lock owner write read table row the of and a
	café naïve façade über straße señal ação Ωμέγα δέλτα λόγος Ελλάδα Привет мир текст
	日本語 文章 字 中文 テキスト 한국어 글 ✓ → 🙂 🧱`)

func largeText(seed uint64, bytes int) string {
	random := rand.New(rand.NewPCG(seed, seed))
	var text strings.Builder
	text.Grow(bytes)
	for {
		word := largeWords[random.IntN(len(largeWords))]
		if text.Len()+len(word)+1 > bytes {
			break
		}
		text.WriteString(word)
		text.WriteByte(' ')
	}
	text.WriteString(strings.Repeat(".", bytes-text.Len()))
	return text.String()
}

func runeAligned(text string, from, to int) (string, int) {
	for from < len(text) && !utf8.RuneStart(text[from]) {
		from++
	}
	for to > from && to < len(text) && !utf8.RuneStart(text[to]) {
		to--
	}
	return text[from:to], from
}

func spanIn(heldIn, holder string, at int, text string) spanAs {
	return spanAs{heldIn: heldIn, start: utf8.RuneCountInString(holder[:at]), length: utf8.RuneCountInString(text)}
}

func sizedSpan(span spanAs) string {
	if span.heldIn == "" {
		return "its own text " + quotedOf(&span.text)
	}
	return span.String()
}

func requireLargeSpan(t *testing.T, database *store.Store, document, block string, want spanAs) {
	t.Helper()
	if got := readSpan(t, database, document, block, 1); got != want {
		t.Errorf("%s@v1 is stored as %s, want %s", block, sizedSpan(got), sizedSpan(want))
	}
}

func childInHolder(seed uint64) (holder, child string, at int) {
	holder = largeText(seed, oversizedBytes)
	child, at = runeAligned(holder, 1000, 1000+oversizedChildBytes)
	return holder, child, at
}

func substringTexts() (a, b, part string, at int) {
	a, b = largeText(15, oversizedABytes), largeText(16, oversizedBBytes)
	part, at = runeAligned(a, 500, 500+oversizedBBytes)
	return a, b, part, at
}

func newOtherIssueDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	other := blocktexttest.Project + "-2"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
	`, other, blocktexttest.Project); err != nil {
		t.Fatalf("create the issue %s: %v", other, err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $3 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, other, blocktexttest.Project, slug).Scan(&id); err != nil {
		t.Fatalf("create the document %s of %s: %v", slug, other, err)
	}
	return id
}

const (
	atCapChildren = 12
	atCapBatch    = 16
	atCapTicks    = 60
)

func atCapVersion() (ids, texts []string) {
	for number := 1; number <= atCapChildren; number++ {
		ids, texts = append(ids, atCapChild(number)), append(texts, fmt.Sprintf("Short text %03d near the end of its holder.", number))
	}
	tail := "\n" + strings.Join(texts, "\n")
	return append(ids, "h"), append(texts, largeText(17, int(copyByteCap)-len(tail))+tail)
}

func atCapChild(number int) string { return fmt.Sprintf("c%03d", number) }

// A version's holder of multibyte text at the byte cap, copyByteCap bytes, holds atCapChildren short
// texts near its end, written by main's statement: each a span of the holder, whose comparison
// reads the holder's text from its first character to the span's (substr), and the holder itself a
// key within the cap, compared in a locked batch. The copy's batches and the verification's ranges
// that compare many of the short texts at once pass the locked deadline, roll back and halve, down
// to one key, and the copy and the verification end within atCapTicks ticks each. They start at
// atCapBatch rows and keys, not at copyBatchRows and verifyBatchKeys, since each cap over the
// version's 13 keys tries the same batch of all of them again. One key's comparison, of the last
// short text and of the holder, each in a check range of one key and in a read-back of one key, each
// in a locked transaction of the copy (inTx), is then measured from its lock to its commit and
// logged: each fits the locked statement_timeout of copyStatementBound, or the test fails naming the
// cap, which is then lowered. verified_at is set, the rule holds, and C1 and C2 commit, after which
// each text reads back as the old table held it.
func TestOneComparisonAtTheByteCapFitsTheLockedDeadline(t *testing.T) {
	// Not parallel: it times one comparison against copyStatementBound's 500 ms, which the package's parallel tests would load.
	ctx := context.Background()
	database := storetest.Open(t)
	document := newCopyDocument(t, database, "at-the-cap")
	ids, texts := atCapVersion()
	legacyWrite(t, database, document.ID, 1, ids, texts)
	service, _ := copyService(t, database)
	c := &service.blockTextsCopy
	c.limits.batchRows, c.limits.verifyKeys = atCapBatch, atCapBatch
	type ended struct {
		committed, rolledBack, most int
	}
	ends := map[string]*ended{}
	c.duringCopyBatch = func(_ context.Context, event copyEvent) error {
		if event.Artifact == document.ID && (event.Stage == copyStageCommitted || event.Stage == copyStageRolledBack) {
			step := ends[event.Step]
			if step == nil {
				step = &ended{}
				ends[event.Step] = step
			}
			if event.Stage == copyStageRolledBack {
				step.rolledBack++
			} else {
				step.committed, step.most = step.committed+1, max(step.most, event.Rows)
			}
		}
		return nil
	}
	c.duringVerifyRange = c.duringCopyBatch
	loop := &copyLoop{service: service}
	tickUntil := func(what string, done func() bool) {
		t.Helper()
		for range atCapTicks {
			if loop.tick(t); done() {
				return
			}
		}
		t.Fatalf("%s did not end in %d ticks, its batches and ranges halved down to one key: one key at the byte cap of %d bytes (copyByteCap) does not fit the locked deadline, so copyByteCap must be lowered: %s",
			what, atCapTicks, copyByteCap, copyState(t, database))
	}
	tickUntil("the copy of the version", func() bool { return !owedOf(t, database, document.ID) })
	verifyAgain(t, database)
	tickUntil("the verification sweep", func() bool {
		return copyCount(t, database, `select count(*) from document_block_spans_copy where verifying or verified_at is null`) == 0
	})
	for _, step := range slices.Sorted(maps.Keys(ends)) {
		t.Logf("%s: %d transactions committed, the most rows or keys one wrote or compared %d, and %d rolled back past the locked deadline",
			step, ends[step].committed, ends[step].most, ends[step].rolledBack)
	}

	var lockedAt time.Time
	var took time.Duration
	c.duringCopyBatch, c.duringVerifyRange = nil, func(_ context.Context, event copyEvent) error {
		switch event.Stage {
		case copyStageLocked:
			lockedAt = time.Now()
		case copyStageCommitted, copyStageRolledBack:
			took = time.Since(lockedAt)
		}
		return nil
	}
	tick := &copyTick{s: service, c: c, budget: c.limits.perTick()}
	rangeOf := func(from, key copyKeyRef) func() error {
		return func() error {
			result, err := tick.checkRange(ctx, document.ID, from, 1, false)
			if err == nil && (result.compared != 1 || result.last != key || result.mismatched != 0) {
				err = fmt.Errorf("the range compared %d keys, the last %s@v%d, and found %d otherwise, want %s@v%d alike", result.compared, result.last.id, result.last.version, result.mismatched, key.id, key.version)
			}
			return err
		}
	}
	readBackOf := func(key copyKeyRef) func() error {
		return func() error {
			return tick.inTx(ctx, copyTx{step: copyStepCheck, document: document.ID}, func(ctx context.Context, tx pgx.Tx, _ *copyEvent, _ func(string) error) error {
				return readBack(ctx, tx, document.ID, []copyKeyRef{key})
			})
		}
	}
	last, before, holder := copyKeyRef{atCapChild(atCapChildren), 1}, copyKeyRef{atCapChild(atCapChildren - 1), 1}, copyKeyRef{"h", 1}
	for _, one := range []struct {
		what    string
		compare func() error
	}{
		{"a check range of the last short text", rangeOf(before, last)},
		{"a check range of the holder", rangeOf(last, holder)},
		{"a read-back of the last short text", readBackOf(last)},
		{"a read-back of the holder", readBackOf(holder)},
	} {
		took = 0
		err := one.compare()
		t.Logf("one comparison at the byte cap of %d bytes, %s, held the owner lock %s, against the locked statement_timeout of %s",
			copyByteCap, one.what, took.Round(time.Microsecond), copyStatementBound)
		if err != nil || took >= copyStatementBound {
			t.Errorf("one comparison at the byte cap of %d bytes (copyByteCap), %s, took %s under the owner lock and answered %v: it does not fit the locked statement_timeout of %s, so copyByteCap must be lowered",
				copyByteCap, one.what, took, err, copyStatementBound)
		}
	}
	if verified := copyCount(t, database, `select count(*) from document_block_spans_copy where verified_at is not null and not verifying`); verified != 1 {
		t.Error("the verification sweep did not set verified_at")
	}
	requireConsistent(t, database)
	want := textsOf(t, database, oldTextsQuery)
	refstest.ApplyContract(t, database.Pool)
	requireSameTexts(t, "the history after the contract migrations", textsOf(t, database, historyTextsQuery), want)
}

var historyBuilt, historyWithoutReplaysBuilt *blocktexttest.Fixture

func openHistory(t *testing.T) (*store.Store, *blocktexttest.Fixture) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: "the block-text fixture (blocktexttest.History)", Fill: func(_ context.Context, database *store.Store) error {
		historyBuilt = blocktexttest.History(t, database)
		return nil
	}})
	return database, historyBuilt.On(database)
}

func openHistoryWithoutReplays(t *testing.T) (*store.Store, *blocktexttest.Fixture) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: "the block-text fixture (blocktexttest.HistoryWithoutReplays)", Fill: func(_ context.Context, database *store.Store) error {
		historyWithoutReplaysBuilt = blocktexttest.HistoryWithoutReplays(t, database)
		return nil
	}})
	return database, historyWithoutReplaysBuilt.On(database)
}

const copyTicksBound = 400

// historyBatch is the rows and keys a batch of historyCopyService starts at: 2,000 spans of the
// fixture's list of 2,100 items pass the batch's deadline, so a copy that starts at copyBatchRows
// spends about ten ticks of half a second halving its batches.
const historyBatch = 125

func historyCopyService(t *testing.T, database *store.Store) (*Service, *storetest.LockedLog) {
	t.Helper()
	service, logs := copyService(t, database)
	service.blockTextsCopy.limits.batchRows, service.blockTextsCopy.limits.verifyKeys = historyBatch, historyBatch
	return service, logs
}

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

var lockHeldMax = regexp.MustCompile(`msg="dispatch: block texts copied".* lock_held_max_ms=(\d+)`)

type copyLoop struct {
	service *Service
	whole   bool
	cursors BlockIndexCursors
}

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

func (l *copyLoop) untilCopied(t *testing.T, database *store.Store, document string) {
	t.Helper()
	for range copyTicksBound {
		if l.tick(t); !owedOf(t, database, document) {
			return
		}
	}
	t.Fatalf("the copy did not copy %s in %d ticks: %s", document, copyTicksBound, copyState(t, database))
}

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

func ownTexts(ids []string, _ []*string) []refs.BlockSpan { return make([]refs.BlockSpan, len(ids)) }

func requireConsistent(t *testing.T, database *store.Store) {
	t.Helper()
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
}

type textKey struct {
	artifact, block string
	version         int
}

const (
	oldTextsQuery     = `select artifact_id::text, block_id, version, text from document_block_texts`
	historyTextsQuery = `select artifact_id::text, block_id, version, text from document_block_history`
	spansQuery        = `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans`
)

func requireOnlyMissedDeadlines(t *testing.T, what, failed string) {
	t.Helper()
	for line := range strings.Lines(failed) {
		if !strings.Contains(line, "passed its deadline") {
			t.Fatalf("%s logged an unexpected error:\n%s", what, line)
		}
	}
}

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

func quotedOf(text *string) string {
	if text == nil {
		return "a deletion"
	}
	if len(*text) > 80 {
		return fmt.Sprintf("%q… (%d bytes)", (*text)[:80], len(*text))
	}
	return fmt.Sprintf("%q", *text)
}

func keyBlocks(texts map[textKey]*string) []string {
	blocks := make([]string, 0, len(texts))
	for key := range texts {
		blocks = append(blocks, key.block)
	}
	return blocks
}

func copyCount(t *testing.T, database *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", strings.Join(strings.Fields(query), " "), err)
	}
	return count
}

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

func owedOf(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	found, _, _, _ := owedEntry(t, database, document)
	return found
}

func requireRehold(t *testing.T, database *store.Store, document string, version int, since time.Time) {
	t.Helper()
	found, _, rehold, reholdSince := owedEntry(t, database, document)
	switch {
	case !found || derefInt(rehold) != version:
		t.Fatalf("the entry of %s is found %v and names %d in rehold, want version %d", document, found, derefInt(rehold), version)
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

func requireSpan(t *testing.T, database *store.Store, document, block string, version int, want spanAs) {
	t.Helper()
	if got := readSpan(t, database, document, block, version); got != want {
		t.Errorf("%s@v%d is stored as %s, want %s", block, version, got, want)
	}
}

func requireReads(t *testing.T, database *store.Store, document string, version int, want map[string]string) {
	t.Helper()
	got := textsOf(t, database, `select artifact_id::text, block_id, version, text from document_block_history where artifact_id = $1 and version = $2`, document, version)
	for block, text := range want {
		if read := got[textKey{document, block, version}]; read == nil || *read != text {
			t.Errorf("%s@v%d reads %s, want %q", block, version, quotedOf(read), text)
		}
	}
}

func newCopyDocument(t *testing.T, database *store.Store, slug string) *blocktexttest.Document {
	t.Helper()
	return blocktexttest.NewDocument(t, database, slug, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC))
}

func legacyWrite(t *testing.T, database *store.Store, document string, version int, ids, texts []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), refstest.MainE4cb76f8BlockTextsUpsert, document, version, ids, texts); err != nil {
		t.Errorf("write %d block texts at version %d of %s as an earlier build writes them: %v", len(ids), version, document, err)
	}
}

type handBlock struct {
	id       string
	from, to int
}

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

func numberedItem(format string) func(int) string {
	return func(number int) string { return fmt.Sprintf(format, number) }
}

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

func indexHandVersion(ctx context.Context, tx pgx.Tx, document string, number int, markdown string, blocks []handBlock) error {
	rendered := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		rendered[index] = model.ArtifactBlock{ID: block.id, Type: "paragraph", From: block.from, To: block.to}
	}
	_, won, stated, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, document, number, time.Now(), markdown, rendered, nil, nil, text.Origins{}, refs.TypedFacts{})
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

const (
	contractDrained       = "block_texts_contract_1_drained.sql"
	contractDrainedCensus = "block_texts_contract_1_drained.census.sql"
)

func contractCensus(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return copyCount(t, database, refstest.ContractFile(t, contractDrainedCensus))
}

func requireRefusedBy(t *testing.T, err error, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
		t.Fatalf("the contract migration answered %v, want it refused by %s", err, constraint)
	}
}

func vacuumFull(t *testing.T, database *store.Store, table string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "vacuum full "+pgx.Identifier{table}.Sanitize()); err != nil {
		t.Fatalf("vacuum %s: %v", table, err)
	}
}

func verifyAgain(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update document_block_spans_copy set verifying = true, verified_at = null, verify_artifact = null, verify_block = null, verify_version = null
	`); err != nil {
		t.Fatalf("start the verification sweep again: %v", err)
	}
}

const copyLockBound = time.Second

const (
	changedItem = 7
	changedText = "item 0007, which a write changed while the copy held its document's lock"
	readItem    = 3
)

func itemID(number int) string { return fmt.Sprintf("i%04d", number) }

func testConn(t *testing.T, database *store.Store, name string) *pgx.Conn {
	t.Helper()
	conn, err := database.Pool.Dedicated(context.Background(), name)
	if err != nil {
		t.Fatalf("open the connection %s: %v", name, err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

type timedAnswer struct {
	err  error
	took time.Duration
}

func callFrom(conn *pgx.Conn, from time.Time, call func(ctx context.Context, conn *pgx.Conn) error) <-chan timedAnswer {
	answered := make(chan timedAnswer, 1)
	go func() {
		err := call(context.Background(), conn)
		answered <- timedAnswer{err: err, took: time.Since(from)}
	}()
	return answered
}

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

func (c *boundedCalls) write(ctx context.Context, conn *pgx.Conn) error {
	if err := writeVersionAsThisBuild(ctx, conn, c.document, 2, c.markdown, c.blocks); err != nil {
		return err
	}
	return inBothTables(ctx, conn, c.document, itemID(changedItem), 2, changedText)
}

func (c *boundedCalls) startWrite(from time.Time) { c.wrote = callFrom(c.writeConn, from, c.write) }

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

func (c *boundedCalls) requireWithinTheBound(t *testing.T) {
	t.Helper()
	if c.read == nil {
		t.Fatal("no transaction of the copy signalled")
	}
	requireWithinTheBound(t, "the read of a block text", *c.read)
	c.requireWriteWithinTheBound(t)
}

func (c *boundedCalls) requireWriteWithinTheBound(t *testing.T) {
	t.Helper()
	if c.wrote == nil {
		t.Fatal("the write never started: no transaction of the copy signalled")
	}
	const what = "this build's write of the next version, its new history row read back in both tables"
	requireWithinTheBound(t, what, awaitAnswer(t, what, c.wrote, 10*time.Second))
}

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

func inBothTables(ctx context.Context, q store.Queryer, document, block string, version int, want string) error {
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

type pausedWrite struct {
	name     string
	conn     *pgx.Conn
	write    func(ctx context.Context, conn *pgx.Conn) error
	answered <-chan timedAnswer
	queued   <-chan error
}

func pauseFor(t *testing.T, database *store.Store, event copyEvent, writes ...*pausedWrite) {
	t.Helper()
	from := time.Now()
	holder := event.Tx.Conn().PgConn().PID()
	for _, write := range writes {
		write.answered = callFrom(write.conn, from, write.write)
		write.queued = watchBlocked(database, write.conn.PgConn().PID(), holder)
	}
	untilSessionEnded(t, database, holder)
}

func untilSessionEnded(t *testing.T, database *store.Store, holder uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to end the session of the paused transaction, backend %d", holder), func() (int64, bool) {
		left := copyCount(t, database, `select count(*) from pg_stat_activity where pid = $1`, int32(holder))
		return left, left == 0
	})
}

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

func watchBlocked(database *store.Store, waiter, holder uint32) <-chan error {
	seen := make(chan error, 1)
	go func() {
		var watched error
		gaveUp := testwait.InHelper("watchBlocked", fmt.Sprintf("backend %d to wait behind backend %d", waiter, holder), func() bool {
			var blocked, holding bool
			if err := database.Pool.QueryRow(context.Background(), `
				select $2::integer = any(pg_blocking_pids($1::integer)),
				       exists (select from pg_stat_activity where pid = $2 and pid <> pg_backend_pid() and xact_start is not null)
			`, int32(waiter), int32(holder)).Scan(&blocked, &holding); err != nil {
				watched = fmt.Errorf("read whether backend %d waits behind backend %d: %w", waiter, holder, err)
				return true
			}
			if !blocked && !holding {
				watched = fmt.Errorf("backend %d did not wait behind backend %d before that backend's transaction ended", waiter, holder)
			}
			return blocked || !holding
		})
		if watched == nil {
			watched = gaveUp
		}
		seen <- watched
	}()
	return seen
}

var copyBoundSettings = []string{"idle_in_transaction_session_timeout", "lock_timeout", "statement_timeout", "transaction_timeout"}

func requirePoolDefaults(t *testing.T, database *store.Store, after string, want uint32) []uint32 {
	t.Helper()
	what := "after " + after + ", an idle connection in the pool to read the settings on"
	if want != 0 {
		what = fmt.Sprintf("after %s, backend %d among the pool's idle connections", after, want)
	}
	pids := testwait.Until(t, what, func() ([]uint32, bool) {
		pids := readPoolDefaults(t, database, after)
		return pids, len(pids) > 0 && (want == 0 || slices.Contains(pids, want))
	})
	t.Logf("after %s, the %d idle connections of the pool read %v at the session's defaults", after, len(pids), copyBoundSettings)
	return pids
}

func readPoolDefaults(t *testing.T, database *store.Store, after string) []uint32 {
	t.Helper()
	ctx := context.Background()
	conns := database.Pool.AcquireAllIdle(ctx)
	defer func() {
		for _, conn := range conns {
			conn.Release()
		}
	}()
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
	return pids
}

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

func explainOf(ctx context.Context, tx pgx.Tx, statement string, args ...any) (string, error) {
	rows, err := tx.Query(ctx, "explain "+statement, args...)
	if err != nil {
		return "", fmt.Errorf("explain %s: %w", strings.Join(strings.Fields(statement), " "), err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return strings.Join(lines, "\n"), err
}

func spanBlocks(ctx context.Context, q store.Queryer, document string) (map[string]bool, error) {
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

func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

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
