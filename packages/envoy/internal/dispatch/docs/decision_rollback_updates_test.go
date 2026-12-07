package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// edit leaves owed (a null version), is restored and retired again within a few passes of the
// decisions step, with the block index's ticks between them. The restore clears the retirement in
// its own transaction and then answers errBlockIndexOwed while any document of the issue owes its
// block index (restoreIssueDecisions), and it rolls that clear back, so only a tick of the block
// index can end that debt. Each case owes the index one way: a version of the release before,
// numbered above the retirement's version mark, whose insert owes the index
// (document_block_versions_owe), with the artifact.version its write appends; RebuildAll's mark
// of every document (refs.RebuildMarkStatement), then such a version; and that mark, then a
// content-changing update above the retirement's update mark, stored with no version. The
// control writes the rollback version with its block index, so the first pass restores it.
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			issue, decisions := newRetiredDecisionsDocument(t)
			tt.owe(t, issue, decisions)
			if at := blockIndexAt(t, issue.database, decisions); (at == nil) != tt.indexOwed {
				t.Fatalf("the rollback edit left the decisions document's block index at %v, want it owed %t: this case proves nothing", derefOrNil(at), tt.indexOwed)
			}
			if census, err := ReadDecisionsCensus(ctx, issue.database.Pool); err != nil || census.Documents != 1 {
				t.Fatalf("after the rollback edit the census reads %+v (%v), want the one decisions document owed: this case proves nothing", census, err)
			}
			var left []string
			for pass := 1; pass <= passes; pass++ {
				for range 3 {
					reconcileBlockIndex(t, issue.service, "")
				}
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
					return
				}
				for _, owed := range result.Left {
					left = append(left, fmt.Sprintf("pass %d: %v", pass, owed.Reason))
				}
			}
			t.Errorf("after %d passes, each after three ticks of the block index, the decisions step has not restored %s, whose decisions document's block index stands at %v; it left the issue %d time(s): %v",
				passes, issue.key, derefOrNil(blockIndexAt(t, issue.database, decisions)), len(left), left)
		})
	}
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
