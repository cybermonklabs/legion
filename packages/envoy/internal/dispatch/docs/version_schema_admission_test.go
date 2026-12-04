package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The background passes' test of INFRA-7476's admission by the stored schema version (plan S3,
// "Admission", and task T4): each pass that parses a stored version admits it by the schema version
// it declares before the parse, and answers a version that declares one this build does not read
// as it answers an element this build does not know. The test reaches each pass through the
// package's API that the base commit has and writes each declaration by SQL, adding the
// schema_version column where the database lacks it (addDeclaredColumn), so it compiles at the
// base and fails there, where the declaration is read by nothing.

// backgroundVariant is one row of what a stored version holds and declares: known elements alone,
// or beside an element this build does not know (UnknownElementForTest), and the schema version
// the row declares, 0 for none. newer is whether a pass answers it as unknown content.
type backgroundVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

// backgroundVariants is the five rows each pass is walked with: known elements declaring nothing
// and declaring this build's schema version, which each pass reads; known elements declaring the
// version after it, which only the admission refuses; and an unknown element declaring nothing and
// this build's version, which the parse refuses either way.
func backgroundVariants() []backgroundVariant {
	reads := pmdoc.SchemaVersion()
	return []backgroundVariant{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	}
}

// unknownBlock is a typed block this build's manifest does not know, as a newer build writes one.
const unknownBlock = "\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

// addDeclaredColumn adds migration M1's schema_version column where the database lacks it: at the
// head it is there, and at the base it is added with no constraint, which no writer names.
func addDeclaredColumn(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`alter table artifact_versions add column if not exists schema_version integer`); err != nil {
		t.Fatalf("add the schema_version column the database lacks: %v", err)
	}
}

// declareVersion writes version number of artifactID as v holds it, by SQL: the markdown it stores
// now, with unknownBlock after it where v holds an unknown element, and the schema version v
// declares (null for none). Its other columns stay. It answers the markdown stored.
func declareVersion(t *testing.T, database *store.Store, artifactID string, number int, v backgroundVariant) string {
	t.Helper()
	addDeclaredColumn(t, database)
	var stored string
	if err := database.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&stored); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	if v.unknown {
		stored += unknownBlock
	}
	var declared *int
	if v.declares > 0 {
		declared = &v.declares
	}
	written, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set markdown = $3, schema_version = $4 where artifact_id = $1::uuid and number = $2`,
		artifactID, number, stored, declared)
	if err != nil || written.RowsAffected() != 1 {
		t.Fatalf("store version %d of %s as %s: %v (%d rows)", number, artifactID, v.name, err, written.RowsAffected())
	}
	return stored
}

// newestVersionNumber is the number of artifactID's newest version.
func newestVersionNumber(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var newest int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&newest); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	return newest
}

// owesSettlement reports whether artifactID owes a settlement (doc_settlements_pending).
func owesSettlement(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read whether %s owes a settlement: %v", artifactID, err)
	}
	return owed
}

// TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent walks each pass of plan S3's
// branches that parses a stored version with each variant of what the version holds and declares
// (backgroundVariants). A version that declares the schema version after this build's and holds
// known elements alone gets the outcome of unknown content: the block index's window pass (B13)
// leaves the document owed and logs, where the base wrote windows of no block and cleared its
// mark; a settlement whose carry reads it (B8) writes no version and leaves the document owed;
// the reopen's follow, which the ask repair runs after a reopen (B11), refuses it as newer
// content, writing nothing; the edit notices (B19) send the notice of two versions that differ in
// server-owned attributes alone, with its raw diff, since such a version is not judged; and the
// stored-order check (B20) keeps the version's mismatch in its report. Each differs from what the
// same known elements get declaring nothing or this build's version, which each row asserts too,
// so a row fails where the admission is taken out; an unknown element gets the same outcome by its
// parse. The routes' branches are api's TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParse.
func TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name string
		walk func(t *testing.T, v backgroundVariant)
	}{
		{"B13 the block index's window pass", declaredWindowPass},
		{"B8 a settlement whose carry reads the approved version", declaredSettlementCarry},
		{"B11 the reopen's follow", declaredClosedIssueFollow},
		{"B19 the edit notices", declaredEditNotice},
		{"B20 the stored-order check", declaredStoredOrder},
	} {
		for _, v := range backgroundVariants() {
			t.Run(pass.name+", "+v.name, func(t *testing.T) {
				t.Parallel()
				pass.walk(t, v)
			})
		}
	}
}

// declaredWindowPass is B13, as TestWindowArmWindowsTheStoredVersionOfADocumentWhoseLiveTextIsAhead
// builds it: a document whose live text is ahead of its latest version, owed its windows, which the
// window pass writes from that version's own rendering (heldVersionBlocks). Over a version this
// build cannot read the pass writes nothing, leaves the document owed its windows and logs it.
func declaredWindowPass(t *testing.T, v backgroundVariant) {
	// blockIndexService seeds the database the block index's tests share; the pass runs on a
	// service of the test's own, writing its lines to the test's own log (Deps.Logger).
	database, _ := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	ctx := context.Background()
	const stored = "# Notes\n\nThe stored paragraph.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", stored, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("first tick = %#v, want the document's blocks indexed", tick)
	}
	if _, err := joinedReplaceText(service, document, stored+"\nThe live paragraph.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("edit the document past its latest version: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from embeddings where kind = $1 and split_part(id, '#', 1) = $2`,
		refs.DocumentWindowKind, document); err != nil {
		t.Fatalf("delete the document's windows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now()) where artifact_id = $1::uuid`, document); err != nil {
		t.Fatalf("mark the document owed its windows: %v", err)
	}
	declareVersion(t, database, document, 1, v)

	tick := reconcileBlockIndex(t, service, "")
	owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 10)
	if err != nil {
		t.Fatalf("list the documents owed their windows: %v", err)
	}
	stillOwed := slices.Contains(owed, document)
	if v.newer {
		if tick.Windows != 0 || !stillOwed {
			t.Errorf("the window pass over %s windowed %d owners (%#v), and the document is still owed its windows %t; want none windowed and the document owed",
				v.name, tick.Windows, tick, stillOwed)
		}
		if lines := logs.Lines("block index skipped a document holding an element this build cannot read"); !strings.Contains(lines, document) {
			t.Errorf("the window pass over %s logged no skip of document %s:\n%s", v.name, document, logs.String())
		}
		return
	}
	if tick.Windows != 1 || stillOwed {
		t.Errorf("the window pass over %s windowed %d owners (%#v), and the document is still owed its windows %t; want the document windowed",
			v.name, tick.Windows, tick, stillOwed)
	}
}

