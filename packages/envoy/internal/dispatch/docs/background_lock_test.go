//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// quickHold is a limit that a step of these tests keeps, unless pastTheLimit makes it slow.
const quickHold = 400 * time.Millisecond

func pastTheLimit(t *testing.T) {
	t.Helper()
	testwait.Span(t, quickHold+50*time.Millisecond, "a step holds its locks past its limit")
}

// limitSteps lets each step of service hold its locks for hold, and answers the counts of its steps.
func limitSteps(service *Service, hold time.Duration) *metrics.Registry {
	limits := service.store.Pool.TurnLimits()
	limits.Hold = hold
	service.store.Pool.SetTurnLimitsForTest(limits)
	registry := metrics.New()
	service.store.Pool.RegisterTurnMetrics(registry)
	return registry
}

func requireHoldEnds(t *testing.T, counts *metrics.Registry, step string, ended, again int) {
	t.Helper()
	for name, want := range map[string]int{"ended": ended, "ended_again": again} {
		metric := "envoy_dispatch_background_holds_" + name + "_total"
		line := fmt.Sprintf("%s{step=%q} %d\n", metric, step, want)
		if served := string(counts.Text(metric)); !strings.Contains(served, line) {
			t.Fatalf("the metrics lack %q:\n%s", line, linesHolding(served, step))
		}
	}
}

func holdIssue(t *testing.T, database *store.Store, issue string) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of issue %s's owner lock: %v", issue, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold issue %s's owner lock: %v", issue, err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("give issue %s's owner lock back: %v", issue, err)
		}
	}
}

// limitedPass is a document whose passes run in a process with quickHold.
func limitedPass(t *testing.T, slug string, paragraphs int) (*batchedDocument, *loadsThen, *metrics.Registry) {
	t.Helper()
	return limitedPassOf(t, slug, strings.Repeat("A paragraph.\n\n", paragraphs))
}

func limitedPassOf(t *testing.T, slug, markdown string) (*batchedDocument, *loadsThen, *metrics.Registry) {
	t.Helper()
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, slug, markdown)
	passing, loads, _, _ := passingService(t, database)
	passing.reads = newDocumentReads(0)
	loads.document = d.id
	d.watch(passing)
	return d, loads, limitSteps(passing, quickHold)
}

func (d *batchedDocument) requireStopped(ctx context.Context, t *testing.T, what string) {
	t.Helper()
	if indexed, err := d.run(ctx, time.Minute); indexed || !errors.Is(err, errPassUnfinished) {
		t.Fatalf("%s: the run answered indexed=%t (%v), want it to end at the limit", what, indexed, err)
	}
}

func (d *batchedDocument) requirePass(ctx context.Context, t *testing.T, what string) {
	t.Helper()
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("%s: the run answered indexed=%t (%v), want the document indexed", what, indexed, err)
	}
	d.requireIndexed(t, what)
}

func TestAPassTooSlowAtEachSizeHalvesUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	d, _, counts := limitedPass(t, "halves", 24)
	keepRows(t, d.database, d.id, "before", indexRows)
	standing := countRows(t, d.database, "document_blocks", d.id)
	d.passing.blockBatchSize = 16
	d.passing.afterBlockIndexWrite = func(_ string, writes int, _ bool) error {
		if writes > 2 {
			pastTheLimit(t)
		}
		return nil
	}
	for _, size := range []int{16, 8, 4} {
		if got := d.passing.batchSize(d.id); got != size {
			t.Fatalf("a batch has at most %d writes, want %d", got, size)
		}
		d.requireStopped(ctx, t, fmt.Sprintf("batches of %d", size))
		if blocks := countRows(t, d.database, "document_blocks", d.id); blocks != standing || d.batches != 0 {
			t.Fatalf("a batch of %d that ended at the limit left %d blocks and %d commits, want the %d blocks of before and none",
				size, blocks, d.batches, standing)
		}
	}
	d.requirePass(ctx, t, "batches of 2")
	requireHoldEnds(t, counts, "block-index", 3, 1)
	d.passing.afterBlockIndexWrite = nil
	d.requireIndexOfOnePass(t, "after the halved batches", false)
}

