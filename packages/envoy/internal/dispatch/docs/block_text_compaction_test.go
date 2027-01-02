package docs

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func blockTextCompactionDocument(t *testing.T, database *store.Store, blocks int) (string, string) {
	t.Helper()
	value := strings.Repeat("A long past paragraph. ", 250)
	document := createProjectDocument(t, database, value)
	if err := database.Pool.QueryRow(t.Context(), `select artifact_version_text($1, 1)`, document).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, 'Newest text.', '[]')`, document); err != nil {
		t.Fatal(err)
	}
	compactionExec(t, database, `update artifact_versions set created_at = now() - interval '13 hours' where artifact_id = $1`, document)
	compactionExec(t, database, `update document_block_versions set texts_written_at = now() - interval '13 hours' where artifact_id = $1`, document)
	if _, err := database.Pool.Exec(t.Context(), `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 4, '0'), v, case when v = 1 then $2 else 'Newest text.' end
		from generate_series(1, $3::int) b cross join generate_series(1, 2) v`, document, value, blocks); err != nil {
		t.Fatal(err)
	}
	return document, value
}

func twoBatchCompactionDocument(t *testing.T, database *store.Store) {
	t.Helper()
	document, value := blockTextCompactionDocument(t, database, 1)
	if _, err := database.Pool.Exec(t.Context(), `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 4, '0'), v,
			case when v = 1 and b = 300 then $2 else 'Short text.' end
		from generate_series(2, 300) b cross join generate_series(1, 2) v`, document, value); err != nil {
		t.Fatal(err)
	}
}

func compactionMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from document_block_texts where shortened_version is not null`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestBlockTextCompactionLoopStartsPausedResumesAndRepeats(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document, value := blockTextCompactionDocument(t, database, 1)
	logs, logger := testLogger(slog.LevelInfo)
	service := &Service{store: database, logger: logger}
	c := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	leases := excerptLeases(t, database)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.runBlockTextCompaction(ctx, c, leases, duty.FillPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}, time.Minute)
	}()
	defer func() { cancel(); testwait.Receive(t, "the block-text loop to stop", done) }()
	armed := c.AwaitArmed(t, "the paused block-text loop", 1)
	if got := armed[0].Sub(c.Now()); got != time.Minute {
		t.Fatalf("paused retry in %s, want a minute", got)
	}
	if count := compactionMarks(t, database); count != 0 {
		t.Fatalf("the paused loop shortened %d texts", count)
	}
	if compactionLeased(t, database) {
		t.Fatal("the paused loop holds its lease and a connection of the lease pool")
	}
	for range 2 {
		c.Set(armed[0])
		armed = c.AwaitArmed(t, "the block-text loop to remain paused", 1)
	}
	if got := strings.Count(logs.String(), "block text compaction is paused"); got != 1 {
		t.Errorf("the paused loop logged its pause %d times, want once", got)
	}
	if strings.Contains(logs.String(), "block text compaction progress") {
		t.Errorf("the paused loop logged progress without running a batch:\n%s", logs.String())
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = false`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	armed = c.AwaitArmed(t, "the completed block-text pass", 1)
	if got := armed[0].Sub(c.Now()); got != 6*time.Hour {
		t.Fatalf("next pass in %s, want six hours", got)
	}
	if count := compactionMarks(t, database); count != 1 {
		t.Fatalf("resumed loop shortened %d texts, want 1", count)
	}
	var got string
	if err := database.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1 and version = 1`, document).Scan(&got); err != nil || got != value {
		t.Fatalf("read after the pass: %d bytes, %v, want %d bytes", len(got), err, len(value))
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2 where artifact_id = $1 and version = 1`, document, value); err != nil {
		t.Fatal(err)
	}
	compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, 'A third text.', '[]')`, document)
	c.Set(armed[0])
	c.AwaitArmed(t, "the second completed pass", 1)
	if count := compactionMarks(t, database); count != 1 {
		t.Fatalf("the second pass shortened %d texts, want 1", count)
	}
	for _, want := range []string{"shortened=1", "rows_skipped=0", "versions_skipped=0", "artifact=" + document, "block=block-0001", "version=2"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("progress log lacks %q:\n%s", want, logs.String())
		}
	}
}

