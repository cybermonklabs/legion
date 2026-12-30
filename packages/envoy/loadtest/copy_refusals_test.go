package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyRefusesATableNoRuleNames adds a table no copy rule names to a migrated database, and
// a project's partition of meaning_vectors, which the server makes at run time
// (store.EnsureMeaningVectorPartitions) and whose rows its partitioned table's rule covers, on a
// database seed-finish has finished, which holds the load test's own commit-time table
// (commit-trigger.sql) and the replay's id tables that replay-prepare moves into public
// (replayIDsDDL). The copy names the first alone, and refuses before it scrubs or multiplies
// anything.
func TestTheCopyRefusesATableNoRuleNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RUL", 1)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' partitions of meaning_vectors: %v", err)
	}
	var partition string
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name('RUL')`).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	var made bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.' || quote_ident($1)) is not null`, partition).Scan(&made); err != nil || !made {
		t.Fatalf("the server made no partition %s of meaning_vectors (err %v), so the test reads none", partition, err)
	}
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatalf("install the commit-time trigger as seed-finish does: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, replayIDsDDL); err != nil {
		t.Fatalf("make the tables of ids that the replay seed carries: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `create table copy_unruled_widgets (id integer primary key, name text)`); err != nil {
		t.Fatal(err)
	}

	unruled, err := copyCatalogRuleFailures(ctx, database.Pool, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unruled, []string{`table "copy_unruled_widgets" has no copy rule`}) {
		t.Errorf("the tables no rule names are %v, want only copy_unruled_widgets (the partition %s takes meaning_vectors' rule)", unruled, partition)
	}

	_, err = copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err == nil || !strings.Contains(err.Error(), "copy_unruled_widgets") || strings.Contains(err.Error(), partition) {
		t.Fatalf("the copy of a database holding a table no rule names answered %v, want a refusal naming copy_unruled_widgets and not %s", err, partition)
	}
	progress := copyProgress{pool: database.Pool, copyID: "refused"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if steps := countTable(t, ctx, database.Pool, "loadtest_copy_progress"); steps != 0 || countTable(t, ctx, database.Pool, "issues") != 1 {
		t.Errorf("the refused copy wrote %d progress rows or changed the source's issue count", steps)
	}
}

func TestTheCopyRefusesUnclassifiedLiveColumnsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, image := range []bool{false, true} {
		t.Run(fmt.Sprintf("image_migrated=%t", image), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "COL", 1)
			opts := copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if image {
				addNewerSchema(t, database)
				installSupportedCopyLedger(t, database, 0)
				opts = imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
				opts.Multiple = 2
				opts.AfterCopyFills = []string{"search_items"}
			}
			if _, err := database.Pool.Exec(ctx, `alter table issues add column unclassified_private_words text;
				alter table issues add column unclassified_private_uuid uuid;
				alter table issues add column unclassified_private_key integer`); err != nil {
				t.Fatal(err)
			}
			_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			for _, column := range []string{"unclassified_private_words", "unclassified_private_uuid", "unclassified_private_key"} {
				if err == nil || !strings.Contains(err.Error(), `"issues"`) || !strings.Contains(err.Error(), `"`+column+`"`) {
					t.Errorf("live column %s was not refused by table and name: %v", column, err)
				}
			}
			progress := copyProgress{pool: database.Pool, copyID: "refused"}
			if err := progress.ensure(ctx); err != nil {
				t.Fatal(err)
			}
			if steps := countTable(t, ctx, database.Pool, "loadtest_copy_progress"); steps != 0 || countTable(t, ctx, database.Pool, "issues") != 1 {
				t.Errorf("the schema refusal wrote %d progress rows or changed the source's issue count", steps)
			}
		})
	}
}

