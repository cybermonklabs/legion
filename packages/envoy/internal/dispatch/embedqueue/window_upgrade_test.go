package embedqueue

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWindowUpgradeDatabase(t *testing.T) *store.Store {
	t.Helper()
	before := storetest.MigrationBefore(t, 20261230112000)
	return storetest.OpenFrom(t, "embedqueue: inherited window memberships before preparation", func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		if err := database.MigrateThrough(ctx, before); err != nil {
			return err
		}
		_, err = database.Pool.Exec(ctx, queuedWindowStatementsBeforePreparation)
		return err
	})
}

const queuedWindowStatementsBeforePreparation = `
	create table public.search_upkeep_switched (id boolean primary key);
	create function public.embedding_queue_windows(p_kind text, p_owner text)
	returns table (id text, covers text[], content_hash text) language sql stable as $$
	  select q.id, q.covers, q.content_hash from public.embedding_queue q
	  where q.kind = p_kind and split_part(q.id, '#', 1) = p_owner
	$$;
	create function public.embedding_queue_drop_windows(p_kind text, p_owner text, p_kept text[]) returns void
	language sql as $$
	  delete from public.embedding_queue q
	  where q.kind = p_kind and split_part(q.id, '#', 1) = p_owner and q.id <> all(p_kept)
	$$`

