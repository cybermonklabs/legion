package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func newRetiredDecisionsDocument(t *testing.T) (*restoreIssue, string) {
	t.Helper()
	issue := newRestoreIssue(t, "# Spec\n\nThe store holds the corpus.\n")
	decisions := issue.document(refs.RetiredDecisionsSlug, "decisions.md", false, "decisions",
		"# Decisions\n\n## Store the corpus in Postgres\n\nWe write the corpus in one transaction.\n")
	if result := issue.run(true); result.Decisions != 1 || !result.Retired {
		t.Fatalf("the first pass did %+v, want one decision and the document retired", result)
	}
	issue.requireRetiredAndOwedNothing(decisions)
	return issue, decisions
}

// retirement is document's artifact_retirements row, read whole.
func (issue *restoreIssue) retirement(document string) documentRetirement {
	issue.t.Helper()
	var row documentRetirement
	if err := issue.database.Pool.QueryRow(context.Background(),
		`select `+retirementColumns+` from artifact_retirements where artifact_id = $1`, document).Scan(row.fields()...); err != nil {
		issue.t.Fatalf("read the document's retirement: %v", err)
	}
	return row
}

func (issue *restoreIssue) requireOneDecisionsDocumentOwed() {
	issue.t.Helper()
	ctx := context.Background()
	if census, err := ReadDecisionsCensus(ctx, issue.database.Pool); err != nil || census.Documents != 1 {
		issue.t.Fatalf("the rollback updates leave census %+v (%v), want one decisions document", census, err)
	}
	if owed, err := countDecisionStepOwed(ctx, issue.database.Pool); err != nil || owed.DecisionsDocuments != 1 || owed.Total != 1 {
		issue.t.Fatalf("the step owes %+v (%v) after the rollback updates, want one decisions document", owed, err)
	}
}

