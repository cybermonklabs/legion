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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func openPreparedWindowDatabase(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "embedqueue: window restoration and switch record preparation", func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, 20261229073104)
	})
}

func TestPreparedRefsWindowEmbedsCurrentTextAfterAModelChange(t *testing.T) {
	t.Parallel()
	const (
		owner       = "7badf9a0-a037-40c8-bdc8-d9079e9c91bd"
		windowID    = owner + "#first"
		currentText = "Prepared notes\n\nThe first paragraph.\n\nThe stored current paragraph."
		staleText   = "Prepared notes\n\nThe first paragraph.\n\nThe intervening paragraph."
	)
	wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(currentText)))
	for _, legacy := range []bool{true, false} {
		t.Run(fmt.Sprintf("legacy_probe=%t", legacy), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openPreparedWindowDatabase(t)
			mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('MODW', 'Model windows', 'alice')`)
			mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1::uuid, 'MODW', 'prepared-notes', 'Prepared notes', 'doc', '{"kind":"user","id":"alice"}')`, owner)
			mustExec(t, database.Pool, `insert into document_block_versions (artifact_id, version, windows_owed_at)
				values ($1::uuid, 1, now())`, owner)
			write := func(secondID, paragraph string) {
				t.Helper()
				markdown, blocks := documentOf(
					[3]string{"first", "paragraph", "The first paragraph."},
					[3]string{secondID, "paragraph", paragraph},
				)
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if err := store.LockOwner(ctx, tx, store.ArtifactOwner(owner)); err != nil {
						return err
					}
					return refs.WriteDocumentWindows(ctx, tx, owner, markdown, blocks)
				}); err != nil {
					t.Fatalf("write the document windows through refs: %v", err)
				}
			}
			write("old", "The stored current paragraph.")
			activateTestQueue(t, database)
			initial := newPlaceEmbedder(foreignIdentity)
			deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: initial})
			process := func(what string) {
				t.Helper()
				if stored, failed, blocked, throttled, err := ProcessBatch(ctx, deps); err != nil || stored != 1 || failed != 0 || blocked || throttled {
					t.Fatalf("%s: stored %d failed %d blocked %t throttled %t: %v; want one stored window", what, stored, failed, blocked, throttled, err)
				}
			}
			process("embed the original window")
			if len(initial.calls) != 1 || !slices.Equal(initial.calls[0], []string{currentText}) {
				t.Fatalf("the original model embedded %v, want exactly the current document window", initial.calls)
			}
			write("old", "The intervening paragraph.")
			var staleMetadata bool
			if err := database.Pool.QueryRow(ctx, `select text_snapshot = $2 and content_hash <> embedded_hash
				and embedded_hash = $3 and model = $4 and embedding is not null
				from embeddings where kind = 'document_block' and id = $1`, windowID, staleText, wantHash, foreignIdentity).
				Scan(&staleMetadata); err != nil || !staleMetadata {
				t.Fatalf("the intervening refs write did not leave stale metadata over the current vector: %v", err)
			}
			if !legacy {
				mustExec(t, database.Pool, `drop trigger issues_embeddings_enqueue on public.issues`)
			}
			var probe bool
			if err := database.Pool.QueryRow(ctx, `select public.search_upkeep_kept_triggers_stand()`).Scan(&probe); err != nil || probe != legacy {
				t.Fatalf("the preparation compatibility probe is %t, want %t: %v", probe, legacy, err)
			}
			write("old", "The stored current paragraph.")
			write("incoming", "The stored current paragraph.")
			requireCurrent := func(identity string) {
				t.Helper()
				var text, hash, embeddedHash, model, project string
				var covers []string
				var vector bool
				if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, embedded_hash, covers,
					model, project_key, embedding is not null from embeddings where kind = 'document_block' and id = $1`, windowID).
					Scan(&text, &hash, &embeddedHash, &covers, &model, &project, &vector); err != nil {
					t.Fatalf("read the current document window under %s: %v", identity, err)
				}
				if text != currentText || hash != wantHash || embeddedHash != wantHash ||
					!slices.Equal(covers, []string{"first", "incoming"}) || model != identity || project != "MODW" || !vector {
					t.Fatalf("the document window has text %q hash %q embedded hash %q covers %v model %q project %q vector %t; want current text/hash, incoming covers and model %s",
						text, hash, embeddedHash, covers, model, project, vector, identity)
				}
			}
			requireCurrent(foreignIdentity)
			if queued := pendingCount(t, database); queued != 0 {
				t.Fatalf("%d windows remain queued after refs restored the stored text, want none", queued)
			}
			next := newPlaceEmbedder(configuredIdentity)
			deps.Embedder = next
			steps, err := recheckCoverage(ctx, deps)
			if err != nil || steps.dropped != 1 || steps.readmitted != 0 || steps.skipped || !steps.mine {
				t.Fatalf("the model change returned %+v: %v; want the one old vector dropped", steps, err)
			}
			var text, hash, project string
			var covers []string
			if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, covers, project_key
				from embedding_queue where kind = 'document_block' and id = $1`, windowID).
				Scan(&text, &hash, &covers, &project); err != nil {
				t.Fatalf("read the window queued by the model change: %v", err)
			}
			if text != currentText || hash != wantHash || !slices.Equal(covers, []string{"first", "incoming"}) || project != "MODW" {
				t.Fatalf("the model change queued text %q hash %q covers %v project %q; want the current window and incoming covers", text, hash, covers, project)
			}
			process("embed the current window under the next model")
			if len(next.calls) != 2 || !slices.Equal(next.calls[0], []string{embedCanary}) || !slices.Equal(next.calls[1], []string{currentText}) {
				t.Fatalf("the next model embedded %v, want its confirmation canary followed by exactly the current document window", next.calls)
			}
			requireCurrent(configuredIdentity)
			if queued := pendingCount(t, database); queued != 0 {
				t.Fatalf("%d windows remain queued under the next model, want none", queued)
			}
		})
	}
}

