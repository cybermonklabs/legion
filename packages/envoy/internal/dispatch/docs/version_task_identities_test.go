package docs

import (
	"context"
	"crypto/sha256"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// textsRead counts the stored version texts that the statements on the pool it traces returned:
// the rows of each statement that reads a version's text through the versions accessor
// (versions.TextOf, whose SQL calls artifact_version_text). The driver receives a statement's
// whole result, rows its reader never scans included, so the count is the stored text a read
// moved, not the text it parsed.
type textsRead struct{ rows atomic.Int64 }

type readsTextKey struct{}

func (r *textsRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "artifact_version_text(") {
		return context.WithValue(ctx, readsTextKey{}, true)
	}
	return ctx
}

func (r *textsRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(readsTextKey{}) != nil {
		r.rows.Add(data.CommandTag.RowsAffected())
	}
}

// Each stored version is read at most once for task identities (INFRA-9925). Before, each read
// parsed every earlier version back to the oldest task's first version, so the work of one read
// grew with the version number: 287 parses and 19.6 s at version 288 of BET-2724's plan.
//
// The first read at version 40 reads the 39 versions below it once. A second read of version 40,
// and a read of the older version 30, read none. After versions 41 to 44 are written, a read of
// version 45 reads only the 5 versions it has not read, 40 to 44. The identities stay those of
// each task's uninterrupted run: steady stands from version 2, fresh from 38, late from 43, and a
// task removed at 42 and given back at 44 starts again at 44. Version 20 is stored as a delta of
// version 21, as the versions accessor stores an earlier version (versions.TextOf), and the read
// takes its text through that delta: a read of the stored markdown alone finds no task in it, and
// dates steady from 21.
func TestATaskIdentityReadReadsEachStoredVersionOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Plan\n")
	const steady = ":::plan_task{#steady steps=\"tester\"}\nKeep testing.\n:::\n"
	const fresh = ":::plan_task{#fresh steps=\"tester\"}\nTest the new part.\n:::\n"
	const back = ":::plan_task{#back steps=\"tester\"}\nTest it again.\n:::\n"
	const late = ":::plan_task{#late steps=\"tester\"}\nTest the late part.\n:::\n"
	ctx := context.Background()
	text := func(number int) string {
		markdown := steady
		if number >= 38 {
			markdown += "\n" + fresh
		}
		if number <= 41 || number >= 44 {
			markdown += "\n" + back
		}
		if number >= 43 {
			markdown += "\n" + late
		}
		return markdown
	}
	write := func(from, to int) {
		t.Helper()
		for number := from; number <= to; number++ {
			if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
				artifactID, number, text(number)); err != nil {
				t.Fatalf("seed version %d: %v", number, err)
			}
		}
	}
	write(2, 40)
	sum := sha256.Sum256([]byte(text(20)))
	if _, err := database.Pool.Exec(ctx, `
		with delta_row as (update artifact_versions set markdown = null where artifact_id = $1 and number = 20 returning id)
		insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		select id, 2, 21, $2::jsonb, $3, $4, 1 from delta_row`,
		artifactID, string(versions.Encode(text(21), text(20))), sum[:], len(text(20))); err != nil {
		t.Fatalf("store version 20 as a delta of version 21: %v", err)
	}
	read := &textsRead{}
	traced := storetest.Traced(t, database.Pool, read, nil)
	const refKey = "DOC-1/plan"
	identify := func(selected int, want map[string]string, texts int64) {
		t.Helper()
		_, blocks, err := VersionBlocks(versions.Stored{Text: text(selected)})
		if err != nil {
			t.Fatalf("list the blocks of version %d: %v", selected, err)
		}
		before := read.rows.Load()
		if err := AddVersionTaskIdentities(ctx, traced, artifactID, refKey, selected, blocks); err != nil {
			t.Fatalf("identify the tasks of version %d: %v", selected, err)
		}
		got := map[string]string{}
		for _, block := range blocks {
			if block.Type == planTaskBlockType {
				got[block.ID] = block.BlockID
			}
		}
		for task, start := range want {
			if wanted := refs.BlockAddress(refKey, task) + start; got[task] != wanted {
				t.Errorf("at version %d, %s's block ID is %q, want %q", selected, task, got[task], wanted)
			}
		}
		if len(got) != len(want) {
			t.Errorf("at version %d the plan tasks are %v, want %d of them", selected, got, len(want))
		}
		if moved := read.rows.Load() - before; moved != texts {
			t.Errorf("identifying the tasks of version %d read %d stored versions, want %d", selected, moved, texts)
		}
	}
	identify(40, map[string]string{"steady": "@2", "fresh": "@38", "back": "@2"}, 39)
	identify(40, map[string]string{"steady": "@2", "fresh": "@38", "back": "@2"}, 0)
	identify(30, map[string]string{"steady": "@2", "back": "@2"}, 0)
	write(41, 45)
	identify(45, map[string]string{"steady": "@2", "fresh": "@38", "back": "@44", "late": "@43"}, 5)
}

// A read at a cut reads the starts stored before it and stores none, since the pool refuses every
// write at a cut (asof.Bind); it still answers each task's identity from the stored texts.
func TestATaskIdentityReadAtACutStoresNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Plan\n")
	const task = ":::plan_task{#steady steps=\"tester\"}\nKeep testing.\n:::\n"
	ctx := context.Background()
	for number := 2; number <= 6; number++ {
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
			artifactID, number, task); err != nil {
			t.Fatalf("seed version %d: %v", number, err)
		}
	}
	_, blocks, err := VersionBlocks(versions.Stored{Text: task})
	if err != nil {
		t.Fatalf("list the blocks: %v", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	if err := AddVersionTaskIdentities(asof.WithCut(ctx, asof.CutAt(now)), database.Pool, artifactID, "DOC-1/plan", 6, blocks); err != nil {
		t.Fatalf("identify at the cut: %v", err)
	}
	if want := refs.BlockAddress("DOC-1/plan", "steady") + "@2"; blocks[0].BlockID != want {
		t.Errorf("at the cut steady's block ID is %q, want %q", blocks[0].BlockID, want)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_version_task_starts`).Scan(&stored); err != nil {
		t.Fatalf("count the stored starts: %v", err)
	}
	if stored != 0 {
		t.Errorf("a read at a cut stored the starts of %d versions, want none", stored)
	}
}
