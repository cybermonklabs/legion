package docs

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set created_at = now() - interval '13 hours'
		where artifact_id = $1`, document); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 4, '0'), v, case when v = 1 then $2 else 'Newest text.' end
		from generate_series(1, $3::int) b cross join generate_series(1, 2) v`, document, value, blocks); err != nil {
		t.Fatal(err)
	}
	return document, value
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
		service.runBlockTextCompaction(ctx, c, leases, duty.Pacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}, time.Minute)
	}()
	defer func() { cancel(); testwait.Receive(t, "the block-text loop to stop", done) }()
	armed := c.AwaitArmed(t, "the paused block-text loop", 1)
	if got := armed[0].Sub(c.Now()); got != time.Minute {
		t.Fatalf("paused retry in %s, want a minute", got)
	}
	if count := compactionMarks(t, database); count != 0 {
		t.Fatalf("the paused loop shortened %d texts", count)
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
	document, value := blockTextCompactionDocument(t, database, 1)
	if _, err := database.Pool.Exec(t.Context(), `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 4, '0'), v,
			case when v = 1 and b = 300 then $2 else 'Short text.' end
		from generate_series(2, 300) b cross join generate_series(1, 2) v`, document, value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update document_block_text_compaction set paused = false`); err != nil {
		t.Fatal(err)
	}
	service := &Service{store: database}
	c := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	leases := excerptLeases(t, database)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.runBlockTextCompaction(ctx, c, leases, duty.Pacing{Duty: 1, WALBytesPerSecond: 1}, time.Minute)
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

func TestBlockTextCompactionLoopNamesEachSkippedVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document, _ := blockTextCompactionDocument(t, database, 1)
	if _, err := database.Pool.Exec(t.Context(), `update document_block_text_compaction set paused = false;
		create function slow_block_text_compaction() returns trigger language plpgsql as $$ begin perform pg_sleep(30); return new; end $$;
		create trigger slow_block_text_compaction after update on document_block_texts for each row execute function slow_block_text_compaction()`); err != nil {
		t.Fatal(err)
	}
	logs, logger := testLogger(slog.LevelInfo)
	service := &Service{store: database, logger: logger}
	c := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	leases := excerptLeases(t, database)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.runBlockTextCompaction(ctx, c, leases, duty.Pacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}, time.Minute)
	}()
	defer func() { cancel(); testwait.Receive(t, "the block-text loop after skipping a version", done) }()
	c.AwaitArmed(t, "the pass after a slow version to finish", 1)
	if got := compactionMarks(t, database); got != 0 {
		t.Errorf("the slow update committed %d marks, want none", got)
	}
	for _, want := range []string{"artifact=" + document, "version=1", "rows_skipped=1", "versions_skipped=1"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the skipped-version log lacks %q:\n%s", want, logs.String())
		}
	}
	if got := strings.Count(logs.String(), fmt.Sprintf("skipped_document=%s", document)); got != 1 {
		t.Errorf("the log names the skipped document %d times, want once:\n%s", got, logs.String())
	}
}