func TestPreparedWaitingWindowKeepsIncomingCoversThroughActivation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openPreparedWindowDatabase(t)
	const (
		owner       = "710b2864-541b-42a2-9b25-874f1f1af52a"
		windowID    = owner + "#first"
		currentText = "Waiting notes\n\nThe first paragraph.\n\nThe waiting paragraph."
	)
	pendingSince := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	nextAttempt := pendingSince.Add(time.Hour)
	wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(currentText)))
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('WAIT', 'Waiting windows', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'WAIT', 'waiting-notes', 'Waiting notes', 'doc', '{"kind":"user","id":"alice"}')`, owner)
	mustExec(t, database.Pool, `insert into document_block_versions (artifact_id, version, windows_owed_at)
		values ($1::uuid, 1, now())`, owner)
	var beforeSwitch bool
	if err := database.Pool.QueryRow(ctx, `select public.search_upkeep_kept_triggers_stand()
		and activated_at is null and not exists (select from search_upkeep_switched)
		from search_upkeep_state where id`).Scan(&beforeSwitch); err != nil || !beforeSwitch {
		t.Fatalf("the fixture must start with the legacy probe true and no activation or permanent switch: %v", err)
	}
	write := func(secondID string) {
		t.Helper()
		markdown, blocks := documentOf(
			[3]string{"first", "paragraph", "The first paragraph."},
			[3]string{secondID, "paragraph", "The waiting paragraph."},
		)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.ArtifactOwner(owner)); err != nil {
				return err
			}
			return refs.WriteDocumentWindows(ctx, tx, owner, markdown, blocks)
		}); err != nil {
			t.Fatalf("write the waiting document windows through refs: %v", err)
		}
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
	requireWaiting := func(stage string) {
		t.Helper()
		requireStates(stage, "incoming", model.BlockEmbeddingPending)
		for _, table := range []string{"embeddings", "embedding_queue"} {
			var text, hash, project, deadModel string
			var covers []string
			var attempts, failures int
			var due, since time.Time
			var dead bool
			if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, covers, project_key,
				attempt_count, confirmed_failures, next_attempt_at, dead, dead_model, pending_since
				from `+table+` where kind = 'document_block' and id = $1`, windowID).
				Scan(&text, &hash, &covers, &project, &attempts, &failures, &due, &dead, &deadModel, &since); err != nil {
				t.Fatalf("%s: read the waiting %s row: %v", stage, table, err)
			}
			if text != currentText || hash != wantHash || project != "WAIT" || !slices.Equal(covers, []string{"first", "incoming"}) {
				t.Errorf("%s: %s has text %q hash %q covers %v project %q, want the current text/hash, covers [first incoming] and project WAIT",
					stage, table, text, hash, covers, project)
			}
			if attempts != 2 || failures != 1 || !due.Equal(nextAttempt) || !dead || deadModel != foreignIdentity || !since.Equal(pendingSince) {
				t.Errorf("%s: %s changed unchanged-text retry/age state: attempts %d failures %d due %s dead %t model %q since %s",
					stage, table, attempts, failures, due, dead, deadModel, since)
			}
		}
	}
	versions := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select 'embeddings ' || ctid::text || ' ' || xmin::text
			from embeddings where kind = 'document_block' and id = $1
			union all
			select 'embedding_queue ' || ctid::text || ' ' || xmin::text
			from embedding_queue where kind = 'document_block' and id = $1 order by 1`, windowID)
		if err != nil {
			t.Fatalf("read the waiting window row versions: %v", err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("scan the waiting window row versions: %v", err)
		}
		return got
	}
	write("old")
	requireStates("the first waiting write", "old", model.BlockEmbeddingPending)
	for _, table := range []string{"embeddings", "embedding_queue"} {
		mustExec(t, database.Pool, `update `+table+` set attempt_count = 2, confirmed_failures = 1,
			next_attempt_at = $2, dead = true, dead_model = $3, pending_since = $4
			where kind = 'document_block' and id = $1`, windowID, nextAttempt, foreignIdentity, pendingSince)
	}
	write("incoming")
	requireWaiting("before activation")
	before := versions()
	write("incoming")
	if after := versions(); !slices.Equal(before, after) {
		t.Errorf("an identical waiting refs write changed ctid/xmin: before %v, after %v", before, after)
	}

	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	var switched bool
	if err := database.Pool.QueryRow(ctx, `select activated_at is not null
		and (select count(*) = 1 from search_upkeep_switched)
		from search_upkeep_state where id`).Scan(&switched); err != nil || !switched {
		t.Fatalf("real activation did not record the permanent switch: %v", err)
	}
	requireWaiting("after activation")
	mustExec(t, database.Pool, `update embedding_queue set dead = false, dead_model = null
		where kind = 'document_block' and id = $1`, windowID)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: embedder})
	if stored, failed, blocked, throttled, err := ProcessBatch(ctx, deps); err != nil || stored != 1 || failed != 0 || blocked || throttled {
		t.Fatalf("embed the activated waiting window: stored %d failed %d blocked %t throttled %t: %v; want one stored window",
			stored, failed, blocked, throttled, err)
	}
	if len(embedder.calls) != 1 || !slices.Equal(embedder.calls[0], []string{currentText}) {
		t.Errorf("the model embedded %v, want exactly the waiting document window", embedder.calls)
	}
	requireStates("after vector storage", "incoming", model.BlockEmbedded)
	var covers []string
	var since time.Time
	var current, queued bool
	if err := database.Pool.QueryRow(ctx, `select covers, pending_since,
		text_snapshot = $2 and content_hash = $3 and embedded_hash = $3 and model = $4 and embedding is not null,
		exists (select from embedding_queue where kind = 'document_block' and id = $1)
		from embeddings where kind = 'document_block' and id = $1`, windowID, currentText, wantHash, configuredIdentity).
		Scan(&covers, &since, &current, &queued); err != nil {
		t.Fatalf("read the stored waiting window: %v", err)
	}
	if !slices.Equal(covers, []string{"first", "incoming"}) || !since.Equal(pendingSince) || !current || queued {
		t.Errorf("the stored window has covers %v since %s current %t queued %t; want incoming covers, the original pending age, a current vector and no queue row",
			covers, since, current, queued)
	}
}
