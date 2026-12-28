package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Step 0's setup wait drains each loop the phase feeds that owes work at its start: it reads each
// live document the compaction sweep owes once, waits for each loop to begin draining within its
// step 1 bound, reads its rate from the minute after, and waits for it to reach 0 within its delay
// and twice the time that rate gives its work, or its step 1 bound where that is longer; a loop
// that does not begin draining, or is past its bound, stops the wait naming its numbers and each
// read Dispatch refused, a 404 in a project the reader sees among them, and a copy owing nothing
// waits for nothing. An owed document deleted or with no document row is counted apart, read by
// none and waited for by none; one whose read answers 410, or 404 in a project the reader does not
// see, is set apart by its read and waited for by none; a wait that cannot read which projects
// the reader sees stops, saying so; and a loop the copy's CI lane mode stops, the CI intake while
// no control serves the lane, is recorded not drained, owing 0 and saying why, and waited for by none.
func TestStepZeroDrainsEachLoopsOwedWorkWithinTheBoundItsFirstMinuteGives(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.bindIntakeDurables(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	settle := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `with published as (update events set published_at = now() where published_at is null)
			insert into issue_facts_cursor (name, position) values ('events', (select coalesce(max(id), 0) from events))
			on conflict (name) do update set position = excluded.position`)
		return err
	}
	if err := settle(ctx); err != nil {
		t.Fatal(err)
	}
	var live []string
	owe := func(n int) {
		c.exec(t, `delete from doc_compaction_owed`)
		live = c.documents(t, "CMP", n)
		c.exec(t, `insert into doc_compaction_owed (artifact_id) select unnest($1::uuid[])`, live)
	}
	compactOne := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed
			where artifact_id = (select artifact_id from doc_compaction_owed where artifact_id = any($1::uuid[]) limit 1)`, live)
		return err
	}
	var reads atomic.Int64
	answers := map[string]int{}
	reader := func(_ context.Context, id string) (int, error) {
		reads.Add(1)
		if answer, ok := answers[id]; ok {
			return answer, nil
		}
		return http.StatusOK, nil
	}
	var listed atomic.Int64
	seen := seesAllBut(&listed, "HID")
	sortSetApart := func(debts []backgroundDebt) []backgroundDebt {
		for i := range debts {
			debts[i].SetApart = sortedSetApart(debts[i].SetApart)
		}
		return debts
	}
	drains := drainDefs(2 * time.Minute)
	inactive := backgroundDebt{Loop: "CI intake", Unit: "messages", Skipped: loopDef(t, "CI intake").lane.why}
	sleeps := 0
	clocked := func(work func(ctx context.Context, poll int) error) (func() time.Time, func(context.Context, time.Duration) bool) {
		at, poll := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC), 0
		return func() time.Time { return at }, func(ctx context.Context, d time.Duration) bool {
			at, poll, sleeps = at.Add(d), poll+1, sleeps+1
			if err := work(ctx, poll); err != nil {
				t.Error(err)
			}
			return true
		}
	}

	owe(10)
	c.oweApart(t)
	hidden, gone := c.documents(t, "HID", 1)[0], c.documents(t, "CMP", 1)[0]
	answers[hidden], answers[gone] = http.StatusNotFound, http.StatusGone
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1), ($2)`, hidden, gone)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	now, sleep := clocked(func(ctx context.Context, poll int) error {
		if poll > 20 {
			if err := compactOne(ctx); err != nil {
				return err
			}
		}
		if poll == 20 {
			return settle(ctx)
		}
		return nil
	})
	debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep)
	if err != nil {
		t.Fatalf("a wait whose loops each drain within their bounds answered %v", err)
	}
	one, none := int64(1), int64(0)
	want := []backgroundDebt{
		inactive,
		{Loop: "outbox publisher", Unit: "events", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
		{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 12, Read: 12, OwedDeleted: &one, OwedNoRow: &one, SetApartCount: 2,
			SetApart:          sortedSetApart([]setApartRead{{ID: hidden, Answer: http.StatusNotFound, Project: "HID"}, {ID: gone, Answer: http.StatusGone, Project: "CMP"}}),
			DrainStartSeconds: 100, AfterMinute: 0, RatePerSecond: 0.2, BoundSeconds: 200, WaitedSeconds: 150},
		{Loop: "Legion facts", Unit: "input debts", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
	}
	if debts = sortSetApart(debts); !reflect.DeepEqual(debts, want) || reads.Load() != 12 || listed.Load() != 1 {
		t.Errorf("the wait recorded %+v after %d reads and %d reads of the projects the reader sees, want %+v after 12 and 1", debts, reads.Load(), listed.Load(), want)
	}

	slow := withBound(drains, "compaction sweep", 5*time.Minute)
	owe(10)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll%2 == 0 && (poll <= 12 || poll > 40) {
			return compactOne(ctx)
		}
		return nil
	})
	debts, err = drainSetupDebts(ctx, conn, c.js, slow, reader, seen, 5*time.Second, now, sleep)
	if want := []backgroundDebt{inactive, {Loop: "compaction sweep", Unit: "documents", OwedAtStart: 10, Read: 10, OwedDeleted: &none, OwedNoRow: &none, DrainStartSeconds: 5, AfterMinute: 4, RatePerSecond: 0.1, BoundSeconds: 300, WaitedSeconds: 240}}; err != nil || !reflect.DeepEqual(debts, want) {
		t.Errorf("a loop that drains within its step 1 bound, past the time its rate gives, answered %+v, %v; want %+v", debts, err, want)
	}

	owe(30)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll <= 12 {
			return compactOne(ctx)
		}
		return nil
	})
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: 18 of the 30 documents owed at its start left after 305 s, past its bound of 300 s (0 s before it began draining, then 2 times the time its first minute's 0.20 documents a second gives the work)") {
		t.Errorf("a loop that stops draining after its first minute answered %v, want a stop naming what is left and the bound its rate gives", err)
	}

	owe(10)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll > 120 {
			return compactOne(ctx)
		}
		return nil
	})
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil ||
		len(debts) != 2 || !reflect.DeepEqual(debts[0], inactive) || debts[1].DrainStartSeconds != 600 || debts[1].Left != 0 {
		t.Errorf("documents first due 10 minutes in answered %+v, %v; want them drained, beginning 600 s in", debts, err)
	}

	owe(10)
	now, sleep = clocked(func(context.Context, int) error { return nil })
	missing := func(context.Context, string) (int, error) { return http.StatusNotFound, nil }
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, missing, seen, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: none of the 10 documents owed at its start drained within its begin bound, 18m0s, which covers the server's internal/dispatch/docs.compactMaxTailAge; of its reads, 10 refused: ") ||
		!strings.Contains(err.Error(), live[0]+": answered 404 in project CMP, which the reader sees") {
		t.Errorf("a loop that drains nothing, each read answered 404 in a project the reader sees, answered %v, want a stop at its begin bound naming what it owes and each refusal", err)
	}

	unread := func(context.Context, []string) (map[string]bool, error) { return nil, errors.New("answered 500") }
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, unread, 5*time.Second, now, sleep); err == nil || !strings.Contains(err.Error(), "read which projects the reader sees: answered 500") {
		t.Errorf("a wait whose read of the projects the reader sees failed answered %v, want a stop naming that read", err)
	}

	owe(0)
	c.oweApart(t)
	sleeps = 0
	reads.Store(0)
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil || sleeps != 0 || reads.Load() != 0 ||
		!reflect.DeepEqual(debts, []backgroundDebt{inactive, {Loop: "compaction sweep", Unit: "documents", OwedDeleted: &one, OwedNoRow: &one}}) {
		t.Errorf("a copy owing only a deleted document and an id with no row answered %+v, %v after %d polls and %d reads; want them counted apart and no wait", debts, err, sleeps, reads.Load())
	}

	owe(0)
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil || !reflect.DeepEqual(debts, []backgroundDebt{inactive}) || sleeps != 0 {
		t.Errorf("a copy owing nothing answered %+v, %v after %d polls; want only the CI intake recorded not drained, and no wait", debts, err, sleeps)
	}
}

