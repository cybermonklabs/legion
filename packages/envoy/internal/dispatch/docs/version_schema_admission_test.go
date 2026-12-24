package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func newestVersionNumber(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var newest int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&newest); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	return newest
}
<<<<<<< ours
||||||| base

// TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent walks each pass that parses a
// stored version with each variant of what the version holds and declares (backgroundVariants). A
// version that declares the schema version after this build's and holds known elements alone gets
// the outcome of unknown content: the block index's window pass (closedVersionBlocks) leaves the
// document owed and logs; a settlement whose carry reads it (approvedVersion) writes no version and
// leaves the document owed; the reopen's follow, which the ask repair runs after a reopen
// (followVersion), refuses it as newer content, writing nothing; the edit notices
// (serverStateOnly), over the earlier version of the two or the later one, send the notice of two
// versions that differ in server-owned attributes alone, with its raw diff, since such a version is
// not judged; the stored-order check
// (judgeRespelledVersions) keeps the version's mismatch in its report; the block index's dating of
// a block's text across the versions one pass covers (refs' textSince) dates no text to it; the
// decisions step's conversion (issueRestore.keptAcrossRenderers) carries no Keep of a section
// across a renderer change at it; the decisions step's restore of an answered ask whose block left
// the spec (readSpecRemoval), and its settlement of a retired decisions document's rollback edits,
// whose version moves an approval request that names it (SettleVersion, changesAskAttributesAlone),
// each fail the issue in the step's pass, writing nothing of it; the decisions census
// (ReadDecisionsCensus) counts it as one unconverted section; the block index's owed-document pass
// (indexOwedDocument), comparing the version another renderer version stored with the live
// rendering (holdsRendering), leaves the document owed; the excerpt reconciliation's record
// (recordReconciledExcerpts), comparing that version with its cut, answers a read mismatch and
// records nothing; and the settlement's repair of a check's ci_check (reconcileCICheckBlocks), whose
// baseline is the newest version written before ci-ok stopped proving checks (ciOKBaseline), leaves
// a browser's ci-ok ci_check as it is, emits no block.invalid and logs that the baseline does not
// read back. Each differs from what the same known elements get declaring nothing or this build's
// version, which each row asserts too, so a row fails where the admission is taken out; an unknown
// element gets the same outcome by its parse. The routes' branches are api's
// TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParse.
func TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name string
		walk func(t *testing.T, v backgroundVariant)
	}{
		{"the block index's window pass (closedVersionBlocks)", declaredWindowPass},
		{"a settlement whose carry reads the approved version (approvedVersion)", declaredSettlementCarry},
		{"the reopen's follow (followVersion)", declaredClosedIssueFollow},
		{"the edit notices (serverStateOnly)", declaredEditNoticeOver(2)},
		{"the edit notices' earlier version (serverStateOnly)", declaredEditNoticeOver(1)},
		{"the stored-order check (judgeRespelledVersions)", declaredStoredOrder},
		{"the block index's dating of a block's text (refs' textSince)", declaredBlockTextSince},
		{"the decisions step's carry of a Keep across a renderer change (issueRestore.keptAcrossRenderers)", declaredKeptAcrossRenderers},
		{"the decisions step's restore of an answered ask whose block left the spec (readSpecRemoval)", declaredSpecRemoval},
		{"the decisions step's settlement of rollback edits under an approval request (SettleVersion, changesAskAttributesAlone)", declaredRollbackSettlement},
		{"the decisions census (ReadDecisionsCensus)", declaredDecisionsCensus},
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
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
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

func declaredEditNoticeOver(number int) func(t *testing.T, v backgroundVariant) {
	return func(t *testing.T, v backgroundVariant) { declaredEditNotice(t, v, number) }
}

func declaredEditNotice(t *testing.T, v backgroundVariant, number int) {
	service, _ := newTestService(t)
	const block = ":::ask{#wave urgency=\"med\" multiple=\"false\"%s}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
	document := createIssueDocument(t, service.store, 7, "Intro.\n\n"+fmt.Sprintf(block, ""))
	addPersonsVersion(t, service.store, document, 2, "Intro.\n\n"+fmt.Sprintf(block, ` state="answered" answered_by="alice@example.com"`),
		model.Actor{Kind: "user", ID: "alice@example.com"})
	declareVersion(t, service.store, document, number, v)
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

func declaredKeptAcrossRenderers(t *testing.T, v backgroundVariant) {
	ctx := context.Background()
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## The corpus lists three sources\n\nThe sources are these:\n\n"+looseList)
	sections := decisionSectionsOf(liveTree(t, issue.service, decisions))
	if len(sections) != 1 {
		t.Fatalf("the decisions document's sections are %+v, want one", sections)
	}
	heading := sections[0].headingID()
	list, respelledList := strings.TrimSuffix(looseList, "\n"), strings.TrimSuffix(respelledLooseList, "\n")
	section, found, err := issue.service.DecisionHeading(ctx, issue.database.Pool, decisions, heading)
	if err != nil || !found || !strings.Contains(section.Text, list) {
		t.Fatalf("the heading %s reads the section %+v (%t, %v), want one holding its loose list", heading, section, found, err)
	}
	var number int
	var stored string
	if err := issue.database.Pool.QueryRow(ctx, `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, decisions).Scan(&number, &stored); err != nil {
		t.Fatalf("read the decisions document's latest version: %v", err)
	}
	respelled := strings.Replace(stored, looseList, respelledLooseList, 1)
	if respelled == stored {
		t.Fatalf("the decisions document's version %d holds no loose list to respell:\n%s", number, stored)
	}
	if _, err := issue.database.Pool.Exec(ctx, `
		update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
	`, decisions, number, respelled, pmdoc.RendererVersion-1); err != nil {
		t.Fatalf("store version %d in another spelling of its loose list: %v", number, err)
	}
	declareVersion(t, issue.database, decisions, number, v)
	kept := strings.Replace(section.Text, list, respelledList, 1)
	if _, err := issue.database.Pool.Exec(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, $4, 'alice')
	`, decisions, heading, decisionread.TextSum(kept), number); err != nil {
		t.Fatalf("write alice's Keep of %s: %v", heading, err)
	}

	if result := issue.run(true); result.Decisions != 1 || !result.Retired {
		t.Fatalf("the conversion over %s did %+v, want the section a decision and the document retired", v.name, result)
	}
	address := issue.movedTo(decisions)[issue.refKey(decisions)+"#"+heading]
	if address == "" {
		t.Fatalf("the conversion over %s stated no move from the heading %s", v.name, heading)
	}
	keptBy, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.TupleKeptBy)
	if err != nil || len(keptBy) != 1 || keptBy[0].ToID != "alice" {
		t.Errorf("the decision %s over %s holds the kept_by tuples %+v (%v), want one to alice", address, v.name, keptBy, err)
	}
	want := 1
	if v.newer {
		want = 0
	}
	keptSum, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.ValueKeptTextSum)
	if err != nil || len(keptSum) != want {
		t.Errorf("the decision %s over %s holds the kept_text_sum values %+v (%v), want %d", address, v.name, keptSum, err, want)
	}
}