// This test runs alone, because the form logs with the process's own logger.
func TestAStepThatEndsAtItsLimitStoresNothingAndIsNamed(t *testing.T) {
	logs, logger := testLogger(slog.LevelWarn)
	usual := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(usual) })
	ctx := testwait.Context(t)
	d, _, counts := limitedPass(t, "named", 12)
	d.passing.blockBatchSize = 8
	d.passing.afterBlockIndexWrite = func(string, int, bool) error {
		pastTheLimit(t)
		return nil
	}
	d.requireStopped(ctx, t, "a pass that is too slow")
	if version := blockIndexAt(t, d.database, d.id); version != nil || countRows(t, d.database, "document_blocks", d.id) != 0 {
		t.Fatalf("a pass that ended at the limit left the index at %v", derefOrNil(version))
	}
	requireHoldEnds(t, counts, "block-index", 1, 0)
	if named := linesHolding(logs.String(), "kept its locks for as long as it may"); !strings.Contains(named, "block-index") || !strings.Contains(named, d.id) {
		t.Fatalf("the log does not name the step and its document: %s", logs.String())
	}
	d.passing.afterBlockIndexWrite = nil
	d.requirePass(ctx, t, "the next try")
	requireHoldEnds(t, counts, "block-index", 1, 0)
}

func TestThreeEndsInARowForOneDocumentRaiseTheSecondCount(t *testing.T) {
	t.Parallel()
	t.Run("with nothing between them", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		d, _, counts := limitedPass(t, "in-a-row", 24)
		d.passing.blockBatchSize = 16
		d.passing.afterBlockIndexWrite = func(string, int, bool) error {
			pastTheLimit(t)
			return nil
		}
		for try, again := range []int{0, 0, 1} {
			d.requireStopped(ctx, t, "a pass that is too slow")
			requireHoldEnds(t, counts, "block-index", try+1, again)
		}
	})
	t.Run("of a read under the lock, with overtaken reads and batches between them", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		d, loads, counts := limitedPass(t, "slow-read", 40)
		d.edit(t, reworded(t, 0, "The first edit."))
		d.passing.blockBatchSize = 4
		for try, again := range []int{0, 0, 1} {
			d.passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
			ended := make(chan struct{})
			loads.after = func() {
				defer close(ended)
				pastTheLimit(t)
			}
			d.requireStopped(ctx, t, "a read under the lock that is too slow")
			requireHoldEnds(t, counts, "block-index", try+1, again)
			testwait.Receive(t, "the stopped read to end", ended)
			d.edit(t, reworded(t, 0, fmt.Sprintf("The edit that gives read %d a version of its own.", try)))

			loads.after = func() {
				loads.after = nil
				d.edit(t, reworded(t, 0, fmt.Sprintf("The edit after end %d.", try)))
			}
			batches := d.batches
			if _, err := d.run(ctx, 0); !errors.Is(err, errPassUnfinished) || d.batches != batches+1 || loads.after != nil {
				t.Fatalf("the overtaken read answered %v after %d batches, want one batch and more to do", err, d.batches-batches)
			}
			if count := d.passing.blockPasses.of(d.id).overtaken; count != 1 {
				t.Fatalf("after the edit during its read the pass counts %d overtaken reads, want 1", count)
			}
		}
	})
}

func requirements(count int) string {
	var text strings.Builder
	for number := range count {
		fmt.Fprintf(&text, ":::requirement{#r%d}\nIt holds.\n:::\n\n", number)
	}
	return text.String()
}

func TestALastBatchOfListedBlocksAloneIsNotStoppedAtTheLimit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	d, _, counts := limitedPassOf(t, "slow-last-batch", requirements(12))
	d.passing.blockBatchSize = 8
	tries := 0
	d.passing.afterBlockIndexWrite = func(_ string, _ int, last bool) error {
		if last {
			tries++
			pastTheLimit(t)
		}
		return nil
	}
	d.requirePass(ctx, t, "a pass whose last batch is slow")
	if tries != 1 || d.batches < 2 {
		t.Fatalf("the pass tried its last batch %d times and wrote %d batches, want one try after an early batch", tries, d.batches)
	}
	requireHoldEnds(t, counts, "block-index", 0, 0)
	const passed = "envoy_dispatch_background_holds_passed_total"
	if served := string(counts.Text(passed)); !strings.Contains(served, passed+"{step=\"block-index\"} 1\n") {
		t.Fatalf("the metrics do not count the one long hold:\n%s", linesHolding(served, "block-index"))
	}
}

