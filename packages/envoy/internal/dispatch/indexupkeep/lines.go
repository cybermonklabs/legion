package indexupkeep

// The messages of the lines the upkeep writes. Each keeps its words: an operator's search, the proof
// drivers and the deployment's two alerts, on LineOverdue and LineGaugeFailing, match on them.
const (
	// LineStarted is a statement's start, with the readings that admitted it.
	LineStarted = "dispatch: index upkeep started"
	// LineRefused is a start a guard refused, with the guard and its reading.
	LineRefused = "dispatch: index upkeep refused"
	// LineRebuild is a rebuild's end, observed or found.
	LineRebuild = "dispatch: index upkeep rebuild"
	// LineCleanup is a cycle cleanup vacuum's end.
	LineCleanup = "dispatch: index upkeep cleanup"
	// LineOption is a change of a table's vacuum_index_cleanup option.
	LineOption = "dispatch: index upkeep option"
	// LineGaveWay is a maintenance backend signalled so a waiter or the freeze goes first.
	LineGaveWay = "dispatch: index upkeep gave way"
	// LineLeftoverDropped is the drop of an invalid index a rebuild left.
	LineLeftoverDropped = "dispatch: index upkeep leftover dropped"
	// LineCycleRestarted is a cycle whose cleanup did not start within the restart window.
	LineCycleRestarted = "dispatch: index upkeep cycle restarted"
	// LineWantServed is a want cleared once each graph of its table has a horizon above the want's
	// transaction ID, with the table's clean horizon.
	LineWantServed = "dispatch: index upkeep want served"
	// LineWantHeld is a want held behind the head cycle at a pass where a cut applied (wantCut),
	// logged once for each want, with the cycle's table, the cut and its readings.
	LineWantHeld = "dispatch: index upkeep want held"
	// LineNoGauge is logged once per process that has no gauge: only a rebuild's guards read one.
	LineNoGauge = "dispatch: index upkeep has no gauge; it starts no rebuild"
	// LineOverdue is the warning, at each pass, of a cycle due past its deadline, with its due time
	// and what held it.
	LineOverdue = "dispatch: index upkeep overdue"
	// LineGaugeFailing is the warning, at each pass, of a gauge with no good reading past the
	// failing age.
	LineGaugeFailing = "dispatch: database gauge failing"
)
