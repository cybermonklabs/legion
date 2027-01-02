//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type backgroundVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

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

const unknownBlock = "\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

func addDeclaredTable(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table if not exists artifact_version_forms (
		  version_id uuid primary key,
		  text_form smallint,
		  delta_base integer,
		  delta jsonb,
		  text_sha256 bytea,
		  text_length integer,
		  schema_version integer
		)`); err != nil {
		t.Fatalf("make the table of the versions' forms the database lacks: %v", err)
	}
}

func declareVersion(t *testing.T, database *store.Store, artifactID string, number int, v backgroundVariant) string {
	t.Helper()
	addDeclaredTable(t, database)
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
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
			on conflict (version_id) do update set schema_version = excluded.schema_version
		)
		select count(*) from version`,
		artifactID, number, stored, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("store version %d of %s as %s: %v (%d rows)", number, artifactID, v.name, err, written)
	}
	return stored
}

func newestVersionNumber(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var newest int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&newest); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	return newest
}

func TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name string
		walk func(t *testing.T, v backgroundVariant)
	}{
		{"the block index's window pass (closedVersionBlocks)", declaredWindowPass},
		{"a settlement whose carry reads the approved version (approvedVersion)", declaredSettlementCarry},
		{"the reopen's follow (followVersion)", declaredClosedIssueFollow},
		{"the edit notices (serverStateOnly)", declaredEditNoticeOver(2, true)},
		{"the edit notices' earlier version (serverStateOnly)", declaredEditNoticeOver(1, true)},
		{"the edit notices over a question's state alone (serverStateOnly)", declaredEditNoticeOver(2, false)},
		{"the stored-order check (judgeRespelledVersions)", declaredStoredOrder},
		{"the block index's dating of a block's text (refs' textSince)", declaredBlockTextSince},
		{"the block index's owed-document pass (indexOwedDocument)", declaredOwedDocumentIndex},
		{"the excerpt reconciliation's record (recordReconciledExcerpts)", declaredExcerptRecord},
		{"the settlement's repair of a check's ci_check (ciOKBaseline)", declaredCIOKBaseline},
	} {
		for _, v := range backgroundVariants() {
			t.Run(pass.name+", "+v.name, func(t *testing.T) {
				t.Parallel()
				pass.walk(t, v)
			})
		}
	}
}