// TestTheCopyRefusesAListThatNamesWhatTheSchemaLacks renames a trigger of each list that the copy
// pauses by name and drops a table of copyQuietTables, as a later migration of the server could. A
// pause by such a name pauses nothing and says nothing, and the trigger that took its place would
// write over the replicas' rows, so the copy refuses before it writes and says the list and the name.
func TestTheCopyRefusesAListThatNamesWhatTheSchemaLacks(t *testing.T) {
	t.Parallel()
	for _, image := range []bool{false, true} {
		t.Run(fmt.Sprintf("image_migrated=%t", image), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "GONE", 1)
			opts := copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if image {
				addNewerSchema(t, database)
				installSupportedCopyLedger(t, database, 0)
				opts = imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
				opts.Multiple = 2
				opts.AfterCopyFills = []string{"search_items"}
			}
			opts.StopAfterSteps = 1
			if _, err := database.Pool.Exec(ctx, `
				alter trigger artifact_versions_search on artifact_versions rename to artifact_versions_search_moved;
				alter trigger check_states_owe_verification_approval on artifact_reviews rename to check_states_owe_approval_moved;
				alter trigger artifact_reviews_content_sha256_insert on artifact_reviews rename to artifact_reviews_sha256_moved;
				alter trigger workflow_step_node_insert on workflow_nodes rename to workflow_step_node_moved;
				alter trigger pull_request_heads_base_observation on pull_request_heads rename to pull_request_heads_base_moved;
				alter trigger asks_written_version on asks rename to asks_written_version_moved;
				alter trigger search_upkeep_issues_insert on issues rename to search_upkeep_issues_moved;
				alter trigger issues_embeddings_enqueue on issues rename to issues_embeddings_moved;
				alter trigger comments_scope_marks on comments rename to comments_scope_marks_moved;
				alter trigger comments_watermark on comments rename to comments_watermark_moved;
				drop table block_refs cascade`); err != nil {
				t.Fatal(err)
			}
			_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			if err == nil {
				t.Fatal("the copy took a schema that lacks what its lists name")
			}
			var named []string
			for line := range strings.Lines(err.Error()) {
				if strings.Contains(line, "which the schema does not hold") {
					named = append(named, strings.TrimSpace(line))
				}
			}
			want := []string{
				`copyOwedTriggers names the trigger "check_states_owe_verification_approval", which the schema does not hold`,
				`copyPausedTriggers["comments"] names the trigger "comments_scope_marks", which the schema does not hold`,
				`copyQuietTables names the table "block_refs", which the schema does not hold`,
				`copyReadinessTriggers names the trigger "pull_request_heads_base_observation", which the schema does not hold`,
				`copyReviewPinTriggers names the trigger "artifact_reviews_content_sha256_insert", which the schema does not hold`,
				`copyRules["comment_list_marks"].KeptBy names the trigger "comments_watermark", which the schema does not hold`,
				`copyRules["comment_watermarks"].KeptBy names the trigger "comments_watermark", which the schema does not hold`,
				`copyStepOrderTriggers names the trigger "workflow_step_node_insert", which the schema does not hold`,
				`copyTextVectors names the trigger "artifact_versions_search", which the schema does not hold`,
				`copyUpkeepTriggers names the trigger "search_upkeep_issues_insert", which the schema does not hold`,
				`copyWaitingTextTriggers names the trigger "issues_embeddings_enqueue", which the schema does not hold`,
				`copyWrittenVersionTriggers names the trigger "asks_written_version", which the schema does not hold`,
			}
			if slices.Sort(named); !slices.Equal(named, want) {
				t.Errorf("the copy names\n%s\nwant\n%s\nin its refusal: %v", strings.Join(named, "\n"), strings.Join(want, "\n"), err)
			}
			progress := copyProgress{pool: database.Pool, copyID: "refused"}
			if err := progress.ensure(ctx); err != nil {
				t.Fatal(err)
			}
			if steps := countTable(t, ctx, database.Pool, "loadtest_copy_progress"); steps != 0 || countTable(t, ctx, database.Pool, "issues") != 1 {
				t.Errorf("the refused copy wrote %d progress rows or changed the source's issue count", steps)
			}
		})
	}
}

