package docs

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// HasTableAnchorMutation is whether ops delete a table's row or column, whose anchors ApplyOps
// checks before it checks the precondition.
func HasTableAnchorMutation(ops []model.EditOp) bool {
	for _, op := range ops {
		if op.Op == "delete_row" || op.Op == "delete_column" {
			return true
		}
	}
	return false
}

type tableAnchorSnapshot struct {
	signature string
	axis      string
	index     int
}

func tableRowMarks(tree *batchTree, blockID string, index int) ([]pmdoc.MarkRef, error) {
	valid, err := tree.validated("TableRowMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableRowMarks(blockID, index)
}

func tableColumnMarks(tree *batchTree, blockID string, index int) ([]pmdoc.MarkRef, error) {
	valid, err := tree.validated("TableColumnMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableColumnMarks(blockID, index)
}

func tableAnchorCheck(tree *batchTree, op model.EditOp) (tableAnchorSnapshot, []pmdoc.MarkRef, bool, error) {
	var (
		axis  string
		index int
		marks []pmdoc.MarkRef
		err   error
	)
	switch op.Op {
	case "delete_row":
		if op.Block == "" {
			return tableAnchorSnapshot{}, nil, false, nil
		}
		index, err = tableIndex(tree.node, op.Block, "row", op.Index)
		if err == nil {
			marks, err = tableRowMarks(tree, op.Block, index)
		}
		axis = "row"
	case "delete_column":
		if op.Block == "" {
			return tableAnchorSnapshot{}, nil, false, nil
		}
		index, err = tableIndex(tree.node, op.Block, "column", op.Index)
		if err == nil {
			marks, err = tableColumnMarks(tree, op.Block, index)
		}
		axis = "column"
	default:
		return tableAnchorSnapshot{}, nil, false, nil
	}
	if err != nil {
		return tableAnchorSnapshot{}, nil, true, invalidTableIndexOp(err)
	}
	refs := make([]string, len(marks))
	for index, mark := range marks {
		refs[index] = mark.Type + ":" + mark.ID
	}
	sort.Strings(refs)
	return tableAnchorSnapshot{
		signature: axis + ":" + op.Block + ":" + strconv.Itoa(index) + ":" + strings.Join(refs, ", "),
		axis:      axis,
		index:     index,
	}, marks, true, nil
}

type prevalidatedBatch struct {
	schema    pmdoc.Schema
	batch     editBatch
	coverage  *guardCoverage
	snapshots []tableAnchorSnapshot
	asRead    []tableAnchorSnapshot
}

func (p *prevalidatedBatch) serves(start *batchTree) bool {
	return p.schema == pmdoc.ServedSchema() && p.batch.beforeTree.EqualWithBlockIDs(start.node) && p.batch.editor.writes(start.rendered)
}

func (s *Service) prevalidateOperations(ctx context.Context, artifactID string, start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, working stillWorking) (*prevalidatedBatch, error) {
	return prevalidateBatch(start, ops, precondition, func(current *batchTree, op model.EditOp) (tableAnchorSnapshot, bool, error) {
		return s.prevalidateTableEditAnchor(ctx, artifactID, current, op)
	}, working)
}

func prevalidateBatch(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, tableAnchor func(*batchTree, model.EditOp) (tableAnchorSnapshot, bool, error), working stillWorking) (*prevalidatedBatch, error) {
	run := &prevalidatedBatch{schema: pmdoc.ServedSchema(), coverage: watchedGuardCoverage(precondition)}
	var err error
	run.batch, err = applyBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		snapshot, table, err := tableAnchor(current, op)
		if err != nil {
			return err
		}
		if table {
			run.snapshots = append(run.snapshots, snapshot)
		}
		run.coverage.watch(current, op)
		return nil
	}, working)
	if err != nil {
		return nil, err
	}
	return run, nil
}

func (s *Service) prevalidateTableEditAnchor(ctx context.Context, artifactID string, tree *batchTree, op model.EditOp) (tableAnchorSnapshot, bool, error) {
	snapshot, marks, table, err := tableAnchorCheck(tree, op)
	if err != nil || !table {
		return snapshot, table, err
	}
	if err := s.rejectLiveTableAnchors(ctx, artifactID, snapshot.axis, snapshot.index, marks); err != nil {
		return snapshot, true, err
	}
	return snapshot, true, s.rejectUnindexedTableMarks(ctx, artifactID, snapshot.axis, snapshot.index, marks)
}

