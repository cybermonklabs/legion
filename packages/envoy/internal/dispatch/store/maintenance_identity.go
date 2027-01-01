package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server: a server-side index build and the meaning vector prewarm pass's own transactions. The
// meaning vector owner repair's wait for older transactions leaves out a backend whose name begins
// with it (MaintenanceBackend) while that backend holds no transaction id.
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

const (
	MaintenanceIndexBuildApplication = MaintenanceApplicationPrefix + "index-build"
	// MeaningVectorPassApplicationName names transactions that write no vectors, so an owner
	// repair need not wait for their potentially long reads.
	MeaningVectorPassApplicationName = MaintenanceApplicationPrefix + "meaning-vector-pass"
)

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend of this
// login in this database: one whose name begins with the prefix, which holds no LIKE wildcard, the
// owed index build's session, whose name a migration run finds it by (IndexBuildApplication), or a
// step of the search index compaction (SearchIndexStepApplicationName).
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and (a.application_name like '` + MaintenanceApplicationPrefix + `%'
		or a.application_name in ('` + IndexBuildApplication + `', '` + SearchIndexStepApplicationName + `'))`
