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
	// LineCleanup is a cleanup vacuum's end, the cycle's or a CleanupVacuum call's.
	LineCleanup = "dispatch: index upkeep cleanup"
	// LineSerialFallback is a parallel build's shared-memory segment refused, after which the
	// cycle builds serially.
	LineSerialFallback = "dispatch: index upkeep serial fallback"
	// LineSpill is a rebuild whose graph will outgrow the build memory, logged before it starts.
	LineSpill = "dispatch: index upkeep build will spill"
	// LineOption is a change of a table's vacuum_index_cleanup option.
	LineOption = "dispatch: index upkeep option"
	// LineGaveWay is a maintenance backend signalled so a waiter or the freeze goes first.
	LineGaveWay = "dispatch: index upkeep gave way"
	// LineLeftoverDropped is the drop of an invalid index a rebuild left.
	LineLeftoverDropped = "dispatch: index upkeep leftover dropped"
	// LineCycleRestarted is a cycle whose cleanup did not start within the restart window.
	LineCycleRestarted = "dispatch: index upkeep cycle restarted"
	// LineNoGauge is logged once per process that has no gauge.
	LineNoGauge = "dispatch: index upkeep has no gauge; it starts no rebuild or cleanup vacuum"
	// LineOverdue is the warning, at each pass, of a cycle due past its deadline; the first pass
	// past it also carries the cycle's failure, its count of overruns in a row and its warning.
	LineOverdue = "dispatch: index upkeep overdue"
	// LineGaugeFailing is the warning, at each pass, of a gauge with no good reading past the
	// failing age.
	LineGaugeFailing = "dispatch: database gauge failing"
)
