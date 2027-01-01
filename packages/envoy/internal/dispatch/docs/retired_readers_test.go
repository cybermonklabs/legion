package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// If this test fails because it is brittle, delete it.
func TestTheDecisionsStepKeepsItsZeroWhileOnlyARetiredDocumentHoldsDebtMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := blockIndexService(t)
	retired := markableDocument(t, database, "owing-retired")
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 1 where artifact_id = $1`, retired); err != nil {
		t.Fatalf("stand the block index of %s at version 1: %v", retired, err)
	}
	retireCommitted(t, database, retired)
	step := NewDecisionStep(database, "", nil)
	if err := step.recountOwed(ctx, false); err != nil {
		t.Fatalf("count before the marks: %v", err)
	}
	counted := step.Owed()
	if counted == nil || counted.Total != 0 || step.recount || step.countedIndexOwed {
		t.Fatalf("before the marks the cached count is %+v (recount %t, index owed %t), want a standing zero",
			counted, step.recount, step.countedIndexOwed)
	}

	setDebtMarks(t, database, retired, true)
	if err := step.recountOwed(ctx, false); err != nil {
		t.Fatalf("count with the retired document's marks standing: %v", err)
	}
	if step.Owed() != counted || step.countedIndexOwed {
		t.Errorf("with only a retired document's debt marks standing the step holds %+v (the zero it cached: %t, index owed %t), want its cached zero kept and no index owed",
			step.Owed(), step.Owed() == counted, step.countedIndexOwed)
	}

	live := markableDocument(t, database, "owing-live")
	setDebtMarks(t, database, live, true)
	if err := step.recountOwed(ctx, false); err != nil {
		t.Fatalf("count with the live twin's marks standing: %v", err)
	}
	if step.Owed() == counted || !step.countedIndexOwed {
		t.Fatalf("with a live document's debt marks standing the step holds the count it cached (index owed %t), want it counted again: the probe never read the shape, so this test proves nothing",
			step.countedIndexOwed)
	}
}

func TestTheCensusExcusesNoDifferenceOfARetiredDocumentThatHoldsDebtMarks(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	const comment = "11111111-1111-4111-8111-111111111111"
	retired := markableDocument(t, database, "census-retired")
	live := markableDocument(t, database, "census-live")
	for _, document := range []string{retired, live} {
		writeOwedShapes(t, database, document, comment)
		setDebtMarks(t, database, document, true)
	}
	retireCommitted(t, database, retired)
	retiredAt, liveAt := refKeyOf(t, database, retired), refKeyOf(t, database, live)

	report := takeStoreCensus(t, database)

	blocks := censusOfBlocks(t, report)
	for _, owed := range []struct {
		test, cause, at string
		differences     []graphcensus.Difference
	}{
		{"typedNodeOwed", "a live node no row projects", "block %s#decided", blocks.ReportedNodes},
		{"typedRowOwed", "the row names a node the store holds gone", "block %s#removed", blocks.ReportedRows},
	} {
		if at := fmt.Sprintf(owed.at, retiredAt); !slices.Contains(owed.differences, graphcensus.Difference{Cause: owed.cause, At: at}) {
			t.Errorf("the census reads the block kind's differences %+v, want %s under %q: a retired document's debt marks excuse nothing (%s)",
				owed.differences, at, owed.cause, owed.test)
		}
		if at := fmt.Sprintf(owed.at, liveAt); slices.Contains(owed.differences, graphcensus.Difference{Cause: owed.cause, At: at}) {
			t.Errorf("the census reads %s under %q, want the live twin's shape excused by its debt marks (%s)", at, owed.cause, owed.test)
		}
	}
	var moved *graphcensus.StoreOnlyReport
	for index := range report.StoreOnly {
		if report.StoreOnly[index].Kind == graphstore.TupleMovedTo {
			moved = &report.StoreOnly[index]
		}
	}
	if moved == nil || moved.Tuples != 2 || moved.Unresolved != 1 || moved.LeftOut != 1 {
		t.Errorf("the census reads the moved_to tuples %+v, want 2 of them, the retired document's unresolved and the live twin's left out (storeOnlyRead)", moved)
	}
	want := []graphcensus.DanglingCitation{{
		Set: graphcensus.DanglingMoved, SourceKind: graphstore.KindComment, SourceID: comment, Target: retiredAt + "#moved",
	}}
	if !slices.Equal(report.Dangling.Citations, want) {
		t.Errorf("the dangling-citation counter counts %+v, want the retired document's target alone %+v, and the live twin's excused (danglingRead)",
			report.Dangling.Citations, want)
	}
}

func TestTheRestoresFinderListsNoWorkOfARetiredSpec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	spec := func(block string) string {
		return "# Spec\n\n:::ask{#" + block + " urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	}
	blocks := []string{"q-owed", "q-marked", "q-live"}
	first := newRestoreIssue(t, spec(blocks[0]))
	issues := []*restoreIssue{first, first.another(2, spec(blocks[1])), first.another(3, spec(blocks[2]))}
	var listed []string
	for index, issue := range issues {
		ask := issue.answer(issue.spec, blocks[index], "The base release.")
		issue.replace(issue.spec, "# Spec\n\nThe corpus.\n")
		listed = append(listed, issue.key+" "+graphcensus.RestoreReturns+" "+ask)
	}
	moving := first.another(4, "# Spec\n\nThe corpus.\n")
	decisions := moving.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## Which build writes the corpus\n\n:::ask{#q-moving urgency=\"low\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	listed = append(listed, moving.key+" "+graphcensus.RestoreMoves+" "+moving.answer(decisions, "q-moving", "The base release."))
	if work := restoreWorkOf(t, first.database); !slices.Equal(work, listed) {
		t.Fatalf("before any retirement the finder lists %v, want each issue's work %v: this test would prove nothing", work, listed)
	}

	setDebtMarks(t, first.database, issues[0].spec, true)
	for _, marked := range []string{issues[1].spec, issues[2].spec, moving.spec} {
		setDebtMarks(t, first.database, marked, false)
	}
	for _, retired := range []string{issues[0].spec, issues[1].spec, moving.spec} {
		retireCommitted(t, first.database, retired)
	}

	if work := restoreWorkOf(t, first.database); !slices.Equal(work, listed[2:3]) {
		t.Errorf("with the specs of DOC-1, DOC-2 and DOC-4 retired the finder lists %v, want DOC-3's return alone %v", work, listed[2:3])
	}
	if owed, err := countDecisionStepOwed(ctx, first.database.Pool); err != nil || owed.AnswersLeftSpec != 1 {
		t.Errorf("the step counts %+v (%v), want one answer whose block left its spec: DOC-3's", owed, err)
	}
}

func setDebtMarks(t *testing.T, database *store.Store, document string, versionNull bool) {
	t.Helper()
	marked, err := database.Pool.Exec(context.Background(), `
		update document_block_versions
		set version = case when $2::boolean then null else version end, store_owed_at = now(), store_owed_rule = $3
		where artifact_id = $1
	`, document, versionNull, refs.BlockIndexMarkingRule)
	if err != nil || marked.RowsAffected() != 1 {
		t.Fatalf("mark %s owed: %d rows (%v), want its one row", document, marked.RowsAffected(), err)
	}
}

func writeOwedShapes(t *testing.T, database *store.Store, document, comment string) {
	t.Helper()
	ctx := context.Background()
	address := refKeyOf(t, database, document)
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	decision := func(block, state string) graphstore.Node {
		return graphstore.Node{
			Kind: refs.BlockNodeKind, ID: address + "#" + block, Supertag: refs.DecisionSupertag,
			Visibility: graphstore.VisibilityProject, State: state, Project: "CORE",
			MadeAt: now, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx,
			[]graphstore.Node{decision("decided", graphstore.StateLive), decision("removed", graphstore.StateGone)},
			[]graphstore.Tuple{{
				FromKind: refs.BlockNodeKind, FromID: address + "#moved", Kind: graphstore.TupleMovedTo,
				ToKind: refs.BlockNodeKind, ToID: address + "#later",
				At: now, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			}})
	}); err != nil {
		t.Fatalf("write the store's shapes of %s: %v", address, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt,
		                             changed_version, changed_at)
		values ($1::uuid, 'removed', $2, 'block', $2, 'decision', '', 'Keep one.', 1, now())
	`, document, address+"#removed"); err != nil {
		t.Fatalf("write the row of the removed decision of %s: %v", address, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'block', $2)
	`, comment, address+"#moved"); err != nil {
		t.Fatalf("cite %s#moved from comment %s: %v", address, comment, err)
	}
}

func restoreWorkOf(t *testing.T, database *store.Store) []string {
	t.Helper()
	work, err := graphcensus.ReadRestoreWork(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the restore's work: %v", err)
	}
	listed := []string{}
	for _, ask := range work {
		listed = append(listed, ask.Issue+" "+ask.Shape+" "+ask.Ask)
	}
	return listed
}

func refKeyOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var ref string
	if err := database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&ref); err != nil {
		t.Fatalf("read the address of artifact %s: %v", id, err)
	}
	return ref
}
