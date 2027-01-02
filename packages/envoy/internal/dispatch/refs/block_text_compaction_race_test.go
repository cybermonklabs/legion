package refs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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
	if _, err := tx.Exec(ctx, `update document_block_versions set texts_written_at = now() - interval '13 hours' where artifact_id = $1`, artifact); err != nil {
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

type compactedTexts struct {
	skipped      []SkippedBlockTexts
	skippedRows  int
	shortened    int64
	versionBytes int64
}

func (c compactedTexts) skippedVersions() []DocumentVersion {
	versions := make([]DocumentVersion, 0, len(c.skipped))
	for _, texts := range c.skipped {
		versions = append(versions, texts.DocumentVersion)
	}
	return versions
}

func compactToTheEnd(t *testing.T, most int, compact func(after BlockTextCompactionCursor) (BlockTextCompactionBatch, error)) (all compactedTexts) {
	t.Helper()
	var cursor BlockTextCompactionCursor
	for batches := range most {
		batch, err := compact(cursor)
		if err != nil {
			t.Fatalf("batch %d: %v", batches, err)
		}
		if batch.Skipped != nil {
			all.skipped = append(all.skipped, *batch.Skipped)
		}
		all.skippedRows += batch.SkippedRows
		all.shortened += batch.Shortened
		all.versionBytes = max(all.versionBytes, batch.VersionBytes)
		if cursor = batch.Next; batch.Done {
			return all
		}
	}
	t.Fatalf("the pass did not reach the end in %d batches: %+v", most, all)
	return all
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
	limits := blockTextCompactionDefaults
	limits.rebuild, limits.loneRebuild, limits.update, limits.transaction = 20*time.Second, 20*time.Second, 20*time.Second, 20*time.Second
	done := make(chan answer, 1)
	go func() {
		batch, err := compactBlockTextsWithin(ctx, database.Pool, BlockTextCompactionCursor{}, limits)
		done <- answer{batch, err}
	}()
	testwait.Until(t, "the pass to wait for the save's row", func() (bool, bool) {
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+`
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
	if result.err != nil || result.batch.Shortened != 0 || result.batch.Skipped != nil {
		t.Fatalf("pass after save: %+v, skipped %+v, %v", result.batch, result.batch.Skipped, result.err)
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
			pass := compactToTheEnd(t, 21, func(after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
				return compactBlockTextsWithin(ctx, database.Pool, after, limits)
			})
			if want := []SkippedBlockTexts{{DocumentVersion: DocumentVersion{artifact, 1}}}; !slices.Equal(pass.skipped, want) || pass.shortened != 1 || pass.skippedRows != 3 {
				t.Errorf("the pass did %+v, want the whole version 1 skipped (3 rows) with no damage, and the one text of version 2 shortened", pass)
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

func damageCompactionVersion(t *testing.T, database *store.Store, artifact string, number int) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `with form as (
			insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select v.id, 2, 2, jsonb_build_array(v.markdown), sha256('another text'::bytea), octet_length(v.markdown)
			from artifact_versions v where v.artifact_id = $1 and v.number = $2 returning version_id)
		update artifact_versions v set markdown = null from form f where v.id = f.version_id`, artifact, number)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("damage version %d: %d rows, %v", number, tag.RowsAffected(), err)
	}
}

func TestBlockTextCompactionGoesPastADamagedVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	damaged, good := strings.Repeat("damaged ", 1000), strings.Repeat("good ", 1000)
	database, artifact := compactionFixture(t, damaged)
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1, 3, $2, '[]', now() - interval '13 hours'), ($1, 4, 'newest', '[]', now() - interval '13 hours')`, artifact, good); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'later', 3, $2), ($1, 'later', 4, 'newest')`, artifact, good); err != nil {
		t.Fatal(err)
	}
	damageCompactionVersion(t, database, artifact, 1)
	pass := compactToTheEnd(t, 6, func(after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
		return CompactBlockTextsBatch(ctx, database.Pool, after)
	})
	if len(pass.skipped) != 1 || pass.skipped[0].DocumentVersion != (DocumentVersion{artifact, 1}) || pass.skipped[0].Block != "" ||
		!store.ReadSQLState(pass.skipped[0].Damage).Is(pgerrcode.DataCorrupted) {
		t.Errorf("skipped %+v, want version 1 once with the server's error", pass.skipped)
	}
	if pass.shortened != 1 {
		t.Errorf("shortened %d texts, want the one of version 3", pass.shortened)
	}
	requireCompactionText(t, database, artifact, damaged, false)
}

func TestBlockTextCompactionReturnsAnErrorThatIsNotOfTheVersion(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ rebuild, code string }{
		"a server without memory": {`raise exception 'no memory is left' using errcode = 'out_of_memory';`, pgerrcode.OutOfMemory},
		"a cancel by a person":    {`perform pg_cancel_backend(pg_backend_pid()); perform pg_sleep(30); return '';`, pgerrcode.QueryCanceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			value := strings.Repeat("kept ", 1000)
			database, artifact := compactionFixture(t, value)
			if _, err := database.Pool.Exec(ctx, `create or replace function artifact_version_text(p_artifact uuid, p_number integer)
				returns text language plpgsql stable strict parallel safe as $$ begin `+tc.rebuild+` end $$`); err != nil {
				t.Fatal(err)
			}
			batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
			if !store.ReadSQLState(err).Is(tc.code) || batch.Skipped != nil {
				t.Errorf("the batch: %+v, %v, want the server's error %s and no version skipped", batch, err, tc.code)
			}
			var place *string
			if err := database.Pool.QueryRow(ctx, `select whole_artifact::text from document_block_text_compaction`).Scan(&place); err != nil || place != nil {
				t.Errorf("the pass keeps the place %v, %v, want none", place, err)
			}
			requireCompactionText(t, database, artifact, value, false)
		})
	}
}

type unmeasuredPool struct {
	*store.Pool
	idle *[]string
}

type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errors.New("the log cannot be read") }

func (p unmeasuredPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "pg_wal_lsn_diff") {
		return unreadRow{}
	}
	return p.Pool.QueryRow(ctx, sql, args...)
}

func (p unmeasuredPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	return idleReadingTx{tx, p.idle}, err
}

type idleReadingTx struct {
	pgx.Tx
	idle *[]string
}

func (tx idleReadingTx) Commit(ctx context.Context) error {
	var idle string
	if err := tx.Tx.QueryRow(ctx, `select current_setting('idle_in_transaction_session_timeout')`).Scan(&idle); err != nil {
		return err
	}
	*tx.idle = append(*tx.idle, idle)
	return tx.Tx.Commit(ctx)
}

func TestBlockTextCompactionSaysWhatItSkippedThoughTheLogCannotBeRead(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("damaged ", 1000)
	database, artifact := compactionFixture(t, value)
	damageCompactionVersion(t, database, artifact, 1)
	var idle []string
	batch, err := CompactBlockTextsBatch(t.Context(), unmeasuredPool{database.Pool, &idle}, BlockTextCompactionCursor{})
	if err != nil || batch.Unmeasured == nil || !batch.Done {
		t.Fatalf("the batch: %+v, %v, want it done, and the unread log beside it", batch, err)
	}
	if batch.Skipped == nil || batch.Skipped.DocumentVersion != (DocumentVersion{artifact, 1}) || batch.Skipped.Damage == nil {
		t.Errorf("the batch says that it skipped %+v, want the damaged version", batch.Skipped)
	}
	if want := []string{"200ms"}; !slices.Equal(idle, want) {
		t.Errorf("the transaction that keeps the place past the version allows itself to stand still for %v, want %v: it holds the pause", idle, want)
	}
}

func requireSkippedText(t *testing.T, batch BlockTextCompactionBatch, err error, artifact string) {
	t.Helper()
	want := SkippedBlockTexts{DocumentVersion: DocumentVersion{artifact, 1}, Block: "block"}
	if err != nil || batch.Shortened != 0 || batch.Skipped == nil || *batch.Skipped != want {
		t.Errorf("the batch: %+v, skipped %+v, %v, want only %+v skipped", batch, batch.Skipped, err, want)
	}
}

type stallingPool struct {
	*store.Pool
	beforeUpdate func(backend int)
}

func (p stallingPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	return stallingTx{tx, p.beforeUpdate}, err
}

type stallingTx struct {
	pgx.Tx
	beforeUpdate func(backend int)
}

func (tx stallingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == shortenBlockTexts {
		var backend int
		if err := tx.Tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
			return pgconn.CommandTag{}, err
		}
		tx.beforeUpdate(backend)
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func TestBlockTextCompactionTriesALoneVersionAgainAfterItsProcessStoodStill(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		stalls, tries int
		shortened     int64
	}{"once": {stalls: 1, tries: 2, shortened: 1}, "each time": {stalls: 2, tries: 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			value := strings.Repeat("kept ", 1000)
			database, artifact := compactionFixture(t, value)
			tries := 0
			pool := stallingPool{database.Pool, func(backend int) {
				if tries++; tries > want.stalls {
					return
				}
				testwait.Eventually(t, "the server to end the idle transaction", func() bool {
					var gone bool
					err := database.Pool.QueryRow(t.Context(), `select not exists (select from pg_stat_activity where pid = $1)`, backend).Scan(&gone)
					return err == nil && gone
				})
			}}
			batch, err := CompactBlockTextsBatch(t.Context(), pool, BlockTextCompactionCursor{})
			if tries != want.tries {
				t.Errorf("the batch tried its update %d times, want %d", tries, want.tries)
			}
			if want.shortened == 0 {
				requireSkippedText(t, batch, err, artifact)
			} else if err != nil || batch.Skipped != nil || batch.Shortened != want.shortened {
				t.Errorf("the batch: %+v, skipped %+v, %v, want its text shortened in the second try", batch, batch.Skipped, err)
			}
			requireCompactionText(t, database, artifact, value, want.shortened == 1)
		})
	}
}

func TestAHeldTextLeavesTheOtherTextsOfItsVersionToThePass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	if _, err := database.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select $1, 'free-' || n, v.number, case when v.number = 1 then $2 else 'newest' end
		from generate_series(1, 5) n, (values (1), (2)) v(number)`, artifact, value); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `select from document_block_texts where artifact_id = $1 and block_id = 'block' and version = 1 for update`, artifact); err != nil {
		t.Fatal(err)
	}
	pass := compactToTheEnd(t, 6, func(after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
		return CompactBlockTextsBatch(ctx, database.Pool, after)
	})
	if want := []SkippedBlockTexts{{DocumentVersion: DocumentVersion{artifact, 1}, Block: "block"}}; !slices.Equal(pass.skipped, want) || pass.shortened != 5 || pass.skippedRows != 1 {
		t.Errorf("the pass did %+v, want the held text alone skipped and the 5 that nobody held shortened", pass)
	}
	requireCompactionText(t, database, artifact, value, false)
}

