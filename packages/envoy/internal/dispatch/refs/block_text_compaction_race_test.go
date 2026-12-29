package refs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func compactionFixture(t *testing.T, value string) (*store.Store, string) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	createReferenceProject(t, tx, "WIND")
	createReferenceIssue(t, tx, "WIND-1", "WIND")
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1, 1, $2, '[]', now() - interval '13 hours'), ($1, 2, 'newest', '[]', now() - interval '13 hours')`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'block', 1, $2), ($1, 'block', 2, 'newest')`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update document_block_text_compaction set paused = false`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return database, artifact
}

func requireCompactionText(t *testing.T, database *store.Store, artifact, want string, marked bool) {
	t.Helper()
	var got string
	var hasMark bool
	if err := database.Pool.QueryRow(t.Context(), `select h.text, b.shortened_version is not null
		from document_block_history h join document_block_texts b using (artifact_id, block_id, version)
		where b.artifact_id = $1 and b.block_id = 'block' and b.version = 1`, artifact).Scan(&got, &hasMark); err != nil {
		t.Fatal(err)
	}
	if got != want || hasMark != marked {
		t.Errorf("version 1: bytes=%d marked=%v, want %d bytes marked=%v", len(got), hasMark, len(want), marked)
	}
}

func TestBlockTextCompactionTakesAnOversizedFirstVersion(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("large ", (2<<20)/6)
	database, artifact := compactionFixture(t, value)
	batch, err := CompactBlockTextsBatch(t.Context(), database.Pool, BlockTextCompactionCursor{})
	if err != nil || batch.Shortened != 1 || batch.Scanned == 0 {
		t.Fatalf("oversized first version: %+v, %v", batch, err)
	}
	requireCompactionText(t, database, artifact, value, true)
}

func TestBlockTextCompactionRechecksASaveAfterWaiting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("original ", 600)
	database, artifact := compactionFixture(t, value)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	replacement := strings.Repeat("replacement ", 500)
	if _, err := writer.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'block', 1, $2) on conflict (artifact_id, block_id, version) do update set kept_text = excluded.kept_text`, artifact, replacement); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		batch BlockTextCompactionBatch
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
		done <- answer{batch, err}
	}()
	testwait.Until(t, "the pass to wait for the save's row", func() (bool, bool) {
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'
			and query like 'update document_block_texts b set%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the pass after the save", done)
	if result.err != nil || result.batch.Shortened != 0 {
		t.Fatalf("pass after save: %+v, %v", result.batch, result.err)
	}
	requireCompactionText(t, database, artifact, replacement, false)
}

// A pass that cannot rebuild one version leaves its texts whole, names it once, and goes on.
func TestBlockTextCompactionGoesPastAVersionThatRunsOutOfTime(t *testing.T) {
	t.Parallel()
	ample := blockTextCompactionDefaults
	ample.rebuild, ample.loneRebuild, ample.update, ample.transaction = 20*time.Second, 20*time.Second, 20*time.Second, 20*time.Second
	statement, transaction := ample, ample
	statement.rebuild, statement.loneRebuild = time.Second, time.Second
	transaction.transaction = time.Second
	for name, limits := range map[string]blockTextCompactionLimits{"statement": statement, "transaction": transaction} {
		t.Run("the "+name+"'s limit", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			slow, later := strings.Repeat("slow ", 1000), strings.Repeat("later ", 1000)
			database, artifact := compactionFixture(t, slow)
			if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`, artifact, later); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
				values ($1, 'block-2', 1, $2), ($1, 'block-2', 2, $3), ($1, 'block-2', 3, 'newest'), ($1, 'block-3', 1, $2), ($1, 'block-3', 2, null)`,
				artifact, slow, later); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
				returns text language plpgsql stable strict parallel safe as $$ begin
					if p_number = 1 then perform pg_sleep(30); end if;
					return (select markdown from public.artifact_versions where artifact_id = p_artifact and number = p_number);
				end $$`); err != nil {
				t.Fatal(err)
			}
			var cursor BlockTextCompactionCursor
			var skipped []DocumentVersion
			var shortened int64
			var skippedRows int
			for batches := 0; ; batches++ {
				if batches > 20 {
					t.Fatal("the pass did not reach the end")
				}
				batch, err := compactBlockTextsWithin(ctx, database.Pool, cursor, limits)
				if err != nil {
					t.Fatalf("batch %d: %v", batches, err)
				}
				if batch.Skipped != nil {
					skipped = append(skipped, *batch.Skipped)
				}
				shortened += batch.Shortened
				skippedRows += batch.SkippedRows
				cursor = batch.Next
				if batch.Done {
					break
				}
			}
			if want := []DocumentVersion{{artifact, 1}}; !slices.Equal(skipped, want) || shortened != 1 || skippedRows != 3 {
				t.Errorf("skipped %v (%d rows) and shortened %d texts, want %v (3 rows) and the one text of version 2", skipped, skippedRows, shortened, want)
			}
			for _, want := range []struct {
				block   string
				version int
				text    string
				marked  bool
			}{{"block", 1, slow, false}, {"block-2", 1, slow, false}, {"block-2", 2, later, true}, {"block-3", 1, slow, false}} {
				var got string
				var marked bool
				if err := database.Pool.QueryRow(ctx, `select h.text, b.shortened_version is not null
					from document_block_history h join document_block_texts b using (artifact_id, block_id, version)
					where b.artifact_id = $1 and b.block_id = $2 and b.version = $3`, artifact, want.block, want.version).Scan(&got, &marked); err != nil {
					t.Fatal(err)
				}
				if got != want.text || marked != want.marked {
					t.Errorf("%s at version %d: %d bytes, marked=%v, want %d and %v", want.block, want.version, len(got), marked, len(want.text), want.marked)
				}
			}
		})
	}
}

func TestBlockTextCompactionGivesOneVersionLongerForItsRebuild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("slow ", 1000)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'saved', 1, $2), ($1, 'saved', 2, 'newest')`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
		returns text language plpgsql stable strict as $$ begin
			perform pg_advisory_xact_lock_shared(7288);
			return (select markdown from public.artifact_versions where artifact_id = p_artifact and number = p_number);
		end $$`); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(7288)`); err != nil {
		t.Fatal(err)
	}
	limits := blockTextCompactionDefaults
	limits.loneRebuild, limits.transaction = time.Minute, time.Minute
	type answer struct {
		batch BlockTextCompactionBatch
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		batch, err := compactBlockTextsWithin(ctx, database.Pool, BlockTextCompactionCursor{}, limits)
		done <- answer{batch, err}
	}()
	testwait.Until(t, "the rebuild to outlast the limit of a batch of many versions", func() (bool, bool) {
		if len(done) > 0 {
			early := <-done
			t.Fatalf("the batch ended before its rebuild could: %+v, %v", early.batch, early.err)
		}
		var outlasts bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
				and clock_timestamp() - query_start > $1::interval)`, limits.rebuild).Scan(&outlasts); err != nil {
			t.Fatal(err)
		}
		return outlasts, outlasts
	})
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = 'saved'
		where artifact_id = $1 and block_id = 'saved' and version = 1`, artifact); err != nil {
		t.Fatalf("a save beside the rebuild: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the batch after its slow rebuild", done)
	if result.err != nil || result.batch.Shortened != 1 || result.batch.Skipped != nil {
		t.Errorf("the batch after its slow rebuild: %+v, %v, want one text shortened and no version skipped", result.batch, result.err)
	}
	requireCompactionText(t, database, artifact, value, true)
}

func TestBlockTextCompactionHoldsASaveUnderASecond(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `create function block_text_compaction_slow() returns trigger language plpgsql as $$
		begin perform pg_sleep(30); return null; end $$;
		create trigger block_text_compaction_slow after update on document_block_texts
		for each row when (new.shortened_version is not null) execute function block_text_compaction_slow()`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		batch BlockTextCompactionBatch
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
		done <- answer{batch, err}
	}()
	testwait.Until(t, "the pass to hold the row", func() (bool, bool) {
		var holds bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and wait_event = 'PgSleep')`).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds, holds
	})
	began := time.Now()
	replacement := strings.Repeat("saved ", 1000)
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, replacement); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(began); waited > 10*time.Second {
		t.Errorf("the save waited %s for the pass, whose update sleeps 30 s", waited)
	}
	if bound := blockTextCompactionDefaults.update + blockTextCompactionIdle; bound >= time.Second {
		t.Errorf("the pass can hold a save for %s, want under a second", bound)
	}
	result := testwait.Receive(t, "the pass that ran out of time", done)
	if want := (DocumentVersion{artifact, 1}); result.err != nil || result.batch.Shortened != 0 || result.batch.Skipped == nil || *result.batch.Skipped != want {
		t.Errorf("the pass that ran out of time: %+v, %v, want version 1 skipped", result.batch, result.err)
	}
	requireCompactionText(t, database, artifact, replacement, false)
}

func TestBlockTextCompactionYieldsToRollbackAndPause(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, blockTextCompactionAdvisoryKey); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), `select pg_advisory_unlock($1)`, blockTextCompactionAdvisoryKey)
	batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || !batch.Busy || batch.Shortened != 0 {
		t.Fatalf("rollback holds the key: %+v, %v", batch, err)
	}
	requireCompactionText(t, database, artifact, value, false)
	if _, err := conn.Exec(ctx, `select pg_advisory_unlock($1)`, blockTextCompactionAdvisoryKey); err != nil {
		t.Fatal(err)
	}
	batch, err = CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || batch.Shortened != 1 {
		t.Fatalf("after rollback releases the key: %+v, %v", batch, err)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = true`); err != nil {
		t.Fatal(err)
	}
	paused, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || !paused.Paused || paused.Shortened != 0 {
		t.Fatalf("pause between batches: %+v, %v", paused, err)
	}
	requireCompactionText(t, database, artifact, value, false)
}

func TestBlockTextCompactionFencesALostLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	fence, err := duty.AdvanceGeneration(ctx, database.Pool, "block-text-compaction-test")
	if err != nil {
		t.Fatal(err)
	}
	fenced, end := duty.WithFence(ctx, fence)
	defer end()
	if _, err := duty.AdvanceGeneration(ctx, database.Pool, "block-text-compaction-test"); err != nil {
		t.Fatal(err)
	}
	if _, err := CompactBlockTextsBatch(fenced, database.Pool, BlockTextCompactionCursor{}); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("old holder: %v, want fenced", err)
	}
	requireCompactionText(t, database, artifact, value, false)
}

