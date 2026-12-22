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
// the 15 left, every earlier version once.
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
	// The first version that contains fresh is stored as a delta against version 39.
	// A scan of nullable markdown alone would mistake it for a gap in both runs.
	text := steady + "\n" + fresh
	sum := sha256.Sum256([]byte(text))
	tag, err := database.Pool.Exec(ctx, `
		with form as (
			insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select id, 2, 39, $2::jsonb, $3, $4 from artifact_versions where artifact_id = $1 and number = 38
			on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base,
				delta = excluded.delta, text_sha256 = excluded.text_sha256, text_length = excluded.text_length
			returning f.version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id
	`, artifactID, string(versions.Encode(text, text)), sum[:], len(text))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version 38 as a delta: updated %d rows: %v", tag.RowsAffected(), err)
	}
	stored, err := versions.Text(ctx, database.Pool, artifactID, 38)
	if err != nil || stored.File || stored.Text != text {
		t.Fatalf("restore the seeded delta: version = %+v, err = %v", stored, err)
	}
	_, listed, err := VersionBlocks(versions.Stored{Number: 40, Text: text})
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