func declaredSpecRemoval(t *testing.T, v backgroundVariant) {
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n"
	issue := newRestoreIssue(t, head+"\n:::ask{#q-b urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	issue.answer(issue.spec, "q-b", "The base release.")
	issue.replace(issue.spec, head)
	dropped := latestVersionNumber(t, issue.service, issue.spec)
	declareVersion(t, issue.database, issue.spec, dropped, v)

	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(context.Background(), "DOC", false, false)
	if err != nil {
		t.Fatalf("the third phase over %s answered %v", v.name, err)
	}
	newest := latestVersionNumber(t, issue.service, issue.spec)
	if v.newer {
		if len(pass.Done) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" ||
			!errors.Is(pass.Failed[0].Err, ErrDocNewerContent) || newest != dropped {
			t.Errorf("the restore over %s did %+v and failed %+v, and the spec's newest version is %d; want DOC-1 failed on newer content (%v) and the spec left at version %d",
				v.name, pass.Done, pass.Failed, newest, ErrDocNewerContent, dropped)
		}
		return
	}
	if len(pass.Failed) != 0 || len(pass.Done) != 1 || pass.Done[0].Issue != "DOC-1" || len(pass.Done[0].Restored) != 1 ||
		newest <= dropped || !strings.Contains(issue.latest(issue.spec), "#q-b urgency=") {
		t.Errorf("the restore over %s did %+v and failed %+v, and the spec's newest version is %d; want DOC-1's ask written back in a version of the spec after version %d",
			v.name, pass.Done, pass.Failed, newest, dropped)
	}
}

func declaredRollbackSettlement(t *testing.T, v backgroundVariant) {
	ctx := context.Background()
	const ask = ":::ask{#q-loose urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"
	const section = "\n## Files stay out of the corpus\n\nWe write no file beside the database"
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	decisions := issue.document(refs.RetiredDecisionsSlug, "decisions.md", false, "decisions", "# Decisions\n\n"+ask+section+".\n")
	named := latestVersionNumber(t, issue.service, decisions)
	request := openStoredApprovalAsk(t, issue.database, decisions, named)
	if err := pgx.BeginFunc(ctx, issue.database.Pool, func(tx pgx.Tx) error {
		_, err := RetireDocument(ctx, tx, decisions, DecisionStepActor, "The test retires it.")
		return err
	}); err != nil {
		t.Fatalf("retire the decisions document: %v", err)
	}
	issue.writeDuringRollback(decisions, "# Decisions\n\n"+ask+section+", nor any export of it.\n", false)
	declareVersion(t, issue.database, decisions, named, v)
	retirement := issue.retirement(decisions)

	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(ctx, "DOC", true, false)
	if err != nil {
		t.Fatalf("the third phase over %s answered %v", v.name, err)
	}
	var requested int
	if err := issue.database.Pool.QueryRow(ctx, `select (approval -> 'documents' -> 0 ->> 'version')::int from asks where id = $1`, request).Scan(&requested); err != nil {
		t.Fatalf("read the approval request: %v", err)
	}
	if v.newer {
		if len(pass.Done) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" || !errors.Is(pass.Failed[0].Err, ErrDocNewerContent) {
			t.Errorf("the settlement over %s did %+v and failed %+v, want DOC-1 failed on newer content (%v)",
				v.name, pass.Done, pass.Failed, ErrDocNewerContent)
		}
		newest, after := latestVersionNumber(t, issue.service, decisions), issue.retirement(decisions)
		if newest != named || requested != named || after != retirement {
			t.Errorf("the failed pass over %s left the decisions document at version %d, the request at version %d and the retirement %+v; want version %d, the request there and the retirement %+v",
				v.name, newest, requested, after, named, retirement)
		}
		return
	}
	if len(pass.Failed) != 0 || len(pass.Done) != 1 || pass.Done[0].Issue != "DOC-1" || !pass.Done[0].Retired || requested <= named {
		t.Errorf("the settlement over %s did %+v and failed %+v, and the request names version %d; want DOC-1's decisions document retired again and the request moved past version %d",
			v.name, pass.Done, pass.Failed, requested, named)
	}
}