var tableAnchorRecordsQuery = `
		select anchor->>'mark_id' from ` + asksAnchorTarget.from + `
		where ` + asksAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
		union
		select anchor->>'mark_id' from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`

func tableAnchorMarkIDs(marks []pmdoc.MarkRef) []string {
	markIDs := make([]string, 0, len(marks))
	for _, mark := range marks {
		switch mark.Type {
		case string(MarkAsk), string(MarkComment), string(MarkSuggestion):
			markIDs = append(markIDs, mark.ID)
		}
	}
	return markIDs
}

func (s *Service) rejectUnindexedTableMarks(ctx context.Context, artifactID, axis string, index int, marks []pmdoc.MarkRef) error {
	markIDs := tableAnchorMarkIDs(marks)
	if len(markIDs) == 0 {
		return nil
	}
	rows, err := s.queryFrom(ctx).Query(ctx, tableAnchorRecordsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("list table anchor records: %w", err)
	}
	defer rows.Close()
	indexed := make(map[string]struct{}, len(markIDs))
	for rows.Next() {
		var markID string
		if err := rows.Scan(&markID); err != nil {
			return fmt.Errorf("scan table anchor record: %w", err)
		}
		indexed[markID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table anchor records: %w", err)
	}
	var missing []string
	for _, markID := range markIDs {
		if _, found := indexed[markID]; !found {
			missing = append(missing, markID)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d has unindexed anchor marks: %s", axis, index, strings.Join(missing, ", "))}
}

func (s *Service) tableSnapshotsOf(ctx context.Context, tree *pmdoc.Node, ops []model.EditOp, working stillWorking) ([]tableAnchorSnapshot, error) {
	start := newBatchTree(tree).answeredBy(s.codec)
	if err := askEditor(ctx, start, agentChanges(ops)); err != nil {
		return nil, err
	}
	var snapshots []tableAnchorSnapshot
	if _, err := runBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		snapshot, _, table, err := tableAnchorCheck(current, op)
		if table {
			snapshots = append(snapshots, snapshot)
		}
		return err
	}, newBlockReadBacks(), working); err != nil {
		return nil, nil
	}
	return snapshots, nil
}

func checkTableSnapshots(readings ...[]tableAnchorSnapshot) operationValidator {
	checked := 0
	return func(current *batchTree, op model.EditOp) error {
		snapshot, _, table, err := tableAnchorCheck(current, op)
		if err != nil || !table {
			return err
		}
		if !slices.ContainsFunc(readings, func(snapshots []tableAnchorSnapshot) bool {
			return checked < len(snapshots) && snapshots[checked].signature == snapshot.signature
		}) {
			return &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
		}
		checked++
		return nil
	}
}

func applyUnguardedBatch(tree *batchTree, ops []model.EditOp, removal model.RemovalRule, validate operationValidator, working stillWorking) (editBatch, error) {
	if removal == model.RemovalNeedsNoToken {
		return applyBatch(tree, ops, validate, working)
	}
	return applyJudgedBatch(tree, ops, refuseUnquotedRemoval(tree.node), validate, working)
}

func (s *Service) validateTableEditAnchors(ctx context.Context, artifactID string, tree *batchTree, op model.EditOp) error {
	snapshot, marks, table, err := tableAnchorCheck(tree, op)
	if err != nil || !table {
		return err
	}
	return s.rejectLiveTableAnchors(ctx, artifactID, snapshot.axis, snapshot.index, marks)
}

var activeTableAnchorsQuery = `
		select 'ask', id::text, anchor->>'mark_id'
		from ` + asksAnchorTarget.from + `
		where ` + asksAnchorTarget.anchoredOn() + ` and ` + asksAnchorTarget.open + ` and anchor->>'mark_id' = any($2::text[])
		union all
		select 'comment', id::text, anchor->>'mark_id'
		from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and ` + commentsAnchorTarget.open + ` and anchor->>'mark_id' = any($2::text[])
		order by 1, 2
	`

func (s *Service) rejectLiveTableAnchors(ctx context.Context, artifactID, axis string, index int, marks []pmdoc.MarkRef) error {
	markIDs := tableAnchorMarkIDs(marks)
	if len(markIDs) == 0 {
		return nil
	}
	rows, err := s.queryFrom(ctx).Query(ctx, activeTableAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("list active table anchors: %w", err)
	}
	defer rows.Close()
	var anchors []string
	for rows.Next() {
		var kind, id, markID string
		if err := rows.Scan(&kind, &id, &markID); err != nil {
			return fmt.Errorf("scan active table anchor: %w", err)
		}
		anchors = append(anchors, fmt.Sprintf("%s %s (anchor %s)", kind, id, markID))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate active table anchors: %w", err)
	}
	if len(anchors) == 0 {
		return nil
	}
	return &ErrInvalidOp{
		Field:  "index",
		Reason: fmt.Sprintf("%s index %d would remove active anchors: %s", axis, index, strings.Join(anchors, ", ")),
	}
}
