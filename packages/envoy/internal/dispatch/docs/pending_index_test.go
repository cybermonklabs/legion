package docs

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOnlyAPendingArtifactSkipsTheSixPriorIndexReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		pending, upload bool
	}{
		{name: "stored artifact"},
		{name: "pending create", pending: true},
		{name: "pending document upload", pending: true, upload: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			prepared := mustPrepareSeed(t, "# Index\n\nSee dispatch://DOC-1.\n")
			ctx := context.Background()
			trace := &storetest.StatementRecorder{}
			pool := storetest.Traced(t, service.store.Pool, trace, nil)
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if row.upload {
				issue, project := "DOC-1", "DOC"
				artifact, _, err := QueueNewArtifact(joined, ledger, NewArtifact{
					IssueKey: &issue, Project: &project, RefPrefix: issue, Slug: "pending", Name: "pending.md", Kind: "doc",
					CreatedBy: model.Actor{Kind: "user", ID: "alice"},
				})
				if err != nil {
					t.Fatal(err)
				}
				artifactID = artifact.ID
			} else if row.pending {
				if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&artifactID); err != nil {
					t.Fatal(err)
				}
				ledger.RegisterPendingArtifact(artifactID, refs.DocumentAddress{RefKey: "DOC-1/pending", IssueKey: "DOC-1", Project: "DOC"})
			}
			markdown, err := service.SeedText(joined, artifactID, prepared, model.Actor{Kind: "user", ID: "alice"})
			if err != nil {
				t.Fatal(err)
			}
			version, err := ledger.QueueVersion(joined, artifactID, markdown, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := len(trace.Statements())
			if _, _, err := service.IndexDocumentReferences(joined, artifactID, version.Number, markdown); err != nil {
				t.Fatal(err)
			}
			statements := trace.Statements()[before:]
			for _, read := range []struct{ name, sql string }{
				{"stored blocks", "select b.block_id, b.text_sha256"},
				{"block references", "from block_refs where artifact_id = $1"},
				{"block stand", "select v.artifact_id is not null"},
				{"cited blocks", "select 'block', b.node_id"},
				{"held targets", "select to_kind, to_id from refs where from_kind = $1"},
				{"moved excerpts", "select r.to_kind, r.to_id, r.excerpt_version"},
			} {
				found := slices.ContainsFunc(statements, func(sql string) bool {
					return strings.Contains(strings.Join(strings.Fields(sql), " "), read.sql)
				})
				if found == row.pending {
					t.Errorf("%s read sent = %t, pending = %t; only a pending UUID proves its stored state empty\n%s", read.name, found, row.pending, strings.Join(statements, "\n"))
				}
			}
			if !slices.ContainsFunc(statements, func(sql string) bool { return strings.Contains(sql, "select block.ordinality") }) {
				t.Fatal("the address-keyed block-parent comparison did not run")
			}
		})
	}
}

