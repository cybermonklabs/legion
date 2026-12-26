package docs

import (
	"context"
	"crypto/sha256"
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type rowsReturned struct {
	rows atomic.Int64
}

func (r *rowsReturned) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *rowsReturned) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.rows.Add(data.CommandTag.RowsAffected())
}

func TestTaskIdentityReadsDoNotGrowWithVersionCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Plan\n")
	const steady = ":::plan_task{#steady steps=\"tester\"}\nKeep testing.\n:::\n"
	const fresh = ":::plan_task{#fresh steps=\"tester\"}\nTest the new part.\n:::\n"
	ctx := context.Background()
	for number := 2; number <= 40; number++ {
		markdown := steady
		if number >= 38 {
			markdown += "\n" + fresh
		}
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
			artifactID, number, markdown); err != nil {
			t.Fatalf("seed version %d: %v", number, err)
		}
	}
	sum := sha256.Sum256([]byte(steady))
	if _, err := database.Pool.Exec(ctx, `
		with delta_row as (update artifact_versions set markdown = null where artifact_id = $1 and number = 20 returning id)
		insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		select id, 2, 21, $2::jsonb, $3, $4, 1 from delta_row`,
		artifactID, string(versions.Encode(steady, steady)), sum[:], len(steady)); err != nil {
		t.Fatalf("store version 20 as a delta of version 21: %v", err)
	}
	if filled, err := store.FillTaskRunStarts(ctx, database.Pool); err != nil || filled != 40 {
		t.Fatalf("backfill wrote %d of the 40 earlier-writer versions: %v", filled, err)
	}
	_, listed, err := VersionBlocks(versions.Stored{Text: steady + "\n" + fresh})
	if err != nil {
		t.Fatalf("list the blocks of version 40: %v", err)
	}
	returned := &rowsReturned{}
	traced := storetest.Traced(t, database.Pool, returned, nil)
	const refKey = "DOC-1/plan"
	for _, test := range []struct {
		version    int
		task, want string
	}{
		{9, "steady", "DOC-1/plan#steady@2"},
		{40, "steady", "DOC-1/plan#steady@2"},
		{40, "fresh", "DOC-1/plan#fresh@38"},
	} {
		var blocks []model.ArtifactBlock
		for _, block := range listed {
			if block.ID == test.task {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) != 1 {
			t.Fatalf("fixture lists %d blocks of %s, want 1", len(blocks), test.task)
		}
		before := returned.rows.Load()
		if err := AddVersionTaskIdentities(ctx, traced, artifactID, refKey, test.version, blocks); err != nil {
			t.Fatalf("identify %s at version %d: %v", test.task, test.version, err)
		}
		if blocks[0].BlockID != test.want {
			t.Errorf("%s at version %d has block ID %q, want %q", test.task, test.version, blocks[0].BlockID, test.want)
		}
		rows := returned.rows.Load() - before
		t.Logf("version %d task %s: read %d rows", test.version, test.task, rows)
		if rows != 1 {
			t.Errorf("version %d task %s: read %d rows, want the single predecessor row", test.version, test.task, rows)
		}
	}
}

func TestTaskIdentityFromStoredStartsIsIndependentOfTheBlockIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const versionCount = 40
	const steady = ":::plan_task{#steady steps=\"tester\"}\nKeep testing.\n:::\n"
	const dropped = ":::plan_task{#dropped steps=\"tester\"}\nTest the part that comes and goes.\n:::\n"
	const quoted = ":::plan_task{id=\"step.one\" steps=\"tester\"}\nTest the part whose id takes a quoted attribute.\n:::\n"
	held := func(number int) bool { return number <= 4 || number >= 8 }
	markdownOf := func(number int) string {
		markdown := "# Plan\n\nVersion " + strconv.Itoa(number) + ".\n\n" + steady + "\n" + quoted
		if held(number) {
			markdown += "\n" + dropped
		}
		return markdown
	}
	artifactID := createDocument(t, database, markdownOf(1))
	for number := 2; number <= versionCount; number++ {
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
		`, artifactID, number, markdownOf(number)); err != nil {
			t.Fatalf("seed version %d: %v", number, err)
		}
	}
	if _, err := store.FillTaskRunStarts(ctx, database.Pool); err != nil {
		t.Fatalf("fill task run starts: %v", err)
	}
	for number := 1; number <= versionCount; number++ {
		indexTaskVersion(t, database, artifactID, number, markdownOf(number))
	}
	_, listed, err := VersionBlocks(versions.Stored{Text: markdownOf(versionCount)})
	if err != nil {
		t.Fatalf("list the blocks of version %d: %v", versionCount, err)
	}
	returned := &rowsReturned{}
	traced := storetest.Traced(t, database.Pool, returned, nil)
	const refKey = "DOC-1/plan"
	checkIdentities := func(what string, want map[string]string) {
		t.Helper()
		blocks := slices.Clone(listed)
		before := returned.rows.Load()
		if err := AddVersionTaskIdentities(ctx, traced, artifactID, refKey, versionCount, blocks); err != nil {
			t.Fatalf("identify the tasks %s: %v", what, err)
		}
		identities := make(map[string]string, len(blocks))
		for _, block := range blocks {
			identities[block.ID] = block.BlockID
		}
		if !maps.Equal(identities, want) {
			t.Errorf("%s: identities %v, want %v", what, identities, want)
		}
		if rows := returned.rows.Load() - before; rows != 1 {
			t.Errorf("%s: read %d rows, want the single predecessor row", what, rows)
		}
	}
	want := map[string]string{
		"steady":   refs.BlockAddress(refKey, "steady") + "@1",
		"step.one": refs.BlockAddress(refKey, "step.one") + "@1",
		"dropped":  refs.BlockAddress(refKey, "dropped") + "@8",
	}
	checkIdentities("with every version indexed", want)
	if _, err := database.Pool.Exec(ctx,
		`delete from document_indexed_versions where artifact_id = $1 and version = $2`, artifactID, 20); err != nil {
		t.Fatalf("take version 20 out of the index: %v", err)
	}
	checkIdentities("with version 20 out of the index", want)
	if _, err := database.Pool.Exec(ctx,
		`insert into document_indexed_versions (artifact_id, version) values ($1, $2)`, artifactID, 20); err != nil {
		t.Fatalf("put version 20 back in the index: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from document_block_texts where artifact_id = $1 and block_id = $2`, artifactID, "dropped"); err != nil {
		t.Fatalf("take the rows of dropped out of the index: %v", err)
	}
	checkIdentities("with the rows of dropped out of the index", want)
}

func indexTaskVersion(t *testing.T, database *store.Store, artifactID string, number int, markdown string) {
	t.Helper()
	ctx := context.Background()
	rendered, blocks, err := VersionRenderingBlocks(versions.Stored{Text: markdown})
	if err != nil {
		t.Fatalf("render the blocks of version %d: %v", number, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version %d: %v", number, err)
	}
	defer tx.Rollback(ctx)
	_, won, written, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, artifactID, number, time.Now().UTC(),
		rendered, blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		t.Fatalf("index version %d: %v", number, err)
	}
	if !won {
		t.Fatalf("the index of version %d lost the fence, so it wrote nothing", number)
	}
	if err := graphstore.Caused(ctx, tx, written, graphstore.NoEvent); err != nil {
		t.Fatalf("append what version %d stated: %v", number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version %d: %v", number, err)
	}
}
