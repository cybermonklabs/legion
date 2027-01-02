package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server that builds no index, such as the meaning vector prewarm pass's own transactions. The
// meaning vector owner repair's wait for older transactions leaves out a backend whose name begins
// with it (MaintenanceBackend) while that backend holds no transaction id.
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

// MeaningVectorPassApplicationName names transactions that write no vectors, so an owner
// repair need not wait for their potentially long reads.
const MeaningVectorPassApplicationName = MaintenanceApplicationPrefix + "meaning-vector-pass"

// EarlierGraphBuildApplication is the application_name of a meaning graph build that legion-envoy-v72
// sent. Such a build outlives its process and can run for hours beside this one, so
// WritingClientBackend passes over it too. No session of this server sets it.
const EarlierGraphBuildApplication = MaintenanceApplicationPrefix + "index-build"

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend of this
// login in this database: one whose name begins with the prefix, which holds no LIKE wildcard, the
// session of an index build, whose name tells a migration run whether it may cancel that build
// (IndexBuildApplication, and SearchBM25BuildApplication for a bm25 build), or a step of the search
// index compaction (SearchIndexStepApplicationName).
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and (a.application_name like '` + MaintenanceApplicationPrefix + `%'
		or a.application_name in ('` + IndexBuildApplication + `', '` + SearchBM25BuildApplication + `', '` + SearchIndexStepApplicationName + `'))`