func TestBlockTextCompactionLoopPacesAndChecksPauseBetweenBatches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	twoBatchCompactionDocument(t, database)
	unpauseCompaction(t, database)
	service := &Service{store: database}
	c := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	leases := excerptLeases(t, database)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.runBlockTextCompaction(ctx, c, leases, steppedPacing, time.Minute)
	}()
	defer func() { cancel(); testwait.Receive(t, "the paced block-text loop to stop", done) }()
	armed := c.AwaitArmed(t, "the wait between batches", 1)
	shortened := compactionMarks(t, database)
	if shortened != 1 || !armed[0].After(c.Now()) {
		t.Fatalf("first batch shortened %d of 2 eligible texts, next due %s, now %s", shortened, armed[0], c.Now())
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = true`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	armed = c.AwaitArmed(t, "the pause after a paced batch", 1)
	if got := compactionMarks(t, database); got != shortened {
		t.Fatalf("the paused batch changed %d texts to %d", shortened, got)
	}
	if got := armed[0].Sub(c.Now()); got != time.Minute {
		t.Fatalf("paused loop retries in %s, want a minute", got)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = false`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	c.AwaitArmed(t, "the resumed pass to finish", 1)
	if got := compactionMarks(t, database); got != 2 {
		t.Fatalf("the resumed pass shortened %d texts, want 2", got)
	}
}

func TestBlockTextCompactionLoopNamesWhatItSkips(t *testing.T) {
	t.Parallel()
	const rebuild = `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
		returns text language plpgsql stable strict parallel safe as $$ begin %s end $$`
	for name, tc := range map[string]struct {
		sql  string
		want []string
	}{
		"a version that is slow to rebuild": {fmt.Sprintf(rebuild, `perform pg_sleep(30); return '';`),
			[]string{"level=WARN", "skipped a version whose rebuild ran out of time", "versions_skipped=1", "versions_damaged=0"}},
		"a damaged version": {fmt.Sprintf(rebuild, `raise exception 'corrupt version text' using errcode = 'XX001';`),
			[]string{"level=ERROR", "skipped a version that cannot be rebuilt", "corrupt version text", "versions_skipped=0", "versions_damaged=1"}},
		"a text that is slow to update": {`create function slow_block_text() returns trigger language plpgsql as $$ begin perform pg_sleep(30); return new; end $$;
			create trigger slow_block_text after update on document_block_texts for each row execute function slow_block_text()`,
			[]string{"level=WARN", "skipped a text whose update ran out of time", "skipped_block=block-0001", "versions_skipped=0", "versions_damaged=0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document, _ := blockTextCompactionDocument(t, database, 1)
			compactionExec(t, database, tc.sql)
			unpauseCompaction(t, database)
			loop := startCompactionLoop(t, database)
			loop.untilFinished(1)
			if got := compactionMarks(t, database); got != 0 {
				t.Errorf("the pass shortened %d texts, want none", got)
			}
			logs := loop.logs.String()
			for _, want := range append(tc.want, "version=1", "rows_skipped=1") {
				if !strings.Contains(logs, want) {
					t.Errorf("the log lacks %q:\n%s", want, logs)
				}
			}
			if got := strings.Count(logs, "skipped_document="+document); got != 1 {
				t.Errorf("the log names the skipped document %d times, want once:\n%s", got, logs)
			}
		})
	}
}

var steppedPacing = duty.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 20}

type compactionLoop struct {
	t       *testing.T
	c       *clocktest.Fake
	logs    *storetest.LockedLog
	began   time.Time
	stopped chan struct{}
	cancel  context.CancelFunc
}

func startCompactionLoop(t *testing.T, database *store.Store) *compactionLoop {
	t.Helper()
	return startPacedCompactionLoop(t, database, steppedPacing)
}

func startPacedCompactionLoop(t *testing.T, database *store.Store, pacing duty.FillPacing) *compactionLoop {
	t.Helper()
	began := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(t.Context())
	logs, logger := testLogger(slog.LevelInfo)
	loop := &compactionLoop{t: t, c: clocktest.New(began), logs: logs, began: began, stopped: make(chan struct{}), cancel: cancel}
	service, leases := &Service{store: database, logger: logger}, excerptLeases(t, database)
	go func() {
		defer close(loop.stopped)
		service.runBlockTextCompaction(ctx, loop.c, leases, pacing, time.Minute)
	}()
	t.Cleanup(loop.stop)
	return loop
}