// Two queued indexes of one newly minted document must reconcile against each other, not against
// the empty tables. The committed block rows, references and gone node are the reader's result.
func TestAPendingArtifactsSecondIndexKeepsTheFirstPlansState(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	var artifactID string
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&artifactID); err != nil {
		t.Fatal(err)
	}
	const refKey = "DOC-1/pending-index"
	actor := model.Actor{Kind: "user", ID: "alice"}
	at, err := ledger.Now(joined)
	if err != nil {
		t.Fatal(err)
	}
	document := graphstore.PlanUncaused([]graphstore.Node{graphstore.ArtifactNode(refKey, "DOC", "", actor, at)}, nil)
	ledger.RegisterPendingArtifact(artifactID, refs.DocumentAddress{RefKey: refKey, IssueKey: "DOC-1", Project: "DOC"})
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, document)
		b.Queue("create the pending document", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'DOC-1', 'DOC', 'pending-index', 'pending-index.md', 'doc', '{"kind":"user","id":"alice"}')
		`, artifactID)
		graphstore.QueueCaused(b, document, graphstore.NoEvent)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, markdown := range []string{
		":::requirement{#kept}\nSee dispatch://DOC-1.\n:::\n\n:::requirement{#dropped}\nSee dispatch://MISSING-1.\n:::\n",
		":::requirement{#kept}\nNow see dispatch://DOC-1 and dispatch://DOC-1/artifact/pending-index.\n:::\n",
	} {
		prepared := mustPrepareSeed(t, markdown)
		// Supply each version's rendering without a room edit: this test exercises the index's
		// two read-phase plans and their one write phase, not the document's update protocol.
		ledger.seeded(artifactID, prepared.rendered, actor, false)
		version, err := ledger.QueueVersion(joined, artifactID, prepared.rendered.markdown, []model.Actor{actor}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, stated, err := service.IndexDocumentReferences(joined, artifactID, version.Number, prepared.rendered.markdown)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, stated, graphstore.NoEvent)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// Registering the same pending address again must not reset an already queued plan.
		ledger.RegisterPendingArtifact(artifactID, refs.DocumentAddress{RefKey: refKey, IssueKey: "DOC-1", Project: "DOC"})
		replayed, restated, err := service.IndexDocumentReferences(joined, artifactID, version.Number, prepared.rendered.markdown)
		if err != nil {
			t.Fatal(err)
		}
		if len(replayed.Targets) != 0 || len(replayed.TruncatedKinds) != 0 || len(restated.Nodes) != 0 || len(restated.Tuples) != 0 {
			t.Fatalf("same-version pending replay moved references or restated blocks: %+v, %+v; want the queued stand, targets and excerpts preserved", replayed, restated)
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := service.store.Pool.Query(ctx, `select block_id from document_blocks where artifact_id = $1 order by block_id`, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// The requirement's paragraph has a generated id too; the dropped requirement must be gone,
	// while the surviving one and its new reference remain.
	if !slices.Contains(blocks, "kept") || slices.Contains(blocks, "dropped") {
		t.Fatalf("committed blocks = %v, want kept and no dropped", blocks)
	}
	var gone string
	if err := service.store.Pool.QueryRow(ctx, `select state from graph_nodes where kind = 'block' and id = $1`, refKey+"#dropped").Scan(&gone); err != nil || gone != "gone" {
		t.Fatalf("dropped block state = %q, %v, want gone", gone, err)
	}
	for _, table := range []string{"refs", "block_refs"} {
		predicate := "from_kind = 'artifact' and from_id = $1"
		if table == "block_refs" {
			predicate = "artifact_id = $1"
		}
		rows, err := service.store.Pool.Query(ctx, `select distinct to_kind, to_id from `+table+` where `+predicate+` order by to_kind, to_id`, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		var targets []refs.Target
		for rows.Next() {
			var target refs.Target
			if err := rows.Scan(&target.Kind, &target.ID); err != nil {
				t.Fatal(err)
			}
			targets = append(targets, target)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := []refs.Target{{Kind: "artifact", ID: refKey}, {Kind: "issue", ID: "DOC-1"}}
		if !reflect.DeepEqual(targets, want) {
			t.Errorf("%s targets = %+v, want %+v", table, targets, want)
		}
	}
}

func TestAPendingDocumentUploadKeepsTheUnskippedIndexRowsAndStamps(t *testing.T) {
	t.Parallel()
	pendingIndexMatchesStored(t, false)
}

func TestAPendingCreateKeepsTheUnskippedIndexRowsAndStamps(t *testing.T) {
	t.Parallel()
	pendingIndexMatchesStored(t, true)
}

// Both producers use the ordinary index and record statements. The no-skip control sends just
// the artifact creation first, then indexes through a fresh ledger with no pending registration.
func pendingIndexMatchesStored(t *testing.T, spec bool) {
	t.Helper()
	self := "dispatch://DOC-1/artifact/uploaded"
	eventKind := "artifact.created"
	if spec {
		self, eventKind = "dispatch://DOC-1/spec", "issue.created"
	}
	prepared := mustPrepareSeed(t, "# Uploaded\n\nSee dispatch://DOC-1 and https://dispatch.example/issues/DOC-1, and "+self+".\n")
	var unskipped string
	for _, pending := range []bool{false, true} {
		service, _ := newTestService(t)
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		issue, project := "DOC-1", "DOC"
		actor := model.Actor{Kind: "user", ID: "alice"}
		var artifact model.Artifact
		var documentNode graphstore.Uncaused
		if spec {
			artifact = model.Artifact{IssueKey: &issue, Project: project, RefKey: issue + "/spec", Slug: "spec", Name: "spec.md", Kind: "doc", Primary: true, CreatedBy: actor}
			var number int
			if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(project),
				`select next_number, gen_random_uuid()::text from projects where key = $1`,
				[]any{project}, &number, &artifact.ID); err != nil {
				t.Fatal(err)
			}
			artifact.CreatedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey)
			if err != nil {
				t.Fatal(err)
			}
			documentNode = graphstore.PlanUncaused([]graphstore.Node{graphstore.ArtifactNode(artifact.RefKey, project, "", actor, artifact.CreatedAt)}, nil)
			ledger.RegisterPendingArtifact(artifact.ID, refs.DocumentAddress{
				RefKey: artifact.RefKey, IssueKey: issue, Project: project,
				Ref: refs.ArtifactRef(&issue, project, nil, "spec", "doc", true),
			})
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, documentNode)
				b.Queue("create the spec", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
					values ($1, 'DOC-1', 'DOC', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
				`, artifact.ID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			artifact, documentNode, err = QueueNewArtifact(joined, ledger, NewArtifact{
				IssueKey: &issue, Project: &project, RefPrefix: issue, Slug: "uploaded", Name: "uploaded.md", Kind: "doc", CreatedBy: actor,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if !pending {
			// Send only the creation first, without committing. A fresh ledger then indexes
			// the stored row with no pending registration and all the ordinary prior reads.
			if err := ledger.runQueue(joined, nil); err != nil {
				t.Fatal(err)
			}
			joined, ledger = service.Join(ctx, tx)
			defer ledger.Discard()
		}
		markdown, err := service.SeedText(joined, artifact.ID, prepared, actor)
		if err != nil {
			t.Fatal(err)
		}
		version, err := ledger.QueueVersion(joined, artifact.ID, markdown, []model.Actor{actor}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ledger.WroteVersion(artifact.ID, version, markdown)
		if err := RecordPreparedTaskProgress(joined, tx, artifact.ID, prepared.TaskProgress()); err != nil {
			t.Fatal(err)
		}
		var stated graphstore.Uncaused
		if spec {
			_, stated, err = ledger.IndexCreatedSpec(joined, artifact.ID, version, markdown, nil)
		} else {
			_, stated, err = service.IndexDocumentReferences(joined, artifact.ID, version.Number, markdown)
		}
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(map[string]any{"artifact": map[string]any{"id": artifact.ID}})
		if err != nil {
			t.Fatal(err)
		}
		event, err := recordIssueEvent(ctx, tx, issue, eventKind, aliceActor, payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			refs.QueueStamp(b, "artifact", artifact.ID)
			graphstore.QueueCaused(b, documentNode, event)
			graphstore.QueueCaused(b, stated, event)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var snapshot string
		var mentions, wrongStamps int
		if err := service.store.Pool.QueryRow(ctx, `
			select jsonb_build_object(
				'blocks', (select jsonb_agg(jsonb_build_array(
					b.block_id, b.type, b.text_sha256, b.excerpt, b.changed_version, b.changed_at = $3,
					n.supertag, n.state, n.source_event = $2) order by b.block_id)
					from document_blocks b join graph_nodes n on n.kind = b.node_kind and n.id = b.node_address
					where b.artifact_id = $1),
				'texts', (select jsonb_agg(jsonb_build_array(block_id, version, text) order by block_id, version)
					from document_block_texts where artifact_id = $1),
				'refs', (select jsonb_agg(jsonb_build_array(to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version, source_seq = $2)
					order by to_kind, to_id) from refs where from_kind = 'artifact' and from_id = $1::text),
				'block_refs', (select jsonb_agg(jsonb_build_array(block_id, kind, to_kind, to_id, to_types, node_kind, node_address, source_seq = $2)
					order by block_id, kind, to_kind, to_id) from block_refs where artifact_id = $1),
				'stand', (select jsonb_build_array(version, store_version, store_owed_at is not null)
					from document_block_versions where artifact_id = $1),
				'facts', (select jsonb_agg(jsonb_build_array(from_kind, from_id, kind, to_kind, to_id, asserted, source_event = $2,
					legacy_source_seq is null or legacy_source_seq = $2)
					order by from_kind, from_id, kind, to_kind, to_id, asserted)
					from graph_tuples where from_kind = 'block' and starts_with(from_id, $4 || '#'))
			)::text,
			(select count(*) from refs where from_kind = 'artifact' and from_id = $1::text),
			(select count(*) from (
				select source_seq from refs where from_kind = 'artifact' and from_id = $1::text
				union all select source_seq from block_refs where artifact_id = $1
				union all select source_event from graph_nodes where kind = 'block' and starts_with(id, $4 || '#')
				union all select source_event from graph_tuples where from_kind = 'block' and starts_with(from_id, $4 || '#')
			) r where source_seq is distinct from $2)
		`, artifact.ID, event, version.CreatedAt, artifact.RefKey).Scan(&snapshot, &mentions, &wrongStamps); err != nil {
			t.Fatal(err)
		}
		if mentions != 2 || wrongStamps != 0 {
			t.Fatalf("pending=%t spec=%t: document mentions=%d, wrong event stamps=%d; want two document targets and every index row caused or stamped by %s", pending, spec, mentions, wrongStamps, eventKind)
		}
		if !pending {
			unskipped = snapshot
		} else if snapshot != unskipped {
			t.Fatalf("pending index (spec=%t) differs from the ordinary index (UUIDs, times and event IDs normalized):\npending %s\nordinary %s", spec, snapshot, unskipped)
		}
	}
}