func declaredDecisionsCensus(t *testing.T, v backgroundVariant) {
	issue := newRestoreIssue(t, "# Spec\n\nThe spec.\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## The corpus lists three sources\n\nThree.\n\n## The store keeps every source\n\nEvery one.\n")
	sections := len(decisionSectionsOf(liveTree(t, issue.service, decisions)))
	if sections < 2 {
		t.Fatalf("the decisions document holds %d sections, want two or more", sections)
	}
	declareVersion(t, issue.database, decisions, 1, v)
	want := int64(sections)
	if v.newer {
		want = 1
	}
	census, err := ReadDecisionsCensus(context.Background(), issue.database.Pool)
	if err != nil || census.Documents != 1 || census.UnconvertedSections != want {
		t.Errorf("the census over %s reads %+v (%v), want one document holding %d unconverted sections", v.name, census, err, want)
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
	outcome, err := service.recordReconciledExcerpts(context.Background(), refs.ExcerptDrift{FromID: document, Version: 1}, nil, &live)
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
=======

func TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name string
		walk func(t *testing.T, v backgroundVariant)
	}{
		{"the block index's window pass (closedVersionBlocks)", declaredWindowPass},
		{"a settlement whose carry reads the approved version (approvedVersion)", declaredSettlementCarry},
		{"the reopen's follow (followVersion)", declaredClosedIssueFollow},
		{"the edit notices (serverStateOnly)", declaredEditNoticeOver(2)},
		{"the edit notices' earlier version (serverStateOnly)", declaredEditNoticeOver(1)},
		{"the stored-order check (judgeRespelledVersions)", declaredStoredOrder},
		{"the block index's dating of a block's text (refs' textSince)", declaredBlockTextSince},
		{"the decisions step's carry of a Keep across a renderer change (issueRestore.keptAcrossRenderers)", declaredKeptAcrossRenderers},
		{"the decisions step's restore of an answered ask whose block left the spec (readSpecRemoval)", declaredSpecRemoval},
		{"the decisions step's settlement of rollback edits under an approval request (SettleVersion, changesAskAttributesAlone)", declaredRollbackSettlement},
		{"the decisions census (ReadDecisionsCensus)", declaredDecisionsCensus},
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
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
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

func declaredEditNoticeOver(number int) func(t *testing.T, v backgroundVariant) {
	return func(t *testing.T, v backgroundVariant) { declaredEditNotice(t, v, number) }
}

func declaredEditNotice(t *testing.T, v backgroundVariant, number int) {
	service, _ := newTestService(t)
	const block = ":::ask{#wave urgency=\"med\" multiple=\"false\"%s}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
	document := createIssueDocument(t, service.store, 7, "Intro.\n\n"+fmt.Sprintf(block, ""))
	addPersonsVersion(t, service.store, document, 2, "Intro.\n\n"+fmt.Sprintf(block, ` state="answered" answered_by="alice@example.com"`),
		model.Actor{Kind: "user", ID: "alice@example.com"})
	declareVersion(t, service.store, document, number, v)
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

func declaredKeptAcrossRenderers(t *testing.T, v backgroundVariant) {
	ctx := context.Background()
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## The corpus lists three sources\n\nThe sources are these:\n\n"+looseList)
	sections := decisionSectionsOf(liveTree(t, issue.service, decisions))
	if len(sections) != 1 {
		t.Fatalf("the decisions document's sections are %+v, want one", sections)
	}
	heading := sections[0].headingID()
	list, respelledList := strings.TrimSuffix(looseList, "\n"), strings.TrimSuffix(respelledLooseList, "\n")
	section, found, err := issue.service.DecisionHeading(ctx, issue.database.Pool, decisions, heading)
	if err != nil || !found || !strings.Contains(section.Text, list) {
		t.Fatalf("the heading %s reads the section %+v (%t, %v), want one holding its loose list", heading, section, found, err)
	}
	var number int
	var stored string
	if err := issue.database.Pool.QueryRow(ctx, `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, decisions).Scan(&number, &stored); err != nil {
		t.Fatalf("read the decisions document's latest version: %v", err)
	}
	respelled := strings.Replace(stored, looseList, respelledLooseList, 1)
	if respelled == stored {
		t.Fatalf("the decisions document's version %d holds no loose list to respell:\n%s", number, stored)
	}
	if _, err := issue.database.Pool.Exec(ctx, `
		update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
	`, decisions, number, respelled, pmdoc.RendererVersion-1); err != nil {
		t.Fatalf("store version %d in another spelling of its loose list: %v", number, err)
	}
	declareVersion(t, issue.database, decisions, number, v)
	kept := strings.Replace(section.Text, list, respelledList, 1)
	if _, err := issue.database.Pool.Exec(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, $4, 'alice')
	`, decisions, heading, decisionread.TextSum(kept), number); err != nil {
		t.Fatalf("write alice's Keep of %s: %v", heading, err)
	}

	if result := issue.run(true); result.Decisions != 1 || !result.Retired {
		t.Fatalf("the conversion over %s did %+v, want the section a decision and the document retired", v.name, result)
	}
	address := issue.movedTo(decisions)[issue.refKey(decisions)+"#"+heading]
	if address == "" {
		t.Fatalf("the conversion over %s stated no move from the heading %s", v.name, heading)
	}
	keptBy, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.TupleKeptBy)
	if err != nil || len(keptBy) != 1 || keptBy[0].ToID != "alice" {
		t.Errorf("the decision %s over %s holds the kept_by tuples %+v (%v), want one to alice", address, v.name, keptBy, err)
	}
	want := 1
	if v.newer {
		want = 0
	}
	keptSum, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.ValueKeptTextSum)
	if err != nil || len(keptSum) != want {
		t.Errorf("the decision %s over %s holds the kept_text_sum values %+v (%v), want %d", address, v.name, keptSum, err, want)
	}
}

func declaredSpecRemoval(t *testing.T, v backgroundVariant) {
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n"
	issue := newRestoreIssue(t, head+"\n:::ask{#q-b urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	issue.answer(issue.spec, "q-b", "The base release.")
	issue.replace(issue.spec, head)
	dropped := latestVersionNumber(t, issue.service, issue.spec)
	declareVersion(t, issue.database, issue.spec, dropped, v)

	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(context.Background(), "DOC", false, false)
	if err != nil {
		t.Fatalf("the third phase over %s answered %v", v.name, err)
	}
	newest := latestVersionNumber(t, issue.service, issue.spec)
	if v.newer {
		if len(pass.Done) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" ||
			!errors.Is(pass.Failed[0].Err, ErrDocNewerContent) || newest != dropped {
			t.Errorf("the restore over %s did %+v and failed %+v, and the spec's newest version is %d; want DOC-1 failed on newer content (%v) and the spec left at version %d",
				v.name, pass.Done, pass.Failed, newest, ErrDocNewerContent, dropped)
		}
		return
	}
	if len(pass.Failed) != 0 || len(pass.Done) != 1 || pass.Done[0].Issue != "DOC-1" || len(pass.Done[0].Restored) != 1 ||
		newest <= dropped || !strings.Contains(issue.latest(issue.spec), "#q-b urgency=") {
		t.Errorf("the restore over %s did %+v and failed %+v, and the spec's newest version is %d; want DOC-1's ask written back in a version of the spec after version %d",
			v.name, pass.Done, pass.Failed, newest, dropped)
	}
}

func declaredRollbackSettlement(t *testing.T, v backgroundVariant) {
	ctx := context.Background()
	const ask = ":::ask{#q-loose urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"
	const section = "\n## Files stay out of the corpus\n\nWe write no file beside the database"
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	decisions := issue.document(refs.RetiredDecisionsSlug, "decisions.md", false, "decisions", "# Decisions\n\n"+ask+section+".\n")
	named := latestVersionNumber(t, issue.service, decisions)
	request := openStoredApprovalAsk(t, issue.database, decisions, named)
	if err := pgx.BeginFunc(ctx, issue.database.Pool, func(tx pgx.Tx) error {
		_, err := RetireDocument(ctx, tx, decisions, DecisionStepActor, "The test retires it.")
		return err
	}); err != nil {
		t.Fatalf("retire the decisions document: %v", err)
	}
	issue.writeDuringRollback(decisions, "# Decisions\n\n"+ask+section+", nor any export of it.\n", false)
	declareVersion(t, issue.database, decisions, named, v)
	retirement := issue.retirement(decisions)

	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(ctx, "DOC", true, false)
	if err != nil {
		t.Fatalf("the third phase over %s answered %v", v.name, err)
	}
	var requested int
	if err := issue.database.Pool.QueryRow(ctx, `select (approval -> 'documents' -> 0 ->> 'version')::int from asks where id = $1`, request).Scan(&requested); err != nil {
		t.Fatalf("read the approval request: %v", err)
	}
	if v.newer {
		if len(pass.Done) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" || !errors.Is(pass.Failed[0].Err, ErrDocNewerContent) {
			t.Errorf("the settlement over %s did %+v and failed %+v, want DOC-1 failed on newer content (%v)",
				v.name, pass.Done, pass.Failed, ErrDocNewerContent)
		}
		newest, after := latestVersionNumber(t, issue.service, decisions), issue.retirement(decisions)
		if newest != named || requested != named || after != retirement {
			t.Errorf("the failed pass over %s left the decisions document at version %d, the request at version %d and the retirement %+v; want version %d, the request there and the retirement %+v",
				v.name, newest, requested, after, named, retirement)
		}
		return
	}
	if len(pass.Failed) != 0 || len(pass.Done) != 1 || pass.Done[0].Issue != "DOC-1" || !pass.Done[0].Retired || requested <= named {
		t.Errorf("the settlement over %s did %+v and failed %+v, and the request names version %d; want DOC-1's decisions document retired again and the request moved past version %d",
			v.name, pass.Done, pass.Failed, requested, named)
	}
}

func declaredDecisionsCensus(t *testing.T, v backgroundVariant) {
	issue := newRestoreIssue(t, "# Spec\n\nThe spec.\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## The corpus lists three sources\n\nThree.\n\n## The store keeps every source\n\nEvery one.\n")
	sections := len(decisionSectionsOf(liveTree(t, issue.service, decisions)))
	if sections < 2 {
		t.Fatalf("the decisions document holds %d sections, want two or more", sections)
	}
	declareVersion(t, issue.database, decisions, 1, v)
	want := int64(sections)
	if v.newer {
		want = 1
	}
	census, err := ReadDecisionsCensus(context.Background(), issue.database.Pool)
	if err != nil || census.Documents != 1 || census.UnconvertedSections != want {
		t.Errorf("the census over %s reads %+v (%v), want one document holding %d unconverted sections", v.name, census, err, want)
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
	outcome, err := service.recordReconciledExcerpts(context.Background(), refs.ExcerptDrift{FromID: document, Version: 1}, nil, &live)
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
>>>>>>> theirs
