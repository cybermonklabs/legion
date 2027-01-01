//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets the process's commit hook (OnTransactionSchemaCheckForTest).
func TestAScopeAnInstallOvertakesStaysOwedForTheNextTick(t *testing.T) {
	useCalloutKindUncreatable(t)
	database, service := blockIndexService(t)
	spec := createRawSpec(t, database, ":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	comment := createRawComment(t, database, "Answered by #q1.")
	settle(t, database, spec)
	reconcileBlockIndex(t, service, "")
	ask := settleQuestion(t, database, spec, "q1", "Ship it?")
	if _, err := database.Pool.Exec(context.Background(), `
		delete from block_grammar_owed;
		delete from refs_grammar_owed where kind <> 'scope';
		update comment_block_state set owed_at = null;
		update message_block_state set owed_at = null;
		update ask_block_state set owed_at = null;
	`); err != nil {
		t.Fatalf("settle every queue but the scope's: %v", err)
	}
	if owed := owedTexts(t, database); !slices.Contains(owed, "scope "+spec) {
		t.Fatalf("the queue holds %v before the tick, want the scope of %s owed", owed, spec)
	}
	installed := false
	OnTransactionSchemaCheckForTest(func() {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	reconcileBlockIndex(t, service, "")
	if !installed {
		t.Fatal("the tick re-indexed no source, so no install landed during the scope's re-index")
	}
	if owed := owedTexts(t, database); !slices.Contains(owed, "scope "+spec) {
		t.Fatalf("after the tick an install overtook the queue holds %v, want the scope of %s still owed", owed, spec)
	}
	reconcileBlockIndex(t, service, "")
	if owed := owedTexts(t, database); slices.Contains(owed, "scope "+spec) {
		t.Fatalf("after the next tick the queue holds %v, want the scope settled", owed)
	}
	assertRef(t, database, "comment", comment, "ask", ask, refsGrammarWritten)
}

func latestVersionDigest(t *testing.T, service *Service, id string) string {
	t.Helper()
	var digest string
	if err := service.store.Pool.QueryRow(context.Background(), `select f.schema_digest from artifact_version_forms f
		join artifact_versions v on v.id = f.version_id where v.artifact_id = $1 order by v.number desc limit 1`, id).Scan(&digest); err != nil {
		t.Fatalf("read the stored spelling's schema: %v", err)
	}
	return digest
}

func stampVersion(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		with stamped as (
			update artifact_versions set renderer_version = $2 where artifact_id = $1 returning id
		)
		insert into artifact_version_forms (version_id, schema_version, schema_digest)
		select id, $3, $4 from stamped
	`, artifactID, pmdoc.RendererVersion, pmdoc.ServedSchema().Version(), pmdoc.ServedSchema().Digest())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stamp the version with this renderer and the served schema: %v, %v", tag, err)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets the process's commit hook (OnTransactionSchemaCheckForTest).
func TestTheNextPassRecordsAVersionAnInstallRespells(t *testing.T) {
	type pass struct {
		name       string
		owe        []string
		run        func(t *testing.T, service *Service) int
		onRead     func(t *testing.T, service *Service, id string, hook func())
		recordedAt func(t *testing.T, service *Service, id string) *int
	}
	passes := []pass{
		{
			name: "the block index",
			owe:  []string{`update document_block_versions set version = null where artifact_id = $1::uuid`},
			run: func(t *testing.T, service *Service) int {
				return reconcileBlockIndex(t, service, "").Documents
			},
			onRead: func(t *testing.T, _ *Service, _ string, hook func()) {
				OnTransactionSchemaCheckForTest(hook)
				testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
			},
			recordedAt: func(t *testing.T, service *Service, id string) *int {
				return blockIndexAt(t, service.store, id)
			},
		},
		{
			name: "the excerpts",
			owe: []string{
				`update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`,
				`delete from reference_excerpt_freshness where artifact_id = $1::uuid`,
				`delete from reference_excerpt_backoff where artifact_id = $1::uuid`,
			},
			run: func(t *testing.T, service *Service) int {
				documents, _, err := service.ReconcileReferenceExcerpts(t.Context())
				if err != nil {
					t.Fatalf("the excerpt pass: %v", err)
				}
				return documents
			},
			onRead: func(_ *testing.T, service *Service, id string, hook func()) {
				service.afterExcerptRead = func(owner string) {
					if owner == id {
						hook()
					}
				}
			},
			recordedAt: func(t *testing.T, service *Service, id string) *int {
				return excerptFreshnessOf(t, service.store, id)
			},
		},
	}
	for _, pass := range passes {
		for _, row := range []struct {
			name                       string
			closed, overtaken, unnamed bool
		}{
			{name: "an open room"},
			{name: "no open room", closed: true},
			{name: "a pass the install overtakes", overtaken: true},
			{name: "a version that names no schema", unnamed: true},
		} {
			t.Run(pass.name+"/"+row.name, func(t *testing.T) {
				useCalloutKindUncreatable(t)
				service, id := newResidentReadService(t, calloutsDocument+"\nRead dispatch://DOC-1 here.\n")
				settleCurrentGeneration(t, service, id)
				version, _ := newestVersion(t, service, id)
				if digest := latestVersionDigest(t, service, id); digest != pmdoc.ServedSchema().Digest() {
					t.Fatalf("the settled version names schema %q, want the served %q", digest, pmdoc.ServedSchema().Digest())
				}
				if row.unnamed {
					if tag, err := service.store.Pool.Exec(t.Context(), `update artifact_version_forms f set schema_digest = ''
						from artifact_versions v where v.id = f.version_id and v.artifact_id = $1`, id); err != nil || tag.RowsAffected() == 0 {
						t.Fatalf("take the schema's name off the stored versions: %v, %v", tag, err)
					}
				}
				for _, statement := range pass.owe {
					if _, err := service.store.Pool.Exec(t.Context(), statement, id); err != nil {
						t.Fatalf("leave %s owed: %v", pass.name, err)
					}
				}
				if row.closed {
					closeDocumentRoom(t, service, id)
				}
				if row.overtaken {
					installed := false
					pass.onRead(t, service, id, func() {
						if !installed {
							installed = true
							installRespellingSchema(t)
						}
					})
					if recorded := pass.run(t, service); !installed || recorded != 0 || pass.recordedAt(t, service, id) != nil {
						t.Fatalf("the pass an install overtook recorded %d documents, installed %t, want nothing recorded", recorded, installed)
					}
				} else {
					installRespellingSchema(t)
				}
				text, _, err := service.TextWithBlocks(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if stored := latestVersionMarkdown(t, service, id); text == stored {
					t.Fatalf("the install left the document's text as the stored version spells it, so the row proves nothing: %q", stored)
				}
				if recorded := pass.run(t, service); recorded != 1 {
					t.Fatalf("the pass after the install recorded %d documents, want the owed one", recorded)
				}
				if at := pass.recordedAt(t, service, id); at == nil || *at != version {
					t.Errorf("after the pass %s stands at %v, want version %d", pass.name, at, version)
				}
			})
		}
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABatchAnInstallOvertakesIsNotCommittedAndTheNextPassRespellsTheOneBefore(t *testing.T) {
	useCalloutKindUncreatable(t)
	ctx := context.Background()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "batches-across-an-install", calloutsDocument)
	service.blockBatchSize = 1
	byBlockID := func(a, b indexedBlock) int { return strings.Compare(a.id, b.id) }
	var before []indexedBlock
	indexed := func() []indexedBlock {
		blocks, err := indexedBlocks(ctx, database.Pool, d.id)
		if err != nil {
			t.Fatalf("read the indexed blocks: %v", err)
		}
		slices.SortFunc(blocks, byBlockID)
		return blocks
	}
	d.between = func() error {
		before = indexed()
		if len(before) == 0 {
			t.Fatal("the first batch wrote no block: this test proves nothing")
		}
		installRespellingSchema(t)
		return nil
	}
	if ended, err := d.run(ctx, time.Minute); err != nil || ended || d.batches != 1 {
		t.Fatalf("the pass an install overtook answered indexed=%t (%v) after %d batches, want it to end after the first with no failure", ended, err, d.batches)
	}
	if after := indexed(); !slices.Equal(after, before) {
		t.Fatalf("the batch an install overtook left the blocks %v, want those of the batch before it, %v", after, before)
	}
	if at := blockIndexAt(t, database, d.id); at != nil {
		t.Fatalf("the pass an install overtook left the index at version %d, want the document still owed", *at)
	}

	d.between = nil
	if ended, err := d.run(ctx, time.Minute); err != nil || !ended {
		t.Fatalf("the next pass answered indexed=%t (%v), want the document indexed", ended, err)
	}
	d.requireIndexed(t, "after the next pass")
	markdown, blocks, err := service.TextWithBlocks(ctx, d.id)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if !strings.Contains(markdown, calloutKindDefault) {
		t.Fatalf("the install respells nothing in %q: this test proves nothing", markdown)
	}
	var want []indexedBlock
	for _, block := range blocks {
		want = append(want, indexedBlock{id: block.ID, typ: block.Type, sum: refs.BlockTextSum(markdown[block.From:block.To])})
	}
	slices.SortFunc(want, byBlockID)
	if after := indexed(); !slices.Equal(after, want) {
		t.Errorf("the index holds the blocks %v, want those of the installed schema, %v", after, want)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestBlockIndexReadsTwoInstallsOvertakeLeaveTheDocumentWithNoFailure(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	for _, pass := range []struct {
		name string
		read func() (bool, error)
	}{
		{"a window pass", func() (bool, error) { return service.windowDocument(context.Background(), id) }},
		{"a window repair", func() (bool, error) { return service.repairWindowOwner(context.Background(), "document", id) }},
		{"a document index", func() (bool, error) {
			indexed, ahead, err := service.indexOwedDocument(context.Background(), owedDocument{id: id, version: 1}, nil)
			return indexed || ahead, err
		}},
	} {
		installEarlierSchemaAgain(t)
		installRespellingSchema(t)
		builds := 0
		service.OnResidentBuildForTest(func(string) {
			builds++
			switch builds {
			case 1:
				installEarlierSchemaAgain(t)
			case 2:
				installRespellingSchema(t)
			}
		})
		testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
		if wrote, err := pass.read(); err != nil || wrote {
			t.Errorf("%s whose read two installs overtook wrote %t (%v), want nothing written and no failure", pass.name, wrote, err)
		}
		if builds != 3 {
			t.Errorf("the read of %s two installs overtook built %d resident entries, want 3", pass.name, builds)
		}
		service.OnResidentBuildForTest(nil)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheAskBlocksARoomHoldsAtItsLoadAreTheLoadsOwn(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newResidentReadService(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n\nOutside paragraph.\n")
	installed := false
	service.afterLoadRendered = func(room string) {
		if room == id && !installed {
			installed = true
			if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
				t.Errorf("install the schema in which poll and not ask waits: %v", err)
			}
		}
	}
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	if !installed {
		t.Fatal("the room loaded with no install after its load's check")
	}
	state := service.room(id)
	state.mu.Lock()
	_, observed := state.askBlocks["ttl"]
	state.mu.Unlock()
	rendering := service.renderingOf(room)
	noted := false
	room.View(func(*crdt.ApplyView) { _, noted = rendering.asks["ttl"] })
	if !observed || !noted {
		t.Errorf("after an install right after its load the room observes ttl %t and notes it %t, want both: the load's schema reads ttl as an ask", observed, noted)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAResidentReadAfterAnInstallWritesNothingBackIntoTheRoomsRendering(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	waitForLandedAppends(t, service, id)
	rendering := service.renderingOf(room)
	held := func() (*layoutRendering, *layoutRendering) {
		var own, cached *layoutRendering
		room.View(func(*crdt.ApplyView) {
			own = rendering.rendering
			rendering.resident.mu.Lock()
			cached = rendering.resident.rendering
			rendering.resident.mu.Unlock()
		})
		return own, cached
	}
	loaded, cachedBefore := held()
	if loaded == nil || cachedBefore != loaded {
		t.Fatalf("after the load the room holds %v and its reads %v, want the load's rendering in both", loaded, cachedBefore)
	}
	installRespellingSchema(t)
	if markdown, _, err := service.TextWithBlocks(context.Background(), id); err != nil || strings.Count(markdown, calloutKindDefault) != 2 {
		t.Fatalf("the resident read after the install answered %q (%v), want the installed schema's spelling", markdown, err)
	}
	if own, cached := held(); own != loaded || cached != loaded {
		t.Errorf("after the read the room holds %p and its reads %p, want the load's %p in both: the read keeps its layout in its entry", own, cached, loaded)
	}
}

func sharedWriteState(t *testing.T, l *Ledger) string {
	t.Helper()
	var written int64
	if err := l.writes.Tx().QueryRow(context.Background(), `
		select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from pg_stat_xact_user_tables
	`).Scan(&written); err != nil {
		t.Errorf("read the rows the write's transaction changed: %v", err)
	}
	queue := reflect.ValueOf(l.writes).Elem()
	var b strings.Builder
	fmt.Fprintf(&b, "rows changed %d, %d queued writes, %d after them; ", written, queue.FieldByName("queue").Len(), queue.FieldByName("afterWrites").Len())
	unsent := reflect.ValueOf(l.Asks).Elem()
	for index := range unsent.NumField() {
		if field := unsent.Field(index); field.Kind() == reflect.Map || field.Kind() == reflect.Slice {
			fmt.Fprintf(&b, "unsent %s %d; ", unsent.Type().Field(index).Name, field.Len())
		}
	}
	fmt.Fprintf(&b, "removals %v; whole texts %v; read-backs %d; seeds %d; versions %d; events %d; flushes %d; ",
		l.removals, l.wholeTexts, len(l.readBacks), len(l.seeds), len(l.versions), len(l.events), len(l.flushes))
	for _, id := range l.order {
		write := l.live[id]
		fmt.Fprintf(&b, "write %s: %d updates, %d versions, renamed %v, carried %v, added %v, loss %t, read tree %p, removed marks %v, upload verdicts %v; ",
			id, len(write.updates), len(write.versions), write.renamedAskBlockIDs, write.carriedAskAuthors, write.addedAskBlockIDs, write.loss != nil, write.readTree,
			write.removedMarkBlocks, write.uploadVerdicts)
	}
	return b.String()
}

type writeStepWatch struct {
	ledger   *Ledger
	start    string
	fresh    bool
	installs int
	checked  int
}

func watchWriteSteps(t *testing.T, service *Service) *writeStepWatch {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
		t.Fatalf("serve the schema in which a callout's kind is not creatable: %v", err)
	}
	watch := &writeStepWatch{}
	service.OnWriteStepForTest(func(ledger *Ledger) {
		watch.ledger, watch.start, watch.fresh = ledger, sharedWriteState(t, ledger), true
	})
	service.OnWriteSchemaCheckForTest(func() {
		if watch.ledger == nil || !watch.ledger.stepping {
			return
		}
		if now := sharedWriteState(t, watch.ledger); now != watch.start {
			t.Errorf("a step changed what its write shares before its check:\nat its start: %s\nat its check: %s", watch.start, now)
		}
		watch.checked++
		if !watch.fresh {
			return
		}
		watch.fresh = false
		watch.installs++
		if err := pmdoc.Install(calloutWithOneMoreDefault(t)); err != nil {
			t.Errorf("install %d, which adds a default to every callout: %v", watch.installs, err)
		}
	})
	testcleanup.Add(t, func() {
		service.OnWriteStepForTest(nil)
		service.OnWriteSchemaCheckForTest(nil)
	})
	return watch
}

func calloutWithOneMoreDefault(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if typ := &schema.Types[index]; typ.Name == "callout" {
			typ.Attributes = append(typ.Attributes, pmdoc.BlockAttribute{
				Name:                 fmt.Sprintf("added%d", len(typ.Attributes)),
				BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeString, Default: "yes"},
			})
		}
	}
	return schema
}

func insertStoredVersion(ctx context.Context, t *testing.T, tx pgx.Tx, id string, number int, markdown string) {
	t.Helper()
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, id, number, markdown); err != nil {
		t.Fatalf("write version %d: %v", number, err)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestEachKindOfWriteStepChangesNothingSharedBeforeItsCheck(t *testing.T) {
	useCalloutKindUncreatable(t)
	edit := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
	const plainDocument = "Outside paragraph.\n\nLast paragraph.\n"
	upload := func(t *testing.T, service *Service, id string) error {
		base := liveDocumentToken(t, service, id)
		return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
			_, err := service.ReplaceText(ctx, id, strings.Replace(calloutsDocument, "Last paragraph.", "Last paragraph, uploaded.", 1), reuseAgent, base)
			return err
		})
	}
	for _, kind := range []struct {
		name     string
		document string
		run      func(t *testing.T, service *Service, id string) error
	}{
		{"live edit and its version", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				if _, err := service.ApplyOps(ctx, id, []model.EditOp{edit}, reuseAgent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, id, reuseAgent)
				return err
			})
		}},
		{"upload", plainDocument, upload},
		{"live edit that takes a comment's words out", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			markOccurrence(t, service, id, uploadCommentID(0), "Last paragraph", nil)
			_, err := joinedApplyOps(service, id, []model.EditOp{{Op: "delete", Find: "Last paragraph"}}, reuseAgent, nil)
			return err
		}},
		{"live edit that takes a comment's mark off a copy", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			markOccurrence(t, service, id, uploadCommentID(0), "Last", nil)
			editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
				copyWords(3, "Last", 1, "Outside paragraph.")(t, tree)
				return tree
			})
			_, err := joinedApplyOps(service, id, []model.EditOp{edit}, reuseAgent, nil)
			return err
		}},
		{"upload that loses a comment's words", plainDocument, func(t *testing.T, service *Service, id string) error {
			markOccurrence(t, service, id, uploadCommentID(0), "Last paragraph.", nil)
			return upload(t, service, id)
		}},
		{"margin", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			return joinedProjectMark(service, id, "c-step", MarkRecord{Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note"}, reuseAlice)
		}},
		{"seed", calloutsDocument, func(t *testing.T, service *Service, _ string) error {
			second := createIssueDocument(t, service.store, 2, "# Second")
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.SeedText(ctx, second, calloutsDocument, model.Actor{Kind: "user", ID: "seed"})
				return err
			})
		}},
		{"named version", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.NamedVersion(ctx, id, "Named across installs", reuseAgent)
				return err
			})
		}},
		{"rebuild", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			closeDocumentRoom(t, service, id)
			corruptStoredHistory(t, service.store, id)
			markdown := calloutsDocument
			_, _, err := rebuildDocument(t, service, id, &markdown)
			return err
		}},
		{"approval move", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			openStoredApprovalAsk(t, service.store, id, 1)
			const moved = "# First\n\nA second paragraph.\n"
			return joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				insertStoredVersion(ctx, t, tx, id, 2, moved)
				return MoveApprovalAsk(ctx, tx, service.events, id, model.Version{Number: 2}, moved, reuseAlice, true)
			})
		}},
		{"approval carry", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			service.SetFormGate(formKept)
			approved := storedVersionMarkdown(t, service.store, id, 1)
			approveStoredVersion(t, service.store, id, 1, "alice")
			return joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				insertStoredVersion(ctx, t, tx, id, 2, approved)
				return CarryUploadedApproval(ctx, tx, service.events, formKept, id, 2, approved, nil)
			})
		}},
		{"issue close", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			typeUnstampedBlock(t, newRoomPeer(t, service, id, 1, reuseAlice, nil), askTypedOnAPage)
			waitForLandedAppends(t, service, id)
			_, err := closeIssue(t, service, id)
			return err
		}},
		{"settlement", calloutsDocument, func(t *testing.T, service *Service, id string) error {
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			outside := peer.text("Outside paragraph")
			peer.send(func(tx *crdt.Transaction) { outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil) })
			settleCurrentGeneration(t, service, id)
			requireRoomOpen(t, service, id, "after a settlement whose step two installs overtook")
			return nil
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			service, id := newResidentReadService(t, kind.document)
			watch := watchWriteSteps(t, service)
			if err := kind.run(t, service, id); err != nil {
				t.Fatalf("the %s across installs answered %v, want it taken", kind.name, err)
			}
			if watch.checked < 2 {
				t.Errorf("the %s ran %d checks of its steps, want a step checked once and once more after the install at its first check", kind.name, watch.checked)
			}
		})
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnExcerptReadTwoInstallsOvertakeStaysOwedWithoutBackoffAndItsNextPassSucceeds(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, "Read dispatch://DOC-1 here.\n")
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	settleCurrentGeneration(t, service, id)
	version, _ := newestVersion(t, service, id)
	for _, statement := range []string{
		`update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`,
		`delete from reference_excerpt_freshness where artifact_id = $1::uuid`,
		`delete from reference_excerpt_backoff where artifact_id = $1::uuid`,
	} {
		if _, err := service.store.Pool.Exec(t.Context(), statement, id); err != nil {
			t.Fatalf("leave the document's excerpts owed: %v", err)
		}
	}
	if !isOwed(t, service.store, id) {
		t.Fatal("the document holds no owed mention before the pass")
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("invalidate the resident entry before the excerpt read: %v", err)
	}
	builds := 0
	service.OnResidentBuildForTest(func(room string) {
		if room != id {
			return
		}
		builds++
		switch builds {
		case 1:
			installEarlierSchemaAgain(t)
		case 2:
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	if documents, full, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != 0 || full {
		t.Fatalf("the excerpt pass two installs overtook = %d documents, full %t (%v), want no record and no failure", documents, full, err)
	}
	if builds != 3 {
		t.Fatalf("the excerpt read built %d times, want the read and one more after each of two installs", builds)
	}
	if !isOwed(t, service.store, id) || excerptFreshnessOf(t, service.store, id) != nil {
		t.Error("the excerpt pass two installs overtook cleared its owed mention or recorded freshness")
	}
	if version, attempts := backoffAttempts(t, service.store, id); version != 0 || attempts != 0 {
		t.Errorf("the excerpt pass two installs overtook left backoff version %d, attempts %d, want no backoff", version, attempts)
	}
	service.OnResidentBuildForTest(nil)
	if documents, full, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != 1 || full {
		t.Fatalf("the next unchanged excerpt pass = %d documents, full %t (%v), want one record with no failure", documents, full, err)
	}
	if isOwed(t, service.store, id) {
		t.Error("the next unchanged excerpt pass left the document owed")
	}
	if freshness := excerptFreshnessOf(t, service.store, id); freshness == nil || *freshness != version {
		t.Errorf("the next unchanged excerpt pass recorded freshness %v, want version %d", freshness, version)
	}
	if version, attempts := backoffAttempts(t, service.store, id); version != 0 || attempts != 0 {
		t.Errorf("the next unchanged excerpt pass left backoff version %d, attempts %d, want no backoff", version, attempts)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAStoredReadingThatAnInstallOvertookReplacesNoReadingUnderTheInstalledSchema(t *testing.T) {
	useCalloutKindUncreatable(t)
	earlier := pmdoc.ServedSchema()
	installRespellingSchema(t)
	const artifactID = "document"
	stamp := DocumentStamp{Version: 1}
	reads := newDocumentReads(1 << 20)
	installed := &documentRead{artifactID: artifactID, stamp: stamp, schema: pmdoc.ServedSchema()}
	reads.put(installed)
	reads.put(&documentRead{artifactID: artifactID, stamp: stamp, schema: earlier})
	if held := reads.get(artifactID, stamp, pmdoc.ServedSchema()); held != installed {
		t.Errorf("after a late reading under the earlier schema the cache holds %p, want the installed schema's %p", held, installed)
	}
}
