package docs

import (
	"context"
	"crypto/sha256"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// rowsReturned counts the rows the statements on the pool it traces whose SQL holds in returned.
// The driver receives a statement's whole result, rows its reader never scans included, so the
// count is the stored text a read moved, not the text it parsed.
type rowsReturned struct {
	in   string
	rows atomic.Int64
}

type countedStatement struct{}

func (r *rowsReturned) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.in == "" || strings.Contains(data.SQL, r.in) {
		return context.WithValue(ctx, countedStatement{}, true)
	}
	return ctx
}

func (r *rowsReturned) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if counted, _ := ctx.Value(countedStatement{}).(bool); counted {
		r.rows.Add(data.CommandTag.RowsAffected())
	}
}

// A task's identity reads back only through the versions that still hold it. The document's block
// index holds no version, so the read walks the stored versions. At version 40, a task first
// written at version 38 reads its first page, versions 32 to 39, rather than all 39 earlier
// versions; a task held since version 2 reads back to version 2 across pages of 8, 16 and the 15
// left, every earlier version once. Version 20 is stored as a delta of version 21, as the versions
// accessor stores an earlier version (versions.TextOf), and the walk reads its text through that
// delta: a walk that reads the stored markdown alone stops at it, and dates steady from 21.
func TestATaskIdentityReadsOnlyTheHistoryItWalks(t *testing.T) {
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
	_, listed, err := VersionBlocks(artifactID, versions.Stored{Text: steady + "\n" + fresh})
	if err != nil {
		t.Fatalf("list the blocks of version 40: %v", err)
	}
	returned := &rowsReturned{in: "artifact_version_text("}
	traced := storetest.Traced(t, database.Pool, returned, nil)
	const refKey = "DOC-1/plan"
	for _, test := range []struct {
		task, start string
		rows        int64
	}{
		{"fresh", "@38", 8},
		{"steady", "@2", 39},
	} {
		var blocks []model.ArtifactBlock
		for _, block := range listed {
			if block.ID == test.task {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) != 1 {
			t.Fatalf("version 40 lists %d blocks of %s, want 1", len(blocks), test.task)
		}
		before := returned.rows.Load()
		if err := AddVersionTaskIdentities(ctx, traced, artifactID, refKey, 40, blocks); err != nil {
			t.Fatalf("identify %s: %v", test.task, err)
		}
		if want := refs.BlockAddress(refKey, test.task) + test.start; blocks[0].BlockID != want {
			t.Errorf("%s's block ID is %q, want %q", test.task, blocks[0].BlockID, want)
		}
		if rows := returned.rows.Load() - before; rows != test.rows {
			t.Errorf("identifying %s returned %d stored versions, want %d", test.task, rows, test.rows)
		}
	}
}

func TestTaskIdentitiesUseQualifiedIndexOrSavedStarts(t *testing.T) {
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
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, versions.DeleteVersionsOf, artifactID); err != nil {
		t.Fatal(err)
	}
	author := []model.Actor{{Kind: "user", ID: "alice"}}
	for number := 1; number <= versionCount; number++ {
		source := markdownOf(number)
		tree, err := pmdoc.ParseRendering(source)
		if err != nil {
			t.Fatalf("parse version %d: %v", number, err)
		}
		_, save, err := versionInsert(artifactID, source, author, number, time.Now(), false, nil, 0,
			renderStampOf(nil, artifactID, renderedTree{tree: tree}, pmdoc.ServedSchema()), pmdoc.DocumentSince(tree), nil)
		if err != nil {
			t.Fatalf("prepare version %d: %v", number, err)
		}
		if err := write(ctx, tx, save); err != nil {
			t.Fatalf("store version %d: %v", number, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for number := 1; number <= versionCount; number++ {
		indexTaskVersion(t, database, artifactID, number, markdownOf(number))
	}
	_, listed, err := VersionBlocks(artifactID, versions.Stored{Text: markdownOf(versionCount)})
	if err != nil {
		t.Fatalf("list the blocks of version %d: %v", versionCount, err)
	}
	returned := &rowsReturned{in: "artifact_version_text("}
	traced := storetest.Traced(t, database.Pool, returned, nil)
	const refKey = "DOC-1/plan"
	check := func(what string, want map[string]string, wantBodies int64) {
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
		if bodies := returned.rows.Load() - before; bodies != wantBodies {
			t.Errorf("%s returned %d earlier version bodies, want %d", what, bodies, wantBodies)
		}
	}
	want := map[string]string{
		"steady":   refs.BlockAddress(refKey, "steady") + "@1",
		"step.one": refs.BlockAddress(refKey, "step.one") + "@1",
		"dropped":  refs.BlockAddress(refKey, "dropped") + "@8",
	}
	check("from the whole qualified index, with one restart boundary", want, 1)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set renderer_version=null
		where artifact_id=$1 and number=20`, artifactID); err != nil {
		t.Fatal(err)
	}
	check("from a whole index with an unqualified version", want, 2)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set renderer_version=$2
		where artifact_id=$1 and number=20`, artifactID, pmdoc.RendererVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from document_indexed_versions where artifact_id = $1 and version = $2`, artifactID, 20); err != nil {
		t.Fatalf("take version 20 out of the index: %v", err)
	}
	check("with version 20 out of the index", want, 39)
	if _, err := database.Pool.Exec(ctx,
		`insert into document_indexed_versions (artifact_id, version) values ($1, $2)`, artifactID, 20); err != nil {
		t.Fatalf("put version 20 back in the index: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from document_block_texts where artifact_id = $1 and block_id = $2`, artifactID, "dropped"); err != nil {
		t.Fatalf("take the rows of dropped out of the index: %v", err)
	}
	check("with the rows of dropped out of the index", want, 39)
	for number := 1; number <= versionCount; number++ {
		ids, err := versions.StoredPlanTaskIDs(markdownOf(number))
		if err != nil {
			t.Fatalf("read the tasks of version %d: %v", number, err)
		}
		starts, err := versions.TaskRunStartsForWrite(ctx, database.Pool, artifactID, number, ids, nil)
		if err != nil {
			t.Fatalf("compute the task run starts of version %d: %v", number, err)
		}
		if _, err := database.Pool.Exec(ctx, `update artifact_version_forms f set task_run_starts = $3::jsonb
			from artifact_versions v where f.version_id = v.id and v.artifact_id = $1 and v.number = $2`, artifactID, number, starts); err != nil {
			t.Fatalf("store the task run starts of version %d: %v", number, err)
		}
	}
	saved, _, err := versions.ReadTaskRunStarts(ctx, database.Pool, artifactID, versionCount)
	if err != nil || !maps.Equal(saved, map[string]int{"steady": 1, "step.one": 1, "dropped": 8}) {
		t.Fatalf("the writer stored %v at version %d: %v", saved, versionCount, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from document_indexed_versions
		where artifact_id=$1 and version < $2`, artifactID, versionCount); err != nil {
		t.Fatal(err)
	}
	check("with saved starts and only the latest version indexed", want, 1)
	if _, err := database.Pool.Exec(ctx, `update artifact_version_forms f
		set task_run_starts=jsonb_set(f.task_run_starts, '{steady}', '2')
		from artifact_versions v where f.version_id=v.id and v.artifact_id=$1 and v.number=20`, artifactID); err != nil {
		t.Fatal(err)
	}
	check("with one conflicting saved start", want, 39)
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
	_, won, written, err := refsindex.IndexBlocks(ctx, tx, versions.HeadForm, artifactID, number, time.Now().UTC(),
		rendered, blockOffsetsOf(blocks), nil, nil, text.Origins{}, refs.TypedFacts{})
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