func TestBlockTextCompactionWaitsUntilTheVersionIsTwelveHoursOld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("recent ", 700)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set created_at = now() - interval '11 hours'
		where artifact_id = $1 and number = 1`, artifact); err != nil {
		t.Fatal(err)
	}
	batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || batch.Shortened != 0 {
		t.Fatalf("young version: %+v, %v", batch, err)
	}
	requireCompactionText(t, database, artifact, value, false)
	shorten := func(statement string, more ...any) int64 {
		t.Helper()
		tag, err := database.Pool.Exec(ctx, statement, append([]any{[]string{artifact}, []string{"block"}, []int{1}, []int{1},
			[]int{len(value)}, []string{fmt.Sprintf("%x", sha256.Sum256([]byte(value)))}, []string{value}}, more...)...)
		if err != nil {
			t.Fatalf("shorten the text of the young version: %v", err)
		}
		return tag.RowsAffected()
	}
	if changed := shorten(shortenBlockTexts, blockTextCompactionVersionAge); changed != 0 {
		t.Errorf("the update shortened %d texts of a young version, want none", changed)
	}
	if changed := shorten(strings.ReplaceAll(shortenBlockTexts, "and v.created_at <= statement_timestamp() - $8::interval", "")); changed != 1 {
		t.Errorf("control: the update without the age changed %d rows, want 1", changed)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set created_at = now() - interval '13 hours'
		where artifact_id = $1 and number = 1`, artifact); err != nil {
		t.Fatal(err)
	}
	batch, err = CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || batch.Shortened != 1 {
		t.Fatalf("old version: %+v, %v", batch, err)
	}
	requireCompactionText(t, database, artifact, value, true)
}

