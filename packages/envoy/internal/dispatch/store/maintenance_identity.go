package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server: a server-side index build and the meaning vector prewarm pass's own transactions. The
// meaning vector owner repair's wait for older transactions leaves out a backend whose name begins
// with it (MaintenanceBackend).
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

const (
	MaintenanceIndexBuildApplication = MaintenanceApplicationPrefix + "index-build"
	// MeaningVectorPassApplicationName names the meaning vector prewarm pass's own transactions:
	// its partition and row prewarms. Neither writes an embeddings row or a copy, so the owner
	// repair's wait for older transactions leaves them out as it leaves out every maintenance
	// backend (meaningVectorRepairWaitsFor).
	MeaningVectorPassApplicationName = MaintenanceApplicationPrefix + "meaning-vector-pass"
)

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend of this
// login in this database. The prefix holds no LIKE wildcard.
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and a.application_name like '` + MaintenanceApplicationPrefix + `%'`