func TestWindowPreparationRepairsInheritedBlockMembershipWithoutASourceEdit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		stored           bool
		olderVector      bool
		beforeActivation bool
	}{
		{name: "waiting_no_vector"},
		{name: "waiting_older_vector", olderVector: true},
		{name: "stored_current_vector", stored: true},
		{name: "legacy_vector_current_queue_before_activation", olderVector: true, beforeActivation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := openWindowUpgradeDatabase(t)
			const (
				owner       = "eae7c458-9901-4b76-8edc-b68e802ee79d"
				unchanged   = "db693e80-dfa9-43e1-a052-0f4b32fcbb87"
				windowID    = owner + "#first"
				currentText = "Upgrade notes\n\nThe first paragraph.\n\nThe current paragraph."
			)
			pendingSince := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			nextAttempt := pendingSince.Add(time.Hour)
			wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(currentText)))
			mustExec(t, database.Pool, `insert into projects (key, name, default_assignee)
				values ('UPGW', 'Upgrade windows', 'alice')`)
			for _, id := range []string{owner, unchanged} {
				mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'UPGW', $1::text, 'Upgrade notes', 'doc', '{"kind":"user","id":"alice"}')`, id)
			}
			version := map[string]int{}
			writeVersion := func(id, secondID, paragraph string, legacy bool) {
				t.Helper()
				markdown, blocks := documentOf(
					[3]string{"first", "paragraph", "The first paragraph."},
					[3]string{secondID, "paragraph", paragraph},
				)
				version[id]++
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if err := store.LockOwner(ctx, tx, store.ArtifactOwner(id)); err != nil {
						return err
					}
					var at time.Time
					if err := tx.QueryRow(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
						values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]') returning created_at`,
						id, version[id], markdown).Scan(&at); err != nil {
						return err
					}
					_, won, _, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, id, version[id], at,
						markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
					if err != nil {
						return err
					}
					if !won {
						return fmt.Errorf("the block index refused document version %d", version[id])
					}
					var owed bool
					if err := tx.QueryRow(ctx, `select windows_owed_at is not null from document_block_versions
						where artifact_id = $1::uuid`, id).Scan(&owed); err != nil {
						return err
					}
					if !owed {
						return fmt.Errorf("document version %d has no window debt", version[id])
					}
					if legacy {
						enqueueWindow(t, tx, refs.DocumentWindowKind, id, "first", "Upgrade notes\n\n"+markdown, "first", secondID)
						return nil
					}
					return refs.WriteDocumentWindows(ctx, tx, id, markdown, blocks)
				}); err != nil {
					t.Fatalf("write and window version %d of %s through refs: %v", version[id], id, err)
				}
			}
			type windowRow struct {
				metadata string
				covers   []string
				version  string
			}
			readRows := func(id string) map[string]windowRow {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `select 'embeddings', (to_jsonb(e) - 'covers')::text,
					e.covers, e.ctid::text || ' ' || e.xmin::text from embeddings e
					where e.kind = 'document_block' and e.id = $1 || '#first'
					union all
					select 'embedding_queue', (to_jsonb(q) - 'covers')::text,
					q.covers, q.ctid::text || ' ' || q.xmin::text from embedding_queue q
					where q.kind = 'document_block' and q.id = $1 || '#first'`, id)
				if err != nil {
					t.Fatalf("read window rows of %s: %v", id, err)
				}
				defer rows.Close()
				got := map[string]windowRow{}
				for rows.Next() {
					var table string
					var row windowRow
					if err := rows.Scan(&table, &row.metadata, &row.covers, &row.version); err != nil {
						t.Fatalf("scan window rows of %s: %v", id, err)
					}
					got[table] = row
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read window rows of %s: %v", id, err)
				}
				return got
			}
			requireStates := func(stage, secondID, state string) {
				t.Helper()
				got, err := refs.BlockEmbeddingStates(ctx, database.Pool, refs.DocumentWindowKind, owner)
				if err != nil {
					t.Fatalf("%s: read block embedding states: %v", stage, err)
				}
				if want := map[string]string{"first": state, secondID: state}; !maps.Equal(got, want) {
					t.Errorf("%s: block embedding states are %v, want %v with replaced IDs absent", stage, got, want)
				}
			}
			activate := func() time.Time {
				t.Helper()
				stop := headCoverageWorker(t, database, nil)()
				waitForHeadCoverage(t, database)
				stop()
				var at time.Time
				if err := database.Pool.QueryRow(ctx, `select activated_at from search_upkeep_state
					where id and marking and ages_filled_at is not null`).Scan(&at); err != nil {
					t.Fatalf("read the real activation's completion: %v", err)
				}
				return at
			}
			seedRetries := func(table string) {
				t.Helper()
				mustExec(t, database.Pool, `update `+table+` set attempt_count = 2, confirmed_failures = 1,
					next_attempt_at = $2, dead = true, dead_model = $3, pending_since = $4
					where kind = 'document_block' and id = $1`, windowID, nextAttempt, foreignIdentity, pendingSince)
			}

			paragraph := "The current paragraph."
			if tc.olderVector {
				paragraph = "The earlier paragraph."
			}
			writeVersion(owner, "old", paragraph, tc.beforeActivation)
			writeVersion(unchanged, "old", "The current paragraph.", false)
			embedRowAs(t, database.Pool, refs.DocumentWindowKind, unchanged+"#first", configuredIdentity)
			mustExec(t, database.Pool, `delete from embedding_queue where kind = 'document_block' and id = $1 || '#first'`, unchanged)
			if tc.stored || tc.olderVector {
				embedRowAs(t, database.Pool, refs.DocumentWindowKind, windowID, configuredIdentity)
				mustExec(t, database.Pool, `delete from embedding_queue where kind = 'document_block' and id = $1`, windowID)
			}
			if tc.olderVector {
				writeVersion(owner, "old", "The current paragraph.", tc.beforeActivation)
			}
			var initial bool
			if err := database.Pool.QueryRow(ctx, `select public.search_upkeep_kept_triggers_stand()
				and activated_at is null from search_upkeep_state where id`).Scan(&initial); err != nil || !initial {
				t.Fatalf("the old-writer fixture must precede activation with the legacy probe true: %v", err)
			}
			if tc.beforeActivation {
				if rows := readRows(owner); len(rows) != 1 || len(rows["embeddings"].covers) != 2 {
					t.Fatalf("the legacy window must have a vector-table row and no queue row, got %d rows", len(rows))
				}
			}
			seedRetries("embeddings")
			if !tc.stored && !tc.beforeActivation {
				seedRetries("embedding_queue")
			}
			var activatedAt time.Time
			if !tc.beforeActivation {
				activatedAt = activate()
			}
			state := model.BlockEmbeddingPending
			if tc.stored {
				state = model.BlockEmbedded
			}
			requireStates("before the covers-only source edit", "old", state)
			beforeEdit := readRows(owner)
			unchangedBefore := readRows(unchanged)
			writeVersion(owner, "incoming", "The current paragraph.", false)
			for table, before := range beforeEdit {
				after := readRows(owner)[table]
				if after.metadata != before.metadata || after.version != before.version || !slices.Equal(after.covers, before.covers) {
					t.Fatalf("the old writer changed the %s row on an identical-text block-ID edit", table)
				}
			}
			if tc.beforeActivation {
				if covers := readRows(owner)["embedding_queue"].covers; !slices.Equal(covers, []string{"first", "incoming"}) {
					t.Fatalf("the old writer inserted queue covers %v, want [first incoming] before activation", covers)
				}
				const earlierText = "Upgrade notes\n\nThe first paragraph.\n\nThe earlier paragraph."
				earlierHash := fmt.Sprintf("%x", sha256.Sum256([]byte(earlierText)))
				var legacyVectorAndCurrentQueue bool
				if err := database.Pool.QueryRow(ctx, `select e.embedding is not null and e.embedded_hash is not null
					and e.embedded_hash = $4 and e.embedded_hash <> e.content_hash
					and e.text_snapshot = $2 and e.content_hash = $3
					and q.text_snapshot = $2 and q.content_hash = $3
					and e.covers = array['first', 'old']::text[]
					and q.covers = array['first', 'incoming']::text[]
					from embeddings e join embedding_queue q using (kind, id)
					where e.kind = 'document_block' and e.id = $1`, windowID, currentText, wantHash, earlierHash).
					Scan(&legacyVectorAndCurrentQueue); err != nil || !legacyVectorAndCurrentQueue {
					t.Fatalf("before activation: want an actual earlier-text legacy vector under current text/hash, stale legacy covers, and current queue text/hash/covers: %v", err)
				}
				seedRetries("embedding_queue")
				before := readRows(owner)["embedding_queue"]
				activatedAt = activate()
				if after := readRows(owner)["embedding_queue"]; after.metadata != before.metadata {
					t.Fatal("activation changed the unchanged-text queue retry, dead, or age state")
				}
			}
			inherited := readRows(owner)
			wantRows := 2
			if tc.stored {
				wantRows = 1
			}
			if len(inherited) != wantRows {
				t.Fatalf("the old writer left %d window rows, want %d", len(inherited), wantRows)
			}
			for table, row := range inherited {
				if !slices.Equal(row.covers, []string{"first", "old"}) {
					t.Fatalf("the old writer and activation left %s covers %v, want stale [first old]", table, row.covers)
				}
				var kept bool
				if err := database.Pool.QueryRow(ctx, `select text_snapshot = $2 and content_hash = $3
					and attempt_count = 2 and confirmed_failures = 1 and next_attempt_at = $4
					and dead and dead_model = $5 and pending_since = $6
					from `+table+` where kind = 'document_block' and id = $1`, windowID, currentText, wantHash,
					nextAttempt, foreignIdentity, pendingSince).Scan(&kept); err != nil || !kept {
					t.Fatalf("the inherited %s row must retain current text/hash and exact retry/dead/age state: %v", table, err)
				}
			}
			var vectorShape bool
			if err := database.Pool.QueryRow(ctx, `select (embedding is not null) = $2
				and case when $3 then embedded_hash is not null and embedded_hash <> content_hash
					when $2 then embedded_hash = content_hash else embedded_hash is null end
				from embeddings where kind = 'document_block' and id = $1`, windowID,
				tc.stored || tc.olderVector, tc.olderVector).Scan(&vectorShape); err != nil || !vectorShape {
				t.Fatalf("the inherited vector must match the subtest's current/older/absent case: %v", err)
			}
			var sourceSettled bool
			if err := database.Pool.QueryRow(ctx, `select v.version = $2 and v.windows_owed_at is null
				and s.block_state = v.version::text and exists (select from document_blocks b
					where b.artifact_id = v.artifact_id and b.block_id = 'incoming')
				and not exists (select from document_blocks b where b.artifact_id = v.artifact_id and b.block_id = 'old')
				from document_block_versions v join embedding_window_states s
					on s.kind = 'document_block' and s.owner_key = v.artifact_id::text
				where v.artifact_id = $1::uuid`, owner, version[owner]).Scan(&sourceSettled); err != nil || !sourceSettled {
				t.Fatalf("the old writer must clear debt and stamp the incoming source version despite stale covers: %v", err)
			}

			mustExec(t, database.Pool, `drop table public.search_upkeep_switched`)
			if err := database.MigrateThrough(ctx, 20261230112200); err != nil {
				t.Fatalf("install window preparation without another source write: %v", err)
			}
			service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
			defer service.Shutdown(ctx)
			var repair docs.WindowMembershipRepair
			testwait.Eventually(t, "the real resumable membership consumer to commit completion", func() bool {
				if _, err := service.ReconcileWindowMembership(ctx, &repair); err != nil {
					t.Fatalf("reconcile inherited membership: %v", err)
				}
				var done bool
				if err := database.Pool.QueryRow(ctx, `select completed_at is not null
					and writers_drained_at is not null and seed_kind = 4
					and not exists (select from embedding_window_membership_owed)
					from embedding_window_membership_repair where id`).Scan(&done); err != nil {
					t.Fatalf("read committed membership completion: %v", err)
				}
				return done
			})
			var switchKept bool
			if err := database.Pool.QueryRow(ctx, `select activated_at = $1
				and public.search_upkeep_kept_triggers_stand() and (select count(*) = 1 from search_upkeep_switched)
				from search_upkeep_state where id`, activatedAt).Scan(&switchKept); err != nil || !switchKept {
				t.Fatalf("preparation must preserve activation and the legacy probe and record the completed switch: %v", err)
			}
			requireStates("after preparation without another source write", "incoming", state)
			prepared := readRows(owner)
			if len(prepared) != len(inherited) {
				t.Errorf("preparation changed the window row count from %d to %d", len(inherited), len(prepared))
			}
			for table, before := range inherited {
				after, exists := prepared[table]
				if !exists || after.metadata != before.metadata {
					t.Errorf("preparation changed the %s row outside its covers, including vector/retry/dead/age state", table)
				}
				if !slices.Equal(after.covers, []string{"first", "incoming"}) {
					t.Errorf("after preparation without another source write: %s covers are %v, want [first incoming]", table, after.covers)
				}
			}
			requireUnchanged := func(stage string) {
				t.Helper()
				after := readRows(unchanged)
				if len(unchangedBefore) != 1 || len(after) != 1 {
					t.Fatalf("%s: the unchanged stored window must keep exactly one vector row and no queue row", stage)
				}
				before, row := unchangedBefore["embeddings"], after["embeddings"]
				if row.metadata != before.metadata || row.version != before.version || !slices.Equal(row.covers, before.covers) {
					t.Errorf("%s: the unchanged stored window changed its row, vector, or ctid/xmin", stage)
				}
			}
			requireUnchanged("after preparation")
			embedder := newPlaceEmbedder(configuredIdentity)
			deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: embedder})
			process := func(stage string, want int) {
				t.Helper()
				if stored, failed, blocked, throttled, err := ProcessBatch(ctx, deps); err != nil || stored != want || failed != 0 || blocked || throttled {
					t.Fatalf("%s: stored %d failed %d blocked %t throttled %t: %v; want %d stored windows",
						stage, stored, failed, blocked, throttled, err, want)
				}
			}
			process("leave current vectors and dead queue entries untouched", 0)
			if len(embedder.calls) != 0 {
				t.Errorf("preparation or the idle queue called the provider with %v, want no calls", embedder.calls)
			}
			if !tc.stored {
				mustExec(t, database.Pool, `update embedding_queue set dead = false, dead_model = null
					where kind = 'document_block' and id = $1`, windowID)
				process("store the repaired waiting window", 1)
				if len(embedder.calls) != 1 || !slices.Equal(embedder.calls[0], []string{currentText}) {
					t.Errorf("the provider received %v, want exactly the current window once", embedder.calls)
				}
				requireStates("after vector storage without another source write", "incoming", model.BlockEmbedded)
				var covers []string
				var since time.Time
				var current bool
				if err := database.Pool.QueryRow(ctx, `select covers, pending_since,
					text_snapshot = $2 and content_hash = $3 and embedded_hash = $3
					and embedding is not null and model = $4 from embeddings
					where kind = 'document_block' and id = $1`, windowID, currentText, wantHash, configuredIdentity).
					Scan(&covers, &since, &current); err != nil {
					t.Fatalf("read the stored upgraded window: %v", err)
				}
				if !current || !since.Equal(pendingSince) || !slices.Equal(covers, []string{"first", "incoming"}) {
					t.Errorf("the stored upgraded window has current %t, pending since %s, covers %v; want current, original pending age and [first incoming]",
						current, since, covers)
				}
			} else if after := readRows(owner)["embeddings"]; after.metadata != prepared["embeddings"].metadata || after.version != prepared["embeddings"].version {
				t.Error("processing a current stored vector changed its row or ctid/xmin")
			}
			if queued := pendingCount(t, database); queued != 0 {
				t.Errorf("%d rows remain queued after upgrade storage, want none", queued)
			}
			settled := readRows(owner)["embeddings"]
			calls := len(embedder.calls)
			process("repeat the settled queue batch", 0)
			if after := readRows(owner)["embeddings"]; after.metadata != settled.metadata || after.version != settled.version || !slices.Equal(after.covers, settled.covers) {
				t.Error("an idle repeat batch changed the stored window or its ctid/xmin")
			}
			if len(embedder.calls) != calls {
				t.Error("an idle repeat batch called the provider")
			}
			requireUnchanged("after vector storage and the idle repeat batch")
		})
	}
}
