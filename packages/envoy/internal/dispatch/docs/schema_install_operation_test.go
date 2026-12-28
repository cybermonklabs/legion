package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func calloutKindSchemaValue(t *testing.T, since int) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if attribute := &schema.Types[index].Attributes[attr]; attribute.Name == "kind" {
				attribute.CreatableSince = since
				return schema
			}
		}
	}
	t.Fatal("the served schema declares no callout kind attribute")
	return schema
}

// useCalloutKindUncreatable serves a schema in which a callout's kind is not creatable yet, so a
// callout without one renders no kind; installRespellingSchema makes it creatable, so the same
// callout renders kind="note".
func useCalloutKindUncreatable(t *testing.T) {
	t.Helper()
	pmdoctest.UseBlockSchema(t, calloutKindSchemaValue(t, pmdoc.BuiltSchemaVersion()+1))
}

func installRespellingSchema(t *testing.T) {
	t.Helper()
	if err := pmdoc.Install(calloutKindSchemaValue(t, 1)); err != nil {
		t.Errorf("install the schema that makes a callout's kind creatable: %v", err)
	}
}

func installAtFirstWriteCheck(t *testing.T, service *Service) {
	t.Helper()
	installed := false
	service.OnWriteSchemaCheckForTest(func() {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
}

func residentEntrySchema(t *testing.T, service *Service, room *crdt.Doc) (pmdoc.Schema, bool) {
	t.Helper()
	rendering := service.renderingOf(room)
	if rendering == nil {
		t.Fatal("the resident room keeps no rendering state")
	}
	rendering.resident.mu.Lock()
	defer rendering.resident.mu.Unlock()
	if rendering.resident.entry == nil {
		return pmdoc.Schema{}, false
	}
	return rendering.resident.entry.schema, true
}

func documentRowCounts(t *testing.T, service *Service, id string) (versions, updates int) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from doc_updates where artifact_id = $1)
	`, id).Scan(&versions, &updates); err != nil {
		t.Fatalf("count the document's versions and updates: %v", err)
	}
	return versions, updates
}

// joinedRefusal runs operate in a transaction joined with service.Join and rolls it back, as a
// handler does when the operation fails.
func joinedRefusal(t *testing.T, service *Service, operate func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	ctx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if err := operate(ctx, tx); err != nil {
		return err
	}
	return ledger.Commit(context.Background())
}

// An install that lands while a resident read renders makes the read answer the installed
// schema's whole rendering and keep its entry under that schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringAResidentReadAnswersTheInstalledSchemasRendering(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	installed := false
	service.OnResidentBuildForTest(func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	requireResidentInstallReading(t, service, id, "a read an install overtook", room)
	if !installed {
		t.Fatal("the read built no resident entry, so no install landed inside it")
	}
	if schema, held := residentEntrySchema(t, service, room); !held || schema != pmdoc.ServedSchema() {
		t.Errorf("the read kept an entry %t under serial %d, want one under the served schema's serial %d", held, schema.Serial(), pmdoc.ServedSchema().Serial())
	}
}

// A resident read that a second install overtakes during its second run answers that the reader
// may read again, and keeps no entry.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAResidentReadTwoInstallsOvertakeAnswersReadAgain(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	builds := 0
	service.OnResidentBuildForTest(func(string) {
		builds++
		since := 1
		if builds == 2 {
			since = pmdoc.BuiltSchemaVersion() + 1
		}
		if err := pmdoc.Install(calloutKindSchemaValue(t, since)); err != nil {
			t.Errorf("install the schema of build %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	if _, _, err := service.TextWithBlocks(t.Context(), id); !errors.Is(err, ErrSchemaChangedDuringRead) || !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("a read two installs overtook answered %v, want %v", err, ErrSchemaChangedDuringRead)
	}
	if builds != 2 {
		t.Errorf("the read built its entry %d times, want 2: the read and its one run again", builds)
	}
	if _, held := residentEntrySchema(t, service, room); held {
		t.Error("a read two installs overtook kept a resident entry")
	}
}

// An agent's edit that an install overtakes after it rendered is refused before it appends or
// stores anything, the room keeps its text, and the same edit sent again stores the installed
// schema's rendering.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAnInstallOvertakesIsRefusedAndItsResendStoresTheInstalledSchema(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	waitForLandedAppends(t, service, id)
	versions, updates := documentRowCounts(t, service, id)
	installAtFirstWriteCheck(t, service)
	edit := applyOps(service, id, reuseAgent, model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})
	if err := joinedWrite(service, edit); !errors.Is(err, ErrSchemaChangedDuringWrite) || !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("an edit an install overtook answered %v, want %v", err, ErrSchemaChangedDuringWrite)
	}
	if gotVersions, gotUpdates := documentRowCounts(t, service, id); gotVersions != versions || gotUpdates != updates {
		t.Errorf("the refused edit left %d versions and %d updates, want the %d and %d before it", gotVersions, gotUpdates, versions, updates)
	}
	after, err := service.liveTree(room)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := documentMarkdown(after); err != nil || strings.Contains(text, "edited by an agent") || !strings.Contains(text, "Last paragraph.") {
		t.Errorf("after the refused edit the room holds %q (%v), want its text from before the edit", text, err)
	}
	if err := joinedWrite(service, edit); err != nil {
		t.Fatalf("the same edit sent again: %v", err)
	}
	waitForLandedAppends(t, service, id)
	settleCurrentGeneration(t, service, id)
	stored := latestVersionMarkdown(t, service, id)
	if !strings.Contains(stored, "edited by an agent") || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the edit sent again stored %q, want the edit with both callouts in the installed schema's spelling", stored)
	}
}

// An install of the schema the process already serves, landing during an agent's edit, neither
// refuses the edit nor makes the room render the document whole.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnUnchangedInstallDuringAnEditRefusesNothingAndRendersNothingWhole(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	served := pmdoc.ServedSchema()
	service.OnWriteSchemaCheckForTest(func() {
		if err := pmdoc.Install(calloutKindSchemaValue(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
			t.Errorf("install the served schema again: %v", err)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	whole := service.renderPaths.noteRendered.Load()
	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})); err != nil {
		t.Fatalf("an edit an unchanged install overtook: %v", err)
	}
	waitForLandedAppends(t, service, id)
	if pmdoc.ServedSchema() != served {
		t.Error("an install of the served schema replaced the served schema")
	}
	if rendered := service.renderPaths.noteRendered.Load() - whole; rendered != 0 {
		t.Errorf("the room rendered the document whole %d times for the edit, want none", rendered)
	}
}

// A named version, whose capture strips the server's ask attributes, that an install overtakes
// before it stores is refused and stores nothing; sent again, it stores the installed schema's
// spelling.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestANamedVersionAnInstallOvertakesIsRefusedAndItsResendStoresTheInstalledSchema(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument+"\n:::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
	versions, _ := documentRowCounts(t, service, id)
	installAtFirstWriteCheck(t, service)
	name := func(ctx context.Context, _ pgx.Tx) error {
		_, err := service.NamedVersion(ctx, id, "Named during an install", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}
	if err := joinedRefusal(t, service, name); !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("a named version an install overtook answered %v, want %v", err, ErrSchemaChangedDuringWrite)
	}
	if got, _ := documentRowCounts(t, service, id); got != versions {
		t.Errorf("the refused named version left %d versions, want the %d before it", got, versions)
	}
	if err := joinedRefusal(t, service, name); err != nil {
		t.Fatalf("the named version sent again: %v", err)
	}
	stored := latestVersionMarkdown(t, service, id)
	if strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "Which cache TTL?") {
		t.Errorf("the named version sent again stored %q, want the ask and both callouts in the installed schema's spelling", stored)
	}
}

// A settlement that an install stops before its first change of the open document counts no
// failure, runs again under the installed schema, and stores the text a page typed once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASettlementAnInstallStopsBeforeItsFirstChangeRunsAgain(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil)
	})
	waitForLandedAppends(t, service, id)
	starts := 0
	service.beforeSettleStart = func(string) {
		starts++
		if starts == 1 {
			installRespellingSchema(t)
		}
	}
	settleCurrentGeneration(t, service, id)
	if starts != 2 {
		t.Fatalf("the settlement started %d times, want 2: the one the install stopped and its run again", starts)
	}
	state := service.room(id)
	state.mu.Lock()
	failures, failed := state.settleFailures, state.failed
	state.mu.Unlock()
	if failures != 0 || failed != nil {
		t.Errorf("the settlement an install stopped counted %d failures and failed the room with %v, want neither", failures, failed)
	}
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, "typed on a page") != 1 || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the settlement run again stored %q, want the typed text once and both callouts in the installed schema's spelling", stored)
	}
}

// A move of an approval request to a new version that an install overtakes is refused and moves
// nothing; sent again, it moves the request.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalMoveAnInstallOvertakesIsRefusedAndItsResendMoves(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newTestService(t)
	askID := openStoredApprovalAsk(t, service.store, id, 1)
	const moved = "# First\n\nA second paragraph.\n"
	move := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
		`, id, moved); err != nil {
			t.Fatalf("write version 2: %v", err)
		}
		return MoveApprovalAsk(ctx, tx, service.events, id, model.Version{Number: 2}, moved, model.Actor{Kind: "user", ID: "alice"}, false, text.Origins{})
	}
	requestedVersion := func() int {
		t.Helper()
		var version int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select (approval -> 'documents' -> 0 ->> 'version')::int from asks where id = $1
		`, askID).Scan(&version); err != nil {
			t.Fatalf("read the request: %v", err)
		}
		return version
	}
	installAtFirstWriteCheck(t, service)
	if err := joinedRefusal(t, service, move); !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("an approval move an install overtook answered %v, want %v", err, ErrSchemaChangedDuringWrite)
	}
	if version := requestedVersion(); version != 1 {
		t.Errorf("the refused move left the request on version %d, want 1", version)
	}
	if err := joinedRefusal(t, service, move); err != nil {
		t.Fatalf("the approval move sent again: %v", err)
	}
	if version := requestedVersion(); version != 2 {
		t.Errorf("the move sent again left the request on version %d, want 2", version)
	}
}

// A carry of a document's approval to a version that restores the approved text, which an
// install overtakes, is refused and carries nothing; sent again, it carries the approval.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalCarryAnInstallOvertakesIsRefusedAndItsResendCarries(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newTestService(t)
	service.SetFormGate(formKept)
	approved := storedVersionMarkdown(t, service.store, id, 1)
	approveStoredVersion(t, service.store, id, 1, "alice")
	reviews, _ := carriedReviews(t, service.store, id)
	carry := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
		`, id, approved); err != nil {
			t.Fatalf("write version 2: %v", err)
		}
		return CarryUploadedApproval(ctx, tx, service.events, formKept, id, 2, approved, nil, service.origins)
	}
	installAtFirstWriteCheck(t, service)
	if err := joinedRefusal(t, service, carry); !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("an approval carry an install overtook answered %v, want %v", err, ErrSchemaChangedDuringWrite)
	}
	if got, _ := carriedReviews(t, service.store, id); got != reviews {
		t.Errorf("the refused carry left %d reviews, want the %d before it", got, reviews)
	}
	if err := joinedRefusal(t, service, carry); err != nil {
		t.Fatalf("the approval carry sent again: %v", err)
	}
	if got, _ := carriedReviews(t, service.store, id); got != reviews+1 {
		t.Errorf("the carry sent again left %d reviews, want %d", got, reviews+1)
	}
}