func declaredCIOKBaseline(t *testing.T, v backgroundVariant) {
	database, _ := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service := newSeamService(t, Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	document := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", ciCheckKept))
	tag, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set created_at = $2 where artifact_id = $1::uuid and number = 1`,
		document, contracts.CIOKEvidenceEnd.Add(-24*time.Hour))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date version 1 of %s before ci-ok stopped proving checks: %d rows, %v; want 1", document, tag.RowsAffected(), err)
	}
	declareVersion(t, database, document, 1, v)
	browserReplaceText(t, service, document, ciCheckOf("c1", `negative_control="Break the build and watch the run fail." ci_check="ci-ok"`), model.Actor{Kind: "user", ID: "bob"})
	settleBrowserWrite(t, service, document)
	ciCheck := liveCIChecks(t, service, document)["c1"]
	invalid := invalidChecks(t, database)
	if v.newer {
		if ciCheck != "ci-ok" || len(invalid) != 0 {
			t.Errorf("settlement over a baseline of %s left c1's ci_check %q and emitted %+v; want ci-ok kept and nothing emitted", v.name, ciCheck, invalid)
		}
		if lines := logs.Lines("does not read back"); !strings.Contains(lines, document) {
			t.Errorf("settlement over a baseline of %s logged no unreadable baseline of document %s:\n%s", v.name, document, logs.String())
		}
		return
	}
	if ciCheck != "" || len(invalid) != 1 || invalid[0].BlockID != "c1" || invalid[0].Reason != ciCheckRuleCIOK {
		t.Errorf("settlement over a baseline of %s left c1's ci_check %q and emitted %+v; want it deleted and one block.invalid of c1 for %q", v.name, ciCheck, invalid, ciCheckRuleCIOK)
	}
}

func declaredWindowPass(t *testing.T, v backgroundVariant) {
	database, _ := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service := newSeamService(t, Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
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

func declaredSettlementCarry(t *testing.T, v backgroundVariant) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\n:::ask{#wave urgency=\"med\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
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
	wrote := latestVersionNumber(t, service, artifactID) > approved
	owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if wrote == v.newer || owed != v.newer {
		t.Errorf("the settlement over %s wrote a version %t and left the document owed %t; want a version %t and owed %t",
			v.name, wrote, owed, !v.newer, v.newer)
	}
}

func declaredClosedIssueFollow(t *testing.T, v backgroundVariant) {
	database := storetest.Open(t)
	artifactID := createIssueDocument(t, database, 1, "Context.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	approveStoredVersion(t, database, artifactID, 1, "alice")
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close DOC-1: %v", err)
	}
	addDeclaredTable(t, database)
	markdown := "Context.\n\nWritten while the issue was closed.\n"
	if v.unknown {
		markdown += unknownBlock
	}
	var declared *int
	if v.declares > 0 {
		declared = &v.declares
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with version as (
			insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
			values ($1::uuid, 2, $2, '[{"kind":"user","id":"alice"}]',
				(select coalesce(max(version), 0) from doc_updates where artifact_id = $1::uuid))
			returning id
		)
		insert into artifact_version_forms (version_id, schema_version) select id, $3::integer from version
	`, artifactID, markdown, declared); err != nil {
		t.Fatalf("write version 2 while the issue is closed: %v", err)
	}
	var followed int
	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return err
		}
		versions, err := service.ClosedIssueVersions(ctx, "DOC-1", nil)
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

func declaredEditNoticeOver(number int, respelled bool) func(t *testing.T, v backgroundVariant) {
	return func(t *testing.T, v backgroundVariant) { declaredEditNotice(t, v, number, respelled) }
}

func declaredEditNotice(t *testing.T, v backgroundVariant, number int, respelled bool) {
	service, _ := newTestService(t)
	const block = ":::ask{#wave %s}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
	const written, otherOrder = `urgency="med" multiple="false"`, `multiple="false" urgency="med"`
	after := written
	if respelled {
		after = otherOrder
	}
	document := createIssueDocument(t, service.store, 7, "Intro.\n\n"+fmt.Sprintf(block, written))
	addPersonsVersion(t, service.store, document, 2, "Intro.\n\n"+fmt.Sprintf(block, after+` state="answered" answered_by="alice@example.com"`),
		model.Actor{Kind: "user", ID: "alice@example.com"})
	declareVersion(t, service.store, document, number, v)
	sent, err := service.sendDueEditNotices(context.Background())
	if err != nil {
		t.Fatalf("sweep the edit notices over %s: %v", v.name, err)
	}
	edits := humanEdits(t, service.store, document)
	if v.newer && (respelled || v.unknown) {
		if sent != 1 || len(edits) != 1 || strings.Contains(edits[0].payload.Diff, otherOrder) != respelled ||
			strings.Contains(edits[0].payload.Diff, "test_newer_block") != v.unknown || strings.Contains(edits[0].payload.Diff, "answered") {
			t.Errorf("the sweep over %s sent %d notices, %+v; want one, whose diff holds the change and not the state of the question", v.name, sent, edits)
		}
		return
	}
	if sent != 0 || len(edits) != 0 {
		t.Errorf("the sweep over %s sent %d notices, %+v; want none, the change being server state alone", v.name, sent, edits)
	}
}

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

