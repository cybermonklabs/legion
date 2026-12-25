package docs

import (
	"context"
	"crypto/sha256"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// rowsReturned counts the rows each statement on the pool it traces returned. The driver receives
// a statement's whole result, rows its reader never scans included, so the count is the stored
// text a read moved, not the text it parsed.
type rowsReturned struct{ rows atomic.Int64 }

func (r *rowsReturned) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *rowsReturned) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.rows.Add(data.CommandTag.RowsAffected())
}

// A task's identity reads back only through the versions that still hold it. At version 40, a
// task first written at version 38 reads its first page, versions 32 to 39, rather than all 39
// earlier versions; a task held since version 2 reads back to version 2 across pages of 8, 16 and
// the 15 left, every earlier version once. Version 20 is stored as a delta of version 21, as the
// versions accessor stores an earlier version (versions.TextOf), and the walk reads its text through
// that delta: a walk that reads the stored markdown alone stops at it, and dates steady from 21.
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
	returned := &rowsReturned{}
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