func TestALastBatchThatAnEarlyOneCanShortenIsStoppedAndThenSplit(t *testing.T) {
	t.Parallel()
	for _, document := range []struct {
		name, markdown string
		listed         int
	}{
		{"plain blocks alone", strings.Repeat("A paragraph.\n\n", 12), 0},
		{"listed blocks and plain ones", requirements(6) + strings.Repeat("A paragraph.\n\n", 6), 6},
	} {
		t.Run(document.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			d, _, counts := limitedPassOf(t, "split-last-batch", document.markdown)
			d.passing.blockBatchSize = 64
			var last []int
			d.passing.afterBlockIndexWrite = func(_ string, writes int, isLast bool) error {
				if isLast {
					last = append(last, writes)
				}
				if isLast && writes > document.listed {
					pastTheLimit(t)
				}
				return nil
			}
			d.requireStopped(ctx, t, "a pass that is one slow last batch")
			if d.batches != 0 || len(last) != 1 {
				t.Fatalf("the first try wrote %d batches after last batches of %v writes, want it stopped in its last batch", d.batches, last)
			}
			d.requirePass(ctx, t, "the next try")
			if d.batches != 2 || len(last) != 2 || last[1] != document.listed {
				t.Errorf("the next try wrote %d batches, and the last ones had %v writes, want an early batch and then the %d listed blocks alone", d.batches, last, document.listed)
			}
			requireHoldEnds(t, counts, "block-index", 1, 0)
		})
	}
}

func TestAPassEndsBesideEditsAfterABatchThatWasStopped(t *testing.T) {
	t.Parallel()
	for _, last := range []struct {
		name         string
		slowFrom     int // the writes from which a last batch takes too long
		tries, ended int
		passed       int // the holds longer than usual, those that were stopped included
	}{
		{"a last batch that then fits in the limit", 10, 2, 1, 1},
		{"a last batch that never fits", 0, 3, 2, 3},
	} {
		t.Run(last.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			d, _, counts := limitedPassOf(t, "edited-after-a-stop", strings.Repeat("A paragraph.\n\n", 12)+requirements(2))
			d.passing.blockBatchSize = 40
			d.passing.afterBlockIndexWrite = func(_ string, writes int, isLast bool) error {
				if isLast && writes >= last.slowFrom {
					pastTheLimit(t)
				}
				return nil
			}
			d.requireStopped(ctx, t, "a pass that is one slow last batch")
			for range overtakenReadsBeforeLock {
				d.passing.noteOvertaken(d.id)
			}
			for try := 1; ; try++ {
				d.edit(t, reworded(t, 0, fmt.Sprintf("The edit before try %d.", try)))
				d.passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
				indexed, err := d.run(ctx, 0)
				if indexed {
					break
				}
				if !errors.Is(err, errPassUnfinished) || try == last.tries {
					t.Fatalf("try %d, each after an edit of one block, answered indexed=%t (%v) after %d batches, want the index complete by then", try, indexed, err, d.batches)
				}
			}
			d.requireIndexed(t, "after the edits")
			if d.batches != 2 {
				t.Fatalf("the index was complete after %d batches, want an early one with the blocks that no edit touches, and the last one", d.batches)
			}
			requireHoldEnds(t, counts, "block-index", last.ended, 0)
			const passed = "envoy_dispatch_background_holds_passed_total"
			if served, want := string(counts.Text(passed)), fmt.Sprintf("%s{step=\"block-index\"} %d\n", passed, last.passed); !strings.Contains(served, want) {
				t.Fatalf("the metrics lack %q:\n%s", want, linesHolding(served, "block-index"))
			}
		})
	}
}

