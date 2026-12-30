//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets refs' re-index hook for the whole process (refs.OnReindexPlanForTest).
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
	refs.OnReindexPlanForTest(func() {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { refs.OnReindexPlanForTest(nil) })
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestADocumentIndexAnInstallOvertakesLeavesTheDocumentOwedForTheNextTick(t *testing.T) {
	useCalloutKindUncreatable(t)
	database, service := blockIndexService(t)
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", calloutsDocument, "")
	settle(t, database, document)
	stampVersion(t, database, document)
	installed := false
	service.beforeIndexCheck = func(owner string) {
		if owner == document && !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	if first := reconcileBlockIndex(t, service, ""); !installed || first.Documents != 0 {
		t.Fatalf("the tick an install overtook indexed %d documents, installed %t; want none indexed", first.Documents, installed)
	}
	if at := blockIndexAt(t, database, document); at != nil {
		t.Fatalf("the tick an install overtook committed the index of version %d, want the document still owed", *at)
	}
	if second := reconcileBlockIndex(t, service, ""); second.Documents != 1 {
		t.Fatalf("the next tick indexed %d documents, want the owed one", second.Documents)
	}
	if at := blockIndexAt(t, database, document); at == nil || *at != 1 {
		t.Errorf("after the next tick the document's index stands at %v, want version 1", at)
	}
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheNextPassRecordsAVersionAnInstallRespells(t *testing.T) {
	type pass struct {
		name       string
		owe        []string
		run        func(t *testing.T, service *Service) int
		onRead     func(service *Service, hook func(string))
		recordedAt func(t *testing.T, service *Service, id string) *int
	}
	passes := []pass{
		{
			name: "the block index",
			owe:  []string{`update document_block_versions set version = null where artifact_id = $1::uuid`},
			run: func(t *testing.T, service *Service) int {
				return reconcileBlockIndex(t, service, "").Documents
			},
			onRead: func(service *Service, hook func(string)) { service.beforeIndexCheck = hook },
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
			onRead: func(service *Service, hook func(string)) { service.afterExcerptRead = hook },
			recordedAt: func(t *testing.T, service *Service, id string) *int {
				return excerptFreshnessOf(t, service.store, id)
			},
		},
	}
	for _, pass := range passes {
		for _, row := range []struct {
			name              string
			closed, overtaken bool
		}{
			{name: "an open room"},
			{name: "no open room", closed: true},
			{name: "a pass the install overtakes", overtaken: true},
		} {
			t.Run(pass.name+"/"+row.name, func(t *testing.T) {
				useCalloutKindUncreatable(t)
				service, id := newResidentReadService(t, calloutsDocument+"\nRead dispatch://DOC-1 here.\n")
				settleCurrentGeneration(t, service, id)
				version, _ := newestVersion(t, service, id)
				if digest := latestVersionDigest(t, service, id); digest != pmdoc.ServedSchema().Digest() {
					t.Fatalf("the settled version names schema %q, want the served %q", digest, pmdoc.ServedSchema().Digest())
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
					pass.onRead(service, func(owner string) {
						if owner == id && !installed {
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
func TestBlockIndexReadsTwoInstallsOvertakeLeaveTheDocumentWithNoFailure(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	builds := 0
	service.OnResidentBuildForTest(func(string) {
		builds++
		since := 1
		if builds%2 == 0 {
			since = pmdoc.BuiltSchemaVersion() + 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install the schema of build %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	if windowed, err := service.windowDocument(context.Background(), id); err != nil || windowed {
		t.Errorf("a window pass whose read two installs overtook = %v (%v), want nothing written and no failure", windowed, err)
	}
	if indexed, ahead, err := service.indexOwedDocument(context.Background(), owedDocument{id: id, version: 1}, nil); err != nil || indexed || ahead {
		t.Errorf("a document index whose read two installs overtook = %v, %v (%v), want nothing indexed and no failure", indexed, ahead, err)
	}
	if builds < 4 {
		t.Errorf("the two reads built %d resident entries, want each read built twice", builds)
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
func TestTheCommitAfterAnInstallAndAReadSplicesTheReadsRendering(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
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
	own, read := held()
	if own != loaded || read == loaded || !read.madeUnder(pmdoc.ServedSchema()) {
		t.Fatalf("after the read the room holds %p and its reads %p, want the load's %p in the room until a commit takes the read's rendering", own, read, loaded)
	}
	if _, measured := read.layout.DocumentTotals(); !measured {
		t.Error("the read kept a rendering with no totals, so the next agent edit owes a whole index")
	}
	paths := commitNotePathsOf(service)
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) { outside.Insert(tx, 0, "The ", nil) })
	after := commitNotePathsOf(service)
	if got := (commitNotePaths{whole: after.whole - paths.whole, spliced: after.spliced - paths.spliced}); got != (commitNotePaths{spliced: 1}) {
		t.Errorf("the commit after the read rendered whole %d times and spliced %d times, want one splice", got.whole, got.spliced)
	}
	waitForLandedAppends(t, service, id)
	own, _ = held()
	want, err := documentMarkdown(liveTree(t, service, id))
	if err != nil || own == nil || own.markdown != want {
		t.Errorf("after the commit the room holds %+v (%v), want its whole rendering %q", own, err, want)
	}
}

// A page's commit after a read notes the asks that the installed schema waits on, although the
// commit touches no ask.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACommitAfterAnInstallAndAReadNotesTheInstalledSchemasAsks(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newResidentReadService(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n\nOutside paragraph.\n")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	rendering := service.renderingOf(room)
	noted := func() (held bool) {
		room.View(func(*crdt.ApplyView) { _, held = rendering.asks["ttl"] })
		return held
	}
	if !noted() {
		t.Fatal("the schema of the load waits on no ask")
	}
	if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
		t.Fatalf("install the schema in which poll and not ask waits: %v", err)
	}
	if _, _, err := service.TextWithBlocks(t.Context(), id); err != nil {
		t.Fatalf("read the room after the install: %v", err)
	}
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) { outside.Insert(tx, 0, "The ", nil) })
	if noted() {
		t.Error("the commit after the read still notes the ask, which the installed schema does not wait on")
	}
}

// The first commit after an install lets a room's document stand inside the schema counts as a
// content change, also where a read rendered the document before it and the commit changes no text:
// no version holds the document yet.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheFirstCommitInsideAnInstalledSchemaCountsAsAContentChange(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(fmt.Sprintf("a read before it %t", read), func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentBlocks))
			service, id := newResidentReadService(t, ":::callout{#c1}\n- the first item\n- the second item\n:::\n\nOutside paragraph.\n")
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			notes := make(chan []byte, 8)
			service.OnCommitNoteForTest(func(name string, note []byte) {
				if name == id {
					notes <- slices.Clone(note)
				}
			})
			testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
			commit := func(what string, edit func(*crdt.Transaction)) commitNoteJSON {
				t.Helper()
				peer.send(edit)
				note, err := decodeCommitNote(testwait.Receive(t, what, notes))
				if err != nil {
					t.Fatal(err)
				}
				return note
			}
			if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
				t.Fatal(err)
			}
			item := peer.text("the first item")
			if note := commit("the commit outside the schema", func(tx *crdt.Transaction) { item.Insert(tx, len("the first item"), ", typed", nil) }); note.Verdict != "outside" {
				t.Fatalf("under a schema whose callout holds paragraphs alone the commit noted %+v, want the verdict outside", note)
			}
			if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentBlocks)); err != nil {
				t.Fatal(err)
			}
			if read {
				if _, _, err := service.TextWithBlocks(t.Context(), id); err != nil {
					t.Fatalf("read the room after the install: %v", err)
				}
			}
			margin := peer.doc.GetMap("margin")
			if note := commit("the commit that changes no text", func(tx *crdt.Transaction) { margin.Set(tx, "seen", "yes") }); note.Verdict != "inside" || !note.ContentChanged {
				t.Errorf("the first commit inside the schema noted %+v, want a content change inside it", note)
			}
		})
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
		fmt.Fprintf(&b, "write %s: %d updates, %d versions, renamed %v, carried %v, added %v, loss %t, read tree %p; ",
			id, len(write.updates), len(write.versions), write.renamedAskBlockIDs, write.carriedAskAuthors, write.addedAskBlockIDs, write.loss != nil, write.readTree)
	}
	return b.String()
}

type writeStepWatch struct {
	ledger  *Ledger
	start   string
	fresh   bool
	respelt bool
	checked int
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
		since := pmdoc.BuiltSchemaVersion() + 1
		if !watch.respelt {
			since = 1
		}
		watch.respelt = !watch.respelt
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install the schema that makes callout's kind creatable from %d: %v", since, err)
		}
	})
	testcleanup.Add(t, func() {
		service.OnWriteStepForTest(nil)
		service.OnWriteSchemaCheckForTest(nil)
	})
	return watch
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
	for _, kind := range []struct {
		name string
		run  func(t *testing.T, service *Service, id string) error
	}{
		{"live edit and its version", func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				if _, err := service.ApplyOps(ctx, id, []model.EditOp{edit}, reuseAgent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, id, reuseAgent)
				return err
			})
		}},
		{"live edit under a sealed queue", func(t *testing.T, service *Service, id string) error {
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.joinAtOnce(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, id, []model.EditOp{edit}, reuseAgent, nil); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}},
		{"upload", func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.ReplaceText(ctx, id, strings.Replace(calloutsDocument, "Last paragraph.", "Last paragraph, uploaded.", 1), reuseAgent, nil)
				return err
			})
		}},
		{"margin", func(t *testing.T, service *Service, id string) error {
			return joinedProjectMark(service, id, "c-step", MarkRecord{Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note"}, reuseAlice)
		}},
		{"seed", func(t *testing.T, service *Service, _ string) error {
			second := createIssueDocument(t, service.store, 2, "# Second")
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.SeedText(ctx, second, calloutsDocument, model.Actor{Kind: "user", ID: "seed"})
				return err
			})
		}},
		{"named version", func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.NamedVersion(ctx, id, "Named across installs", reuseAgent)
				return err
			})
		}},
		{"rebuild", func(t *testing.T, service *Service, id string) error {
			closeDocumentRoom(t, service, id)
			corruptStoredHistory(t, service.store, id)
			markdown := calloutsDocument
			_, _, err := rebuildDocument(t, service, id, &markdown)
			return err
		}},
		{"approval move", func(t *testing.T, service *Service, id string) error {
			openStoredApprovalAsk(t, service.store, id, 1)
			const moved = "# First\n\nA second paragraph.\n"
			return joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				insertStoredVersion(ctx, t, tx, id, 2, moved)
				return MoveApprovalAsk(ctx, tx, service.events, id, model.Version{Number: 2}, moved, reuseAlice, true)
			})
		}},
		{"approval carry", func(t *testing.T, service *Service, id string) error {
			service.SetFormGate(formKept)
			approved := storedVersionMarkdown(t, service.store, id, 1)
			approveStoredVersion(t, service.store, id, 1, "alice")
			return joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				insertStoredVersion(ctx, t, tx, id, 2, approved)
				return CarryUploadedApproval(ctx, tx, service.events, formKept, id, 2, approved, nil)
			})
		}},
		{"issue close", func(t *testing.T, service *Service, id string) error {
			typeUnstampedBlock(t, newRoomPeer(t, service, id, 1, reuseAlice, nil), askTypedOnAPage)
			waitForLandedAppends(t, service, id)
			_, err := closeIssue(t, service, id)
			return err
		}},
		{"settlement", func(t *testing.T, service *Service, id string) error {
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			outside := peer.text("Outside paragraph")
			peer.send(func(tx *crdt.Transaction) { outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil) })
			settleCurrentGeneration(t, service, id)
			requireRoomOpen(t, service, id, "after a settlement whose step two installs overtook")
			return nil
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			service, id := newResidentReadService(t, calloutsDocument)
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
		since := pmdoc.BuiltSchemaVersion() + 1
		if builds == 2 {
			since = 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install the schema of excerpt read %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	if documents, full, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != 0 || full {
		t.Fatalf("the excerpt pass two installs overtook = %d documents, full %t (%v), want no record and no failure", documents, full, err)
	}
	if builds != 2 {
		t.Fatalf("the excerpt read built %d times, want the read and its one retry", builds)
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