// A task count that an install overtakes publishes nothing; the same pass counts the issue again
// under the installed schema and publishes it, with no failed transaction and no drift left.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATaskCountAnInstallOvertakesIsCountedAgainInItsPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := taskProgressService(t, database)
	counts, publishes := 0, 0
	var failed []error
	service.taskProgressTest = &taskProgressTest{
		inCount: func(context.Context, []string) {
			counts++
			if counts == 1 {
				installRespellingSchema(t)
			}
		},
		afterTransaction: func(record taskProgressTransaction) {
			if record.err != nil {
				failed = append(failed, record.err)
			}
			if record.phase == "publish" {
				publishes++
			}
		},
	}
	if drift := service.ReconcileTaskProgress(context.Background()); drift {
		t.Error("the pass left drift")
	}
	if counts != 2 || publishes != 1 || len(failed) != 0 {
		t.Errorf("the pass counted %d times, published %d times and failed %v; want two counts, one publish and no failure", counts, publishes, failed)
	}
	if done, total, _ := taskCount(t, database, key); done != 1 || total != 2 {
		t.Errorf("the issue's published count is %d of %d, want 1 of 2", done, total)
	}
}

// An edit notice whose versions an install overtook while the sweep compared them sends nothing
// and fails nothing; the next sweep sends it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditNoticeAnInstallOvertakesIsSentByTheNextSweep(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	installed := false
	service.afterEditNoticeRead = func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("the sweep an install overtook = %d sent, %v; want none sent and no failure", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("the sweep an install overtook sent %d notices, want none", len(edits))
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 1 {
		t.Fatalf("the next sweep = %d sent, %v; want the notice sent", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 1 {
		t.Errorf("after the next sweep the document has %d notices, want 1", len(edits))
	}
}

func requireRoomOpen(t *testing.T, service *Service, id, what string) {
	t.Helper()
	state := service.room(id)
	state.mu.Lock()
	failures, failed := state.settleFailures, state.failed
	state.mu.Unlock()
	if failures != 0 || failed != nil {
		t.Errorf("%s: the room counted %d settlement failures and failed with %v, want neither", what, failures, failed)
	}
	if service.srv.GetDoc(id) == nil {
		t.Errorf("%s: the document is no longer open", what)
	}
}

// An install that lands right after a settlement stamped the open document's block ids, and a
// second one before it commits, refuse nothing: the settlement finishes under the schema it
// started with, the document stays open, and the stamped ids are stored.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestInstallsAfterASettlementsStampRefuseNothing(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	typed, err := pmdoc.Parse("A paragraph typed on a page, with no block id yet.\n")
	if err != nil {
		t.Fatal(err)
	}
	typed.Children[0].SetID("")
	tree.Children = append(tree.Children, typed.Children...)
	var updateErr error
	peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
	if updateErr != nil {
		t.Fatalf("type the paragraph on the page: %v", updateErr)
	}
	waitForLandedAppends(t, service, id)
	stamps, commits := 0, 0
	service.afterSettleStamp = func(string) {
		stamps++
		if stamps == 1 {
			installRespellingSchema(t)
		}
	}
	service.beforeSettleCommit = func(string) {
		commits++
		if commits == 1 {
			if err := pmdoc.Install(calloutKindSchemaValue(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Errorf("install the first schema again: %v", err)
			}
		}
	}
	settleCurrentGeneration(t, service, id)
	if stamps != 1 || commits == 0 {
		t.Fatalf("the settlement stamped %d times and committed %d times, want one stamp and a commit", stamps, commits)
	}
	requireRoomOpen(t, service, id, "after installs that followed a settlement's stamp")
	stored, err := service.storedTree(context.Background(), id)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(stored); repairs != 0 {
		t.Errorf("the stored document still owes %d block ids, want the stamped ids stored", repairs)
	}
	if markdown := latestVersionMarkdown(t, service, id); strings.Count(markdown, "typed on a page") != 1 {
		t.Errorf("the settlement stored %q, want the typed paragraph once", markdown)
	}
}

// An install that lands while a page's own commit is queued for its append leaves the document
// open, and the typed text is stored once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringAPagesAppendKeepsTheDocumentOpen(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	installed := false
	service.OnClassQueuedForTest(func(string, *roomCursor, uint64, bool, bool) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnClassQueuedForTest(nil) })
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil)
	})
	waitForLandedAppends(t, service, id)
	if !installed {
		t.Fatal("the page's commit queued no append, so no install landed during it")
	}
	requireRoomOpen(t, service, id, "after an install during a page's append")
	settleCurrentGeneration(t, service, id)
	requireRoomOpen(t, service, id, "after the settlement that followed")
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, "typed on a page") != 1 || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the settlement stored %q, want the typed text once and both callouts in the installed schema's spelling", stored)
	}
}