func TestAPassNamesADocumentOfManyListedBlocks(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service.logger = logger
	listed := func(slug string, count int) string {
		var text strings.Builder
		for number := range count {
			fmt.Fprintf(&text, ":::requirement{#r%d}\nIt holds.\n:::\n\n", number)
		}
		return createOwedDocument(t, database, service, "CORE-1", "", slug, text.String(), "")
	}
	few, many := listed("few", manyListedBlocks), listed("many", manyListedBlocks+1)
	for _, document := range []string{few, many} {
		if indexed, _, err := service.runBlockPass(t.Context(), owedDocument{id: document, version: 1}, nil, time.Minute); err != nil || !indexed {
			t.Fatalf("index %s = %t (%v), want it indexed", document, indexed, err)
		}
	}
	if named := linesHolding(logs.String(), "listed_blocks"); strings.Contains(named, few) || !strings.Contains(named, many) ||
		!strings.Contains(named, fmt.Sprintf("listed_blocks=%d", manyListedBlocks+1)) {
		t.Errorf("the log names other documents than %s with its %d listed blocks:\n%s", many, manyListedBlocks+1, named)
	}
}

func TestOnlyACompleteIndexClearsTheEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	d, _, counts := limitedPass(t, "clears", 12)
	d.passing.blockBatchSize = 8
	slow := func(string, int, bool) error {
		pastTheLimit(t)
		return nil
	}
	d.passing.afterBlockIndexWrite = slow
	for range 2 {
		d.requireStopped(ctx, t, "a pass that is too slow")
	}
	d.passing.afterBlockIndexWrite = nil
	if _, err := d.run(ctx, 0); !errors.Is(err, errPassUnfinished) || d.batches != 1 {
		t.Fatalf("the first quick run answered %v after %d batches, want one early batch", err, d.batches)
	}
	d.requirePass(ctx, t, "the rest of the pass")
	d.edit(t, appended(t, strings.Repeat("One more paragraph.\n\n", 24)))
	d.passing.blockBatchSize = 16
	d.passing.afterBlockIndexWrite = slow
	for try, again := range []int{0, 0, 1} {
		d.requireStopped(ctx, t, "a pass after the complete one")
		requireHoldEnds(t, counts, "block-index", 3+try, again)
	}
}

// quickRounds lets a step give up on the owners that it does not get within a moment.
func quickRounds(service *Service) {
	limits := service.store.Pool.TurnLimits()
	limits.GiveWay, limits.Round = 50*time.Millisecond, 200*time.Millisecond
	service.store.Pool.SetTurnLimitsForTest(limits)
}

func TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	quickRounds(service)
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	author := model.Actor{Kind: "user", ID: "alice"}
	free, _ := commentOnIssueAsThePreviousRelease(t, database, "CORE-2", author, "", "A remark on the free issue.")
	busy, busyEvent := commentOnIssueAsThePreviousRelease(t, database, "CORE-1", author, "", "A remark on the held issue.")
	if _, err := service.blockIndexHorizon().Await(ctx); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	release := holdIssue(t, database, "CORE-1")
	var tick BlockIndexTick
	if full, err := service.readEventsAfterCursor(ctx, &tick); err != nil || !full {
		t.Fatalf("the tick beside the held issue answered full=%t (%v), want more to read", full, err)
	}
	if !commentNamesItsNode(t, database, free) || commentNamesItsNode(t, database, busy) {
		t.Fatal("beside the held issue the tick did not write the node of the free issue's comment alone")
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor != busyEvent-1 {
		t.Fatalf("the cursor stands at %d, want just before event %d, whose comment has no node", cursor, busyEvent)
	}
	release()
	if _, err := service.readEventsAfterCursor(ctx, &tick); err != nil {
		t.Fatalf("the tick after the issue was given back: %v", err)
	}
	if !commentNamesItsNode(t, database, busy) || blockIndexEventCursor(t, database, "") < busyEvent {
		t.Fatalf("the next tick left the comment of event %d without a node", busyEvent)
	}
}