// declaredSettlementCarry is B8's settlement: alice approved the version a settlement wrote of a
// document holding a decision block, and a browser's edit then changes its paragraph. The
// settlement of that edit runs the carry, which reads the approved version for its cases
// (approvedVersion): over a version this build cannot read the settlement writes no version and
// leaves the document owed, for a build that reads it.
func declaredSettlementCarry(t *testing.T, v backgroundVariant) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\n:::ask{#wave urgency=\"med\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	approved := newestVersionNumber(t, database, artifactID)
	var indexed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from asks where block_artifact_id = $1::uuid and block_id = 'wave'`, artifactID).Scan(&indexed); err != nil || indexed != 1 {
		t.Fatalf("the decision block is indexed by %d asks (%v), want one: the carry reads the approved version only for a version holding an indexed ask block", indexed, err)
	}
	approveStoredVersion(t, database, artifactID, approved, "alice")
	declareVersion(t, database, artifactID, approved, v)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && node.Text == "Intro." {
				node.Text = "Intro, changed."
			}
			return true
		})
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	wrote := newestVersionNumber(t, database, artifactID) > approved
	owed := owesSettlement(t, database, artifactID)
	if wrote == v.newer || owed != v.newer {
		t.Errorf("the settlement over %s wrote a version %t and left the document owed %t; want a version %t and owed %t",
			v.name, wrote, owed, !v.newer, v.newer)
	}
}

// declaredClosedIssueFollow is B11 as the reopen and the ask repair after a reopen run it: a
// closed issue's document gains version 2 while alice's approval of version 1 stands, and the
// follow of the issue's versions (ClosedIssueVersions, FollowClosedIssueVersions), in a
// transaction holding the issue's owner lock, reads version 2 for the carry. Over a version this
// build cannot read it refuses with ErrDocNewerContent, which the reopen answers 409 and the
// repair logs, keeping the issue for its next pass.
func declaredClosedIssueFollow(t *testing.T, v backgroundVariant) {
	database := storetest.Open(t)
	artifactID := createIssueDocument(t, database, 1, "Context.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	approveStoredVersion(t, database, artifactID, 1, "alice")
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close DOC-1: %v", err)
	}
	addDeclaredColumn(t, database)
	markdown := "Context.\n\nWritten while the issue was closed.\n"
	if v.unknown {
		markdown += unknownBlock
	}
	var declared *int
	if v.declares > 0 {
		declared = &v.declares
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, schema_version)
		values ($1::uuid, 2, $2, '[{"kind":"user","id":"alice"}]',
			(select coalesce(max(version), 0) from doc_updates where artifact_id = $1::uuid), $3)
	`, artifactID, markdown, declared); err != nil {
		t.Fatalf("write version 2 while the issue is closed: %v", err)
	}
	var followed int
	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return err
		}
		versions, err := service.ClosedIssueVersions(ctx, "DOC-1")
		if err != nil {
			return err
		}
		followed = len(versions)
		return service.FollowClosedIssueVersions(ctx, "DOC-1", versions)
	})
	if followed != 1 {
		t.Fatalf("the follow over %s read %d closed versions (%v), want the document's version 2", v.name, followed, err)
	}
	if newer := errors.Is(err, ErrDocNewerContent); newer != v.newer || (!v.newer && err != nil) {
		t.Errorf("the follow over %s = %v, want ErrDocNewerContent %t", v.name, err, v.newer)
	}
}