func TestBlockTextCompactionShrinksABatchBeforeSkippingAVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("A long block whose update takes one tenth of a second. ", 100)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'block-' || lpad(b::text, 2, '0'), v, case when v = 1 then $2 else 'Newest.' end
		from generate_series(2, 12) b cross join generate_series(1, 2) v`, artifact, value); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
		returns text language sql stable strict parallel safe as $$
			select markdown from public.artifact_versions where artifact_id = p_artifact and number = p_number
		$$;
		create function block_text_compaction_row_cost() returns trigger language plpgsql as $$
			begin perform pg_sleep(0.1); return new; end $$;
		create trigger block_text_compaction_row_cost after update on document_block_texts
			for each row when (new.shortened_version is not null) execute function block_text_compaction_row_cost()`); err != nil {
		t.Fatal(err)
	}
	limits := blockTextCompactionDefaults
	limits.rebuild, limits.loneRebuild, limits.transaction, limits.update = 20*time.Second, 20*time.Second, 20*time.Second, time.Second
	var cursor BlockTextCompactionCursor
	var shortened int64
	var skippedRows int
	for batches := 0; ; batches++ {
		if batches == 24 {
			t.Fatal("the pass did not reach the end")
		}
		batch, err := compactBlockTextsWithin(ctx, database.Pool, cursor, limits)
		if err != nil {
			t.Fatalf("batch %d: %v", batches, err)
		}
		if batch.Skipped != nil {
			t.Errorf("batch %d skipped version %+v, whose single-row update fits", batches, *batch.Skipped)
		}
		shortened += batch.Shortened
		skippedRows += batch.SkippedRows
		cursor = batch.Next
		if batch.Done {
			break
		}
	}
	if shortened != 12 || skippedRows != 0 {
		t.Errorf("shortened %d and skipped %d rows, want 12 and 0", shortened, skippedRows)
	}
	var marked int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_block_texts where artifact_id = $1
		and shortened_version is not null`, artifact).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked != 12 {
		t.Errorf("stored %d ranges, want 12", marked)
	}
}

func TestBlockTextCompactionRechecksEligibilityAfterPlanning(t *testing.T) {
	t.Parallel()
	for name, replacement := range map[string]string{
		"a short text":            "short",
		"a protected typed block": ":::ask{#a}\n" + strings.Repeat("Protected ask. ", 400) + "\n:::",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			value := strings.Repeat("Original long paragraph. ", 200) + replacement
			database, artifact := compactionFixture(t, value)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			batch := BlockTextCompactionBatch{}
			chosen, err := batch.plan(ctx, tx, blockTextCompactionDefaults)
			if err != nil || batch.selected != 1 {
				t.Fatalf("plan the old text: selected=%d, %v", batch.selected, err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
				where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, replacement); err != nil {
				t.Fatal(err)
			}
			ranges, err := batch.findRanges(ctx, tx, chosen, blockTextCompactionDefaults)
			if err != nil || len(ranges.blocks) != 0 {
				t.Errorf("find ranges after the save: %d ranges, %v, want none", len(ranges.blocks), err)
			}
		})
	}
}

func TestBlockTextCompactionReachesTheEndWhenEachBatchFollowsARestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	slow, later := strings.Repeat("slow ", 1000), strings.Repeat("later ", 1000)
	database, artifact := compactionFixture(t, slow)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`, artifact, later); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'block-2', 1, $2), ($1, 'block-2', 2, $3), ($1, 'block-2', 3, 'newest')`, artifact, slow, later); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
		returns text language plpgsql stable strict parallel safe as $$ begin
			if p_number = 1 then perform pg_sleep(30); end if;
			return (select markdown from public.artifact_versions where artifact_id = p_artifact and number = p_number);
		end $$`); err != nil {
		t.Fatal(err)
	}
	limits := blockTextCompactionDefaults
	limits.rows, limits.update, limits.transaction = 2, 20*time.Second, 20*time.Second
	var skipped []DocumentVersion
	var shortened int64
	for batches := 0; ; batches++ {
		if batches > 10 {
			t.Fatalf("the pass did not reach the end in %d batches: skipped %v, shortened %d", batches, skipped, shortened)
		}
		batch, err := compactBlockTextsWithin(ctx, database.Pool, BlockTextCompactionCursor{}, limits)
		if err != nil {
			t.Fatalf("batch %d: %v", batches, err)
		}
		if batch.Skipped != nil {
			skipped = append(skipped, *batch.Skipped)
		}
		shortened += batch.Shortened
		if batch.Done {
			break
		}
	}
	if want := []DocumentVersion{{artifact, 1}, {artifact, 1}}; !slices.Equal(skipped, want) || shortened != 1 {
		t.Errorf("skipped %v and shortened %d texts, want version 1 skipped at each of its two blocks and the one text of version 2", skipped, shortened)
	}
}