func declaredBlockTextSince(t *testing.T, v backgroundVariant) {
	database, service := blockIndexService(t)
	spec := indexedSpec(t, database, service)
	writeAsAnOlderBuild(t, database, service, spec, "Ship it.", "Ship it now.")
	third, _ := writeAsAnOlderBuild(t, database, service, spec, "Other paragraph.", "Other paragraph, edited.")
	declareVersion(t, database, spec, 2, v)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the tick over %s = %#v, want the spec indexed", v.name, tick)
	}
	if indexed := blockIndexAt(t, database, spec); indexed == nil || *indexed != third.Number {
		t.Fatalf("the tick over %s indexed the spec at %v, want version %d", v.name, indexed, third.Number)
	}
	want := 2
	if v.newer {
		want = third.Number
	}
	var changed int
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_version from document_blocks where artifact_id = $1 and block_id = 'ship_it'
	`, spec).Scan(&changed); err != nil || changed != want {
		t.Errorf("the tick over %s dates the callout's text to version %d (%v), want version %d", v.name, changed, err, want)
	}
}

func declaredRespelledDocument(t *testing.T, database *store.Store, service *Service, slug string, v backgroundVariant) (string, string) {
	t.Helper()
	document := createOwedDocument(t, database, service, "CORE-1", "", slug, looseList, "")
	settle(t, database, document)
	live, _, err := service.TextWithBlocks(context.Background(), document)
	if err != nil {
		t.Fatalf("read document %s: %v", slug, err)
	}
	if stored := respellLatestVersion(t, database, document, respelledLooseList, pmdoc.RendererVersion-1); stored != 1 {
		t.Fatalf("respelled version %d of %s, want version 1", stored, slug)
	}
	if declared := declareVersion(t, database, document, 1, v); declared == live {
		t.Fatalf("version 1 of %s stores the live rendering byte for byte: this row proves nothing", slug)
	}
	return document, live
}

func declaredOwedDocumentIndex(t *testing.T, v backgroundVariant) {
	database, service := blockIndexService(t)
	document, _ := declaredRespelledDocument(t, database, service, "owed-respelled", v)
	indexed, liveAhead, err := service.indexOwedDocument(context.Background(), owedDocument{id: document, version: 1}, nil)
	if err != nil {
		t.Fatalf("the owed-document pass over %s: %v", v.name, err)
	}
	at := blockIndexAt(t, database, document)
	if v.newer {
		if indexed || liveAhead || at != nil {
			t.Errorf("the owed-document pass over %s answered indexed=%t liveAhead=%t and left the index at %v; want nothing indexed and the document owed",
				v.name, indexed, liveAhead, derefOrNil(at))
		}
		return
	}
	if !indexed || liveAhead || at == nil || *at != 1 {
		t.Errorf("the owed-document pass over %s answered indexed=%t liveAhead=%t and left the index at %v; want the document indexed at version 1",
			v.name, indexed, liveAhead, derefOrNil(at))
	}
}

func declaredExcerptRecord(t *testing.T, v backgroundVariant) {
	database, service := blockIndexService(t)
	document, live := declaredRespelledDocument(t, database, service, "excerpt-respelled", v)
	before := excerptFreshnessOf(t, database, document)
	outcome, err := service.recordReconciledExcerpts(context.Background(), refs.ExcerptDrift{FromID: document, Version: 1}, nil, &live, DocumentStamp{}, pmdoc.ServedSchema())
	if err != nil {
		t.Fatalf("the excerpt record over %s: %v", v.name, err)
	}
	after := excerptFreshnessOf(t, database, document)
	if v.newer {
		if outcome != excerptReadMismatch || !reflect.DeepEqual(after, before) {
			t.Errorf("the excerpt record over %s answered %d and moved the freshness from %v to %v; want a read mismatch and no write",
				v.name, outcome, derefOrNil(before), derefOrNil(after))
		}
		return
	}
	if outcome != excerptRecorded || after == nil || *after != 1 {
		t.Errorf("the excerpt record over %s answered %d and left the freshness at %v; want it recorded at version 1",
			v.name, outcome, derefOrNil(after))
	}
}