// The same step that counted zero must see a rollback edit even if it never saw the release
// before serving. Each case leaves the retired document one of the three things that make it owed
// again (retiredDecisionsOwed), and nothing else: a version newer than the retirement, with the
// non-spec artifact.version its write appends and no update above the retirement's mark; stored
// updates that change its content above that mark, with no event; and a checkpoint above that
// mark, with no event and no update row above it.
func TestTheDecisionsStepRecountsRollbackEditsAfterZero(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// edit writes the rollback's change into the retired document decisions of issue.
		edit func(t *testing.T, issue *restoreIssue, decisions string)
		// appends is whether edit appends an event.
		appends bool
	}{
		{"version and event", writeRollbackVersionAlone, true},
		{"stored updates alone", func(t *testing.T, issue *restoreIssue, decisions string) {
			issue.writeDuringRollback(decisions, "# Decisions\n\n## Check the replica\n\nWe check its lag before switching.\n", false)
		}, false},
		{"checkpoint alone", func(t *testing.T, issue *restoreIssue, decisions string) {
			ctx := context.Background()
			mark := issue.retirement(decisions).updatesThrough
			if _, err := issue.database.Pool.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, decisions, mark+1); err != nil {
				t.Fatalf("store the checkpoint: %v", err)
			}
			var afterMark int
			if err := issue.database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1 and version > $2`,
				decisions, mark).Scan(&afterMark); err != nil || afterMark != 0 {
				t.Fatalf("the document holds %d updates above the mark (%v), want the checkpoint alone", afterMark, err)
			}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			issue, decisions := newRetiredDecisionsDocument(t)
			step := NewDecisionStep(issue.database, "", nil)
			if err := step.recountOwed(ctx, false); err != nil {
				t.Fatalf("count before the rollback: %v", err)
			}
			if owed := step.Owed(); owed == nil || owed.Total != 0 || step.recount || step.countedIndexOwed {
				t.Fatalf("before the rollback the cached count is %+v (recount %t, index owed %t), want a standing zero",
					owed, step.recount, step.countedIndexOwed)
			}
			var newest int64
			if err := issue.database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&newest); err != nil {
				t.Fatalf("read the event log before the rollback: %v", err)
			}
			tt.edit(t, issue, decisions)
			var appended, indexOwed bool
			if err := issue.database.Pool.QueryRow(ctx, `
				select exists (select 1 from events where id > $1),
				       exists (select 1 from document_block_versions where version is null)
			`, newest).Scan(&appended, &indexOwed); err != nil || appended != tt.appends || indexOwed {
				t.Fatalf("after the rollback, event appended %t, index owed %t (%v); want event appended %t and no index owed",
					appended, indexOwed, err, tt.appends)
			}
			if err := step.recountOwed(ctx, false); err != nil {
				t.Fatalf("count with the same step after the rollback: %v", err)
			}
			if owed := step.Owed(); owed == nil || owed.DecisionsDocuments != 1 || owed.Total != 1 {
				t.Errorf("after the rollback the step counts %+v, want one decisions document owed", owed)
			}
		})
	}
}

// writeRollbackVersionAlone stores a version of the retired document decisions numbered after its
// retirement and dated a microsecond after it (insertVersionAfterTheRetirement), as a writer of the
// release before stores one, and appends the artifact.version that write appends; it stores no
// update.
func writeRollbackVersionAlone(t *testing.T, issue *restoreIssue, decisions string) {
	t.Helper()
	insertVersionAfterTheRetirement(t, issue, decisions, "1 microsecond")
	appendRollbackVersionEvent(t, issue, decisions)
}

// appendRollbackVersionEvent records the version as a writer of the release before records it.
func appendRollbackVersionEvent(t *testing.T, issue *restoreIssue, decisions string) {
	t.Helper()
	if err := joinedWrite(issue.service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		_, err := issue.service.events.Append(ctx, tx, model.Event{
			IssueKey: &issue.key, Type: "artifact.version", Actor: agentOfTheReleaseBefore,
			Payload: map[string]string{"artifact_id": decisions},
		})
		return err
	}); err != nil {
		t.Fatalf("append the rollback version's event: %v", err)
	}
}

// insertVersionAfterTheRetirement stores a version of the retired document decisions numbered one
// past its newest, a copy of the newest one's text, dated the interval dated from the latest
// retirement, and answers its number. Its insert owes the document's block index
// (document_block_versions_owe), which would make the count read again whatever the retirement
// probe answers, so the index is marked at the copy, which holds its source's blocks.
func insertVersionAfterTheRetirement(t *testing.T, issue *restoreIssue, decisions, dated string) int {
	t.Helper()
	ctx := context.Background()
	var number int
	if err := issue.database.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, created_at)
		select v.artifact_id, v.number + 1, v.markdown, v.authors, v.doc_update_version, r.last_retired_at + $2::interval
		from artifact_versions v join artifact_retirements r on r.artifact_id = v.artifact_id
		where v.artifact_id = $1 order by v.number desc limit 1
		returning number
	`, decisions, dated).Scan(&number); err != nil {
		t.Fatalf("write the rollback version: %v", err)
	}
	if _, err := issue.database.Pool.Exec(ctx, `update document_block_versions set version = $2 where artifact_id = $1`, decisions, number); err != nil {
		t.Fatalf("mark the block index at the rollback version: %v", err)
	}
	return number
}

// A writer of the release before begins its transaction, and so dates its version (created_at is
// its transaction's start), before the retiring transaction, but takes the owner's lock and numbers
// the version after the retirement committed. The version is numbered above the retirement's
// version mark though dated before last_retired_at, and the document is owed again: the census
// and the count (decisions_step_owed) owe it, and the retirement probe answers it owed.
func TestAVersionNumberedAfterTheRetirementButDatedBeforeItIsOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issue, decisions := newRetiredDecisionsDocument(t)
	mark := issue.retirement(decisions).versionsThrough
	if number := insertVersionAfterTheRetirement(t, issue, decisions, "-1 second"); int64(number) != mark+1 {
		t.Fatalf("the late writer's version is number %d, want %d, one past the retirement's version mark", number, mark+1)
	}
	issue.requireOneDecisionsDocumentOwed()
	var owed bool
	if err := issue.database.Pool.QueryRow(ctx, retiredDecisionsOwed).Scan(&owed); err != nil || !owed {
		t.Errorf("the retirement probe answers owed %t (%v), want true: a version numbered above the mark", owed, err)
	}
}