// A commit that waits holds the shortened rows' locks, and no statement limit ends it.
func TestBlockTextCompactionChecksAShortenedVersionBeforeItsCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("kept ", 1000)
	database, artifact := compactionFixture(t, value)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `select from artifact_versions where artifact_id = $1 and number = 1 for update`, artifact); err != nil {
		t.Fatal(err)
	}
	var holding int
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holding); err != nil {
		t.Fatal(err)
	}
	limits := blockTextCompactionDefaults
	limits.transaction = time.Minute
	type answer struct {
		batch BlockTextCompactionBatch
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		batch, err := compactBlockTextsWithin(ctx, database.Pool, BlockTextCompactionCursor{}, limits)
		done <- answer{batch, err}
	}()
	testwait.Until(t, "the batch to end beside the held version", func() (string, bool) {
		var waits string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(query, '; '), '') from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))`, holding).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(strings.ToLower(waits), "commit") {
			_ = holder.Rollback(ctx)
			t.Fatalf("a commit of the pass waits for the version's row")
		}
		return waits, len(done) > 0
	})
	result := testwait.Receive(t, "the batch beside the held version", done)
	requireSkippedText(t, result.batch, result.err, artifact)
	requireCompactionText(t, database, artifact, value, false)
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
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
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
		begin
			perform set_config('application_name', extract(epoch from current_setting('statement_timeout')::interval
				+ current_setting('idle_in_transaction_session_timeout')::interval)::text, false);
			perform pg_sleep(30);
			return null;
		end $$;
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
	var limits string
	testwait.Until(t, "the pass to hold the row", func() (string, bool) {
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(application_name), '') from pg_stat_activity
			where datname = current_database() and wait_event = 'PgSleep'`).Scan(&limits); err != nil {
			t.Fatal(err)
		}
		return limits, limits != ""
	})
	if bound, err := strconv.ParseFloat(limits, 64); err != nil || bound <= 0 || bound >= 1 {
		t.Errorf("the update and an idle transaction after it may hold the row for %s s together, %v, want under a second", limits, err)
	}
	replacement := strings.Repeat("saved ", 1000)
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, replacement); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the pass that ran out of time", done)
	requireSkippedText(t, result.batch, result.err, artifact)
	requireCompactionText(t, database, artifact, replacement, false)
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
	shorten := func() int64 {
		t.Helper()
		tag, err := database.Pool.Exec(ctx, shortenBlockTexts, []string{artifact}, []string{"block"}, []int{1}, []int{1},
			[]int{len(value)}, []string{fmt.Sprintf("%x", sha256.Sum256([]byte(value)))}, []string{value}, blockTextCompactionVersionAge)
		if err != nil {
			t.Fatal(err)
		}
		return tag.RowsAffected()
	}
	if changed := shorten(); changed != 0 {
		t.Errorf("the update shortened %d texts of a version of eleven hours, want none", changed)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set created_at = now() - interval '13 hours'
		where artifact_id = $1 and number = 1`, artifact); err != nil {
		t.Fatal(err)
	}
	if changed := shorten(); changed != 1 {
		t.Errorf("the same update shortened %d texts of a version of thirteen hours, want 1", changed)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
		where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, value); err != nil {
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
	pass := compactToTheEnd(t, 24, func(after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
		return compactBlockTextsWithin(ctx, database.Pool, after, limits)
	})
	if pass.shortened != 12 || len(pass.skipped) != 0 || pass.skippedRows != 0 {
		t.Errorf("the pass did %+v, want 12 texts shortened and none skipped, since each single-row update fits", pass)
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
			if err := batch.plan(ctx, tx, blockTextCompactionDefaults); err != nil || len(batch.chosen.blocks) != 1 {
				t.Fatalf("plan the old text: chosen=%v, %v", batch.chosen.blocks, err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_text_store set kept_text = $2
				where artifact_id = $1 and block_id = 'block' and version = 1`, artifact, replacement); err != nil {
				t.Fatal(err)
			}
			ranges, err := batch.findRanges(ctx, tx, blockTextCompactionDefaults)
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
	limits.rows, limits.loneRebuild, limits.update, limits.transaction = 2, time.Second, 20*time.Second, 20*time.Second
	pass := compactToTheEnd(t, 11, func(BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
		return compactBlockTextsWithin(ctx, database.Pool, BlockTextCompactionCursor{}, limits)
	})
	if want := []DocumentVersion{{artifact, 1}, {artifact, 1}}; !slices.Equal(pass.skippedVersions(), want) || pass.shortened != 1 {
		t.Errorf("the pass did %+v, want version 1 skipped at each of its two blocks and the one text of version 2 shortened", pass)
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