// declaredEditNotice is B19: a person's version 2 differs from version 1 in the server-owned
// attributes of a decision block alone, and its notice is due. The sweep drops such a notice as
// server state; over a version this build cannot read it does not judge the change and sends the
// notice, artifact.human_edited with the two versions' raw diff.
func declaredEditNotice(t *testing.T, v backgroundVariant) {
	service, _ := newTestService(t)
	const block = ":::ask{#wave urgency=\"med\" multiple=\"false\"%s}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
	document := createIssueDocument(t, service.store, 7, "Intro.\n\n"+fmt.Sprintf(block, ""))
	addPersonsVersion(t, service.store, document, 2, "Intro.\n\n"+fmt.Sprintf(block, ` state="answered" answered_by="alice@example.com"`),
		model.Actor{Kind: "user", ID: "alice@example.com"})
	declareVersion(t, service.store, document, 2, v)
	sent, err := service.sendDueEditNotices(context.Background())
	if err != nil {
		t.Fatalf("sweep the edit notices over %s: %v", v.name, err)
	}
	edits := humanEdits(t, service.store, document)
	if v.newer {
		if sent != 1 || len(edits) != 1 || !strings.Contains(edits[0].payload.Diff, "answered") {
			t.Errorf("the sweep over %s sent %d notices, %+v; want one, whose diff holds the answer", v.name, sent, edits)
		}
		return
	}
	if sent != 0 || len(edits) != 0 {
		t.Errorf("the sweep over %s sent %d notices, %+v; want none, the change being server state alone", v.name, sent, edits)
	}
}

// declaredStoredOrder is B20, as TestStoredOrderReadsAVersionOfAnotherRendererVersionAsTheTreeItSpells
// builds it: a version another renderer version stored in its spelling of the fold's tree, which the
// check reads as the fold's render and reports clean; over a version this build cannot read the
// check renders nothing, and the version's mismatch stays in its report.
func declaredStoredOrder(t *testing.T, v backgroundVariant) {
	another := pmdoc.RendererVersion - 1
	history := newCraftedHistory(t, looseList)
	history.version(respelledLooseList, 1)
	if _, err := history.database.Pool.Exec(context.Background(), `
		update artifact_versions set renderer_version = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, history.artifactID, another); err != nil {
		t.Fatalf("stamp the version's renderer version: %v", err)
	}
	declareVersion(t, history.database, history.artifactID, newestVersionNumber(t, history.database, history.artifactID), v)
	report := history.check(time.Time{})
	if !v.newer {
		if !report.Clean() || report.VersionsChecked != 1 {
			t.Errorf("the check over %s = %+v, want a clean check of the one version", v.name, report)
		}
		return
	}
	if report.Refused != "" || len(report.Mismatches) != 1 || report.Mismatches[0].Kind != StoredOrderVersion || report.Mismatches[0].Version != 2 {
		t.Errorf("the check over %s = %+v, want version 2's mismatch kept in the report", v.name, report)
	}
}
