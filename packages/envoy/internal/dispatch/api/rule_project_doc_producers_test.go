package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	ruleProjectProducerFamilies["docs_lifecycle"] = ruleProjectProducerFamily{
		Tables: map[string]string{
			"artifact_deletions":          "DELETE /api/v1/artifacts/{id} and POST restores -> deletedMarkStatement/clearedMarkStatement (api/artifact_removal.go), retaining the restored mark row",
			"artifact_retirements":        "docs.RetireDocument -> retireDocument (docs/retire.go)",
			"artifact_reviews":            "POST /api/v1/artifacts/{id}/reviews -> docs.QueueReview (docs/approval_review.go)",
			"decision_keeps":              "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep -> keepDecisionNode (api/decisions.go)",
			"doc_ask_block_authors":       "docs.Service.ReplaceText -> Ledger.recordSettlementCredit -> askAuthorsStatement (docs/ask_authors.go)",
			"doc_checkpoints":             "docs.PgVersioned.PruneAfter, after checkpoint commit and before finishing prune (docs/persistence.go)",
			"doc_closed_edit_sources":     "closed browser edit -> Service.SettleIssueDocuments -> clearSettlementPending (docs/persistence.go)",
			"doc_conditional_edit_queue":  "docs.Service.AcquireConditionalEdit -> admitConditionalEdit (docs/conditional_edit_queue.go)",
			"doc_pending_authors":         "docs.Service.ReplaceText -> Ledger.recordSettlementCredit -> queuePendingAuthors (docs/pending_author_rows.go)",
			"doc_retired_clients":         "POST /api/v1/issues/{key}/artifacts -> Service.ReplaceText -> rebuildUpload (docs/upload_rebuild.go)",
			"doc_snapshots":               "docs.PgVersioned.CaptureSnapshot (docs/persistence.go)",
			"document_edit_notices":       "POST /api/v1/artifacts/{id}/versions -> Service.NamedVersion -> recordEditNotice (docs/edit_notices.go)",
			"embedding_window_states":     "docs.Service.ReconcileBlockIndex -> windowDocument -> refs.WriteDocumentWindows -> writeWindows (refs/blocks.go)",
			"reference_excerpt_freshness": "POST /api/v1/issues/{key}/artifacts -> IndexDocumentReferences -> refs.QueueRecordExcerpts (refs/excerpts.go)",
			"reference_excerpt_owed":      "unchanged POST /api/v1/issues/{key}/artifacts -> indexUnrenderedVersion -> refs.OweExcerpts (refs/excerpts.go)",
			"search_text_versions_spec":   "textversions.FillToHorizonUnpaced -> textversions.SweepToEnd -> filler.narrow (textversions/specvectors.go)",
		},
		Seed:       seedRuleProjectDocProducers,
		AfterDrain: seedRuleProjectPendingDocProducers,
	}
}

func ruleProjectDocService(t *testing.T, world *driveWorld) *docs.Service {
	t.Helper()
	service := docs.New(docs.Deps{
		Store: world.raw, Request: storetest.Request(t, world.raw), Events: world.rig.served.deps.Events,
		Identity: headerIdentity(world.raw), Origins: testOrigins, Clock: clocktest.Held(),
		Settle: pastTheRun, CloseMargin: pastTheRun, NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("shut down the document producer: %v", err)
		}
	})
	return service
}

func ruleProjectDocUpload(t *testing.T, world *driveWorld, issue, name, markdown string) model.Artifact {
	t.Helper()
	return decodeBody[uploadedArtifact](t, world.asSession(t, driveSession, http.MethodPost,
		"/api/v1/issues/"+issue+"/artifacts", map[string]any{
			"name": name, "content": markdown,
			"precondition": uploadBaseNamed(t, world.rig.handler, "/api/v1/issues/"+issue+"/artifacts", name),
		}, http.StatusCreated)).Artifact
}