func (l *compactionLoop) stop() {
	l.cancel()
	testwait.Receive(l.t, "the block-text loop to stop", l.stopped)
}

func (l *compactionLoop) until(what string, done func() bool) time.Duration {
	l.t.Helper()
	for range 200 {
		armed := l.c.AwaitArmed(l.t, "the block-text loop to wait", 1)
		if done() {
			return l.c.Now().Sub(l.began)
		}
		l.c.Set(armed[0])
	}
	l.t.Fatalf("%s did not come in 200 waits, %s after the start:\n%s", what, l.c.Now().Sub(l.began), l.logs.String())
	return 0
}

func (l *compactionLoop) untilFinished(passes int) time.Duration {
	l.t.Helper()
	return l.until(fmt.Sprintf("the end of pass %d", passes), func() bool {
		return strings.Count(l.logs.String(), "block text compaction pass finished") == passes
	})
}

func compactionDocuments(t *testing.T, database *store.Store, count int) (documents []string, value string) {
	t.Helper()
	for range count {
		document, text := blockTextCompactionDocument(t, database, 1)
		documents, value = append(documents, document), text
	}
	slices.Sort(documents)
	return documents, value
}

func fillCompactionBatches(t *testing.T, database *store.Store, document, value string) {
	t.Helper()
	compactionExec(t, database, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 4, '0'), v, case when v = 1 and b = 300 then $2 else 'Short text.' end
		from generate_series(2, 300) b cross join generate_series(1, 2) v`, document, value)
}

func compactionExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func isShortened(t *testing.T, database *store.Store, document, block string) bool {
	t.Helper()
	var shortened bool
	if err := database.Pool.QueryRow(t.Context(), `select shortened_version is not null from document_block_texts
		where artifact_id = $1 and block_id = $2 and version = 1`, document, block).Scan(&shortened); err != nil {
		t.Fatal(err)
	}
	return shortened
}

func makeWholeAgain(t *testing.T, database *store.Store, document, value string) {
	t.Helper()
	compactionExec(t, database, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block-0001' and version = 1`, document, value)
}