func TestStepZeroReadsBWithTheEmbeddingQueueAtItsTarget(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `delete from embeddings`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g from generate_series(1, 1500) g`)
	if err := storetest.WithoutStatementTimeout(ctx, c.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
			select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
			from generate_series(1, 2000) g`)
		return err
	}); err != nil {
		t.Fatalf("write 2,000 embedded rows: %v", err)
	}
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	conn := openBackgroundConn(t, c)
	never := func(context.Context, time.Duration) bool { return true }
	quiet := log.New(&bytes.Buffer{}, "", 0)
	if got, err := waitEmbeddingPending(ctx, conn, 2000, 1000, time.Minute, time.Now, never, quiet); err != nil || got != 1500 {
		t.Errorf("step 0 with 1,500 pending and a target of 2,000 answered %d, %v; want 1,500 at once", got, err)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 1200, 1000, 0, time.Now, never, quiet); err == nil || !strings.Contains(err.Error(), "embedding queue: it still holds 1500") {
		t.Errorf("step 0 whose queue never came down to its target answered %v, want a stop naming the embedding queue", err)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 2500, 2000, time.Minute, time.Now, never, quiet); err == nil || !strings.Contains(err.Error(), "below the floor of 2000") {
		t.Errorf("step 0 whose queue holds fewer than its floor answered %v, want a stop naming the floor", err)
	}

	before, _ := c.run(t, backgroundPhaseBefore, "1", "-embed-pending", "2000")
	if before.Embedding == nil || *before.Embedding != (backgroundEmbedding{Pending: 1500, Embedded: 2000}) {
		t.Errorf("the step 0 file holds the embedding queue at %+v, want 1,500 pending and 2,000 embedded", before.Embedding)
	}
	c.exec(t, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.1::real, array[1536])::vector where id in ('owed-1', 'owed-2')`)
	_, _ = c.run(t, backgroundPhaseHeld, "1")
	start, loops := c.run(t, backgroundPhaseStart, "2", "-before", c.file(backgroundPhaseBefore, "1"), "-held", c.file(backgroundPhaseHeld, "1"), "-phase-record", c.phaseRecord(t, 2))
	if start.EmbeddingAtRaise == nil || *start.EmbeddingAtRaise != (backgroundEmbedding{Pending: 1498, Embedded: 2002}) {
		t.Errorf("the start file holds the queue before the raise at %+v, want 1,498 pending and 2,002 embedded (step 5)", start.EmbeddingAtRaise)
	}
	if start.Embedding == nil || start.Embedding.Pending != 3000 || loops["embedding queue"].Owed != 3000 {
		t.Errorf("the start file holds the queue after the raise at %+v (counted %d), want 2 × max(1,500, 1,498) = 3,000 pending", start.Embedding, loops["embedding queue"].Owed)
	}
	if err := runBackground([]string{"-pg-file", c.pgFile, "-phase", backgroundPhaseHeld, "-embed-pending", "2000", "-out", filepath.Join(c.dir, "x.json")}); err == nil {
		t.Error("-embed-pending was taken at a phase other than step 0")
	}
	if err := runBackground([]string{"-pg-file", c.pgFile, "-phase", backgroundPhaseBefore, "-embed-pending", "1000", "-embed-wait", "1ms", "-out", filepath.Join(c.dir, "x.json")}); err == nil || !strings.Contains(err.Error(), "is not above -embed-floor 1000") {
		t.Errorf("-embed-pending at its floor gave %v, want a refusal naming the floor", err)
	}
}

// Step 0's embedding wait logs its first count, then each minute its pending and embedded counts
// and the rate the queue was embedded at since the wait began, and a wait past its bound states
// that rate in its stop, so a queue drained too slowly says how slowly.
func TestStepZeroLogsTheEmbeddingQueueEachMinuteAndItsRate(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `delete from embeddings`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g from generate_series(1, 1500) g`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 200) g`)
	conn := openBackgroundConn(t, c)
	clock := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	sleep := func(context.Context, time.Duration) bool {
		clock = clock.Add(20 * time.Second)
		c.exec(t, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.1::real, array[1536])::vector
			where (kind, id) in (select kind, id from embeddings where embedded_hash is distinct from content_hash order by id limit 100)`)
		return true
	}
	var logged bytes.Buffer
	if got, err := waitEmbeddingPending(ctx, conn, 1100, 0, 30*time.Minute, now, sleep, log.New(&logged, "", 0)); err != nil || got != 1100 {
		t.Fatalf("a queue embedded 100 rows each 20 s answered %d, %v; want 1,100 once it came down to the target", got, err)
	}
	want := "embedding queue: 1500 pending and 200 embedded as the wait for at most 1100 pending begins (floor 0, bound 30m0s)\n" +
		"embedding queue: 1200 pending and 500 embedded after 1m0s, 300 embedded a minute since the wait began\n"
	if logged.String() != want {
		t.Errorf("the wait logged %q, want %q", logged.String(), want)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 100, 0, 30*time.Second, now, sleep, log.New(&bytes.Buffer{}, "", 0)); err == nil ||
		!strings.Contains(err.Error(), "embedding queue: it still holds 900 pending rows after 30s, above the target 100, at 300 embedded a minute since the wait began") {
		t.Errorf("a wait past its bound answered %v, want a stop stating the rate", err)
	}
}

// A seed copy, embedded before the copy, holds no standing backlog, so step 0 reads B with an empty
// queue at its floor of 0; a dump copy's floor of 1,000 still stops the same empty queue, naming it.
func TestStepZeroReadsAnEmptyQueueAtASeedCopysFloorOfZero(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.1::real, array[1536])::vector`)
	conn := openBackgroundConn(t, c)
	never := func(context.Context, time.Duration) bool { return true }
	quiet := log.New(&bytes.Buffer{}, "", 0)
	if got, err := waitEmbeddingPending(ctx, conn, 1500, 0, time.Minute, time.Now, never, quiet); err != nil || got != 0 {
		t.Errorf("a seed copy's step 0 with no pending row answered %d, %v; want 0 at once at the floor of 0", got, err)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 1500, 1000, time.Minute, time.Now, never, quiet); err == nil || !strings.Contains(err.Error(), "it holds 0 pending rows, below the floor of 1000") {
		t.Errorf("a dump copy's step 0 with no pending row answered %v, want a stop naming the floor of 1000", err)
	}
}