func TestTheObjectPassStaysOwedWhileAnOwnerIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, service := blockIndexService(t)
	quickRounds(service)
	appendIssueEvent(t, database)
	// The pass takes the documents in the order of their addresses.
	addresses := make(map[string]string)
	for _, issue := range []string{"CORE-1", "CORE-2"} {
		var address string
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'CORE', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}') returning ref_key
		`, issue).Scan(&address); err != nil {
			t.Fatalf("write a document of %s with no node: %v", issue, err)
		}
		addresses[issue] = address
	}
	hasNode := func(issue string) bool {
		var found bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = 'artifact' and id = $1)`,
			addresses[issue]).Scan(&found); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the node of %s: %v", addresses[issue], err)
		}
		return found
	}
	if _, err := service.blockIndexHorizon().Await(ctx); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	// The end of a pass is stored in the row of this build's cursor.
	if _, err := service.readEventsAfterCursor(ctx, &BlockIndexTick{}); err != nil {
		t.Fatalf("store this build's event cursor: %v", err)
	}
	release := holdIssue(t, database, "CORE-2")
	ended := make(chan error, 1)
	go func() {
		_, err := service.ReconcileObjectNodes(ctx)
		ended <- err
	}()
	testwait.Eventually(t, "the node of the free issue's document", func() bool { return hasNode("CORE-1") })
	if hasNode("CORE-2") || !objectPassOwed(t, service) {
		t.Fatal("beside the held issue the pass wrote the node of its document, or is no longer owed")
	}
	release()
	if err := testwait.Receive(t, "the pass to end", ended); err != nil {
		t.Fatalf("the object pass: %v", err)
	}
	if !hasNode("CORE-2") || objectPassOwed(t, service) {
		t.Fatal("after the issue was given back the pass left a document without a node, or is still owed")
	}
}

func TestTheCloseOfADeletedRoomEndsAtItsLimitAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	counts := limitSteps(service, quickHold)
	artifactID := documentOfIssue(t, database, service, 1)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	busy, open := service.srv.holdOpen(artifactID, service.srv.GetDoc(artifactID))
	if !open {
		t.Fatal("the document's room is not open")
	}
	free := sync.OnceFunc(busy)
	testcleanup.Add(t, free)
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	service.documentRemoved(ctx, artifactID)
	requireHoldEnds(t, counts, "deleted-room", 1, 0)
	if !service.roomHeld(artifactID) {
		t.Fatal("the close went on while the room was in use")
	}
	free()
	rereadRooms(t, service)
	if service.roomHeld(artifactID) {
		t.Fatal("the reread left the room of the deleted document")
	}
	requireHoldEnds(t, counts, "deleted-room", 1, 0)
}

// TestALongListOfExcerptsIsRecordedInPartsThatStand stops the second step of each of three runs. What the first
// step of a run wrote stands, so the next run goes on from there. But a part does not say that the rest fits in the
// limit, so the three ends are in a row.
func TestALongListOfExcerptsIsRecordedInPartsThatStand(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := blockIndexService(t)
	var cited strings.Builder
	for issue := range 9 {
		fmt.Fprintf(&cited, " dispatch://CORE-%d", 101+issue)
	}
	document := writeIndexedDocument(t, database, writer, "long-list", "This paragraph cites"+cited.String()+".\n")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		with stale as (delete from reference_excerpt_freshness where artifact_id = $1::text::uuid)
		update refs set excerpt_version = null, excerpt_block_id = null, excerpt_text = null
		where from_kind = 'artifact' and from_id = $1::text
	`, document); err != nil {
		t.Fatalf("take the document's excerpts away: %v", err)
	}
	service := newExcerptService(t, database, nil)
	service.excerptBatchSize = 2
	counts := limitSteps(service, quickHold)
	markdown, blocks, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	mentions := refs.NewReader(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, "artifact", document, testOrigins).Mentions(markdown)
	excerpts := refs.MentionExcerpts(markdown, blockOffsetsOf(blocks), mentions, testOrigins)
	record := func() (excerptRecordOutcome, error) {
		return service.recordReconciledExcerpts(ctx, refs.ExcerptDrift{FromID: document, Version: 1}, excerpts, &markdown, DocumentStamp{}, pmdoc.ServedSchema())
	}
	requireWritten := func(what string, want int, fresh bool) {
		t.Helper()
		var written, all int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where excerpt_version = 1 and excerpt_text is not null), count(*)
			from refs where from_kind = 'artifact' and from_id = $1`, document).Scan(&written, &all); err != nil {
			t.Fatal(err)
		}
		if freshness := excerptFreshnessOf(t, database, document); written != want || all != 9 || (freshness != nil) != fresh {
			t.Fatalf("%s: %d of %d excerpts stand, and the document is fresh at %v; want %d of 9, and it fresh: %t", what, written, all, derefOrNil(freshness), want, fresh)
		}
	}

	steps := 0
	service.afterExcerptLock = func(string) {
		if steps++; steps%2 == 0 {
			pastTheLimit(t)
		}
	}
	for run := 1; run <= 3; run++ {
		if _, err := record(); !stoppedAtLimit(err) {
			t.Fatalf("run %d answered %v, want its second step stopped at the limit", run, err)
		}
		requireWritten(fmt.Sprintf("after run %d", run), 2*run, false)
	}
	requireHoldEnds(t, counts, "reference-excerpts", 3, 1)
	service.afterExcerptLock = nil
	if outcome, err := record(); err != nil || outcome != excerptRecorded {
		t.Fatalf("the run with no stop answered %v (%v), want the excerpts recorded", outcome, err)
	}
	requireWritten("after the run with no stop", 9, true)
}