func compactionLeased(t *testing.T, database *store.Store) bool {
	t.Helper()
	var leased bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2 and classid = $1::int::oid and objid = hashtext($2)::oid
			and database = (select oid from pg_database where datname = current_database()))`,
		advisorystore.LeaseNamespace, BlockTextCompactionLease).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	return leased
}

func unpauseCompaction(t *testing.T, database *store.Store) {
	t.Helper()
	compactionExec(t, database, `update document_block_text_compaction set paused = false`)
}

func TestBlockTextCompactionGoesOnAtItsPlace(t *testing.T) {
	t.Parallel()
	restart := func(t *testing.T, database *store.Store, loop *compactionLoop) *compactionLoop {
		loop.stop()
		return startCompactionLoop(t, storetest.SecondProcess(t, database))
	}
	for name, interrupt := range map[string]func(*testing.T, *store.Store, *compactionLoop) *compactionLoop{
		"after a restart": restart,
		"after a pause and a restart": func(t *testing.T, database *store.Store, loop *compactionLoop) *compactionLoop {
			compactionExec(t, database, `update document_block_text_compaction set paused = true`)
			loop.until("the pause", func() bool { return strings.Contains(loop.logs.String(), "block text compaction is paused") })
			next := restart(t, database, loop)
			next.until("the pause after the restart", func() bool { return strings.Contains(next.logs.String(), "block text compaction is paused") })
			unpauseCompaction(t, database)
			return next
		},
		"after a lost lease": func(t *testing.T, database *store.Store, loop *compactionLoop) *compactionLoop {
			if _, err := duty.AdvanceGeneration(t.Context(), database.Pool, BlockTextCompactionLease); err != nil {
				t.Fatal(err)
			}
			loop.until("the end of the lost lease", func() bool { return strings.Contains(loop.logs.String(), "ended by a later holder of its lease") })
			return loop
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document, value := blockTextCompactionDocument(t, database, 1)
			fillCompactionBatches(t, database, document, value)
			unpauseCompaction(t, database)
			loop := startCompactionLoop(t, database)
			loop.until("the first batch", func() bool { return isShortened(t, database, document, "block-0001") })
			if isShortened(t, database, document, "block-0300") {
				t.Fatal("the first batch reached the last block, so nothing is left for the next one")
			}
			makeWholeAgain(t, database, document, value)

			next := interrupt(t, database, loop)
			next.until("the rest of the pass", func() bool { return isShortened(t, database, document, "block-0300") })
			if isShortened(t, database, document, "block-0001") {
				t.Error("the pass started again at the first key")
			}
		})
	}
}

func TestBlockTextCompactionGoesOnPastASkippedTextAfterARestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document, value := blockTextCompactionDocument(t, database, 1)
	fillCompactionBatches(t, database, document, value)
	compactionExec(t, database, `create function slow_first_block() returns trigger language plpgsql as $$ begin perform pg_sleep(30); return new; end $$;
		create trigger slow_first_block after update on document_block_texts for each row
			when (new.block_id = 'block-0001') execute function slow_first_block()`)
	unpauseCompaction(t, database)
	loop := startCompactionLoop(t, database)
	loop.until("the skipped text", func() bool { return strings.Contains(loop.logs.String(), "skipped_document="+document) })
	if isShortened(t, database, document, "block-0300") {
		t.Fatal("the batch that skipped the text reached the last block, so nothing is left for the next one")
	}
	loop.stop()
	compactionExec(t, database, `drop trigger slow_first_block on document_block_texts`)

	next := startCompactionLoop(t, storetest.SecondProcess(t, database))
	next.until("the rest of the pass", func() bool { return isShortened(t, database, document, "block-0300") })
	if isShortened(t, database, document, "block-0001") {
		t.Error("the pass started again at the text it had skipped")
	}
}

func TestAShortPassReadsOnlyChangedDocumentsAndTheNextWholeOneReadsTheRest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents, value := compactionDocuments(t, database, 2)
	unchanged, changed := documents[0], documents[1]
	unpauseCompaction(t, database)
	loop := startCompactionLoop(t, database)
	loop.untilFinished(1)
	for _, document := range documents {
		if !isShortened(t, database, document, "block-0001") {
			t.Fatalf("the first pass left the text of %s whole", document)
		}
		makeWholeAgain(t, database, document, value)
	}
	compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, 'A third text.', '[]')`, changed)

	if took := loop.untilFinished(2); took >= 7*time.Hour {
		t.Errorf("the short pass finished %s after the first pass began, want about six hours", took)
	}
	if !isShortened(t, database, changed, "block-0001") {
		t.Error("the short pass left the past text of the changed document whole")
	}
	if isShortened(t, database, unchanged, "block-0001") {
		t.Error("the short pass read a document that did not change")
	}
	finished := linesHolding(loop.logs.String(), "block text compaction pass finished")
	if last := finished[strings.LastIndex(strings.TrimSpace(finished), "\n")+1:]; !strings.Contains(last, " scanned=2 ") {
		t.Errorf("the short pass finished with %q, want the two rows of the changed document scanned", last)
	}

	took := loop.until("the next whole-table pass", func() bool { return isShortened(t, database, unchanged, "block-0001") })
	if took < 7*24*time.Hour || took > 8*24*time.Hour {
		t.Errorf("the whole-table pass read the unchanged document %s after the first one, want seven days", took)
	}
}