func TestTheCopyClassifiesColumnsAfterMigrations(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("migration_drops_column=%t", dropped), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "MIGC", 1)
			if _, err := database.Pool.Exec(ctx, `alter table merge_bot_stagings add column first_failure jsonb`); err != nil {
				t.Fatal(err)
			}
			if dropped {
				if _, err := database.Pool.Exec(ctx, `delete from schema_migrations where version = 20261224115352`); err != nil {
					t.Fatal(err)
				}
			}
			opts := copyOptions{CopyID: "migration-catalog", Multiple: 2, RecoveryPoint: time.Now().UTC(), StopAfterSteps: 1}
			_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			if dropped {
				if !errors.Is(err, errCopyStopped) {
					t.Fatalf("a column dropped by migration prevented the copy: %v", err)
				}
				var present bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
					where attrelid = 'merge_bot_stagings'::regclass and attname = 'first_failure' and not attisdropped)`).Scan(&present); err != nil || present {
					t.Errorf("migration left first_failure present=%t: %v", present, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), `"merge_bot_stagings"`) || !strings.Contains(err.Error(), `"first_failure"`) {
				t.Fatalf("a column that stays was not refused: %v", err)
			}
			progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
			if err := progress.ensure(ctx); err != nil {
				t.Fatal(err)
			}
			if steps := countTable(t, ctx, database.Pool, "loadtest_copy_progress"); steps != 0 {
				t.Errorf("schema refusal wrote %d progress rows", steps)
			}
			var title string
			if err := database.Pool.QueryRow(ctx, `select title from issues where key = 'MIGC-1'`).Scan(&title); err != nil || title != copySmallTitles[0] {
				t.Errorf("schema refusal changed the source row: title=%q, %v", title, err)
			}
		})
	}
}

// TestTheCopyRefusesANodeTheServerReservesForNoAuthor makes two comments' graph nodes author-only,
// beside an author-only lens and a finding of it, which the store holds as a block. The server takes
// such a lens and finding and refuses such a comment (graphstore.CheckVisibilityAdmitted), so no rule
// of the copy looks for one in every table that holds a comment's words. The copy names the kind and
// the number alone, before it scrubs or multiplies anything. The tests that copy an author-only issue
// or document admit those two kinds themselves (copy_reserved_kinds_test.go).
func TestTheCopyRefusesANodeTheServerReservesForNoAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RSV", 2)
	if tag, err := database.Pool.Exec(ctx, `update graph_nodes set visibility = 'author' where kind = 'comment'`); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("reserve the comments' nodes: %d rows, %v", tag.RowsAffected(), err)
	}
	const lens = "7c2e9a41-5b3d-4f8e-a1c6-0d9b2e4f7a35"
	if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
		('lens', $1, 'lens', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'RSV'),
		('block', 'lens/' || $1 || '#b81f4c2d-9e6a-4d3b-8f05-1a7c3e9d2b64', 'block', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'RSV')`, lens); err != nil {
		t.Fatal(err)
	}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err == nil || !strings.Contains(err.Error(), "for no author: comment (2);") {
		t.Fatalf("the copy of a source that holds two author-only comments answered %v, want a refusal naming their kind and number alone", err)
	}
	var steps, comments int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from public.loadtest_copy_progress where step <> $1),
		(select count(*) from comments where body = 'A comment on the copied issue.')`, copyStepCensus).Scan(&steps, &comments); err != nil {
		t.Fatal(err)
	}
	if steps != 0 || comments != 2 {
		t.Errorf("the refused copy recorded %d steps past its census and left %d comments as they were, want none and 2", steps, comments)
	}
}

// TestTheCopyTakesAnAuthorOnlyInteraction copies a public project with an author-only node of a kind
// that the server does reserve for its author.
func TestTheCopyTakesAnAuthorOnlyInteraction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RSV", 1)
	if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
		('interaction', '5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c', 'interaction', 'author', 'live',
			'{"words":"why","ends_at":"2026-12-01T10:20:30Z","source":"going_requests"}', now(), '{"kind":"user","id":"alice"}', 0, 'RSV')`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copy a source that holds an author-only interaction: %v", err)
	}
}