func ruleProjectDocWitness(t *testing.T, world *driveWorld, table, column, key string) {
	t.Helper()
	var rows int64
	query := "select count(*) from public." + pgx.Identifier{table}.Sanitize() + " where " + pgx.Identifier{column}.Sanitize() + "::text = $1"
	if err := world.raw.Pool.QueryRow(t.Context(), query, key).Scan(&rows); err != nil {
		t.Fatalf("read the %s producer's rows for %s: %v", table, key, err)
	}
	if rows == 0 {
		t.Fatalf("the real %s producer left no row for its own object %s", table, key)
	}
}

func seedRuleProjectDocProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	// Held settlement timers cannot discharge ordinary edits while the next producer waits for quiet.
	drain := testcleanup.Scope(t)
	defer drain()
	service := world.rig.served.deps.Docs.(*docs.Service)
	controlled := ruleProjectDocService(t, world)
	persistence := docs.NewPgVersioned(world.raw)
	for _, project := range []string{"ACME", "BETA"} {
		issue := world.values["producer"+project+"Issue"]
		artifact := world.values["producer"+project+"Artifact"]
		awaitSettled(t, world.raw, artifact)
		reviewDocument(t, world.rig.handler, artifact, ruleProjectProducerPerson, "approved", "The document producer is reviewed.")
		ruleProjectDocWitness(t, world, "artifact_reviews", "artifact_id", artifact)

		for _, restore := range []bool{false, true} {
			name := "producer-deleted.md"
			if restore {
				name = "producer-restored.md"
			}
			deleted := ruleProjectDocUpload(t, world, issue, name, "The document keeps its history through deletion.\n")
			awaitSettled(t, world.raw, deleted.ID)
			world.as(t, ruleProjectProducerPerson, http.MethodDelete, "/api/v1/artifacts/"+deleted.ID, nil, http.StatusNoContent)
			if restore {
				world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/artifacts/"+deleted.ID+"/restores", nil, http.StatusOK)
			}
			ruleProjectDocWitness(t, world, "artifact_deletions", "artifact_id", deleted.ID)
		}

		choices := ruleProjectDocUpload(t, world, issue, "producer-choices.md", ":::decision{#producer-decision}\nKeep the document's own decision.\n:::\n")
		awaitSettled(t, world.raw, choices.ID)
		decision, found, err := world.rig.served.readDecisionNode(t.Context(), world.raw.Pool,
			model.Actor{Kind: "user", ID: ruleProjectProducerPerson}, choices, "producer-decision")
		if err != nil || !found {
			t.Fatalf("read the producer's decision: found=%t, %v", found, err)
		}
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/artifacts/"+choices.ID+"/blocks/producer-decision/keep",
			map[string]string{"text_sha256": decision.TextSHA256}, http.StatusOK)
		ruleProjectDocWitness(t, world, "decision_keeps", "artifact_id", choices.ID)

		seedRuleProjectDocCopy(t, world, project, issue)

		snapshot := ruleProjectDocUpload(t, world, issue, "producer-snapshot.md", "The snapshot holds this document's actual state.\n")
		awaitSettled(t, world.raw, snapshot.ID)
		loaded, err := persistence.Load(t.Context(), snapshot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := persistence.CaptureSnapshot(t.Context(), snapshot.ID, "producer", loaded.Update); err != nil {
			t.Fatal(err)
		}
		ruleProjectDocWitness(t, world, "doc_snapshots", "artifact_id", snapshot.ID)
		world.values["producer"+project+"CheckpointDocument"] = snapshot.ID

		notice := ruleProjectDocUpload(t, world, issue, "producer-notice.md", "Before the person's edit.\n")
		awaitSettled(t, world.raw, notice.ID)
		if _, err := replaceDocumentText(world.raw, controlled, notice.ID, "After the person's edit.\n",
			model.Actor{Kind: "user", ID: ruleProjectProducerPerson}); err != nil {
			t.Fatal(err)
		}
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/artifacts/"+notice.ID+"/versions",
			map[string]string{"summary": "The person's document edit"}, http.StatusCreated)
		ruleProjectDocWitness(t, world, "document_edit_notices", "artifact_id", notice.ID)

		pending := ruleProjectDocUpload(t, world, issue, "producer-pending.md", "Before the pending document edit.\n")
		world.values["producer"+project+"PendingDocument"] = pending.ID
		owed := ruleProjectDocUpload(t, world, issue, "producer-excerpt.md", "Read dispatch://"+issue+" for this document's context.\n")
		world.values["producer"+project+"ExcerptDocument"] = owed.ID
		ruleProjectDocWitness(t, world, "reference_excerpt_freshness", "artifact_id", owed.ID)

		seedRuleProjectClosedDoc(t, world, controlled, project)
		seedRuleProjectLateDoc(t, world, service, project, issue)

		retired := ruleProjectDocUpload(t, world, issue, "producer-retired.md", "This document's saved versions stay readable.\n")
		awaitSettled(t, world.raw, retired.ID)
		tx, err := world.raw.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		retirement, err := docs.RetireDocument(t.Context(), tx, retired.ID,
			model.Actor{Kind: "system", ID: "document-producer"}, "The fixture retains the retirement record.")
		if err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		world.rig.served.deps.Events.Publish(retirement.Event)
		ruleProjectDocWitness(t, world, "artifact_retirements", "artifact_id", retired.ID)
	}

	seedRuleProjectRebuiltDocs(t, world)
	if err := textversions.FillToHorizonUnpaced(t.Context(), world.raw, events.NewHorizon(world.raw.Pool)); err != nil {
		t.Fatal(err)
	}
	if _, err := textversions.SweepToEnd(t.Context(), world.raw); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"ACME", "BETA"} {
		ruleProjectDocWitness(t, world, "search_text_versions_spec", "id", world.values["producer"+project+"Issue"])
	}
}