func TestAShortPassGoesOnAfterItsLastFinishedDocumentAndTheNextOneFindsWhatChangedBefore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents, value := compactionDocuments(t, database, 2)
	finished, large := documents[0], documents[1]
	fillCompactionBatches(t, database, large, value)
	unpauseCompaction(t, database)
	loop := startCompactionLoop(t, database)
	loop.untilFinished(1)
	makeWholeAgain(t, database, finished, value)
	makeWholeAgain(t, database, large, value)
	compactionExec(t, database, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block-0300' and version = 1`, large, value)
	compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select unnest($1::uuid[]), 3, 'A third text.', '[]'`, documents)
	loop.until("the first batch of the short pass", func() bool { return isShortened(t, database, large, "block-0001") })
	if !isShortened(t, database, finished, "block-0001") || isShortened(t, database, large, "block-0300") {
		t.Fatal("the first batch did not end inside the second document")
	}
	loop.stop()

	compactionExec(t, database, `update document_block_text_compaction set changed_since = changed_since - interval '21 hours',
		changed_began = changed_began - interval '20 hours'`)
	makeWholeAgain(t, database, finished, value)
	makeWholeAgain(t, database, large, value)
	compactionExec(t, database, `update artifact_versions set created_at = now() - interval '15 hours' where artifact_id = $1`, finished)
	compactionExec(t, database, `update document_block_versions set texts_written_at = now() - interval '15 hours' where artifact_id = $1`, finished)

	next := startCompactionLoop(t, storetest.SecondProcess(t, database))
	resumed := next.untilFinished(1)
	if !isShortened(t, database, large, "block-0001") || !isShortened(t, database, large, "block-0300") {
		t.Error("the resumed pass left a text of the document that it had not finished whole")
	}
	if isShortened(t, database, finished, "block-0001") {
		t.Error("the resumed pass started again at its first document")
	}
	if took := next.untilFinished(2) - resumed; took > 7*time.Hour {
		t.Errorf("the next pass finished %s after the resumed one, want about six hours", took)
	}
	if !isShortened(t, database, finished, "block-0001") {
		t.Error("the next pass left a text whole that was written behind the place of the pass before it")
	}
}

func TestASlowlyFailingListOfChangedDocumentsLeavesTheWholeTablePassRunning(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document, value := blockTextCompactionDocument(t, database, 1)
	unpauseCompaction(t, database)
	loop := startPacedCompactionLoop(t, database, duty.FillPacing{Duty: 0.25, WALBytesPerSecond: math.MaxInt64})
	loop.untilFinished(1)
	makeWholeAgain(t, database, document, value)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `lock table document_block_versions in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var holding int
	if err := holder.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holding); err != nil {
		t.Fatal(err)
	}
	loop.c.Advance(8 * 24 * time.Hour)
	storetest.WaitForLockWaiters(t, holder, 1)
	loop.c.Advance(2 * time.Minute)
	var cancelled bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(bool_and(pg_cancel_backend(pid)), false) from pg_stat_activity
		where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, holding).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the list that waits behind the lock: cancelled=%t, %v", cancelled, err)
	}
	whole := loop.until("the whole-table pass", func() bool { return isShortened(t, database, document, "block-0001") })
	if failed := strings.Count(loop.logs.String(), "list the documents changed since the last block text compaction"); failed != 1 {
		t.Fatalf("the whole-table pass ran after %d failed lists, want 1:\n%s", failed, loop.logs.String())
	}

	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	compactionExec(t, database, `update document_block_versions set texts_written_at = now() where artifact_id = $1`, document)
	makeWholeAgain(t, database, document, value)
	short := loop.until("the short pass", func() bool { return isShortened(t, database, document, "block-0001") })
	if waited := short - whole; waited > 2*time.Minute {
		t.Errorf("the short pass ran %s after its list could be read again, want about a minute:\n%s", waited, loop.logs.String())
	}
}

func TestTheBlockTextCompactionGoesOnBesideABusyLog(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	twoBatchCompactionDocument(t, database)
	unpauseCompaction(t, database)
	logs, logger := testLogger(slog.LevelInfo)
	service, leases := &Service{store: database, logger: logger}, excerptLeases(t, database)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockTextCompaction(ctx, leases, duty.FillPacing{Duty: 1, WALBytesPerSecond: 1}, time.Minute)
	}()
	defer func() { cancel(); testwait.Receive(t, "the block-text loop to stop", stopped) }()
	testwait.Eventually(t, "the second batch of a pass whose log is far above its rate", func() bool {
		return strings.Contains(logs.String(), "block text compaction pass finished")
	})
	if strings.Contains(linesHolding(logs.String(), "block text compaction pass finished"), "batches=1 ") {
		t.Fatalf("the pass had no rest between two batches:\n%s", logs.String())
	}
}

func TestAWholeTablePassTriesASkippedTextAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document, _ := blockTextCompactionDocument(t, database, 1)
	compactionExec(t, database, `create function slow_block_text() returns trigger language plpgsql as $$ begin perform pg_sleep(30); return new; end $$;
		create trigger slow_block_text after update on document_block_texts for each row execute function slow_block_text()`)
	unpauseCompaction(t, database)
	loop := startCompactionLoop(t, database)
	loop.untilFinished(1)
	if isShortened(t, database, document, "block-0001") {
		t.Fatal("the slow text was not skipped")
	}
	compactionExec(t, database, `drop trigger slow_block_text on document_block_texts`)

	took := loop.until("the text to be tried again", func() bool { return isShortened(t, database, document, "block-0001") })
	if took < 7*24*time.Hour || took > 8*24*time.Hour {
		t.Errorf("the skipped text was tried again %s after the first pass, want the whole-table pass seven days later", took)
	}
}

func TestTheNextShortPassFindsATextThatBecamePastWhileAPassRan(t *testing.T) {
	t.Parallel()
	for name, short := range map[string]bool{"a whole-table pass": false, "a short pass": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			documents, value := compactionDocuments(t, database, 4)
			replaced, young, rewritten, last := documents[0], documents[1], documents[2], documents[3]
			fillCompactionBatches(t, database, last, value)
			compactionExec(t, database, `delete from document_block_text_store where artifact_id = $1 and version = 2`, replaced)
			versionTurns := func(document, age string) {
				compactionExec(t, database, `update artifact_versions set created_at = now() - $2::interval where artifact_id = $1`, document, age)
				compactionExec(t, database, `update document_block_versions set texts_written_at = now() - $2::interval where artifact_id = $1`, document, age)
			}
			versionTurns(young, "11 hours")
			unpauseCompaction(t, database)
			loop := startCompactionLoop(t, database)
			passes := 1
			if short {
				loop.untilFinished(1)
				passes++
				makeWholeAgain(t, database, last, value)
				compactionExec(t, database, `update document_block_text_store set kept_text = $2
					where artifact_id = $1 and block_id = 'block-0300' and version = 1`, last, value)
				compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
					select unnest($1::uuid[]), 3, 'A third text.', '[]'`, []string{replaced, last})
			}
			loop.until("the first batch of the pass", func() bool { return isShortened(t, database, last, "block-0001") })
			if isShortened(t, database, last, "block-0300") {
				t.Fatal("the pass ended in one batch, so no text can become past while it runs")
			}

			compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 4, 'A new text.', '[]')`, replaced)
			compactionExec(t, database, `insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, 'block-0001', 4, 'A new text.')`, replaced)
			versionTurns(young, "12 hours")
			makeWholeAgain(t, database, rewritten, value)
			compactionExec(t, database, `update document_block_versions set texts_written_at = now() where artifact_id = $1`, rewritten)

			ended := loop.untilFinished(passes)
			for _, document := range []string{replaced, young, rewritten} {
				if isShortened(t, database, document, "block-0001") {
					t.Fatalf("the running pass read %s again", document)
				}
			}
			found := loop.untilFinished(passes + 1)
			if took := found - ended; took > 7*time.Hour {
				t.Errorf("the next pass finished %s after the running one, want about six hours", took)
			}
			for what, document := range map[string]string{"a later version replaced": replaced, "turned twelve hours old": young, "an indexing wrote again": rewritten} {
				if !isShortened(t, database, document, "block-0001") {
					t.Errorf("the next short pass left the text that %s whole", what)
				}
			}
		})
	}
}

