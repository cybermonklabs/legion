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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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
	_, listed, err := VersionBlocks(versions.Stored{Text: steady + "\n" + fresh})
	if err != nil {
		t.Fatalf("list the blocks of version 40: %v", err)
	}
	returned := &rowsReturned{in: "artifact_versions"}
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

// A task identity of a document whose block index holds every version reads the index and no
// stored version's text: the index records a block at each version that changed its text, and
// records it with no text at the version that dropped it, so one statement over a task's own rows
// answers a run that began at the first version. An id the renderer writes as a quoted attribute
// rather than a shortcut reads back the same way. The identities are the ones the walk over the
// stored versions answers: one control takes a version out of the index and another takes a task's
// rows out of it, each of which sends the same read back to that walk, and the identities do not
// move.
func TestATaskIdentityOfAnIndexedDocumentReadsNoStoredVersion(t *testing.T) {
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
	for number := 1; number <= versionCount; number++ {
		indexTaskVersion(t, database, artifactID, number, markdownOf(number))
	}
	_, listed, err := VersionBlocks(versions.Stored{Text: markdownOf(versionCount)})
	if err != nil {
		t.Fatalf("list the blocks of version %d: %v", versionCount, err)
	}
	returned := &rowsReturned{in: "artifact_versions"}
	traced := storetest.Traced(t, database.Pool, returned, nil)
	const refKey = "DOC-1/plan"
	identify := func(t *testing.T, what string) map[string]string {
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
		t.Logf("%s returned %d stored versions", what, returned.rows.Load()-before)
		return identities
	}
	want := map[string]string{
		"steady":   refs.BlockAddress(refKey, "steady") + "@1",
		"step.one": refs.BlockAddress(refKey, "step.one") + "@1",
		"dropped":  refs.BlockAddress(refKey, "dropped") + "@8",
	}
	before := returned.rows.Load()
	if identities := identify(t, "from the whole index"); !maps.Equal(identities, want) {
		t.Errorf("the index answers %v, want %v", identities, want)
	}
	if rows := returned.rows.Load() - before; rows != 0 {
		t.Errorf("the read of a wholly indexed document returned %d stored versions, want none", rows)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from document_indexed_versions where artifact_id = $1 and version = $2`, artifactID, 20); err != nil {
		t.Fatalf("take version 20 out of the index: %v", err)
	}
	before = returned.rows.Load()
	if identities := identify(t, "with version 20 out of the index"); !maps.Equal(identities, want) {
		t.Errorf("the walk answers %v, want %v, as the index does", identities, want)
	}
	if rows := returned.rows.Load() - before; rows == 0 {
		t.Error("the read of a document the index misses a version of returned no stored version, so it did not walk them")
	}
	if _, err := database.Pool.Exec(ctx,
		`insert into document_indexed_versions (artifact_id, version) values ($1, $2)`, artifactID, 20); err != nil {
		t.Fatalf("put version 20 back in the index: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`delete from document_block_texts where artifact_id = $1 and block_id = $2`, artifactID, "dropped"); err != nil {
		t.Fatalf("take the rows of dropped out of the index: %v", err)
	}
	before = returned.rows.Load()
	if identities := identify(t, "with the rows of dropped out of the index"); !maps.Equal(identities, want) {
		t.Errorf("the walk answers %v, want %v: a read that gives up leaves every run for the walk", identities, want)
	}
	if rows := returned.rows.Load() - before; rows == 0 {
		t.Error("the read of a document whose index holds no row of a task returned no stored version, so it did not walk them")
	}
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