// TestTheCopyOfASourceNoRestoreLoadedNeedsItsSnapshotTime copies a database no restore loaded
// with no recovery point: the source records no snapshot, and taking the copy's own start as one
// would read as a source made at the run's start, so the copy refuses, naming -recovery-point,
// before it writes anything.
func TestTheCopyOfASourceNoRestoreLoadedNeedsItsSnapshotTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true,
	})
	if err == nil || !strings.Contains(err.Error(), "-recovery-point is required") {
		t.Fatalf("the copy of a source no restore loaded, with no recovery point, answered %v, want a refusal naming -recovery-point", err)
	}
	var progress *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != nil {
		t.Errorf("the refused copy made %s, want nothing written", *progress)
	}
}

// TestTheCopyRefusesABuildThatStarts25HoursAfterItsSnapshot: on a database no restore loaded the
// run gives the copy's build start beside its snapshot. A build 25 hours after the snapshot is
// refused, naming both times, before the copy writes anything; one 24 hours after is taken. A
// seed's build starts at its snapshot unless the run gives another start, and a database outside
// the pod, whose creation only the run knows, is refused without one.
func TestTheCopyRefusesABuildThatStarts25HoursAfterItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	snapshot := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	late := snapshot.Add(25 * time.Hour)
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: snapshot, BuildStart: late,
	})
	if err == nil || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339Nano)) || !strings.Contains(err.Error(), late.Format(time.RFC3339Nano)) {
		t.Fatalf("a copy whose build starts 25 hours after its snapshot answered %v, want a refusal naming both times", err)
	}
	var progress *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != nil {
		t.Errorf("the refused copy made %s, want nothing written", *progress)
	}

	seed := newStoreTestCopyTarget(t, database)
	src, err := readCopySource(ctx, database, seed, snapshot, snapshot.Add(24*time.Hour))
	if err != nil || !src.BuildStartedAt.Equal(snapshot.Add(24*time.Hour)) {
		t.Errorf("a build 24 hours after the snapshot: %+v, %v; want it taken with that start", src, err)
	}
	if src, err := readCopySource(ctx, database, seed, snapshot, time.Time{}); err != nil || src.Kind != copySourceSeed || !src.BuildStartedAt.Equal(snapshot) {
		t.Errorf("a seed with no build start: %+v, %v; want its build started at its snapshot %s", src, err, snapshot)
	}
	if _, err := readCopySource(ctx, database, cloudSQLCopyTarget{}, snapshot, time.Time{}); err == nil || !strings.Contains(err.Error(), "-build-start") {
		t.Errorf("a database outside the pod with no build start answered %v, want a refusal naming -build-start", err)
	}
}

// TestACopyBelowAFloorItsMultipleWasChosenForIsRefused holds checkCopyFloors to R1's floors: a
// copy whose multiple the floors chose is refused for each kind it holds below its floor, naming
// the kind, its count and its floor; one that reaches every floor passes; and a multiple the run
// gives promises no floor.
func TestACopyBelowAFloorItsMultipleWasChosenForIsRefused(t *testing.T) {
	t.Parallel()
	floors := map[string]int64{}
	reached := map[string]int64{}
	for i, kind := range copyFloorKinds {
		floors[kind] = int64(100 * (i + 1))
		reached[kind] = int64(100 * (i + 1))
	}
	short := map[string]int64{}
	for kind, n := range reached {
		short[kind] = n
	}
	short[copyKindAsks] = floors[copyKindAsks] - 1
	short[copyKindSearchWindows] = 0

	if err := checkCopyFloors(copyMultipleRule{Rule: copyRuleSmallestMultiple, Floors: floors, CopyCounts: reached}); err != nil {
		t.Errorf("a copy at every floor was refused: %v", err)
	}
	err := checkCopyFloors(copyMultipleRule{Rule: copyRuleSmallestMultiple, Floors: floors, CopyCounts: short})
	for _, want := range []string{"asks 599, below its floor of 600", "search_windows 0, below its floor of 800"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a copy short of two floors answered %v, want a refusal naming %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), copyKindIssues+" ") {
		t.Errorf("the refusal names issues, which reach their floor: %v", err)
	}
	if err := checkCopyFloors(copyMultipleRule{Rule: copyRuleGivenMultiple, Floors: floors, CopyCounts: short}); err != nil {
		t.Errorf("a copy at a multiple the run gave was held to the floors: %v", err)
	}
}