func seedRuleProjectDocCopy(t *testing.T, world *driveWorld, project, issue string) {
	t.Helper()
	blockID := "producer-copy-" + strings.ToLower(issue)
	source := ruleProjectDocUpload(t, world, issue, "producer-copy-source.md",
		"Context.\n\n:::ask{#"+blockID+" urgency=\"med\" multiple=\"false\"}\nWhich document should hold the copy?\n:::\n")
	awaitIndexedAskBlock(t, world.rig.handler, source.ID, blockID, "Which document should hold the copy?")
	ask := requireBlockAsk(t, world.rig.handler, issue, source.ID, blockID)
	copy := ruleProjectDocUpload(t, world, issue, "producer-copy.md", documentMarkdown(t, world.rig.handler, source.ID))
	awaitSettled(t, world.raw, copy.ID)
	var tuple string
	if err := world.raw.Pool.QueryRow(t.Context(), `
		select g.seq::text from graph_tuples g
		join document_blocks b on b.node_kind = g.from_kind and b.node_address = g.from_id
		where b.artifact_id = $1::uuid and g.kind = 'copied_from' and g.to_kind = 'ask'
		  and g.to_id = $2 and g.asserted
		order by g.seq desc limit 1`, copy.ID, ask).Scan(&tuple); err != nil {
		t.Fatalf("read the normal document copy's asserted source tuple: %v", err)
	}
	world.values["producer"+project+"CopyAsk"] = ask
	world.values["producer"+project+"CopyArtifact"] = copy.ID
	world.values["producer"+project+"CopyTuple"] = tuple
	if project == "ACME" {
		world.values["copyAsk"], world.values["copyArtifact"], world.values["copyTuple"] = ask, copy.ID, tuple
	}
}

