package graphcensus

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheBlockRefBackfillTakesAPublishedRowsCauseFromItsEvent(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"version event", "no version event", "other event"} {
		t.Run(kind, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PUB', 'Publication', 'alice')`); err != nil {
				t.Fatal(err)
			}
			var document, refKey string
			if err := database.Pool.QueryRow(ctx, `insert into artifacts (project_key, slug, name, kind, created_by) values ('PUB', 'notes', 'notes', 'doc', '{"kind":"user","id":"alice"}') returning id::text, ref_key`).Scan(&document, &refKey); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			broker := events.NewBroker()
			version, err := broker.Append(ctx, tx, model.Event{ArtifactID: &document, Type: "artifact.version", Actor: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, Payload: map[string]any{"artifact_id": document, "version": map[string]any{"number": 1}}})
			if err != nil {
				t.Fatal(err)
			}
			cause := version.ID
			payload := model.ReferencesPublishedEventPayload{ArtifactID: document, Version: 1, VersionEventID: &cause}
			if kind == "no version event" {
				cause = graphstore.NoEvent
				payload.VersionEventID = nil
			}
			publication := version
			if kind != "other event" {
				publication, err = broker.Append(ctx, tx, model.Event{Type: "references.published", Actor: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "block-index"}}, Payload: payload})
				if err != nil {
					t.Fatal(err)
				}
			}
			at := time.Now().UTC().Truncate(time.Microsecond)
			address := refKey + "#p1"
			if err := graphstore.Write(ctx, tx, []graphstore.Node{{Kind: "block", ID: address, Supertag: "block", Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "PUB", MadeAt: at, MadeBy: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, SourceEvent: version.ID}}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, created_at, changed_at) values ($1, 'p1', $2, 'paragraph', 'sum', 'A mention.', 1, $3, $3)`, document, address, at); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at, source_seq) values ($1, 'p1', $2, 'issue', 'PUB-1', 'mentions', 1, $3, $4)`, document, address, at, publication.ID); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			batch, err := readBlockRefRows(ctx, database, []any{"", "", "", ""})
			if err != nil {
				t.Fatal(err)
			}
			if len(batch) != 1 {
				t.Fatalf("batch has %d rows, want 1", len(batch))
			}
			if written, err := writeBlockRefBatch(ctx, database, batch); err != nil || written != 1 {
				t.Fatalf("backfill = %d, %v", written, err)
			}
			var gotCause int64
			var legacy *int64
			if err := database.Pool.QueryRow(ctx, `select source_event, legacy_source_seq from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'mentions' order by seq desc limit 1`, address).Scan(&gotCause, &legacy); err != nil {
				t.Fatal(err)
			}
			if gotCause != cause || legacy == nil || *legacy != publication.ID {
				t.Fatalf("backfilled (source_event, legacy_source_seq) = (%d, %v), want (%d, %d)", gotCause, legacy, cause, publication.ID)
			}
		})
	}
}
