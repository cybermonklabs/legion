package pgmigrate

import (
	"maps"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

type relationSavepoint struct {
	name  string
	bound EffectiveLockTimeout
	state relationState
}

func (state relationState) clone() relationState {
	state.created = maps.Clone(state.created)
	state.functions = cloneLists(state.functions)
	state.replacements = maps.Clone(state.replacements)
	state.triggers = cloneLists(state.triggers)
	state.eventTriggers = slices.Clone(state.eventTriggers)
	state.indexes = maps.Clone(state.indexes)
	state.views = maps.Clone(state.views)
	state.rules = cloneLists(state.rules)
	state.triggerModeChanges = slices.Clone(state.triggerModeChanges)
	state.droppedTriggers = cloneBoolLists(state.droppedTriggers)
	state.columns = cloneLists(state.columns)
	state.catalogColumns = cloneLists(state.catalogColumns)
	state.columnReferences = maps.Clone(state.columnReferences)
	state.expressionParameters = maps.Clone(state.expressionParameters)
	state.expressionBindings = maps.Clone(state.expressionBindings)
	state.keys = slices.Clone(state.keys)
	state.priorWrites = maps.Clone(state.priorWrites)
	state.relationNames = maps.Clone(state.relationNames)
	state.temporary = maps.Clone(state.temporary)
	state.casts = cloneLists(state.casts)
	state.operators = cloneLists(state.operators)
	state.routineConfig = cloneLists(state.routineConfig)
	state.dropped = maps.Clone(state.dropped)
	state.unresolvedOperators = maps.Clone(state.unresolvedOperators)
	state.routineSecurity = maps.Clone(state.routineSecurity)
	state.droppedFunctions = maps.Clone(state.droppedFunctions)
	state.currentRelations = maps.Clone(state.currentRelations)
	state.relationLabels = maps.Clone(state.relationLabels)
	state.relationBindings = maps.Clone(state.relationBindings)
	return state
}

func cloneLists[K comparable, V any](source map[K][]V) map[K][]V {
	out := make(map[K][]V, len(source))
	for key, value := range source {
		out[key] = slices.Clone(value)
	}
	return out
}

func cloneBoolLists(source map[string]map[string]bool) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(source))
	for key, value := range source {
		out[key] = maps.Clone(value)
	}
	return out
}

func (w *relationWalk) restoreRelationState(entry *StatementLock, bound *EffectiveLockTimeout) func() {
	state, timeout, entryTimeout, changes := w.relationState.clone(), *bound, entry.Timeout, len(entry.TimeoutChanges)
	return func() {
		w.relationState = state
		*bound = timeout
		entry.Timeout = entryTimeout
		entry.TimeoutChanges = entry.TimeoutChanges[:changes]
	}
}

func (w *relationWalk) transaction(s statement, entry *StatementLock, bound *EffectiveLockTimeout, called bool) (bool, error) {
	tx := s.tree.GetTransactionStmt()
	if tx == nil {
		return false, nil
	}
	if called {
		return true, w.fallback(entry, bound, "transaction control in called code: "+firstLine(s.text))
	}
	switch tx.GetKind() {
	case pg_query.TransactionStmtKind_TRANS_STMT_SAVEPOINT:
		w.savepoints = append(w.savepoints, relationSavepoint{
			name: tx.GetSavepointName(), bound: *bound, state: w.relationState.clone(),
		})
		return true, nil
	case pg_query.TransactionStmtKind_TRANS_STMT_RELEASE, pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK_TO:
		for i := len(w.savepoints) - 1; i >= 0; i-- {
			point := w.savepoints[i]
			if point.name != tx.GetSavepointName() {
				continue
			}
			if tx.GetKind() == pg_query.TransactionStmtKind_TRANS_STMT_RELEASE {
				w.savepoints = w.savepoints[:i]
				return true, nil
			}
			*bound = point.bound
			w.relationState = point.state.clone()
			w.savepoints = w.savepoints[:i+1]
			return true, nil
		}
	}
	w.resolutionUnknown = "unsupported transaction state: " + firstLine(s.text)
	*bound = unknownLockTimeout(w.resolutionUnknown)
	w.rowPrecisionUnknown = true
	return true, nil
}
