package pgmigrate

import (
	"maps"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

type relationSavepoint struct {
	name                               string
	bound                              EffectiveLockTimeout
	created                            map[string]bool
	functions                          map[string][]lockFunction
	replacements                       map[string]lockFunction
	triggers                           map[string][]localLockTrigger
	eventTriggers                      []functionCall
	indexes                            map[string]string
	views                              map[string]*pg_query.Node
	defaults                           map[string][]columnDefault
	triggerModeChanges                 []triggerModeChange
	droppedTriggers                    map[string]map[string]bool
	triggerSequence                    int
	columns                            map[string][]expressionColumn
	columnPositions                    map[string]map[string]int
	viewTargets                        map[string]string
	viewAliases                        map[string][]string
	expressionParameters               map[int32]uint32
	expressionBindings                 map[string]uint32
	keys                               []keyReference
	keysRead                           bool
	priorWrites                        map[string]bool
	rowPrecisionUnknown                bool
	resolutionUnknown, replicationRole string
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

func cloneIntLists(source map[string]map[string]int) map[string]map[string]int {
	out := make(map[string]map[string]int, len(source))
	for key, value := range source {
		out[key] = maps.Clone(value)
	}
	return out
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
			name: tx.GetSavepointName(), bound: *bound, created: maps.Clone(w.created), functions: cloneLists(w.functions),
			replacements: maps.Clone(w.replacements), triggers: cloneLists(w.triggers), eventTriggers: slices.Clone(w.eventTriggers),
			indexes: maps.Clone(w.indexes), views: maps.Clone(w.views), defaults: cloneLists(w.defaults),
			triggerModeChanges: slices.Clone(w.triggerModeChanges), droppedTriggers: cloneBoolLists(w.droppedTriggers), triggerSequence: w.triggerSequence,
			columns: cloneLists(w.columns), columnPositions: cloneIntLists(w.columnPositions), viewTargets: maps.Clone(w.viewTargets), viewAliases: cloneLists(w.viewAliases),
			expressionParameters: maps.Clone(w.expressionParameters), expressionBindings: maps.Clone(w.expressionBindings),
			keys: slices.Clone(w.keys), keysRead: w.keysRead, priorWrites: maps.Clone(w.priorWrites),
			rowPrecisionUnknown: w.rowPrecisionUnknown, resolutionUnknown: w.resolutionUnknown, replicationRole: w.replicationRole,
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
			w.created, w.functions = maps.Clone(point.created), cloneLists(point.functions)
			w.replacements, w.triggers, w.eventTriggers = maps.Clone(point.replacements), cloneLists(point.triggers), slices.Clone(point.eventTriggers)
			w.indexes, w.views, w.defaults = maps.Clone(point.indexes), maps.Clone(point.views), cloneLists(point.defaults)
			w.triggerModeChanges, w.droppedTriggers, w.triggerSequence = slices.Clone(point.triggerModeChanges), cloneBoolLists(point.droppedTriggers), point.triggerSequence
			w.columns, w.columnPositions, w.viewTargets, w.viewAliases = cloneLists(point.columns), cloneIntLists(point.columnPositions), maps.Clone(point.viewTargets), cloneLists(point.viewAliases)
			w.expressionParameters, w.expressionBindings = maps.Clone(point.expressionParameters), maps.Clone(point.expressionBindings)
			w.keys, w.keysRead, w.priorWrites = slices.Clone(point.keys), point.keysRead, maps.Clone(point.priorWrites)
			w.rowPrecisionUnknown, w.resolutionUnknown, w.replicationRole = point.rowPrecisionUnknown, point.resolutionUnknown, point.replicationRole
			w.savepoints = w.savepoints[:i+1]
			return true, nil
		}
	}
	w.resolutionUnknown = "unsupported transaction state: " + firstLine(s.text)
	*bound = unknownLockTimeout(w.resolutionUnknown)
	w.rowPrecisionUnknown = true
	return true, nil
}