func TestThreeEndsInARowAreCountedForADocumentPutOffBeforeTheServerStarted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "put-off", "This paragraph cites dispatch://CORE-101.\n")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1
	`, document); err != nil {
		t.Fatalf("owe the document's mentions: %v", err)
	}
	for range 10 {
		if err := refs.DeferExcerptsAt(ctx, database.Pool, document, 1, time.Minute, referenceExcerptRetryCeiling, nil); err != nil {
			t.Fatalf("put the document off: %v", err)
		}
	}
	if wait := time.Until(backoffRetryAt(t, database, document)); wait < referenceExcerptRetryCeiling-time.Minute {
		t.Fatalf("the document waits %s, want the longest wait: this test proves nothing", wait)
	}

	started := newExcerptService(t, database, nil)
	counts := limitSteps(started, quickHold)
	started.afterExcerptLock = func(string) { pastTheLimit(t) }
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		started.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{minGap: 10 * time.Millisecond, retryBase: 50 * time.Millisecond})
	})
	const again = "envoy_dispatch_background_holds_ended_again_total"
	testwait.Eventually(t, "the third end in a row to be counted", func() bool {
		return !strings.Contains(string(counts.Text(again)), again+"{step=\"reference-excerpts\"} 0\n")
	})
}

func (u *ownerLockTracer) holding() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.open) > 0
}

func TestAPassThatWritesLittleOutsideTheLockReadsUnderItMoreOften(t *testing.T) {
	t.Parallel()
	const outside, locked, quiet = 'o', 'L', 'q'
	for name, reads := range map[string]string{
		"each read under the lock takes one off": "oooLooLoLLL",
		"a full batch without one starts again":  "oooLooLqoooL",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, writer := batchService(t)
			d := newBatchedDocument(t, database, writer, "little-outside", strings.Repeat("A paragraph.\n\n", 120))
			passing, loads, statements, _ := passingService(t, database)
			d.watch(passing)
			passing.blockBatchSize = 4
			passing.reads = newDocumentReads(0)
			loads.document = d.id
			edits, underLock := 0, 0
			// Every paragraph is in the index already, so a read that an edit overtakes adds none.
			rewordAll := func() {
				edits++
				d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
					for index, paragraph := range paragraphNodes(tree) {
						paragraph.Children = parsedNodes(t, fmt.Sprintf("Paragraph %d of edit %d.", index, edits))[0].Children
					}
					return tree
				})
			}
			if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
				t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
			}
			rewordAll()
			for index, read := range reads {
				loaded := false
				loads.after = func() {
					loads.after, loaded = nil, true
					// Under the pass's lock the edit would wait for the pass, which waits here.
					if read == outside && !statements.holding() {
						rewordAll()
					}
				}
				if read == locked {
					rewordAll()
				}
				batches := d.batches
				if _, err := d.run(ctx, 0); !errors.Is(err, errPassUnfinished) || !loaded {
					t.Fatalf("read %d of %s answered %v, loaded=%t, want the document loaded and more to do", index+1, reads, err, loaded)
				}
				documents, _ := readsUnderTheLock(statements)
				if got := documents > underLock; got != (read == locked) {
					t.Fatalf("read %d of %s was made under the lock: %t", index+1, reads, got)
				}
				underLock = documents
				if wrote := d.batches > batches; wrote != (read != outside) {
					t.Fatalf("read %d of %s wrote a batch: %t", index+1, reads, wrote)
				}
			}
			if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
				t.Fatalf("once the writer stopped the pass answered indexed=%t (%v)", indexed, err)
			}
			d.requireIndexed(t, "once the writer stopped")
		})
	}
}