// A rollback edit stores updates but shuts down before writing a version. The next pass writes
// the settled version, then converts that section and includes its own updates in the retirement.
func TestTheDecisionsStepSettlesStoredRollbackUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issue, decisions := newRetiredDecisionsDocument(t)
	before, _, _ := latestDocumentVersion(t, issue.database, decisions)
	const words = "We check the replica before moving traffic."
	prior := issue.writeDuringRollback(decisions, "# Decisions\n\n## Check the replica\n\n"+words+"\n", false)
	if prior.versionsThrough != int64(before) {
		t.Fatalf("the first retirement marks versions through %d, want its newest version %d", prior.versionsThrough, before)
	}
	if latest, _, _ := latestDocumentVersion(t, issue.database, decisions); latest != before {
		t.Fatalf("the rollback edit wrote version %d, want the latest still at %d", latest, before)
	}
	var rollbackHead int64
	if err := issue.database.Pool.QueryRow(ctx, `
		select coalesce(max(version), 0) from doc_updates
		where artifact_id = $1 and version > $2 and content_changed
	`, decisions, prior.updatesThrough).Scan(&rollbackHead); err != nil || rollbackHead <= prior.updatesThrough {
		t.Fatalf("the rollback edit's stored head is %d (%v), want it above retirement mark %d", rollbackHead, err, prior.updatesThrough)
	}
	issue.requireOneDecisionsDocumentOwed()

	if result := issue.run(true); result.Decisions != 1 || result.Left != 0 || !result.Retired || result.DecisionsVersion != before+2 {
		t.Fatalf("the next pass did %+v, want one decision and retirement after the settlement and conversion versions", result)
	}
	if settled := versionMarkdown(t, issue.database, decisions, before+1); !strings.Contains(settled, words) {
		t.Errorf("the settled version does not hold %q:\n%s", words, settled)
	}
	if spec := issue.latest(issue.spec); !strings.Contains(spec, words) || !strings.Contains(spec, ":::decision{") {
		t.Errorf("the spec has no converted decision with %q:\n%s", words, spec)
	}
	issue.requireRetiredAndOwedNothing(decisions)
	step := NewDecisionStep(issue.database, "", nil)
	if err := step.recountOwed(ctx, false); err != nil {
		t.Fatalf("refresh the health count after the pass: %v", err)
	}
	if got := step.OwedTotal(); got == nil || *got != 0 {
		t.Errorf("the health count after the pass is %+v, want zero", step.Owed())
	}
	var head int64
	if err := issue.database.Pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, decisions).Scan(&head); err != nil {
		t.Fatalf("read the stored head after the pass: %v", err)
	}
	retirement := issue.retirement(decisions)
	if retirement.updatesThrough != head || retirement.updatesThrough <= rollbackHead {
		t.Errorf("the new retirement marks updates through %d, want the committed head %d above the rollback head %d", retirement.updatesThrough, head, rollbackHead)
	}
	if retirement.versionsThrough != int64(before+2) {
		t.Errorf("the new retirement marks versions through %d, want its newest version %d, past the old mark %d", retirement.versionsThrough, before+2, prior.versionsThrough)
	}
}

// Changing text and changing it back stores content changes, but the final Markdown already
// has a version. Advancing the retirement's update mark ends that debt without a new version.
func TestTheDecisionsStepClearsDebtForARollbackEditThatRestoresTheSameText(t *testing.T) {
	t.Parallel()
	issue, decisions := newRetiredDecisionsDocument(t)
	before, markdown, _ := latestDocumentVersion(t, issue.database, decisions)
	issue.writeDuringRollback(decisions, markdown+"\n## A temporary section\n\nThis edit will be undone.\n", false)
	prior := issue.writeDuringRollback(decisions, markdown, false)
	issue.requireOneDecisionsDocumentOwed()

	if result := issue.run(true); result.Decisions != 0 || result.DecisionsVersion != 0 || !result.Retired {
		t.Fatalf("the pass did %+v, want retirement, no decision and no version", result)
	}
	if latest, _, _ := latestDocumentVersion(t, issue.database, decisions); latest != before {
		t.Errorf("the pass wrote version %d, want the latest still at %d", latest, before)
	}
	issue.requireRetiredAndOwedNothing(decisions)
	if mark := issue.retirement(decisions).updatesThrough; mark <= prior.updatesThrough {
		t.Errorf("the new retirement marks updates through %d, want it above the old mark %d", mark, prior.updatesThrough)
	}
}