func TestAShortPassThatIsDueRunsBeforeTheWholeTablePassIsDone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents, value := compactionDocuments(t, database, 2)
	large, changed := documents[0], documents[1]
	fillCompactionBatches(t, database, large, value)
	unpauseCompaction(t, database)
	loop := startCompactionLoop(t, database)
	loop.until("the first batch", func() bool { return isShortened(t, database, large, "block-0001") })
	makeWholeAgain(t, database, large, value)
	compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, 'A third text.', '[]')`, changed)
	loop.c.Advance(6 * time.Hour)

	loop.until("the short pass", func() bool { return isShortened(t, database, changed, "block-0001") })
	if isShortened(t, database, large, "block-0300") {
		t.Error("the whole-table pass went on before the short pass that was due")
	}
	loop.until("the rest of the whole-table pass", func() bool { return isShortened(t, database, large, "block-0300") })
	if isShortened(t, database, large, "block-0001") {
		t.Error("the whole-table pass lost its place to the short pass")
	}
}

func TestAWholeTablePassEndsWhileEachShortPassTakesLongerThanItsPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents, value := compactionDocuments(t, database, 2)
	for _, document := range documents {
		fillCompactionBatches(t, database, document, value)
		compactionExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, 'A third text.', '[]')`, document)
	}
	unpauseCompaction(t, database)
	logs, logger := testLogger(slog.LevelInfo)
	c := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	newProcess := func() blockTextCompactionRun {
		return blockTextCompactionRun{service: &Service{store: database, logger: logger}, clock: c, pacing: steppedPacing, retry: time.Minute}
	}
	run := newProcess()
	finished := func(pass string) int {
		return strings.Count(linesHolding(logs.String(), "block text compaction pass finished"), "pass=\""+pass+"\"")
	}
	duty.ExclusiveFenced(t.Context(), logger, excerptLeases(t, database), BlockTextCompactionLease, time.Time{}, 0, func(ctx context.Context) {
		run.step(ctx)
		if run.whole == nil {
			t.Fatal("the first batch ended the whole-table pass")
		}
		c.Advance(6 * time.Hour)
		for range 30 {
			ended := finished("changed documents")
			wait, _ := run.step(ctx)
			if finished("whole table") == 1 {
				return
			}
			if finished("changed documents") > ended {
				run = newProcess()
			}
			if run.changed != nil {
				wait = 3 * time.Hour
			}
			c.Advance(wait)
		}
	})
	if short := finished("changed documents"); finished("whole table") != 1 || short == 0 {
		t.Fatalf("%d short passes of over six hours each ended, and the whole-table pass %d times, want it to end between them:\n%s",
			short, finished("whole table"), logs.String())
	}
}

func TestALongRestBetweenTwoBatchesLooksForThePause(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	twoBatchCompactionDocument(t, database)
	unpauseCompaction(t, database)
	loop := startPacedCompactionLoop(t, database, duty.FillPacing{Duty: 1, WALBytesPerSecond: 1})
	for range 2 {
		armed := loop.c.AwaitArmed(t, "a rest of more than a minute", 1)
		if rest := armed[0].Sub(loop.c.Now()); rest != time.Minute || !compactionLeased(t, database) {
			t.Fatalf("the loop looks again in %s, leased=%v, want a minute with its lease", rest, compactionLeased(t, database))
		}
		loop.c.Set(armed[0])
	}
	loop.c.AwaitArmed(t, "the rest to go on", 1)
	if count := compactionMarks(t, database); count != 1 {
		t.Fatalf("%d texts are shortened in the rest after the first batch, want 1", count)
	}
	compactionExec(t, database, `update document_block_text_compaction set paused = true`)
	loop.c.Advance(time.Minute)
	loop.c.AwaitArmed(t, "the paused loop", 1)
	if compactionLeased(t, database) {
		t.Error("the loop keeps its lease a minute after the pause")
	}
}

func TestAPauseThatABatchFindsGivesTheLeaseBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	blockTextCompactionDocument(t, database, 1)
	unpauseCompaction(t, database)
	operator, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = operator.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := operator.Exec(t.Context(), `lock table document_block_text_compaction in exclusive mode;
		update document_block_text_compaction set paused = true`); err != nil {
		t.Fatal(err)
	}
	loop := startCompactionLoop(t, database)
	storetest.WaitForLockWaiters(t, operator, 1)
	if err := operator.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	armed := loop.c.AwaitArmed(t, "the paused block-text loop", 1)
	if compactionLeased(t, database) {
		t.Error("the loop keeps its lease for the wait after a batch that found the pause")
	}
	if count := compactionMarks(t, database); count != 0 {
		t.Errorf("the paused batch shortened %d texts", count)
	}
	unpauseCompaction(t, database)
	loop.c.Set(armed[0])
	loop.untilFinished(1)
	if count := compactionMarks(t, database); count != 1 {
		t.Errorf("the resumed loop shortened %d texts, want 1", count)
	}
}
