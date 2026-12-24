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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// A read stores the starts of the version below the one it reads, and a later read walks down only
// to the newest version whose starts are stored (INFRA-9925). Before, each read parsed every earlier
// version back to where the oldest task's run began, so the work of one read grew with the version
// number: 287 parses and 19.6 s at version 288 of the plan INFRA-9925 timed.
//
// The first read at version 40 walks the 39 versions below it, since steady stands from version 2.
// A second read of version 40 reads none. After versions 41 to 45 are written, a read of version 45
// reads only versions 44 to 40, and a read of version 43 only 42 to 40. The identities stay those
// of each task's uninterrupted run: steady from version 2, fresh from 38, late from 43, and a task
// removed at 42 and given back at 44 starts again at 44. Version 20 is stored as a delta of version
// 21, as the versions accessor stores an earlier version (versions.TextOf), and the read takes its
// text through that delta: a read of the stored markdown alone finds no task in it, and dates steady
// from 21.
func TestATaskIdentityReadWalksOnlyTheVersionsNoReadStored(t *testing.T) {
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
	write(41, 45)
	identify(45, map[string]string{"steady": "@2", "fresh": "@38", "back": "@44", "late": "@43"}, 5)
	identify(43, map[string]string{"steady": "@2", "fresh": "@38", "late": "@43"}, 3)
}

// The walk stops where every run of the tasks the read asks for ends, as the walk before stored
// starts did, and needs nothing of the history below. A task that began at version 38 reads one
// page of 8 versions at version 40, not all 39. And where version 1 declares a schema version this
// build cannot read, and version 2 holds only old, which version 1 holds too, a read of version 3,
// which holds only fresh, answers fresh's identity: the page it reads holds version 1, but no run of
// fresh reaches it, and old's run, which does, is no run the read follows. Since the read did not
// follow old, it stores no starts for version 2.
func TestATaskIdentityReadStopsWhereEveryRunEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const fresh = ":::plan_task{#fresh steps=\"tester\"}\nTest the new part.\n:::\n"
	seed := func(artifactID string, from, to int, markdown string) {
		t.Helper()
		for number := from; number <= to; number++ {
			if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
				artifactID, number, markdown); err != nil {
				t.Fatalf("seed version %d: %v", number, err)
			}
		}
	}
	_, blocks, err := VersionBlocks(versions.Stored{Text: fresh})
	if err != nil {
		t.Fatalf("list the blocks: %v", err)
	}
	read := &textsRead{}
	traced := storetest.Traced(t, database.Pool, read, nil)

	recent := createDocument(t, database, "# Plan\n")
	seed(recent, 2, 37, "# Plan\n\nNo task yet.\n")
	seed(recent, 38, 40, fresh)
	if err := AddVersionTaskIdentities(ctx, traced, recent, "DOC-1/plan", 40, blocks); err != nil {
		t.Fatalf("identify version 40 of the recent task's plan: %v", err)
	}
	if want := refs.BlockAddress("DOC-1/plan", "fresh") + "@38"; blocks[0].BlockID != want {
		t.Errorf("the recent task's block ID is %q, want %q", blocks[0].BlockID, want)
	}
	if moved := read.rows.Load(); moved != 8 {
		t.Errorf("identifying the recent task read %d stored versions, want the first page of 8", moved)
	}

	const old = ":::plan_task{#old steps=\"tester\"}\nKeep the old part.\n:::\n"
	unreadable := createDocument(t, database, old)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_version_forms (version_id, schema_version)
		select id, $2 from artifact_versions where artifact_id = $1 and number = 1
		on conflict (version_id) do update set schema_version = excluded.schema_version`,
		unreadable, pmdoc.SchemaVersion()+1); err != nil {
		t.Fatalf("make version 1 declare a schema version this build cannot read: %v", err)
	}
	seed(unreadable, 2, 2, old)
	seed(unreadable, 3, 3, fresh)
	if err := AddVersionTaskIdentities(ctx, traced, unreadable, "DOC-2/plan", 3, blocks); err != nil {
		t.Fatalf("identify version 3 above an unreadable version 1: %v", err)
	}
	if want := refs.BlockAddress("DOC-2/plan", "fresh") + "@3"; blocks[0].BlockID != want {
		t.Errorf("the task above an unreadable version 1 has block ID %q, want %q", blocks[0].BlockID, want)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from artifact_version_task_starts s join artifact_versions v on v.id = s.version_id
		where v.artifact_id = $1`, unreadable).Scan(&stored); err != nil {
		t.Fatalf("count the stored starts: %v", err)
	}
	if stored != 0 {
		t.Errorf("a read that did not follow old stored the starts of %d versions, want none", stored)
	}
	// The control: a read of version 2, which asks for old, follows old's run to version 1 and
	// answers its error.
	_, oldBlocks, err := VersionBlocks(versions.Stored{Text: old})
	if err != nil {
		t.Fatalf("list old's blocks: %v", err)
	}
	if err := AddVersionTaskIdentities(ctx, traced, unreadable, "DOC-2/plan", 2, oldBlocks); err == nil {
		t.Error("a read whose run reaches the unreadable version 1 answered no error, so version 1 is readable and the case above shows nothing")
	}
}

// A read at a cut neither reads nor stores starts (asof.Bind refuses every write there, and a cut can
// hide a version below one it shows), and answers each task's identity from the texts at the cut.
// Version 5's starts are stored wrong on purpose: the read at the cut dates steady from 2 as its
// texts do, and a read at the present, the control, dates it from the stored 4.
func TestATaskIdentityReadAtACutReadsAndStoresNoStarts(t *testing.T) {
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
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_version_task_starts (version_id, starts)
		select id, '{"steady": 4}' from artifact_versions where artifact_id = $1 and number = 5`, artifactID); err != nil {
		t.Fatalf("store version 5's starts wrong: %v", err)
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
	if stored != 1 {
		t.Errorf("after a read at a cut the starts of %d versions are stored, want only version 5's", stored)
	}
	if err := AddVersionTaskIdentities(ctx, database.Pool, artifactID, "DOC-1/plan", 6, blocks); err != nil {
		t.Fatalf("identify at the present: %v", err)
	}
	if want := refs.BlockAddress("DOC-1/plan", "steady") + "@4"; blocks[0].BlockID != want {
		t.Errorf("at the present steady's block ID is %q, want the stored %q", blocks[0].BlockID, want)
	}
}