// The checkpoint can outlive the rows above the retirement mark. The checkpoint's ceiling
// alone makes the document owed, and the next retirement records at least that ceiling.
func TestTheDecisionsStepOwesARetiredDocumentWithOnlyACheckpointAboveItsMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issue, decisions := newRetiredDecisionsDocument(t)
	mark := issue.retirement(decisions).updatesThrough
	ceiling := mark + 1
	if _, err := issue.database.Pool.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, decisions, ceiling); err != nil {
		t.Fatalf("store the checkpoint: %v", err)
	}
	var afterMark int
	if err := issue.database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1 and version > $2`,
		decisions, mark).Scan(&afterMark); err != nil || afterMark != 0 {
		t.Fatalf("the document holds %d updates above the mark (%v), want the checkpoint alone", afterMark, err)
	}
	issue.requireOneDecisionsDocumentOwed()
	if result := issue.run(true); !result.Retired {
		t.Fatalf("the pass did %+v, want it to retire the document again", result)
	}
	issue.requireRetiredAndOwedNothing(decisions)
	if got := issue.retirement(decisions).updatesThrough; got != ceiling {
		t.Errorf("the new retirement marks updates through %d, want the checkpoint's ceiling %d", got, ceiling)
	}
}

// A retired decisions document that a rollback edit makes owed again, and whose block index that
// edit leaves owed, is restored and retired again within a few passes of the decisions step, with
// the block index's ticks between them. The block index leaves a retired document out, so the
// ticks before each pass index nothing of the document while it is retired: the version its
// blocks stand at, the version the store last stated (store_version), and its block rows, block
// texts, block references and mention rows stay as they were (owedDocuments, indexOwedDocument).
// A tick may still mark its row owed from an event that names it (markVersionedDocuments), a debt
// no reader counts, and the window pass windows it from its latest version and settles its window
// marker (windowDocument). The restore takes the document out of its retirement and brings its
// block index current in its own transaction, before it reads any block row
// (restoreIssueDecisions, readState): the version its settlement of the rollback edits writes
// indexes it, and where that settlement writes none, because the latest version holds the live
// text, the restore indexes that version from the text the settlement compared. So the restore
// completes, and the document's block index ends at its latest version. Each case owes the index
// one way: a version of the release before, numbered above the retirement's version mark, whose
// insert owes the index (document_block_versions_owe), with the artifact.version its write
// appends; RebuildAll's mark of every document (refs.RebuildMarkStatement), then such a version;
// that mark, then a content-changing update above the retirement's update mark, stored with no
// version; such a version, indexed, then that mark; and such a version, then such an update. The
// control writes the rollback version with its block index, so the first pass restores it.
//
// The restore reads where each ask block stands from the block rows (readState,
// planDocumentMoves). So in one more case the release before's agent moves an answered ask's block
// out of the spec into the retired decisions document, in a version that holds the document's live
// text and whose insert owes the index, and points the ask's row at the block there: the restore
// reads the block in the version it indexed and moves the ask into the spec, its row naming its
// block there, and writes no version of the decisions document but the conversion's. A decisions
// document the restore cannot read, one holding an element this build does not know
// (InjectUnknownElementForTest), fails the pass, which writes nothing: the document's retirement
// row and its block rows stay as they were.
//
// Where that latest version is stamped in the math grammar and the live text it holds is this
// build's base-grammar rendering of the same tree, the two spell a text dollar otherwise (`$x$` and
// `\$x\$`), and the held rendering reads apart from the version's stamp. The restore then indexes
// the version from its own stored bytes and the tree its stamp reads (indexHeldVersion,
// storedVersionBlocks), so each block text the index records at that version is the version's
// spelling, cut at the stored text's offsets, never the held rendering's.
func TestARetiredDecisionsDocumentOwedAgainWithItsBlockIndexOwedIsRestored(t *testing.T) {
	t.Parallel()
	const passes = 5
	const section = "## Check the replica before switching\n\nWe check the replica before moving traffic.\n"
	markEveryDocument := func(t *testing.T, issue *restoreIssue) {
		t.Helper()
		if _, err := issue.database.Pool.Exec(context.Background(), refs.RebuildMarkStatement, refs.BlockIndexMarkingRule); err != nil {
			t.Fatalf("mark every document owed a block index (RebuildMarkStatement): %v", err)
		}
	}
	// restoreWithin runs the third phase over DOC for at most passes passes, each after three
	// ticks of the block index, until it restores issue, whose retired decisions document
	// decisions a rollback edit made owed again, with its block index owed where indexOwed.
	restoreWithin := func(t *testing.T, issue *restoreIssue, decisions string, indexOwed bool) {
		t.Helper()
		ctx := context.Background()
		if at := blockIndexAt(t, issue.database, decisions); (at == nil) != indexOwed {
			t.Fatalf("the rollback edit left the decisions document's block index at %v, want it owed %t: this case proves nothing", derefOrNil(at), indexOwed)
		}
		if census, err := ReadDecisionsCensus(ctx, issue.database.Pool); err != nil || census.Documents != 1 {
			t.Fatalf("after the rollback edit the census reads %+v (%v), want the one decisions document owed: this case proves nothing", census, err)
		}
		var left []string
		for pass := 1; pass <= passes; pass++ {
			// assertIndexHeldAsBefore keeps the retired document's version exactly. assertStandKept
			// rejects a moved stand or a cleared mark, but accepts a debt the row takes: a null
			// version or a mark. The index-held check still rejects a version becoming null. The
			// window pass may settle the window marker (windowDocument), and the tick's marking may
			// add a debt mark no reader counts (markVersionedDocuments); neither indexes the document.
			stand, held := blockRowOf(t, issue.database, decisions), indexHeldOf(t, issue.database, decisions)
			for range 3 {
				reconcileBlockIndex(t, issue.service, "")
			}
			ticks := fmt.Sprintf("the three ticks of the block index before pass %d", pass)
			assertStandKept(t, stand, blockRowOf(t, issue.database, decisions), ticks, "the retired decisions document")
			assertIndexHeldAsBefore(t, issue.database, decisions, held, ticks, "the retired decisions document's")
			step := NewDecisionStep(issue.database, "", nil)
			step.UseDocuments(issue.service)
			result, err := step.RestoreAndConvert(ctx, "DOC", true, false)
			if err != nil || len(result.Failed) > 0 {
				t.Fatalf("pass %d of the third phase answered %v with failures %+v", pass, err, result.Failed)
			}
			for _, done := range result.Done {
				if done.Issue != issue.key {
					continue
				}
				if !done.Retired {
					t.Errorf("pass %d did %+v, want the decisions document retired again", pass, done)
				}
				issue.requireRetiredAndOwedNothing(decisions)
				latest, _, _ := latestDocumentVersion(t, issue.database, decisions)
				if at := blockIndexAt(t, issue.database, decisions); at == nil || *at != latest {
					t.Errorf("after pass %d the decisions document's block index stands at %v, want its latest version %d", pass, derefOrNil(at), latest)
				}
				return
			}
			for _, owed := range result.Left {
				left = append(left, fmt.Sprintf("pass %d: %v", pass, owed.Reason))
			}
		}
		t.Errorf("after %d passes, each after three ticks of the block index, the decisions step has not restored %s, whose decisions document's block index stands at %v; it left the issue %d time(s): %v",
			passes, issue.key, derefOrNil(blockIndexAt(t, issue.database, decisions)), len(left), left)
	}
	for _, tt := range []struct {
		name string
		// owe makes the retired document decisions of issue owed again.
		owe func(t *testing.T, issue *restoreIssue, decisions string)
		// indexOwed is whether owe leaves the document's block index owed.
		indexOwed bool
	}{
		{"a version written after the retirement", func(t *testing.T, issue *restoreIssue, decisions string) {
			writeRollbackVersionOwingTheIndex(t, issue, decisions)
		}, true},
		{"RebuildAll's mark, then a version written after the retirement", func(t *testing.T, issue *restoreIssue, decisions string) {
			markEveryDocument(t, issue)
			writeRollbackVersionOwingTheIndex(t, issue, decisions)
		}, true},
		{"RebuildAll's mark, then a content-changing update", func(t *testing.T, issue *restoreIssue, decisions string) {
			markEveryDocument(t, issue)
			mark := issue.retirement(decisions).updatesThrough
			issue.writeDuringRollback(decisions, "# Decisions\n\n"+section, false)
			var above int
			if err := issue.database.Pool.QueryRow(context.Background(),
				`select count(*) from doc_updates where artifact_id = $1 and version > $2 and content_changed`, decisions, mark).Scan(&above); err != nil || above == 0 {
				t.Fatalf("the rollback edit stored %d content-changing updates above the update mark %d (%v), want some", above, mark, err)
			}
		}, true},
		{"control: the rollback version written with its block index", func(t *testing.T, issue *restoreIssue, decisions string) {
			issue.writeDuringRollback(decisions, "# Decisions\n\n"+section, true)
		}, false},
		{"a version written after the retirement, indexed, then RebuildAll's mark", func(t *testing.T, issue *restoreIssue, decisions string) {
			writeRollbackVersionAlone(t, issue, decisions)
			markEveryDocument(t, issue)
		}, true},
		{"a version written after the retirement, then a content-changing update", func(t *testing.T, issue *restoreIssue, decisions string) {
			writeRollbackVersionOwingTheIndex(t, issue, decisions)
			issue.writeDuringRollback(decisions, "# Decisions\n\n"+section, false)
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			issue, decisions := newRetiredDecisionsDocument(t)
			tt.owe(t, issue, decisions)
			restoreWithin(t, issue, decisions, tt.indexOwed)
		})
	}
	t.Run("an answered ask's block moved into the decisions document in a version written after the retirement", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		const block = ":::ask{#q-store urgency=\"med\" multiple=\"false\"}\nWhich store holds the corpus?\n:::\n"
		issue := newRestoreIssue(t, "# Spec\n\nThe store holds the corpus.\n\n"+block)
		moved := issue.answer(issue.spec, "q-store", "The seeded database.")
		decisions := issue.document(refs.RetiredDecisionsSlug, "decisions.md", false, "decisions",
			"# Decisions\n\n## Store the corpus in Postgres\n\nWe write the corpus in one transaction.\n")
		if result := issue.run(true); result.Decisions != 1 || !result.Retired {
			t.Fatalf("the first pass did %+v, want one decision and the document retired", result)
		}
		issue.requireRetiredAndOwedNothing(decisions)
		spec := issue.latest(issue.spec)
		start := strings.Index(spec, ":::ask{#q-store ")
		if start < 0 {
			t.Fatalf("the spec's newest version holds no block of the ask:\n%s", spec)
		}
		end := start + strings.Index(spec[start:], "\n:::\n") + len("\n:::\n")
		issue.replace(issue.spec, spec[:start]+spec[end:])
		issue.writeDuringRollback(decisions, "# Decisions\n\n"+block, false)
		live, _, err := issue.service.Text(ctx, decisions)
		if err != nil {
			t.Fatalf("read the decisions document the rollback edit wrote: %v", err)
		}
		number := nextVersionRow(t, issue.database, decisions, live)
		appendRollbackVersionEvent(t, issue, decisions)
		if _, err := issue.database.Pool.Exec(ctx, `update asks set block_id = 'q-store', block_artifact_id = $2::uuid where id = $1::uuid`, moved, decisions); err != nil {
			t.Fatalf("point the ask's row at its block in the decisions document: %v", err)
		}
		restoreWithin(t, issue, decisions, true)
		if blockID, document := issue.askRow(moved); blockID != "q-store" || document != issue.spec {
			t.Errorf("the ask's row names block %s of %s, want q-store of the spec %s", blockID, document, issue.spec)
		}
		if spec := issue.latest(issue.spec); !strings.Contains(spec, "#q-store ") {
			t.Errorf("the spec's newest version holds no block of the ask:\n%s", spec)
		}
		if latest, _, _ := latestDocumentVersion(t, issue.database, decisions); latest != number+1 {
			t.Errorf("the decisions document's latest version is %d, want %d, the conversion's alone: version %d holds the live text, so the settlement writes none",
				latest, number+1, number)
		}
	})
	t.Run("a held base-grammar rendering under a math-stamped latest version is indexed from that version's stored bytes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		issue, decisions := newRetiredDecisionsDocument(t)
		issue.writeDuringRollback(decisions, "# Decisions\n\n## Price the rollout\n\nCosts $x$ here.\n", false)
		live, liveMath, err := issue.service.Text(ctx, decisions)
		if err != nil || liveMath {
			t.Fatalf("read the decisions document the rollback edit wrote: math %t (%v), want this build's base-grammar rendering", liveMath, err)
		}
		// The same tree as the math grammar spells it, which a build that creates math stores and
		// stamps pmdoc.MathRendererVersion.
		tree, err := pmdoc.ParseRendered(live, false)
		if err != nil {
			t.Fatalf("read the live rendering back: %v", err)
		}
		stored, _, err := documentMarkdownInGrammar(tree, true)
		if err != nil {
			t.Fatalf("render the live tree in the math grammar: %v", err)
		}
		const heldParagraph = "Costs $x$ here."
		var storedParagraph string
		for line := range strings.SplitSeq(stored, "\n") {
			if strings.HasPrefix(line, "Costs ") {
				storedParagraph = line
			}
		}
		if !strings.Contains(live, heldParagraph) || storedParagraph == "" || storedParagraph == heldParagraph {
			t.Fatalf("the live rendering %q and its math-grammar spelling %q spell the paragraph alike: this case proves nothing", live, stored)
		}
		number := nextVersionRow(t, issue.database, decisions, stored)
		if _, err := issue.database.Pool.Exec(ctx, `
			update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2
		`, decisions, number, pmdoc.MathRendererVersion); err != nil {
			t.Fatalf("stamp version %d in the math grammar: %v", number, err)
		}
		appendRollbackVersionEvent(t, issue, decisions)
		restoreWithin(t, issue, decisions, true)
		rows, err := issue.database.Pool.Query(ctx, `
			select text from document_block_texts
			where artifact_id = $1 and version = $2 and text is not null order by block_id
		`, decisions, number)
		if err != nil {
			t.Fatalf("read the block texts of version %d: %v", number, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the block texts of version %d: %v", number, err)
		}
		if !slices.Contains(texts, storedParagraph) || slices.Contains(texts, heldParagraph) {
			t.Errorf("the block texts recorded at version %d are %q, want the paragraph cut from that version's stored bytes, %q, never the held rendering's %q",
				number, texts, storedParagraph, heldParagraph)
		}
	})
	t.Run("an unreadable decisions document", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		issue, decisions := newRetiredDecisionsDocument(t)
		writeRollbackVersionOwingTheIndex(t, issue, decisions)
		if err := issue.service.InjectUnknownElementForTest(ctx, decisions); err != nil {
			t.Fatalf("write an element this build does not know into the decisions document: %v", err)
		}
		if err := issue.service.Evict(ctx, decisions); err != nil {
			t.Fatalf("store the decisions document's element this build does not know: %v", err)
		}
		retirement, stand, held := issue.retirement(decisions), blockStandRow(t, issue.database, decisions), indexHeldOf(t, issue.database, decisions)
		step := NewDecisionStep(issue.database, "", nil)
		step.UseDocuments(issue.service)
		result, err := step.RestoreAndConvert(ctx, "DOC", true, false)
		if err != nil {
			t.Fatalf("the third phase answered %v", err)
		}
		failed := slices.IndexFunc(result.Failed, func(failure DecisionIssueFailure) bool { return failure.Issue == issue.key })
		if failed < 0 || !errors.Is(result.Failed[failed].Err, ErrDocNewerContent) {
			t.Errorf("the pass did %+v, left %+v and failed %+v, want %s failed on its decisions document's newer content (%v)",
				result.Done, result.Left, result.Failed, issue.key, ErrDocNewerContent)
		}
		if after := issue.retirement(decisions); after != retirement {
			t.Errorf("the failed pass changed the decisions document's retirement from %+v to %+v, want it as it was", retirement, after)
		}
		if row := blockStandRow(t, issue.database, decisions); row != stand {
			t.Errorf("the failed pass moved the decisions document's document_block_versions row from %s to %s, want it as it was", stand, row)
		}
		assertIndexHeldAsBefore(t, issue.database, decisions, held, "the failed pass", "the decisions document's")
	})
}

// writeRollbackVersionOwingTheIndex stores a version of the retired document decisions numbered
// one past its newest, a copy of the newest one's text dated a microsecond after its latest
// retirement, and appends the artifact.version its write appends, as a writer of the release
// before stores one (writeRollbackVersionAlone), and leaves the block index as that insert leaves
// it: owed (document_block_versions_owe).
func writeRollbackVersionOwingTheIndex(t *testing.T, issue *restoreIssue, decisions string) {
	t.Helper()
	ctx := context.Background()
	mark := issue.retirement(decisions).versionsThrough
	var number int64
	if err := issue.database.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, created_at)
		select v.artifact_id, v.number + 1, v.markdown, v.authors, v.doc_update_version, r.last_retired_at + interval '1 microsecond'
		from artifact_versions v join artifact_retirements r on r.artifact_id = v.artifact_id
		where v.artifact_id = $1 order by v.number desc limit 1
		returning number
	`, decisions).Scan(&number); err != nil {
		t.Fatalf("write the rollback version: %v", err)
	}
	if number <= mark {
		t.Fatalf("the rollback version is number %d, want one above the retirement's version mark %d", number, mark)
	}
	appendRollbackVersionEvent(t, issue, decisions)
}
