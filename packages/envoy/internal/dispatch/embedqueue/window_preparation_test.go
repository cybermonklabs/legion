package embedqueue

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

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