func seedRuleProjectClosedDoc(t *testing.T, world *driveWorld, service *docs.Service, project string) {
	t.Helper()
	issue := decodeBody[model.Issue](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "A document edited across its issue's close", "force": true, "spec": "Context.\n",
		"components": map[string]string{"mode": "none", "reason": "The document has no architecture attachment."},
	}, http.StatusCreated))
	awaitSettled(t, world.raw, issue.PrimaryArtifactID)
	peer := connectBrowserPeer(t, service, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]string{"status": "done"}, http.StatusOK)
	stored := storedUpdateCount(t, world.raw, issue.PrimaryArtifactID)
	peer.appendParagraph(t, ":::ask{#producer-closed urgency=\"med\" multiple=\"false\"}\nWho wrote this block while closed?\n:::\n")
	peer.barrier(t)
	awaitStoredUpdates(t, world.raw, issue.PrimaryArtifactID, stored+1)
	if err := service.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	awaitSettled(t, world.raw, issue.PrimaryArtifactID)
	ruleProjectDocWitness(t, world, "doc_closed_edit_sources", "artifact_id", issue.PrimaryArtifactID)
	ruleProjectDocWitness(t, world, "doc_ask_block_authors", "artifact_id", issue.PrimaryArtifactID)
	peer.closeAndWait(t)
}

func seedRuleProjectLateDoc(t *testing.T, world *driveWorld, service *docs.Service, project, issue string) {
	t.Helper()
	var next int
	if err := world.raw.Pool.QueryRow(t.Context(), `select coalesce(max(number), 0) + 1 from issues where project_key = $1`, project).Scan(&next); err != nil {
		t.Fatal(err)
	}
	target := project + "-" + strconv.Itoa(next)
	// An explicit dispatch:// address is indexed before its target exists; a bare key is not.
	document := ruleProjectDocUpload(t, world, issue, "producer-late.md",
		"Read "+target+" after it exists.\n\n"+strings.Repeat("- Context.\n", itemsOverTheBlockBound))
	awaitSettled(t, world.raw, document.ID)
	if indexed := blockIndexVersion(t, world.raw, document.ID); indexed != nil {
		t.Fatalf("the late document's upload indexed version %d, want its blocks left to the reconciliation", *indexed)
	}
	var mentioned bool
	if err := world.raw.Pool.QueryRow(t.Context(), `
		select exists(select 1 from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2)
		    or exists(select 1 from block_refs where artifact_id = $1::uuid and to_kind = 'issue' and to_id = $2)`,
		document.ID, target).Scan(&mentioned); err != nil {
		t.Fatal(err)
	}
	if mentioned {
		t.Fatalf("the late document already mentions %s before its target exists", target)
	}
	created := decodeBody[model.Issue](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "The late reference's real target", "force": true}, http.StatusCreated))
	if created.Key != target {
		t.Fatalf("the late target was %s, want the next project issue %s", created.Key, target)
	}
	testwait.Until(t, "the late document's real publication and window stamp", func() (string, bool) {
		if _, err := service.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatal(err)
		}
		var published, windowed bool
		if err := world.raw.Pool.QueryRow(t.Context(), `
			select exists(select 1 from events where type = 'references.published'
			              and payload->>'artifact_id' = $1 and issue_key is null and project_key is null and artifact_id is null),
			       exists(select 1 from embedding_window_states where kind = 'document_block' and owner_key = $1)`, document.ID).Scan(&published, &windowed); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("published=%t windowed=%t", published, windowed), published && windowed
	})
	requireIndexedAt(t, world.raw, document.ID, 1)
	var blocks int
	if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from document_blocks where artifact_id = $1`, document.ID).Scan(&blocks); err != nil || blocks != blocksOverTheBound+1 {
		t.Fatalf("the late document holds %d indexed blocks, want %d: %v", blocks, blocksOverTheBound+1, err)
	}
	world.values["producer"+project+"PublishedArtifact"] = document.ID
}

func seedRuleProjectRebuiltDocs(t *testing.T, world *driveWorld) {
	t.Helper()
	// The only retired-client producer rebuilds an upload whose history approaches the real decode cap.
	writer := crdt.New(crdt.WithClientID(7))
	fragment := writer.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		next, err := pmdoc.ParseForWrite("Kept paragraph.\n\n"+strings.Repeat(string(rune('a'+index%26))+"\n\n", 4096), tree)
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.TransactE(func(tx *crdt.Transaction) error { return pmdoc.Update(tx, fragment, next) }); err != nil {
			t.Fatal(err)
		}
		tree = next
	}
	items := func() uint64 {
		t.Helper()
		decoder := encoding.NewDecoder(crdt.EncodeStateAsUpdateV1(writer, nil))
		clients, err := decoder.ReadVarUint()
		if err != nil || clients != 1 {
			t.Fatalf("read the rebuild history's client count: %d, %v", clients, err)
		}
		count, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	write(0)
	first := items()
	write(1)
	added := items() - first
	cap := uint64(docs.MaxUpdateItems())
	versions := 2 + int((cap-64-first)/added) - 1
	for index := 2; index < versions; index++ {
		write(index)
	}
	if count := items(); count > cap-64 || count+added <= cap-64 {
		t.Fatalf("the real rebuild history holds %d items with %d per replacement, cap %d", count, added, cap)
	}
	update := crdt.EncodeStateAsUpdateV1(writer, nil)
	writer, fragment, tree = nil, nil, nil
	service := world.rig.served.deps.Docs.(*docs.Service)
	for _, project := range []string{"ACME", "BETA"} {
		issue := world.values["producer"+project+"Issue"]
		document := ruleProjectDocUpload(t, world, issue, "producer-rebuild.md", "Seed.\n")
		awaitSettled(t, world.raw, document.ID)
		if err := service.Evict(t.Context(), document.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := docs.NewPgVersioned(world.raw).AppendUpdate(t.Context(), document.ID, update); err != nil {
			t.Fatal(err)
		}
		rebuilt := ruleProjectDocUpload(t, world, issue, "producer-rebuild.md",
			"Kept paragraph.\n\n"+strings.Repeat("z\n\n", 8192))
		if rebuilt.ID != document.ID {
			t.Fatalf("the upload made %s instead of rebuilding %s", rebuilt.ID, document.ID)
		}
		var clients int
		if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from doc_retired_clients where artifact_id = $1 and client = 7`, document.ID).Scan(&clients); err != nil || clients != 1 {
			t.Fatalf("the actual upload retired %d rows for its old client: %v", clients, err)
		}
	}
}

func seedRuleProjectPendingDocProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	service := ruleProjectDocService(t, world)
	for _, project := range []string{"ACME", "BETA"} {
		document := world.values["producer"+project+"PendingDocument"]
		if _, err := replaceDocumentText(world.raw, service, document,
			":::ask{#producer-pending urgency=\"med\" multiple=\"false\"}\nWho owns the pending edit?\n:::\n",
			model.Actor{Kind: "user", ID: ruleProjectProducerPerson}); err != nil {
			t.Fatal(err)
		}
		ruleProjectDocWitness(t, world, "doc_pending_authors", "artifact_id", document)
		ruleProjectDocWitness(t, world, "doc_ask_block_authors", "artifact_id", document)

		queued := world.values["producer"+project+"CheckpointDocument"]
		release, err := service.AcquireConditionalEdit(t.Context(), queued)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, release)
		ruleProjectDocWitness(t, world, "doc_conditional_edit_queue", "artifact_id", queued)

		loaded, err := docs.NewPgVersioned(world.raw).Load(t.Context(), queued)
		if err != nil {
			t.Fatal(err)
		}
		gate := storetest.NewStatementGate()
		pruning := &store.Store{Pool: storetest.Traced(t, world.raw.Pool, gate, nil)}
		ctx, cancel := context.WithCancel(t.Context())
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "delete from doc_updates where artifact_id = $1 and version > $2")
		}, func(context.Context, *pgx.Conn) { cancel() })
		err = docs.NewPgVersioned(pruning).PruneAfter(ctx, queued, loaded.Version, loaded.Update)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the interrupted prune answered %v, want cancellation after its committed checkpoint", err)
		}
		ruleProjectDocWitness(t, world, "doc_checkpoints", "artifact_id", queued)

		excerpt := world.values["producer"+project+"ExcerptDocument"]
		markdown := documentMarkdown(t, world.rig.handler, excerpt)
		issue := world.values["producer"+project+"Issue"]
		ruleProjectDocUpload(t, world, issue, "producer-excerpt.md", markdown)
		ruleProjectDocWitness(t, world, "reference_excerpt_owed", "artifact_id", excerpt)
	}
}