func TestBlockTextCompactionStandsBackFromAnOpenWriteOfItsPause(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	operator, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Rollback(context.Background())
	if _, err := operator.Exec(ctx, `update document_block_text_compaction set paused = true where singleton`); err != nil {
		t.Fatal(err)
	}
	batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || !batch.Busy || batch.Skipped != nil {
		t.Errorf("a batch beside the open write: %+v, %v, want it to stand back and to skip no version", batch, err)
	}
	requireCompactionText(t, database, artifact, value, false)
}

func TestAPauseWrittenWhileABatchRunsHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `create function block_text_compaction_slow() returns trigger language plpgsql as $$
		begin perform pg_sleep(30); return null; end $$;
		create trigger block_text_compaction_slow after update on document_block_texts
		for each row when (new.shortened_version is not null) execute function block_text_compaction_slow()`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
		done <- err
	}()
	testwait.Until(t, "the batch to run its update", func() (bool, bool) {
		var runs bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and wait_event = 'PgSleep')`).Scan(&runs); err != nil {
			t.Fatal(err)
		}
		return runs, runs
	})
	began := time.Now()
	if _, err := database.Pool.Exec(ctx, `update public.document_block_text_compaction set paused = true where singleton`); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(began); waited > 10*time.Second {
		t.Errorf("the pause waited %s for the batch, whose update sleeps 30 s", waited)
	}
	if err := testwait.Receive(t, "the batch beside the pause", done); err != nil {
		t.Fatal(err)
	}
	batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || !batch.Paused {
		t.Errorf("the batch after the pause: %+v, %v, want paused", batch, err)
	}
	requireCompactionText(t, database, artifact, value, false)
}
